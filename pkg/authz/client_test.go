package authz_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The client of a key changes no decision, no rate limit and no kept answer: a key that gets one, another one or loses it
// stays the same caller.
func TestRouter_TheClientOfAKeyChangesNothing(t *testing.T) {
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	issuer := testkit.NewIssuer(t, c, clk)
	const limit = 12
	ran := 0
	count := func(w http.ResponseWriter, _ *http.Request) error {
		ran++
		return httpx.JSON(w, http.StatusOK, ran)
	}
	newRouter := func() http.Handler {
		rt := authz.NewRouter(authz.Deps{Limits: httpx.Limits{Product: "test", Cache: c, Clock: clk, Proxies: 1}, BaseURL: issuer.Base,
			InstallState: func(context.Context) (string, error) { return install.Installed, nil }, Verifier: issuer.Verifier()})
		rt.Handle("POST /test/v1/allowed", count, authz.Rule{Permission: "test.run"}, httpx.Idempotent(), httpx.Rate("test", limit))
		rt.Handle("POST /test/v1/refused", count, authz.Rule{Permission: "test.other"})
		rt.Handle("POST /test/v1/user", count, authz.Rule{AllowUser: true})
		return rt.Public()
	}
	key := issuer.Key(t, "test.run")
	was, _, err := c.Get(t.Context(), testkit.KeyEntry(key))
	require.NoError(t, err)

	var first string
	calls := 0
	for n, client := range []any{nil, ids.New("kcl"), ids.New("kcl"), "nonsense"} {
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(was), &rec))
		if client != nil {
			rec["client"] = client
		}
		b, err := json.Marshal(rec)
		require.NoError(t, err)
		require.NoError(t, c.Set(t.Context(), testkit.KeyEntry(key), string(b), 0))
		h := newRouter() // a new one remembers no record
		call := func(path, once string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, "/test/v1/"+path, strings.NewReader("{}"))
			r.Header.Set("Authorization", "Bearer "+key)
			r.Header.Set("Idempotency-Key", once)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		w := call("allowed", "one")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		if n == 0 {
			first = w.Body.String()
		}
		require.Equal(t, first, w.Body.String(), "the kept answer")
		require.Equal(t, http.StatusOK, call("allowed", "two-"+strconv.Itoa(n)).Code)
		require.Equal(t, http.StatusForbidden, call("refused", "three").Code)
		require.Equal(t, http.StatusForbidden, call("user", "four").Code)
		calls += 2
		require.Equal(t, 1+n+1, ran)
		if n == 3 {
			for ; calls < limit; calls++ {
				require.Equal(t, http.StatusOK, call("allowed", "one").Code)
			}
			require.Equal(t, http.StatusTooManyRequests, call("allowed", "one").Code, "all calls were counted together")
		}
	}
}
