package testkit

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
)

// Issuer stands for Heimdall in a test: it signs tokens, publishes keys and answers with its key set.
type Issuer struct {
	Tenant, Base string
	Fetches      func() int
	cache        cache.Client
	clock        clock.Clock
	kid          string
	key          *ecdsa.PrivateKey
}

// NewIssuer makes an Issuer with a fresh tenant and a fresh signing key.
func NewIssuer(t *testing.T, c cache.Client, clk clock.Clock) *Issuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	i := &Issuer{Tenant: ids.New("tnt"), cache: c, clock: clk, kid: ids.New("sig"), key: key}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	set, err := json.Marshal(map[string]any{"keys": []map[string]string{
		{"kty": "EC", "crv": "P-256", "alg": "ES256", "use": "sig", "kid": i.kid, "x": b64(point[1:33]), "y": b64(point[33:])}}})
	if err != nil {
		t.Fatal(err)
	}
	fetched := make(chan int, 1)
	fetched <- 0
	i.Fetches = func() int { n := <-fetched; fetched <- n; return n }
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/heimdall/.well-known/jwks.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fetched <- <-fetched + 1
		_, _ = w.Write(set)
	}))
	t.Cleanup(s.Close)
	i.Base = s.URL
	return i
}

// Verifier makes a verifier that trusts this issuer.
func (i *Issuer) Verifier() *credential.Verifier {
	return credential.NewVerifier(credential.Config{BaseURL: i.Base, Tenant: i.Tenant}, i.cache, i.clock)
}

// Token signs a token of a user. claims changes or, with nil, removes a claim.
func (i *Issuer) Token(t *testing.T, claims map[string]any) string {
	t.Helper()
	now := i.clock.Now()
	c := jwt.MapClaims{"iss": i.Base + "/heimdall", "sub": ids.New("usr"), "tid": i.Tenant, "aud": []string{"odin", "cli_test"},
		"sid": ids.New("ses"), "cid": "cli_test", "first_party": true, "iat": now.Unix(), "auth_time": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(), "amr": []string{"pwd"}}
	for k, v := range claims {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, c)
	tok.Header["kid"] = i.kid
	s, err := tok.SignedString(i.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// AppToken is a token of another application that signed a user in and was granted these scopes: it has no
// first_party claim. claims overwrite, as in Token, which makes the token of one of the platform's own.
func (i *Issuer) AppToken(t *testing.T, claims map[string]any, scopes ...string) string {
	t.Helper()
	all := map[string]any{"cid": "cli_app", "aud": []string{"odin", "cli_app"}, "first_party": nil,
		"scope": strings.Join(scopes, " ")}
	maps.Copy(all, claims)
	return i.Token(t, all)
}

// Run makes the credential of a run of a user and publishes that it is good, with the user's record. fields change the claim
// run. A second call for the same run and service makes another credential that is as good.
func (i *Issuer) Run(t *testing.T, user, run string, fields map[string]any, scopes ...string) string {
	t.Helper()
	of := map[string]any{"id": run, "service": "kcl_01arz3ndektsv4rrffq69g5fav", "grant": "rgr_01arz3ndektsv4rrffq69g5fav"}
	maps.Copy(of, fields)
	service, _ := of["service"].(string)
	grant, _ := of["grant"].(string)
	if err := i.cache.Set(context.Background(), credential.RunEntry(service, run), grant, 0); err != nil {
		t.Fatal(err)
	}
	if _, found, err := i.cache.Get(context.Background(), UserEntry(user)); err != nil || !found {
		i.User(t, user, nil)
	}
	return i.Token(t, map[string]any{"sub": user, "sid": nil, "cid": nil, "first_party": nil, "auth_time": nil, "amr": nil,
		"run": of, "scope": strings.Join(scopes, " ")})
}

// Key makes a key and publishes its record.
func (i *Issuer) Key(t *testing.T, scopes ...string) string { return i.KeyWith(t, nil, scopes...) }

// KeyWith makes a key whose record is changed by fields: user, groups, client or expires_at.
func (i *Issuer) KeyWith(t *testing.T, fields map[string]any, scopes ...string) string {
	t.Helper()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	id := ids.New("key")
	raw := "odk_" + strings.TrimPrefix(id, "key_") + "_" + base64.RawURLEncoding.EncodeToString(secret)
	rec := map[string]any{"key_id": id, "user": nil, "scopes": scopes, "expires_at": nil}
	for k, v := range fields {
		rec[k] = v
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := i.cache.Set(context.Background(), KeyEntry(raw), string(b), 0); err != nil {
		t.Fatal(err)
	}
	return raw
}

// User publishes the record of an active user, which a key that names the user with odin-user needs. fields
// are role, groups and attrs; nil makes a user with none of them. A second call replaces the record.
func (i *Issuer) User(t *testing.T, id string, fields map[string]any) {
	t.Helper()
	rec := maps.Clone(fields)
	if rec == nil {
		rec = map[string]any{}
	}
	rec["v"] = 1
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := i.cache.Set(context.Background(), UserEntry(id), string(b), 0); err != nil {
		t.Fatal(err)
	}
}

// UserEntry is where a user's record is published. Removing it is what a suspension does.
func UserEntry(id string) string { return cache.Key("heimdall", "user", id) }

// KeyEntry is where a key's record is published.
func KeyEntry(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return cache.Key("heimdall", "key", hex.EncodeToString(sum[:]))
}

// AssertNoSecrets fails if a log holds one of the secrets.
func AssertNoSecrets(t *testing.T, logs []byte, secrets ...string) {
	t.Helper()
	for n, s := range secrets {
		if s == "" {
			t.Fatalf("secret %d is empty, so nothing was checked", n)
		}
		if bytes.Contains(logs, []byte(s)) {
			t.Errorf("the log holds secret %d", n)
		}
	}
}

// CallTwice sends the same request twice, asserts that both answers are equal and returns the answer. That the effect
// happened once is for the test to assert afterwards.
func CallTwice(t *testing.T, do func() *http.Response) (status int, body []byte) {
	t.Helper()
	read := func() (int, []byte) {
		r := do()
		defer func() { _ = r.Body.Close() }()
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return r.StatusCode, b
	}
	s1, b1 := read()
	s2, b2 := read()
	if s1 != s2 || !bytes.Equal(b1, b2) {
		t.Fatalf("the answers differ: %d and %d, %d and %d bytes", s1, s2, len(b1), len(b2))
	}
	return s1, b1
}
