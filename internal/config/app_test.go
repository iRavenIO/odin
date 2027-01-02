package config_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/events"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// Odin has nothing for another application: with the owner's sign-in and every scope there is, it passes only
// where nobody has to sign in, and where a person asks what they can use.
func TestRoutes_ClosedToAnotherApplication(t *testing.T) {
	issuer := testkit.NewIssuer(t, testkit.Cache(testkit.Clock(time.Now())), testkit.Clock(time.Now()))
	deps := authz.Deps{Verifier: issuer.Verifier()}
	recorder := events.Routes(deps, &events.Service{})
	(&events.Hooks{}).Routes(recorder)
	(&events.Alerts{}).Routes(recorder)
	routes := append(config.Routes(deps, &config.Service{}).Routes(), recorder.Routes()...)

	every := []string{"openid", "email", "profile", "offline_access", "huginn.call", "muninn.user", "act_for_user"}
	for _, r := range routes {
		every = append(every, r.Rule.Permission, r.Rule.UserScope)
	}
	every = slices.DeleteFunc(every, func(s string) bool { return s == "" })
	slices.Sort(every)
	token := issuer.AppToken(t, map[string]any{"role": "owner", "groups": []string{"grp_x"}}, slices.Compact(every)...)

	var caller credential.Caller
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	issuer.Verifier().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller = credential.From(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), req)
	require.Equal(t, credential.User, caller.Kind)

	closed := 0
	for _, r := range routes {
		if r.Rule.AllowAnonymous {
			continue
		}
		if r.Pattern == "GET /odin/v1/me/products" {
			require.NoError(t, r.Rule.Decide(caller), r.Pattern)
			continue
		}
		require.Error(t, r.Rule.Decide(caller), r.Pattern)
		closed++
	}
	require.GreaterOrEqual(t, closed, 20)
}
