package authz_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestDecide_AnotherApplication(t *testing.T) {
	authz.RegisterRole("owner", "test.write")
	clk := testkit.Clock(time.Now())
	issuer := testkit.NewIssuer(t, testkit.Cache(clk), clk)
	call := func(token string) (got credential.Caller, status int) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		issuer.Verifier().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = credential.From(r.Context())
		})).ServeHTTP(w, req)
		return got, w.Code
	}
	owner := map[string]any{"role": "owner", "groups": []string{"grp_x"}, "attrs": map[string]string{"a": "b"}}
	role := authz.Rule{Permission: "test.write"}
	anyUser := authz.Rule{AllowUser: true}
	scoped := authz.Rule{AllowUser: true, UserScope: "huginn.call"}
	signedIn := authz.Rule{AllowUser: true, UserScope: credential.OpenID}

	// The platform's own applications are the user.
	own, _ := call(issuer.Token(t, owner))
	require.False(t, own.App)
	require.Empty(t, own.Scopes)
	for _, rule := range []authz.Rule{role, anyUser, scoped, signedIn} {
		require.NoError(t, rule.Decide(own))
	}

	app, _ := call(issuer.AppToken(t, owner, "openid", "huginn.call"))
	require.True(t, app.App)
	require.Equal(t, []string{"openid", "huginn.call"}, app.Scopes)
	require.Empty(t, app.Role)
	// Ceilings and rules hang on these, so an application's calls carry them.
	require.Equal(t, []string{"grp_x"}, app.Groups)
	require.Equal(t, map[string]string{"a": "b"}, app.Attrs)
	require.Error(t, role.Decide(app))
	require.Error(t, anyUser.Decide(app))
	require.NoError(t, scoped.Decide(app))
	require.NoError(t, signedIn.Decide(app))
	require.NoError(t, authz.Rule{AllowAnonymous: true}.Decide(app))
	require.Error(t, authz.Rule{Internal: true}.Decide(app))
	// The permission of a route is not asked of a token's scopes.
	named, _ := call(issuer.AppToken(t, owner, "test.write"))
	require.Error(t, role.Decide(named))
	require.Error(t, scoped.Decide(named))
	// A role that is in the caller all the same does not help.
	app.Role = "owner"
	require.Error(t, role.Decide(app))

	// Only the value true makes a token one of the platform's own.
	for _, claim := range []any{nil, false, "true", 1, []any{true}, map[string]any{"a": true}} {
		got, status := call(issuer.Token(t, map[string]any{"role": "owner", "first_party": claim}))
		require.Equal(t, 200, status, "%v", claim)
		require.True(t, got.App, "%v", claim)
		require.Error(t, role.Decide(got), "%v", claim)
		require.Error(t, anyUser.Decide(got), "%v", claim)
	}

	twenty := strings.TrimSuffix(strings.Repeat("a ", 20), " ")
	for what, scope := range map[string]any{"21": twenty + " a", "65 characters": strings.Repeat("a", 65),
		"upper case": "Openid", "a dash": "a-b", "a comma": "openid,huginn.call", "two spaces": "a  b",
		"a space first": " a", "a list": []string{"huginn.call"}, "a number": 1} {
		_, status := call(issuer.Token(t, map[string]any{"first_party": nil, "scope": scope}))
		require.Equal(t, 401, status, what)
	}
	for _, scope := range []any{nil, "", twenty, strings.Repeat("a", 64)} {
		_, status := call(issuer.Token(t, map[string]any{"first_party": nil, "scope": scope}))
		require.Equal(t, 200, status, "%v", scope)
	}

	// openid never passes for a key, also one whose record should not hold it.
	key, _ := call(issuer.KeyWith(t, map[string]any{"user": "usr_01j00000000000000000000000"}, "openid", "huginn.call"))
	require.Equal(t, credential.Key, key.Kind)
	require.NoError(t, scoped.Decide(key))
	require.Error(t, signedIn.Decide(key))
	require.Equal(t, "cli_app", credential.Info(credential.With(t.Context(), app)).App)
	require.Equal(t, app.User, credential.Info(credential.With(t.Context(), app)).Subject, "limits count the user")
}
