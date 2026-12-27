package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const misplaced = "a-secret-in-the-wrong-place"

func planFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "setup.json")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestLoadPlan_RefusesWithoutRepeatingTheFile(t *testing.T) {
	for _, text := range []string{
		`{"owner": {"password": "` + misplaced + `"}}`,
		`{"` + misplaced + `": 1}`,
		`{"owner": "` + misplaced,
		`{} "` + misplaced + `"`,
		`{"settings": ["` + misplaced + `"]}`,
	} {
		_, err := LoadPlan(planFile(t, text))
		require.Error(t, err, text)
		require.NotContains(t, err.Error(), misplaced)
	}
}

func TestPlan_SecretOnlyFromAFile(t *testing.T) {
	p, err := LoadPlan(planFile(t, `{}`))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(p.dir, "key"), []byte("s e\"cret\r\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(p.dir, "empty"), []byte("\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(p.dir, "binary"), []byte{0xff, 0xfe}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(p.dir, "large"), make([]byte, maxSecret+1), 0o600))

	for _, name := range []string{"key", filepath.Join(p.dir, "key")} {
		raw, err := json.Marshal(SecretFile{name})
		require.NoError(t, err)
		value, err := p.secretValue("x", raw)
		require.NoError(t, err)
		require.JSONEq(t, `"s e\"cret"`, string(value))
	}
	for _, raw := range []string{`"` + misplaced + `"`, `null`, `{}`, `{"file": "` + misplaced + `"}`, `{"value": "` + misplaced + `"}`,
		`{"file": "empty"}`, `{"file": "binary"}`, `{"file": "large"}`} {
		_, err := p.secretValue("x", json.RawMessage(raw))
		require.Error(t, err, raw)
		require.NotContains(t, err.Error(), misplaced)
	}
}

func TestOwnerAddress_NeverInTheClear(t *testing.T) {
	for base, good := range map[string]bool{
		"https://ai.example.org": true, "https://ai.example.org:8443/": true, "http://127.0.0.1:8080": true,
		"http://localhost:8080": true, "http://[::1]:8080": true,
		"http://ai.example.org": false, "http://10.0.0.4": false, "http://localhost.example.org": false,
		"ftp://localhost": false, "": false, "ai.example.org": false,
	} {
		s := &Service{BaseURL: base}
		_, _, err := s.ownerAddress()
		require.Equal(t, good, err == nil, base)
	}
}

// Whoever else answers at the base address, such as a page for all names of a domain, never sees the password.
func TestSetupOwner_OnlyThisInstallationIsToldThePassword(t *testing.T) {
	for name, stranger := range map[string]http.HandlerFunc{
		"redirects":           func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) },
		"knows nothing of it": http.NotFound,
		"a page for all":      func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") },
		"another installation": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"issuer":"https://other.example.org/heimdall"}`)
		},
	} {
		var written atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.ContentLength > 0 {
				written.Add(1)
			}
			stranger(w, r)
		}))
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "owner"), []byte("a long password"), 0o600))
		path := filepath.Join(dir, "setup.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"owner":{"email":"o@example.org","display_name":"O","password":{"file":"owner"}}}`), 0o600))
		p, err := LoadPlan(path)
		require.NoError(t, err, name)
		s := &Service{BaseURL: server.URL, SetupWait: 50 * time.Millisecond}
		require.ErrorContains(t, s.setupOwner(context.Background(), p), "the owner's password was not sent", name)
		require.Zero(t, written.Load(), name)
		server.Close()
	}
}

func TestAnswersHere_ByTheIssuer(t *testing.T) {
	var base string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/heimdall/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"issuer":"`+base+`/heimdall"}`)
	}))
	defer server.Close()
	base = server.URL
	status, own := (&Service{BaseURL: base + "/"}).answersHere(context.Background(), server.Client())
	require.Equal(t, http.StatusOK, status)
	require.True(t, own)
}
