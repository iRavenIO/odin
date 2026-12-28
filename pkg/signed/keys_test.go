package signed_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/signed"
)

// web answers for the issuers and counts the reads of each address.
type web struct {
	mu      sync.Mutex
	answers map[string]string
	reads   map[string]int
	// hold, when set, keeps every answer back until it is closed.
	hold chan struct{}
}

func (w *web) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	w.reads[r.URL.String()]++
	hold := w.hold
	w.mu.Unlock()
	if hold != nil {
		<-hold
	}
	w.mu.Lock()
	answer, ok := w.answers[r.URL.String()]
	w.mu.Unlock()
	if !ok {
		return nil, errors.New("nobody answers")
	}
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}
	if to, moved := strings.CutPrefix(answer, "to "); moved {
		res.StatusCode = http.StatusFound
		res.Header.Set("Location", to)
	}
	return res, nil
}

func (w *web) client() *http.Client { return &http.Client{Transport: w} }

func (w *web) set(address, answer string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answers[address] = answer
}

func (w *web) hang(until chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hold = until
}

func (w *web) release() {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.hold)
	w.hold = nil
}

func (w *web) count(address string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reads[address]
}

func keySet(t *testing.T, pairs ...pair) string {
	t.Helper()
	keys := []signed.JWK{}
	for _, p := range pairs {
		keys = append(keys, p.jwk(t))
	}
	b, err := json.Marshal(map[string]any{"keys": keys})
	require.NoError(t, err)
	return string(b)
}

type hand struct {
	mu  sync.Mutex
	now time.Time
}

func (h *hand) Now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *hand) add(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

func reader() (*signed.KeySets, *web, *hand) {
	w := &web{answers: map[string]string{}, reads: map[string]int{}}
	h := &hand{now: time.Unix(start, 0)}
	return signed.NewKeySets(w.client(), h.Now), w, h
}

const (
	setA = "https://a.example.com/thing/.well-known/jwks.json"
	setB = "https://b.example.com/thing/.well-known/jwks.json"
	issA = "https://a.example.com/thing"
	issB = "https://b.example.com/thing"
)

func TestKeySets_KeepsIssuersApart(t *testing.T) {
	sets, w, _ := reader()
	a, b := newPair(t), newPair(t)
	w.set(setA, keySet(t, a))
	w.set(setB, keySet(t, b))
	for _, c := range []struct {
		issuer string
		key    pair
		want   error
	}{{issA, a, nil}, {issB, b, nil}, {issA, b, signed.KeyUnknown}, {issB, a, signed.KeyUnknown}} {
		_, err := sets.Key(t.Context(), c.issuer, c.key.kid)
		require.ErrorIs(t, err, c.want)
	}

	// The same through Open: both sets were read before.
	p := payload()
	p.Issuer = issA
	x := signed.Expect{Type: docType, Issuer: issA, Tenant: tenant, Person: signed.ForPerson(person), Name: docName,
		Now: time.Unix(start, 0), Keys: sets.Key, OnCluster: &signed.Cluster{Head: []byte(headOf(3, 41, b.kid))}}
	_, err := signed.Open(t.Context(), []byte(seal(t, docType, p, b)), x)
	require.ErrorIs(t, err, signed.KeyUnknown)
}

func TestKeySets_ReadsAgain(t *testing.T) {
	sets, w, clock := reader()
	first, next := newPair(t), newPair(t)
	w.set(setA, keySet(t, first))
	find := func(p pair) error { _, err := sets.Key(t.Context(), issA, p.kid); return err }

	require.NoError(t, find(first))
	require.NoError(t, find(first))
	require.Equal(t, 1, w.count(setA), "a known key costs no read")
	w.set(setA, keySet(t, next))
	require.ErrorIs(t, find(next), signed.KeyUnknown)
	require.Equal(t, 1, w.count(setA), "invented keys cause no flood")
	clock.add(10 * time.Second)
	require.NoError(t, find(next))
	require.Equal(t, 2, w.count(setA))
	require.ErrorIs(t, find(first), signed.KeyUnknown, "a key that is no longer published")

	clock.add(50*time.Minute - time.Second)
	require.NoError(t, find(next))
	require.Equal(t, 2, w.count(setA))
	w.set(setA, keySet(t))
	clock.add(10*time.Minute + time.Second)
	require.ErrorIs(t, find(next), signed.KeyUnknown, "after an hour the set is read again")
	require.Equal(t, 3, w.count(setA))
}

func TestKeySets_IssuerAway(t *testing.T) {
	sets, w, clock := reader()
	key, other := newPair(t), newPair(t)
	find := func(p pair) error { _, err := sets.Key(t.Context(), issA, p.kid); return err }
	require.ErrorIs(t, find(key), signed.KeysUnavailable)
	clock.add(10 * time.Second)
	w.set(setA, keySet(t, key))
	require.NoError(t, find(key))
	for _, answer := range []string{"<html>", "{}", `{"keys":null}`, "to " + setB, strings.Repeat(" ", 1<<20) + keySet(t, key)} {
		w.set(setA, answer)
		w.set(setB, keySet(t, other))
		clock.add(30 * 24 * time.Hour)
		require.NoError(t, find(key), "the keys that were read stay")
		require.ErrorIs(t, find(other), signed.KeysUnavailable)
	}
	require.Zero(t, w.count(setB), "a redirect is not followed")
}

// An issuer that takes the call and never answers holds up nobody who has the key.
func TestKeySets_IssuerHangs(t *testing.T) {
	sets, w, clock := reader()
	key, other := newPair(t), newPair(t)
	w.set(setA, keySet(t, key))
	find := func(ctx context.Context, p pair) error { _, err := sets.Key(ctx, issA, p.kid); return err }
	require.NoError(t, find(t.Context(), key))
	over, cancel := context.WithCancel(t.Context())
	cancel()

	w.hang(make(chan struct{}))
	clock.add(50 * time.Minute)
	require.NoError(t, find(t.Context(), key), "the early read runs beside the call")
	clock.add(24 * time.Hour)
	require.NoError(t, find(over, key), "a caller without time left has the key too")
	require.ErrorIs(t, find(over, other), signed.KeysUnavailable)

	// The read fails, and the next one hangs again: now nobody waits.
	w.set(setA, "<html>")
	w.release()
	require.ErrorIs(t, find(t.Context(), other), signed.KeysUnavailable)
	w.hang(make(chan struct{}))
	clock.add(time.Hour - time.Second)
	for range 3 {
		require.NoError(t, find(t.Context(), key))
	}

	// The issuer is back, without the key.
	w.set(setA, keySet(t, other))
	w.release()
	clock.add(time.Minute)
	require.NoError(t, find(t.Context(), other))
	require.ErrorIs(t, find(t.Context(), key), signed.KeyUnknown)
}

// A read that failed long ago says nothing about the issuer now.
func TestKeySets_OldFailureDoesNotKeepAWithdrawnKey(t *testing.T) {
	sets, w, clock := reader()
	key, next := newPair(t), newPair(t)
	w.set(setA, keySet(t, key))
	find := func(p pair) error { _, err := sets.Key(t.Context(), issA, p.kid); return err }
	require.NoError(t, find(key))
	w.set(setA, "<html>")
	clock.add(20 * time.Second)
	require.ErrorIs(t, find(next), signed.KeysUnavailable)
	w.set(setA, keySet(t, next))
	clock.add(time.Hour)
	require.ErrorIs(t, find(key), signed.KeyUnknown)
}

func TestKeySets_TakesOnlyKeysNamedByTheirThumbprint(t *testing.T) {
	sets, w, _ := reader()
	good, bad := newPair(t), newPair(t)
	named := bad.jwk(t)
	named.Kid = "chosen"
	b, err := json.Marshal(map[string]any{"keys": []any{named, map[string]string{"kty": "RSA", "kid": "rsa"}, 5, good.jwk(t)}})
	require.NoError(t, err)
	w.set(setA, string(b))
	_, err = sets.Key(t.Context(), issA, good.kid)
	require.NoError(t, err)
	for _, kid := range []string{"chosen", bad.kid, "rsa", ""} {
		_, err = sets.Key(t.Context(), issA, kid)
		require.ErrorIs(t, err, signed.KeyUnknown, kid)
	}
}

func TestKeySets_NeedsTLSOrThisMachine(t *testing.T) {
	sets, w, _ := reader()
	key := newPair(t)
	for iss, ok := range map[string]bool{"http://odin.example.com/thing": false, "ftp://odin.example.com": false, "odin.example.com": false,
		"https://user@odin.example.com/thing": false, "https://odin.example.com/thing?x=": false, "https://odin.example.com/thing?": false, "https://odin.example.com/thing#": false, "": false,
		"http://127.0.0.1:8080/thing": true, "http://localhost:8080/thing": true, "http://[::1]:8080/thing": true, "https://odin.example.com": true} {
		w.set(iss+"/.well-known/jwks.json", keySet(t, key))
		_, err := sets.Key(t.Context(), iss, key.kid)
		if ok {
			require.NoError(t, err, iss)
			continue
		}
		require.ErrorIs(t, err, signed.KeysUnavailable, iss)
		require.Zero(t, w.count(iss+"/.well-known/jwks.json"), iss)
	}
}

func TestKeySets_ManyCallsReadOnce(t *testing.T) {
	sets, w, _ := reader()
	key := newPair(t)
	w.set(setA, keySet(t, key))
	w.hang(make(chan struct{}))
	var calls sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		calls.Go(func() { _, errs[i] = sets.Key(t.Context(), issA, key.kid) })
	}
	w.release()
	calls.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, 1, w.count(setA))
}

func TestJWK_Thumbprint(t *testing.T) {
	// The key of RFC 7515, appendix A.3. The thumbprint was reckoned apart from this package.
	j := signed.JWK{Kty: "EC", Crv: "P-256", X: "f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU",
		Y: "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0", Kid: "oKIywvGUpTVTyxMQ3bwIIeQUudfr_CkLMjCE19ECD-U"}
	key, err := j.Key()
	require.NoError(t, err)
	got, err := signed.NewJWK(key)
	require.NoError(t, err)
	require.Equal(t, "ES256", got.Alg)
	require.Equal(t, "sig", got.Use)
	got.Alg, got.Use = "", ""
	require.Equal(t, j, got)

	for name, change := range map[string]func(*signed.JWK){
		"off the curve": func(j *signed.JWK) { j.Y = j.X },
		"short":         func(j *signed.JWK) { j.X = j.X[:20] },
		"line end":      func(j *signed.JWK) { j.X = j.X[:20] + "\n" + j.X[20:] },
		"curve":         func(j *signed.JWK) { j.Crv = "P-384" },
		"algorithm":     func(j *signed.JWK) { j.Alg = "ES384" },
		"use":           func(j *signed.JWK) { j.Use = "enc" },
		"kid":           func(j *signed.JWK) { j.Kid = "" },
	} {
		bad := j
		change(&bad)
		_, err := bad.Key()
		require.Error(t, err, name)
	}
}
