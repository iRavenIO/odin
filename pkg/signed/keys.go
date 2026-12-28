package signed

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// JWK is a public key in the form of a key set (RFC 7517). Only a key of ES256 is one.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	Kid string `json:"kid,omitempty"`
	Alg string `json:"alg,omitempty"`
	Use string `json:"use,omitempty"`
}

// NewJWK gives a public key the form that a key set publishes. Its kid is the thumbprint.
func NewJWK(key *ecdsa.PublicKey) (JWK, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return JWK{}, errors.New("signed: the key is not of the curve P-256")
	}
	point, err := key.Bytes()
	if err != nil {
		return JWK{}, errors.New("signed: the key is not a point of its curve")
	}
	j := JWK{Kty: "EC", Crv: "P-256", X: encode(point[1 : 1+half]), Y: encode(point[1+half:]), Alg: algorithm, Use: "sig"}
	// The members of RFC 7638, in its order and without space.
	sum := sha256.Sum256([]byte(`{"crv":"` + j.Crv + `","kty":"` + j.Kty + `","x":"` + j.X + `","y":"` + j.Y + `"}`))
	j.Kid = encode(sum[:])
	return j, nil
}

// Key gives the public key, if it is a key of ES256 and its kid is its thumbprint.
func (j JWK) Key() (*ecdsa.PublicKey, error) {
	wrong := errors.New("signed: not a public key of ES256 named by its thumbprint")
	if j.Kty != "EC" || j.Crv != "P-256" || j.Alg != "" && j.Alg != algorithm || j.Use != "" && j.Use != "sig" {
		return nil, wrong
	}
	x, errX := decode(j.X)
	y, errY := decode(j.Y)
	if errX != nil || errY != nil || len(x) != half || len(y) != half {
		return nil, wrong
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
	if err != nil {
		return nil, wrong
	}
	if print, err := Thumbprint(key); err != nil || print != j.Kid {
		return nil, wrong
	}
	return key, nil
}

// Thumbprint is the kid of a key: its JWK thumbprint (RFC 7638) with SHA-256, as base64url.
func Thumbprint(key *ecdsa.PublicKey) (string, error) {
	j, err := NewJWK(key)
	return j.Kid, err
}

// KeyFunc finds a public key of an issuer. Open gives it the expected issuer, never the one that a document names. It
// returns KeyUnknown for a key that the issuer does not publish.
type KeyFunc func(ctx context.Context, issuer, kid string) (*ecdsa.PublicKey, error)

const (
	// keysAge is after how long a key set is read again.
	keysAge = time.Hour
	// keysEarly is when the next read begins, so that an issuer that hangs is noticed while the set still counts.
	keysEarly = 50 * time.Minute
	// keysPause is the least time between two reads for one issuer, so that documents with invented keys cause no
	// flood of them.
	keysPause   = 10 * time.Second
	readTimeout = 5 * time.Second
	readLargest = 1 << 20
)

// KeySets reads the published key sets of issuers. Its method Key is a KeyFunc.
type KeySets struct {
	http *http.Client
	now  func() time.Time

	mu   sync.Mutex
	sets map[string]*keySet
}

type keySet struct {
	keys        map[string]*ecdsa.PublicKey
	read, tried time.Time
	reading     chan struct{}
	// failed is why the last read failed, and failedAt when it began. Both are empty after a read that succeeded.
	failed   error
	failedAt time.Time
}

// NewKeySets reads with the client, or with one of its own when it is nil. now is the clock.
func NewKeySets(client *http.Client, now func() time.Time) *KeySets {
	return &KeySets{http: publicReader(client), now: now, sets: map[string]*keySet{}}
}

// publicReader is a client that reads an issuer's public records from the issuer's own address and from no other.
func publicReader(client *http.Client) *http.Client {
	c := http.Client{}
	if client != nil {
		c = *client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.Timeout <= 0 || c.Timeout > readTimeout {
		c.Timeout = readTimeout
	}
	return &c
}

// Key finds a key in the set at <issuer>/.well-known/jwks.json. The set of each issuer is kept apart. It is read again
// after an hour and when a kid is unknown, at most every 10 seconds. While it cannot be read, the keys that were read
// before stay in use without a limit: the product may be away, and a document's own end and the head bound its use. For an
// hour after a read that failed nobody waits for the next one.
func (s *KeySets) Key(ctx context.Context, issuer, kid string) (*ecdsa.PublicKey, error) {
	address, err := wellKnown(issuer, "jwks.json")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", KeysUnavailable, err)
	}
	s.mu.Lock()
	set := s.sets[issuer]
	if set == nil {
		set = &keySet{}
		s.sets[issuer] = set
	}
	for {
		now := s.now()
		key := set.keys[kid]
		if set.reading == nil && !(key != nil && within(now, set.read, keysEarly)) {
			if within(now, set.tried, keysPause) {
				break
			}
			set.tried, set.reading = now, make(chan struct{})
			// The read is for every caller that waits, so the end of one call does not end it.
			go s.fetch(context.WithoutCancel(ctx), set, address)
		}
		if key != nil && (within(now, set.read, keysAge) || within(now, set.failedAt, keysAge)) {
			break
		}
		done := set.reading
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			if key != nil {
				return key, nil
			}
			return nil, fmt.Errorf("%w: %w", KeysUnavailable, ctx.Err())
		}
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	switch key := set.keys[kid]; {
	case key != nil:
		return key, nil
	case set.failed != nil:
		return nil, fmt.Errorf("%w: %w", KeysUnavailable, set.failed)
	}
	return nil, KeyUnknown
}

// within says whether less than d passed since then. A clock that was set back makes it false.
func within(now, then time.Time, d time.Duration) bool {
	return !then.IsZero() && !now.Before(then) && now.Sub(then) < d
}

func (s *KeySets) fetch(ctx context.Context, set *keySet, address string) {
	keys, err := s.get(ctx, address)
	s.mu.Lock()
	defer s.mu.Unlock()
	set.failed, set.failedAt = err, set.tried
	if err == nil {
		set.keys, set.read, set.failedAt = keys, set.tried, time.Time{}
	}
	close(set.reading)
	set.reading = nil
}

func (s *KeySets) get(ctx context.Context, address string) (map[string]*ecdsa.PublicKey, error) {
	body, err := fetch(ctx, s.http, address)
	if err != nil {
		return nil, err
	}
	var a struct {
		Keys *[]jsontext.Value `json:"keys"`
	}
	if json.Unmarshal(body, &a) != nil || a.Keys == nil {
		return nil, errors.New("signed: the answer is not a key set")
	}
	keys := map[string]*ecdsa.PublicKey{}
	for _, raw := range *a.Keys {
		// A key of another form is for somebody else.
		var j JWK
		if json.Unmarshal(raw, &j) != nil {
			continue
		}
		if key, err := j.Key(); err == nil {
			keys[j.Kid] = key
		}
	}
	return keys, nil
}

func fetch(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	// A cache on the way may hold a list from before the newest key.
	req.Header.Set("Cache-Control", "no-cache")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("signed: %s answered %d", address, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, readLargest+1))
	if err != nil {
		return nil, err
	}
	if len(body) > readLargest {
		return nil, errors.New("signed: the answer is too large")
	}
	return body, nil
}

// wellKnown is the address of a public record of an issuer. The issuer's word counts only because TLS shows who
// answers, so an address without TLS is taken on this machine only.
func wellKnown(issuer, name string) (string, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.User != nil || strings.ContainsAny(issuer, "?#") {
		return "", errors.New("signed: the issuer is not an address")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
		return "", errors.New("signed: the issuer is not https")
	}
	return strings.TrimRight(issuer, "/") + "/.well-known/" + name, nil
}
