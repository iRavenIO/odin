package config_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The routes that are open while the installation is not set up.
var openRoutes = []string{
	"GET /odin/v1/install", "POST /odin/v1/install/check-address", "GET /odin/v1/install/ping",
	"POST /odin/v1/install/steps/{step}", "POST /odin/v1/install/finish", "GET /odin/v1/brand", "GET /odin/v1/portal", "GET /odin/v1/products",
	"GET /odin/v1/settings", "GET /odin/v1/settings/{name}", "PUT /odin/v1/settings/{name}", "DELETE /odin/v1/settings/{name}",
	"GET /odin/v1/resources", "POST /odin/v1/resources/{name}/test", "PUT /odin/v1/resources/{name}",
}

func TestFresh_EveryOtherRouteIs503(t *testing.T) {
	for _, state := range []string{"fresh", "setup"} {
		clk := testkit.Clock(time.Now())
		c := testkit.Cache(clk)
		issuer := testkit.NewIssuer(t, c, clk)
		rt := config.Routes(authz.Deps{
			Limits:       httpx.Limits{Product: "odin", Cache: c, Clock: clk, Proxies: 1},
			BaseURL:      issuer.Base,
			InstallState: func(context.Context) (string, error) { return state, nil },
			Verifier:     issuer.Verifier(),
		}, &config.Service{Cache: c})
		// Of this service the documents, the changes of a setting and what a person can use are closed. One more is added, as the other services have.
		rt.Handle("GET /odin/v1/events", func(w http.ResponseWriter, _ *http.Request) error { return httpx.NoContent(w) },
			authz.Rule{AllowAnonymous: true})
		var open []string
		closed := 0
		for _, route := range rt.Routes() {
			method, path, _ := strings.Cut(route.Pattern, " ")
			path = strings.NewReplacer("{name}", "x", "{step}", "brand").Replace(path)
			w := httptest.NewRecorder()
			rt.Public().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader("{}")))
			if slices.Contains(openRoutes, route.Pattern) {
				require.NotContains(t, w.Body.String(), "not_installed", route.Pattern)
				open = append(open, route.Pattern)
				continue
			}
			closed++
			require.False(t, route.OpenDuringInstall, "%s is open and not in the list", route.Pattern)
			require.Equal(t, http.StatusServiceUnavailable, w.Code, route.Pattern)
			require.Contains(t, w.Body.String(), `"not_installed"`, route.Pattern)
		}
		require.ElementsMatch(t, openRoutes, open)
		require.Equal(t, 9, closed)
	}
	require.Empty(t, config.Routes(authz.Deps{Verifier: testkit.NewIssuer(t, testkit.Cache(testkit.Clock(time.Now())),
		testkit.Clock(time.Now())).Verifier()}, nil).Routes(), "the other services of the program serve no route")
}

func TestSetupCode_Form(t *testing.T) {
	require.Equal(t, "23456789ABCDEFGHJKLMNPQRSTUVWXYZ", config.CodeAlphabet)
	form := regexp.MustCompile(`^(?:[2-9A-HJ-NP-Z]{4}-){4}[2-9A-HJ-NP-Z]{4}$`)
	seen, letters := map[string]bool{}, map[rune]int{}
	for range 2000 {
		code := config.NewSetupCodeText()
		require.Regexp(t, form, code)
		require.False(t, seen[code])
		seen[code] = true
		for _, r := range strings.ReplaceAll(code, "-", "") {
			letters[r]++
		}
	}
	// 40,000 letters, 1,250 of each on average: a letter outside these bounds is chosen far more or less often.
	require.Len(t, letters, len(config.CodeAlphabet))
	for r, n := range letters {
		require.InDelta(t, 1250, n, 250, "%c", r)
	}
	require.Equal(t, 10*time.Second, config.PingTimeout)
}
