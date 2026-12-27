//go:build integration

package config_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/rq"
)

const policy = "/odin/v1/documents/example.policy"

type given struct {
	status int
	header http.Header
	body   []byte
}

func (r given) code(t *testing.T) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	require.NoError(t, json.Unmarshal(r.body, &e), string(r.body))
	return e.Error.Code
}

func (w *web) ask(t *testing.T, who, method, path string, body []byte, headers ...string) given {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, w.url+path, bytes.NewReader(body))
	require.NoError(t, err)
	if who != "" {
		req.Header.Set("Authorization", "Bearer "+who)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return given{res.StatusCode, res.Header, b}
}

// newDocuments names two documents and removes what the test writes: the names are the same in every test.
func newDocuments(t *testing.T) *web {
	t.Helper()
	w := newWeb(t)
	w.svc.Documents = []domain.Document{{Name: "example.policy", Label: "Rules"}, {Name: "example.other", Label: "Other"}}
	clean := func() {
		_, err := w.store.DB.Exec(context.Background(), rq.Stmt{SQL: "DELETE FROM odin_document WHERE name LIKE 'example.%'"})
		require.NoError(t, err)
	}
	clean()
	t.Cleanup(clean)
	return w
}

func TestDocument_TheSameBytesComeBack(t *testing.T) {
	w := newDocuments(t)
	user := w.as(t, "")
	never := w.ask(t, user, "GET", policy, nil)
	require.Equal(t, 204, never.status)
	require.Equal(t, `"0"`, never.header.Get("ETag"))

	content := make([]byte, domain.DocumentSize)
	_, err := rand.Read(content)
	require.NoError(t, err)
	put := w.ask(t, w.admin, "PUT", policy, content, "If-Match", `"0"`, "Content-Type", "application/vnd.example+json")
	require.Equal(t, 200, put.status, string(put.body))
	require.Equal(t, `"1"`, put.header.Get("ETag"))

	got := w.ask(t, user, "GET", policy, nil)
	require.Equal(t, 200, got.status)
	require.True(t, bytes.Equal(content, got.body))
	sum := sha512.Sum384(content)
	require.Equal(t, "sha-384=:"+base64.StdEncoding.EncodeToString(sum[:])+":", got.header.Get("Repr-Digest"))
	require.Equal(t, "application/vnd.example+json", got.header.Get("Content-Type"))
	require.Equal(t, "nosniff", got.header.Get("X-Content-Type-Options"))
	require.Contains(t, got.header.Get("Content-Security-Policy"), "sandbox")
	for _, tag := range []string{`"1"`, `W/"1"`, `"0", "1"`} {
		same := w.ask(t, user, "GET", policy, nil, "If-None-Match", tag)
		require.Equal(t, 304, same.status, tag)
		require.Empty(t, same.body)
	}
	require.Equal(t, 200, w.ask(t, user, "GET", policy, nil, "If-None-Match", `"0"`).status)
	require.Equal(t, 204, w.ask(t, user, "GET", "/odin/v1/documents/example.other", nil).status)

	large := w.ask(t, w.admin, "PUT", policy, append(content, 1), "If-Match", `"1"`, "Content-Type", "text/plain")
	require.Equal(t, 413, large.status)
	require.Equal(t, "document_too_large", large.code(t))
}

func TestDocument_WhoMay(t *testing.T) {
	w := newDocuments(t)
	app := func(claims map[string]any) string {
		return w.issuer.AppToken(t, claims)
	}
	own := app(map[string]any{"role": "admin", "own_app": true})
	for name, c := range map[string]struct {
		who           string
		reads, writes int
	}{
		"nobody":              {"", 401, 401},
		"a person":            {w.as(t, ""), 204, 403},
		"a reader":            {w.as(t, "reader"), 204, 403},
		"a developer":         {w.as(t, "developer"), 204, 403},
		"an own application":  {own, 204, 403},
		"another application": {app(map[string]any{"role": "admin"}), 403, 403},
	} {
		require.Equal(t, c.reads, w.ask(t, c.who, "GET", policy, nil).status, name)
		for _, call := range [][2]string{{"PUT", policy}, {"DELETE", policy}, {"GET", "/odin/v1/documents"}, {"GET", policy + "/versions"},
			{"GET", policy + "/versions/1"}, {"PUT", "/odin/v1/documents/example.unknown"}} {
			// Without a header and a type: the refusal comes before every other check.
			require.Equal(t, c.writes, w.ask(t, c.who, call[0], call[1], nil).status, name+" "+call[0]+" "+call[1])
		}
	}
	unknown := w.ask(t, w.as(t, ""), "GET", "/odin/v1/documents/example.unknown", nil)
	require.Equal(t, 404, unknown.status)
	require.Equal(t, "document_unknown", unknown.code(t))
}

func TestDocument_VersionOnlyRises(t *testing.T) {
	w := newDocuments(t)
	write := func(tag, body, query string) given {
		return w.ask(t, w.admin, "PUT", policy+query, []byte(body), "If-Match", tag, "Content-Type", "text/plain")
	}
	for _, tag := range []string{"", "0", `"x"`, `"0", "1"`, "*"} {
		r := write(tag, "a", "")
		require.Equal(t, 428, r.status, tag)
		require.Equal(t, "version_required", r.code(t))
	}
	require.Equal(t, 400, w.ask(t, w.admin, "PUT", policy, []byte("a"), "If-Match", `"0"`, "Content-Type", "text/html\tx").status)
	require.Equal(t, 200, write(`"0"`, "one", "").status)
	require.Equal(t, 200, write(`"0"`, "one", "").status, "the same write sent again")
	stale := write(`"0"`, "two", "")
	require.Equal(t, 409, stale.status)
	require.Equal(t, "version_conflict", stale.code(t))

	emptied := w.ask(t, w.admin, "DELETE", policy, nil, "If-Match", `"1"`)
	require.Equal(t, 200, emptied.status, string(emptied.body))
	gone := w.ask(t, w.admin, "GET", policy, nil)
	require.Equal(t, 204, gone.status)
	require.Equal(t, `"2"`, gone.header.Get("ETag"))
	require.Equal(t, 409, write(`"0"`, "one", "").status)
	require.Equal(t, `"3"`, write(`"2"`, "three", "").header.Get("ETag"))

	// An installation that was restored from an old copy.
	require.Equal(t, `"41"`, write(`"3"`, "four", "?above=40").header.Get("ETag"))
	require.Equal(t, `"42"`, write(`"41"`, "five", "?above=7").header.Get("ETag"))
	for _, above := range []string{"-1", "x", "1000000000001"} {
		require.Equal(t, 400, write(`"42"`, "six", "?above="+above).status, above)
	}

	old := w.ask(t, w.admin, "GET", policy+"/versions/1", nil)
	require.Equal(t, "one", string(old.body))
	require.Equal(t, 204, w.ask(t, w.admin, "GET", policy+"/versions/2", nil).status)
	require.Equal(t, 404, w.ask(t, w.admin, "GET", policy+"/versions/4", nil).status)

	for v := int64(42); v < 54; v++ {
		require.Equal(t, 200, w.ask(t, w.admin, "DELETE", policy, nil, "If-Match", tagOf(v)).status)
	}
	var kept struct{ Versions []config.Document }
	require.NoError(t, json.Unmarshal(w.ask(t, w.admin, "GET", policy+"/versions", nil).body, &kept))
	require.Len(t, kept.Versions, domain.DocumentVersions)
	require.EqualValues(t, 54, kept.Versions[0].Version)
}

func tagOf(v int64) string { b, _ := json.Marshal(v); return `"` + string(b) + `"` }

func TestDocument_TwoWritersOneWins(t *testing.T) {
	w := newDocuments(t)
	var group sync.WaitGroup
	status := make([]int, 6)
	for i := range status {
		group.Go(func() {
			status[i] = w.ask(t, w.admin, "PUT", policy, []byte{byte('a' + i)}, "If-Match", `"0"`, "Content-Type", "text/plain").status
		})
	}
	group.Wait()
	won := 0
	for _, s := range status {
		if s == 200 {
			won++
		} else {
			require.Equal(t, 409, s)
		}
	}
	require.Equal(t, 1, won)
}

func TestDocument_ContentIsToldToNobody(t *testing.T) {
	w := newDocuments(t)
	const hidden = "nobody-else-reads-this"
	require.Equal(t, 200, w.ask(t, w.admin, "PUT", policy, []byte(hidden), "If-Match", `"0"`, "Content-Type", "text/plain").status)
	w.ask(t, w.admin, "PUT", policy, []byte(hidden+"2"), "If-Match", `"0"`, "Content-Type", "text/plain")
	told, seqs := read(t, w.stream, w.env.Tenant, config.DocumentChanged)
	t.Cleanup(func() {
		for _, seq := range seqs {
			_ = w.stream.DeleteMsg(context.Background(), seq)
		}
	})
	require.Len(t, told, 1, "a refused write tells of nothing")
	b, err := json.Marshal(told)
	require.NoError(t, err)
	require.NotContains(t, string(b), hidden)
	require.Contains(t, string(b), `"version":1`)
	require.False(t, strings.Contains(w.log.String(), hidden))

	var list struct{ Documents []config.Document }
	require.NoError(t, json.Unmarshal(w.ask(t, w.admin, "GET", "/odin/v1/documents", nil).body, &list))
	require.Len(t, list.Documents, 2)
	require.Equal(t, "Rules", list.Documents[0].Label)
	require.EqualValues(t, len(hidden), list.Documents[0].Size)
	require.True(t, list.Documents[1].Empty)
}
