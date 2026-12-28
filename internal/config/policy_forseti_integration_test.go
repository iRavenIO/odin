//go:build integration

package config_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// besideRoot is a file of the development stack that stack.env names from the root of the repository.
func besideRoot(e *testkit.Env, name string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(e.KeyServiceTokenFile())), e.Var(name))
}

// with signs in to the key service with a token file of the development stack.
func with(t *testing.T, e *testkit.Env, name string) *sealer.Sealer {
	t.Helper()
	s, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), besideRoot(e, name), e.Name())
	require.NoError(t, err)
	return s
}

func TestPolicyOfForseti_OneServiceOpensTheSigningKey(t *testing.T) {
	e := testkit.Stack(t)
	effective, documents := with(t, e, "DEV_FORSETI_EFFECTIVE_TOKEN_FILE"), with(t, e, "DEV_FORSETI_DOCUMENTS_TOKEN_FILE")
	odin, heimdall := as(t, e, "odin"), as(t, e, "heimdall")

	sealed, err := effective.Seal(t.Context(), "odin-forseti-signing", []byte("content"), "a")
	require.NoError(t, err)
	plain, err := effective.Open(t.Context(), "odin-forseti-signing", sealed, "a")
	require.NoError(t, err)
	require.Equal(t, "content", string(plain))
	for _, other := range []*sealer.Sealer{documents, odin, heimdall} {
		_, err = other.Open(t.Context(), "odin-forseti-signing", sealed, "a")
		require.ErrorIs(t, err, sealer.ErrRefused)
	}
	_, err = documents.Seal(t.Context(), "odin-forseti-signing", []byte("content"), "a")
	require.ErrorIs(t, err, sealer.ErrRefused)

	sealed, err = heimdall.Seal(t.Context(), "odin-heimdall-signing", []byte("content"), "a")
	require.NoError(t, err)
	_, err = effective.Open(t.Context(), "odin-heimdall-signing", sealed, "a")
	require.ErrorIs(t, err, sealer.ErrRefused)

	// Odin seals a setting of Forseti, and both services open it.
	sealed, err = odin.Seal(t.Context(), "odin-forseti-settings", []byte("content"), "a")
	require.NoError(t, err)
	for _, own := range []*sealer.Sealer{effective, documents} {
		plain, err = own.Open(t.Context(), "odin-forseti-settings", sealed, "a")
		require.NoError(t, err)
		require.Equal(t, "content", string(plain))
		_, err = own.Seal(t.Context(), "odin-forseti-settings", []byte("content"), "a")
		require.ErrorIs(t, err, sealer.ErrRefused)
	}
}

func TestInitOfTheKeyService_ASecondRunChangesNothing(t *testing.T) {
	e := testkit.Stack(t)
	root, err := os.ReadFile(e.KeyServiceTokenFile())
	require.NoError(t, err)
	ask := func(method, path string, body []byte) map[string]any {
		req, err := http.NewRequestWithContext(t.Context(), method, e.Var("ODIN_KEYSERVICE_URL")+"/v1/"+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("X-Vault-Token", strings.TrimSpace(string(root)))
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, http.StatusOK, res.StatusCode, path)
		var a struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.NewDecoder(res.Body).Decode(&a))
		return a.Data
	}
	state := func() map[string]any {
		out := map[string]any{}
		for _, key := range []string{"odin-forseti-settings", "odin-forseti-signing", "odin-brokkr-settings", "odin-brokkr-signing",
			"odin-brokkr-bundles", "odin-heimdall-signing"} {
			out[key] = ask(http.MethodGet, "transit/keys/"+key, nil)
		}
		for _, policy := range []string{"odin-odin", "odin-forseti-effective", "odin-forseti-documents", "odin-brokkr-sign", "odin-brokkr-library"} {
			// The script writes a policy anew each time, so its time and its number change, and what it allows must not.
			rules, _ := ask(http.MethodGet, "sys/policy/"+policy, nil)["rules"].(string)
			require.NotEmpty(t, rules, policy)
			out[policy] = rules
		}
		for _, name := range []string{"DEV_FORSETI_EFFECTIVE_TOKEN_FILE", "DEV_FORSETI_DOCUMENTS_TOKEN_FILE",
			"DEV_BROKKR_SIGN_TOKEN_FILE", "DEV_BROKKR_LIBRARY_TOKEN_FILE"} {
			token, err := os.ReadFile(besideRoot(e, name))
			require.NoError(t, err)
			body, err := json.Marshal(map[string]string{"token": strings.TrimSpace(string(token))})
			require.NoError(t, err)
			out[name] = ask(http.MethodPost, "auth/token/lookup", body)["accessor"]
		}
		return out
	}
	before := state()
	e.Prepare("keyservice-init")
	require.Equal(t, before, state())
}
