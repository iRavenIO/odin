package credential_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/testkit"
)

type world struct {
	clock *testkit.FakeClock
	cache *testkit.FakeCache
	iss   *testkit.Issuer
	h     http.Handler
	got   credential.Caller
}

func setup(t *testing.T) *world {
	t.Helper()
	w := &world{clock: testkit.Clock(time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC))}
	w.cache = testkit.Cache(w.clock)
	w.iss = testkit.NewIssuer(t, w.cache, w.clock)
	w.h = w.iss.Verifier().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { w.got = credential.From(r.Context()) }))
	return w
}

// send returns the status and the error's code, if any.
func (w *world) send(cred string, headers ...string) (int, string) {
	r := httptest.NewRequest("GET", "/", nil)
	if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w.got = credential.Caller{}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	var b struct{ Error struct{ Code string } }
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	return rec.Code, b.Error.Code
}

func (w *world) refused(t *testing.T, code, cred string, headers ...string) {
	t.Helper()
	_, got := w.send(cred, headers...)
	require.Equal(t, code, got)
	require.Empty(t, w.got.Kind, "the handler ran")
}

func TestNoCredential_IsAnonymous(t *testing.T) {
	w := setup(t)
	status, _ := w.send("")
	require.Equal(t, 200, status)
	require.Equal(t, credential.Anonymous, w.got.Kind)
	require.Equal(t, w.iss.Tenant, w.got.Tenant)
}

func TestToken_FillsTheCaller(t *testing.T) {
	w := setup(t)
	user, ses := ids.New("usr"), ids.New("ses")
	w.send(w.iss.Token(t, map[string]any{"sub": user, "sid": ses, "role": "admin", "groups": []string{"grp_1"}, "attrs": map[string]string{"a": "b"}}))
	require.Equal(t, credential.Caller{Tenant: w.iss.Tenant, Kind: "user", User: user, Role: "admin", Client: "cli_test", Session: ses,
		Groups: []string{"grp_1"}, Attrs: map[string]string{"a": "b"}, AMR: []string{"pwd"}, SignedInAt: time.Unix(w.clock.Now().Unix(), 0), SaysSignedInAt: true}, w.got)
	w.send(w.iss.Token(t, map[string]any{"cid": "odin-internal", "sub": nil, "sid": nil}))
	require.Equal(t, credential.Internal, w.got.Kind)
}

func TestToken_WrongSignature(t *testing.T) {
	w := setup(t)
	good := w.iss.Token(t, nil)
	other := testkit.NewIssuer(t, w.cache, w.clock)
	forged := other.Token(t, map[string]any{"iss": w.iss.Base + "/heimdall", "tid": w.iss.Tenant})
	w.refused(t, "invalid_token", forged)

	// The head names our key, the signature is by another.
	w.refused(t, "invalid_token", strings.Split(good, ".")[0]+"."+strings.SplitN(forged, ".", 2)[1])

	enc := base64.RawURLEncoding.EncodeToString
	body := strings.Split(good, ".")[1]
	w.refused(t, "invalid_token", enc([]byte(`{"alg":"none"}`))+"."+body+".")
	hs, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "x"}).SignedString([]byte("k"))
	require.NoError(t, err)
	w.refused(t, "invalid_token", hs)
	w.refused(t, "invalid_token", "", "Authorization", "Bearer ")
	w.refused(t, "invalid_token", strings.Repeat("a", 5000))
}

func TestHeader_OtherSchemesAndTwoHeadersRefused(t *testing.T) {
	w := setup(t)
	w.refused(t, "invalid_token", "", "Authorization", "Basic abc")
	good := "Bearer " + w.iss.Token(t, nil)
	w.refused(t, "invalid_token", "", "Authorization", good, "Authorization", good)
}

func TestToken_Expired(t *testing.T) {
	w := setup(t)
	tok := w.iss.Token(t, nil)
	w.clock.Add(10*time.Minute - time.Second)
	status, _ := w.send(tok)
	require.Equal(t, 200, status)
	w.clock.Add(time.Second)
	w.refused(t, "invalid_token", tok)
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"exp": nil}))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"iat": nil}))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"iat": w.clock.Now().Add(61 * time.Second).Unix()}))
}

func TestToken_WrongIssuerOrAudience(t *testing.T) {
	w := setup(t)
	for claim, bad := range map[string]any{"iss": "https://evil.example.com/heimdall", "aud": []string{"cli_test"}, "tid": ids.New("tnt"),
		"sub": "someone", "sid": "x"} {
		w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{claim: bad}))
		w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{claim: nil}))
	}
}

func TestToken_RevokedSessionOrUser(t *testing.T) {
	w := setup(t)
	ctx := context.Background()
	user, ses := ids.New("usr"), ids.New("ses")
	tok := w.iss.Token(t, map[string]any{"sub": user, "sid": ses})
	status, _ := w.send(tok)
	require.Equal(t, 200, status)
	require.NoError(t, w.cache.Set(ctx, "heimdall:revoked:ses:"+ses, "1", time.Hour))
	w.clock.Add(5 * time.Second)
	w.refused(t, "invalid_token", tok)

	tok = w.iss.Token(t, map[string]any{"sub": user})
	w.clock.Add(time.Second)
	require.NoError(t, w.cache.Set(ctx, "heimdall:revoked:usr:"+user, strconv.FormatInt(w.clock.Now().Unix(), 10), time.Hour))
	w.clock.Add(5 * time.Second)
	w.refused(t, "invalid_token", tok)
	status, _ = w.send(w.iss.Token(t, map[string]any{"sub": user})) // signed in again
	require.Equal(t, 200, status)

	// Within one second the order is not known: refused.
	same := ids.New("usr")
	require.NoError(t, w.cache.Set(ctx, "heimdall:revoked:usr:"+same, strconv.FormatInt(w.clock.Now().Unix(), 10), time.Hour))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"sub": same}))

	// An entry without a time refuses.
	other := ids.New("usr")
	require.NoError(t, w.cache.Set(ctx, "heimdall:revoked:usr:"+other, "1", time.Hour))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"sub": other}))
}

func TestCacheDown_RefusesAndDoesNotAdmit(t *testing.T) {
	w := setup(t)
	tok, key := w.iss.Token(t, nil), w.iss.Key(t)
	w.cache.SetDown(true)
	w.refused(t, "cache_unavailable", tok)
	w.refused(t, "cache_unavailable", key)
}

func TestKeySet_UnknownKidReadsAtMostOnceAMinute(t *testing.T) {
	w := setup(t)
	stranger := testkit.NewIssuer(t, w.cache, w.clock)
	w.send(w.iss.Token(t, nil))
	require.Equal(t, 1, w.iss.Fetches())
	for range 5 {
		w.refused(t, "invalid_token", stranger.Token(t, nil))
	}
	require.Equal(t, 1, w.iss.Fetches())
	w.clock.Add(time.Minute)
	for range 5 {
		w.refused(t, "invalid_token", stranger.Token(t, nil))
	}
	require.Equal(t, 2, w.iss.Fetches())
	w.clock.Add(time.Hour)
	w.send(w.iss.Token(t, nil))
	require.Equal(t, 3, w.iss.Fetches())
}

func TestKeySet_Unreachable_IsNotCalledAnInvalidToken(t *testing.T) {
	w := setup(t)
	v := credential.NewVerifier(credential.Config{BaseURL: "http://127.0.0.1:1", Tenant: w.iss.Tenant}, w.cache, w.clock)
	w.h = v.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the handler ran") }))
	for range 2 {
		status, code := w.send(w.iss.Token(t, nil))
		require.Equal(t, 503, status)
		require.Equal(t, "store_unavailable", code)
	}
}

func TestKey_UnknownRevokedExpired(t *testing.T) {
	w := setup(t)
	ctx := context.Background()
	key := w.iss.Key(t, "huginn.call")
	status, _ := w.send(key)
	require.Equal(t, 200, status)
	require.Equal(t, []string{"huginn.call"}, w.got.Scopes)
	require.Empty(t, w.got.User)
	_, reported, _ := w.cache.Get(ctx, "heimdall:key_used:"+w.got.Key)
	require.True(t, reported)

	last := byte('A')
	if key[len(key)-1] == 'A' {
		last = 'B'
	}
	w.refused(t, "invalid_key", key[:len(key)-1]+string(last))
	w.refused(t, "invalid_key", "odk_short")

	w.send(key)
	id := w.got.Key
	require.NoError(t, w.cache.Set(ctx, "heimdall:revoked:key:"+id, "1", time.Hour))
	w.clock.Add(5 * time.Second) // the record is still in memory, the revocation is seen all the same
	w.refused(t, "invalid_key", key)

	gone := w.iss.Key(t)
	w.send(gone)
	require.NoError(t, w.cache.Del(ctx, testkit.KeyEntry(gone)))
	w.clock.Add(30 * time.Second)
	w.refused(t, "invalid_key", gone)

	old := w.iss.KeyWith(t, map[string]any{"expires_at": w.clock.Now().Add(time.Second).UnixMilli()})
	status, _ = w.send(old)
	require.Equal(t, 200, status)
	w.clock.Add(time.Second)
	w.refused(t, "invalid_key", old)
}

func TestKey_ActForUser_NeedsScope(t *testing.T) {
	w := setup(t)
	user := ids.New("usr")
	w.refused(t, "forbidden", w.iss.Key(t, "huginn.call"), "odin-user", user)
	may := w.iss.Key(t, "huginn.call", "act_for_user")
	w.iss.User(t, user, nil)
	w.send(may, "odin-user", user)
	require.Equal(t, user, w.got.User)
	require.Equal(t, credential.Key, w.got.Kind)
	w.refused(t, "invalid_request", may, "odin-user", "someone")
	w.refused(t, "invalid_request", may, "odin-user", user, "odin-user", ids.New("usr"))
}

func TestKey_OfAUser_ActsAsThatUserOnly(t *testing.T) {
	w := setup(t)
	user := ids.New("usr")
	key := w.iss.KeyWith(t, map[string]any{"user": user, "groups": []string{"grp_1"}}, "huginn.call")
	w.send(key)
	require.Equal(t, user, w.got.User)
	require.Equal(t, []string{"grp_1"}, w.got.Groups)
	w.refused(t, "forbidden", key, "odin-user", ids.New("usr"))
}

func TestTenant_NeverFromACallerField(t *testing.T) {
	w := setup(t)
	w.send(w.iss.Key(t), "odin-tenant", ids.New("tnt"), "tenant", ids.New("tnt"))
	require.Equal(t, w.iss.Tenant, w.got.Tenant)
	w.send(w.iss.Token(t, nil), "odin-user", ids.New("usr"))
	require.Equal(t, credential.User, w.got.Kind)
}

func TestNoLogLineHoldsACredential(t *testing.T) {
	var b bytes.Buffer
	logx.Setup(&b, "", true)
	defer logx.Setup(os.Stdout, "", false)
	w := setup(t)
	tok, key := w.iss.Token(t, nil), w.iss.Key(t)
	w.send(tok)
	w.send(key)
	w.cache.SetDown(true)
	w.clock.Add(time.Hour)
	w.send(tok)
	w.send(key)
	testkit.AssertNoSecrets(t, b.Bytes(), tok, key)
}

func TestKey_OfAUser_StopsWithin5sOfItsRecord(t *testing.T) {
	w := setup(t)
	user := ids.New("usr")
	own, server := w.iss.KeyWith(t, map[string]any{"user": user}), w.iss.Key(t)
	w.send(own)
	w.send(server)
	// "Sign out everywhere" revokes the user's tokens, not the user's keys.
	require.NoError(t, w.cache.Set(context.Background(), "heimdall:revoked:usr:"+user, strconv.FormatInt(w.clock.Now().Unix(), 10), time.Hour))
	w.clock.Add(5 * time.Second)
	status, _ := w.send(own)
	require.Equal(t, 200, status)
	// Suspending the user removes the record.
	require.NoError(t, w.cache.Del(context.Background(), testkit.KeyEntry(own)))
	w.clock.Add(5 * time.Second)
	w.refused(t, "invalid_key", own)
}

func TestKeySet_FirstReadFailed_TriedAgainAfter5s(t *testing.T) {
	w := setup(t)
	tok := w.iss.Token(t, nil)
	down := true
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if down {
			return nil, errors.New("down")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	v := credential.NewVerifier(credential.Config{BaseURL: w.iss.Base, Tenant: w.iss.Tenant, HTTP: client}, w.cache, w.clock)
	w.h = v.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	status, _ := w.send(tok)
	require.Equal(t, 503, status)
	down = false
	w.clock.Add(4 * time.Second)
	status, _ = w.send(tok)
	require.Equal(t, 503, status)
	w.clock.Add(time.Second)
	status, _ = w.send(tok)
	require.Equal(t, 200, status)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInfo_AKeyIsCountedByItselfWhoeverItActsFor(t *testing.T) {
	one := credential.Info(credential.With(context.Background(), credential.Caller{Kind: credential.Key, Key: "key_1", User: "usr_1"}))
	two := credential.Info(credential.With(context.Background(), credential.Caller{Kind: credential.Key, Key: "key_1", User: "usr_2"}))
	require.Equal(t, one.Key, two.Key)
	require.NotEqual(t, one.Subject, two.Subject) // they do not share kept answers
}
