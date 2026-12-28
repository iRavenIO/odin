package credential_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestKey_ItsClient(t *testing.T) {
	clock := testkit.Clock(time.Now())
	issuer := testkit.NewIssuer(t, testkit.Cache(clock), clock)
	verifier := issuer.Verifier()
	read := func(raw string) (got credential.Caller) {
		h := verifier.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = credential.From(r.Context()) }))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+raw)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, credential.Key, got.Kind)
		return got
	}
	client := ids.New("kcl")
	require.Equal(t, client, read(issuer.KeyWith(t, map[string]any{"client": client})).Client)
	require.Empty(t, read(issuer.Key(t)).Client)
	for _, wrong := range []any{nil, "", "kcl_", ids.New("cli"), ids.New("key"), client + "0", " " + client, strings.ToUpper(client),
		"kcl_8" + client[5:], 7, json.RawMessage("1e999"), true, []string{client}, map[string]string{"id": client}} {
		require.Empty(t, read(issuer.KeyWith(t, map[string]any{"client": wrong})).Client, "%v", wrong)
	}
}
