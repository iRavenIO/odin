package credential_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestKey_MakerIsReadAndUnknownWithoutOne(t *testing.T) {
	clock := testkit.Clock(time.Now())
	issuer := testkit.NewIssuer(t, testkit.Cache(clock), clock)
	verifier := issuer.Verifier()
	read := func(raw string) (got credential.Caller) {
		h := verifier.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = credential.From(r.Context()) }))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+raw)
		h.ServeHTTP(httptest.NewRecorder(), req)
		require.Equal(t, credential.Key, got.Kind)
		return got
	}
	require.Equal(t, "usr_1", read(issuer.KeyWith(t, map[string]any{"maker": "usr_1"})).Maker)
	require.Empty(t, read(issuer.Key(t)).Maker)
}
