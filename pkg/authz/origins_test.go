package authz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestOtherOrigins_ClosedUnlessOpened(t *testing.T) {
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	const app = "https://app.example.com"
	require.NoError(t, c.Set(context.Background(), httpx.OriginsKey(), `{"origins":["`+app+`"]}`, 0))
	rt := NewRouter(Deps{Limits: httpx.Limits{Product: "odin", Cache: c, Clock: clk}, BaseURL: "https://odin.test",
		InstallState: func(context.Context) (string, error) { return "installed", nil },
		Verifier:     credential.NewVerifier(credential.Config{BaseURL: "https://odin.test", Tenant: "t"}, c, clk)})
	h := func(w http.ResponseWriter, _ *http.Request) error { return httpx.NoContent(w) }
	open := Rule{AllowAnonymous: true}
	rt.Handle("GET /open", h, open, httpx.OtherOrigins())
	rt.Handle("DELETE /open", h, open)
	rt.Handle("GET /closed", h, open)
	rt.Handle("GET /guarded", h, Rule{Permission: "p.x.read"}, httpx.OtherOrigins())
	ask := func(method, path, wanted string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Origin", app)
		if wanted != "" {
			r.Header.Set("Access-Control-Request-Method", wanted)
		}
		w := httptest.NewRecorder()
		rt.Public().ServeHTTP(w, r)
		return w
	}
	allowed := func(w *httptest.ResponseRecorder) string { return w.Header().Get("Access-Control-Allow-Origin") }
	require.Equal(t, app, allowed(ask("GET", "/open", "")))
	require.Equal(t, app, allowed(ask("OPTIONS", "/open", "GET")))
	require.Equal(t, "GET", ask("OPTIONS", "/open", "GET").Header().Get("Access-Control-Allow-Methods"))
	require.Empty(t, allowed(ask("OPTIONS", "/open", "DELETE")))
	require.Empty(t, allowed(ask("DELETE", "/open", "")))
	require.Empty(t, allowed(ask("GET", "/closed", "")))
	require.Empty(t, allowed(ask("OPTIONS", "/closed", "GET")))
	refused := ask("GET", "/guarded", "")
	require.Equal(t, 401, refused.Code)
	require.Equal(t, app, allowed(refused), "a refusal can be read")
	require.Equal(t, "Origin", refused.Header().Get("Vary"))

	require.Panics(t, func() { rt.Handle("POST /cookie", h, open, httpx.Cookie(), httpx.OtherOrigins()) })
	require.Panics(t, func() { rt.Handle("POST /inner", h, Rule{Internal: true}, httpx.OtherOrigins()) })
}
