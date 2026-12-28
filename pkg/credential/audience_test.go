package credential_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
)

// named has a verifier for one audience of its own.
func named(t *testing.T, audience string) *world {
	t.Helper()
	w := setup(t)
	v := credential.NewVerifier(credential.Config{BaseURL: w.iss.Base, Tenant: w.iss.Tenant, Audience: audience}, w.cache, w.clock)
	w.h = v.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { w.got = credential.From(r.Context()) }))
	return w
}

func TestAudience_OnlyItsOwnToken(t *testing.T) {
	w := named(t, "bifrost")
	user, ses := ids.New("usr"), ids.New("ses")
	signedIn := w.clock.Now().Add(-time.Hour).Unix()
	for _, form := range []string{`"bifrost"`, `["bifrost"]`} {
		status, _ := w.send(w.iss.Token(t, map[string]any{"aud": json.RawMessage(form), "sub": user, "sid": ses, "role": "admin", "auth_time": signedIn}))
		require.Equal(t, 200, status, form)
		require.Equal(t, credential.Caller{Tenant: w.iss.Tenant, Kind: credential.User, User: user, Role: "admin", Client: "cli_test",
			Session: ses, Audience: "bifrost", SignedInAt: time.Unix(signedIn, 0), SaysSignedInAt: true, AMR: []string{"pwd"}}, w.got)
	}
	for _, form := range []string{`"odin"`, `["odin"]`, `["bifrost","odin"]`, `["odin","bifrost"]`, `["bifrost","cli_test"]`,
		`["bifrost","bifrost"]`, `[]`, `""`, `[""]`, `null`, `"Bifrost"`, `"bifrost "`, `"bifrost odin"`, `"*"`, `{"bifrost":true}`, `true`} {
		w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": json.RawMessage(form)}))
	}
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": nil}))
}

func TestAudience_TheOrdinaryVerifier(t *testing.T) {
	for _, audience := range []string{"", "odin"} {
		w := named(t, audience)
		w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost"}))
		status, _ := w.send(w.iss.Token(t, map[string]any{"aud": []string{"odin", "cli_test"}}))
		require.Equal(t, 200, status)
		require.Empty(t, w.got.Audience)
		status, _ = w.send(w.iss.KeyWith(t, map[string]any{"user_id": ids.New("usr")}))
		require.Equal(t, 200, status)
		status, _ = w.send("")
		require.Equal(t, 200, status)
	}
}

func TestAudience_NoKey(t *testing.T) {
	w := named(t, "bifrost")
	w.refused(t, "invalid_token", w.iss.KeyWith(t, map[string]any{"user_id": ids.New("usr")}))
}

func TestAudience_NoHeaderThatNamesAUser(t *testing.T) {
	w := named(t, "bifrost")
	user := ids.New("usr")
	token := w.iss.Token(t, map[string]any{"aud": "bifrost", "sub": user})
	for _, named := range []string{user, ids.New("usr"), ""} {
		w.refused(t, "invalid_token", token, "odin-user", named)
	}
	status, _ := w.send(token)
	require.Equal(t, 200, status, "the token alone is right")
}

func TestAudience_NoServiceToken(t *testing.T) {
	w := named(t, "bifrost")
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "cid": "odin-internal", "sub": nil, "sid": nil}))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "cid": "odin-internal", "first_party": nil}))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "cid": "odin-internal"}))
}

func TestAudience_NoTokenOfAnotherApplication(t *testing.T) {
	w := named(t, "bifrost")
	for _, form := range []string{"null", "false", `"true"`, "1", "[true]"} {
		w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "first_party": json.RawMessage(form)}))
	}
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "first_party": nil}))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "first_party": nil, "own_app": true}))
}

func TestAudience_NoCallWithoutACredential(t *testing.T) {
	w := named(t, "bifrost")
	status, code := w.send("")
	require.Equal(t, 401, status)
	require.Equal(t, "missing_credentials", code)
	require.Empty(t, w.got.Kind, "the handler ran")
}

// What holds for every token holds here too.
func TestAudience_ARevokedSession(t *testing.T) {
	w := named(t, "bifrost")
	ses := ids.New("ses")
	require.NoError(t, w.cache.Set(t.Context(), cache.Key("heimdall", "revoked", "ses", ses), "1", 0))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "sid": ses}))
	w.refused(t, "invalid_token", w.iss.Token(t, map[string]any{"aud": "bifrost", "exp": w.clock.Now().Unix()}))
}
