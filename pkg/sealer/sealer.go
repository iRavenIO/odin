// Package sealer seals and opens small secrets through the key service. It is the only code that speaks to it,
// and nothing here returns a key.
package sealer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/instance"
)

const (
	timeout         = 2 * time.Second
	accountFile     = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	maxAnswer       = 4 << 20
	developmentLife = time.Minute
)

// ErrOpen is a sealed value that does not open: it was changed, moved to another place, or sealed with another key.
var ErrOpen = errors.New("sealer: the value does not open")

// ErrRefused is a key that this service may not use in this way.
var ErrRefused = errors.New("sealer: the key service refused")

// Sealer is a signed-in connection to the key service.
type Sealer struct {
	address string
	// mount is where the installation's keys are, login where its services sign in.
	mount, login string
	http         *http.Client
	clock        clock.Clock
	signIn       func(ctx context.Context) (token string, life time.Duration, err error)

	mu    sync.Mutex
	token string
	renew time.Time
}

func open(address string, name instance.Name) (*Sealer, error) {
	if err := name.Check(); err != nil {
		return nil, err
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("sealer: the address is not http:// or https://")
	}
	return &Sealer{address: strings.TrimRight(address, "/"), mount: name.TransitMount(), login: name.SignInPath() + "/login",
		clock: clock.System{}, http: &http.Client{
			// A redirect would carry the token to another place.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Open signs in with the service's Kubernetes account and the role, where the installation of that name does. It
// sends nothing before the first use. The name of a development stack is refused: its mount and its other names
// have no installation in them, so it could meet what belongs to another.
func Open(address, role string, name instance.Name) (*Sealer, error) {
	s, err := open(address, name)
	if err != nil {
		return nil, err
	}
	if role == "" {
		return nil, errors.New("sealer: a role is needed")
	}
	if name.IsDev() {
		return nil, errors.New("sealer: ODIN_NAME " + instance.Dev + " is for a development stack, which signs in with a token file")
	}
	s.signIn = func(ctx context.Context) (string, time.Duration, error) { return s.kubernetes(ctx, role, accountFile) }
	return s, nil
}

// OpenWithTokenFile uses the token in a file. It is for development only.
func OpenWithTokenFile(address, file string, name instance.Name) (*Sealer, error) {
	s, err := open(address, name)
	if err != nil {
		return nil, err
	}
	s.signIn = func(context.Context) (string, time.Duration, error) {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", 0, errors.New("sealer: the token file cannot be read")
		}
		return strings.TrimSpace(string(b)), developmentLife, nil
	}
	return s, nil
}

func (s *Sealer) kubernetes(ctx context.Context, role, file string) (string, time.Duration, error) {
	account, err := os.ReadFile(file)
	if err != nil {
		return "", 0, errors.New("sealer: the service account's token cannot be read")
	}
	var a struct {
		Auth struct {
			Token string `json:"client_token"`
			Life  int    `json:"lease_duration"`
		} `json:"auth"`
	}
	status, err := s.post(ctx, s.login, "", map[string]string{"role": role, "jwt": strings.TrimSpace(string(account))}, &a)
	if err != nil {
		return "", 0, err
	}
	if status != http.StatusOK || a.Auth.Token == "" {
		return "", 0, ErrRefused
	}
	return a.Auth.Token, time.Duration(a.Auth.Life) * time.Second, nil
}

// current returns the token, signing in again when two thirds of its life have passed.
func (s *Sealer) current(ctx context.Context, used string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	if s.token != "" && s.token != used && now.Before(s.renew) {
		return s.token, nil
	}
	token, life, err := s.signIn(ctx)
	if err != nil {
		return "", err
	}
	s.token, s.renew = token, now.Add(life*2/3)
	return token, nil
}

func unavailable() error { return errs.New("key_service_unavailable") }

func (s *Sealer) post(ctx context.Context, path, token string, in, out any) (int, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.address+"/v1/"+path, bytes.NewReader(body))
	if err != nil {
		return 0, unavailable()
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	res, err := s.http.Do(req)
	if err != nil {
		return 0, unavailable()
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return 0, unavailable()
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusBadRequest, http.StatusForbidden:
	default:
		// Only these three are judgements of the request. A redirect, a missing path or a failure is not.
		return 0, unavailable()
	}
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, out); err != nil {
			return 0, unavailable()
		}
	}
	return res.StatusCode, nil
}

var keyName = regexp.MustCompile(`^odin-[a-z]+-[a-z][a-z-]*$`)

type answer struct {
	Data struct {
		Ciphertext string `json:"ciphertext"`
		Plaintext  string `json:"plaintext"`
	} `json:"data"`
}

func (s *Sealer) transit(ctx context.Context, verb, key string, in map[string]string) (answer, int, error) {
	if !keyName.MatchString(key) {
		return answer{}, 0, errors.New("sealer: a key is named odin-<product>-<purpose>")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	used := ""
	for {
		token, err := s.current(ctx, used)
		if err != nil {
			return answer{}, 0, err
		}
		var a answer
		status, err := s.post(ctx, s.mount+"/"+verb+"/"+key, token, in, &a)
		if err != nil {
			return answer{}, 0, err
		}
		if status == http.StatusForbidden {
			if used == "" { // the token may have been ended early: sign in once more
				used = token
				continue
			}
			return answer{}, status, ErrRefused
		}
		return a, status, nil
	}
}

// Seal seals a value for one place. aad names the table, the row and the column; Open needs the same.
func (s *Sealer) Seal(ctx context.Context, key string, plaintext []byte, aad string) (string, error) {
	if aad == "" {
		return "", errors.New("sealer: the place of the value is needed")
	}
	a, status, err := s.transit(ctx, "encrypt", key, map[string]string{"plaintext": base64.StdEncoding.EncodeToString(bind(plaintext, aad))})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || a.Data.Ciphertext == "" {
		return "", ErrRefused
	}
	return a.Data.Ciphertext, nil
}

// Open opens a value that was sealed with the same key for the same place.
func (s *Sealer) Open(ctx context.Context, key string, sealed string, aad string) ([]byte, error) {
	a, status, err := s.transit(ctx, "decrypt", key, map[string]string{"ciphertext": sealed})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, ErrOpen
	}
	b, err := base64.StdEncoding.DecodeString(a.Data.Plaintext)
	if err != nil {
		return nil, ErrOpen
	}
	return unbind(b, aad)
}

// bind writes the length of aad, aad and the value, so that what is sealed says where it belongs.
func bind(plaintext []byte, aad string) []byte {
	out := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(aad)+len(plaintext)), uint32(len(aad)))
	return append(append(out, aad...), plaintext...)
}

func unbind(b []byte, aad string) ([]byte, error) {
	want := bind(nil, aad)
	if aad == "" || !bytes.HasPrefix(b, want) {
		return nil, ErrOpen
	}
	return b[len(want):], nil
}
