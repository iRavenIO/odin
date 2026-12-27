package authz

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestRule_DecisionOrder(t *testing.T) {
	RegisterRole("t_admin", "p.x.write", "p.x.read")
	RegisterRole("t_reader", "p.x.read")
	c := func(kind, user, role string, scopes ...string) credential.Caller {
		return credential.Caller{Kind: kind, User: user, Role: role, Scopes: scopes}
	}
	write := Rule{Permission: "p.x.write"}
	mine := Rule{AllowUser: true, UserScope: "p.user"}
	for name, x := range map[string]struct {
		rule Rule
		c    credential.Caller
		want string
	}{
		"internal route, internal":          {Rule{Internal: true}, c("internal", "", ""), ""},
		"internal route, owner":             {Rule{Internal: true, AllowAnonymous: true, Permission: "p.x.write"}, c("user", "u", "t_admin"), "not_found"},
		"open route, anonymous":             {Rule{AllowAnonymous: true}, c("anonymous", "", ""), ""},
		"anonymous":                         {write, c("anonymous", "", ""), "missing_credentials"},
		"no caller at all":                  {write, credential.Caller{}, "missing_credentials"},
		"role holds it":                     {write, c("user", "u", "t_admin"), ""},
		"role lacks it":                     {write, c("user", "u", "t_reader"), "forbidden"},
		"no role":                           {write, c("user", "u", ""), "forbidden"},
		"a user's token has no scopes":      {write, c("user", "u", "", "p.x.write"), "forbidden"},
		"key holds it":                      {write, c("key", "", "", "p.x.write"), ""},
		"key lacks it":                      {write, c("key", "", "", "p.x.read"), "forbidden"},
		"a key has no role":                 {write, c("key", "", "t_admin"), "forbidden"},
		"own data, user":                    {mine, c("user", "u", ""), ""},
		"own data, key for a user":          {mine, c("key", "u", "", "p.user"), ""},
		"own data, key without scope":       {mine, c("key", "u", "", "act_for_user"), "forbidden"},
		"own data, key without user":        {mine, c("key", "", "", "p.user"), "forbidden"},
		"own data, route that takes no key": {Rule{AllowUser: true}, c("key", "u", "", ""), "forbidden"},
		"internal caller on a normal route": {write, c("internal", "", ""), "forbidden"},
	} {
		err := x.rule.Decide(x.c)
		if x.want == "" {
			require.NoError(t, err, name)
		} else {
			require.True(t, errs.Is(err, x.want), name)
		}
	}
}

func TestRequire_RouteWithoutARulePanics(t *testing.T) {
	require.Panics(t, func() { Require(Rule{}) })
}

type site struct {
	rt    *Router
	iss   *testkit.Issuer
	state string
	ran   int
}

func newSite(t *testing.T) *site {
	clk := testkit.Clock(time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC))
	c := testkit.Cache(clk)
	s := &site{iss: testkit.NewIssuer(t, c, clk), state: "installed"}
	s.rt = NewRouter(Deps{Limits: httpx.Limits{Product: "odin", Cache: c, Clock: clk}, BaseURL: s.iss.Base,
		InstallState: func(context.Context) (string, error) { return s.state, nil }, Verifier: s.iss.Verifier()})
	return s
}

func (s *site) ok(w http.ResponseWriter, _ *http.Request) error { s.ran++; return httpx.NoContent(w) }

func (s *site) call(h http.Handler, method, path, cred string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestNotInstalled_503_ExceptMarkedRoutes(t *testing.T) {
	s := newSite(t)
	s.rt.Handle("GET /a", s.ok, Rule{AllowAnonymous: true})
	s.rt.Handle("GET /b", s.ok, Rule{AllowAnonymous: true}, httpx.OpenDuringInstall())
	for _, state := range []string{"fresh", "setup", ""} {
		s.state = state
		w := s.call(s.rt.Public(), "GET", "/a", "")
		require.Equal(t, 503, w.Code)
		require.Contains(t, w.Body.String(), "not_installed")
		require.Equal(t, 204, s.call(s.rt.Public(), "GET", "/b", "").Code)
	}
}

func TestInternalRoute_IsNotOnThePublicPort(t *testing.T) {
	s := newSite(t)
	s.rt.Handle("POST /i", s.ok, Rule{Internal: true})
	tok := s.iss.Token(t, map[string]any{"cid": "odin-internal"})
	require.Equal(t, 404, s.call(s.rt.Public(), "POST", "/i", tok).Code)
	require.Equal(t, 204, s.call(s.rt.Internal(), "POST", "/i", tok).Code)
	require.Equal(t, 404, s.call(s.rt.Internal(), "POST", "/i", s.iss.Token(t, nil)).Code)
	require.Equal(t, 1, s.ran)
}

func TestUnknownRoute_HasTheErrorForm(t *testing.T) {
	w := newSite(t).call(newSite(t).rt.Public(), "GET", "/none", "")
	b, _ := io.ReadAll(w.Body)
	require.Equal(t, 404, w.Code)
	require.Contains(t, string(b), `"code":"not_found"`)
}

func TestKeptAnswer_IsNotGivenAfterThePermissionIsGone(t *testing.T) {
	RegisterRole("t_writer", "q.x.write")
	s := newSite(t)
	s.rt.Handle("POST /w", s.ok, Rule{Permission: "q.x.write"}, httpx.Idempotent())
	user := ids.New("usr")
	may := s.iss.Token(t, map[string]any{"sub": user, "role": "t_writer"})
	require.Equal(t, 204, s.call(s.rt.Public(), "POST", "/w", may, "Idempotency-Key", "k").Code)
	require.Equal(t, 204, s.call(s.rt.Public(), "POST", "/w", may, "Idempotency-Key", "k").Code)
	require.Equal(t, 1, s.ran)
	require.Equal(t, 403, s.call(s.rt.Public(), "POST", "/w", s.iss.Token(t, map[string]any{"sub": user}), "Idempotency-Key", "k").Code)
}

// The count of a route's body comes after the rule: who may not call it has nothing read.
func TestCountBody_OnlyAfterTheRule(t *testing.T) {
	RegisterRole("t_counter", "q.y.write")
	s := newSite(t)
	counted := 0
	s.rt.Handle("POST /c", s.ok, Rule{Permission: "q.y.write"}, httpx.Idempotent(), httpx.CountBody(
		func(_ http.ResponseWriter, r *http.Request, _ int64) ([]byte, *http.Request, func(), error) {
			counted++
			return nil, r, func() {}, nil
		}))
	user := ids.New("usr")
	require.Equal(t, 403, s.call(s.rt.Public(), "POST", "/c", s.iss.Token(t, map[string]any{"sub": user}), "Idempotency-Key", "k").Code)
	require.Zero(t, counted)
	may := s.iss.Token(t, map[string]any{"sub": user, "role": "t_counter"})
	require.Equal(t, 204, s.call(s.rt.Public(), "POST", "/c", may, "Idempotency-Key", "k").Code)
	require.Equal(t, 1, counted)
}
