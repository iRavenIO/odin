package migrate_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/version"
)

// installed is a database that holds an installation's row and no applied file. It keeps what it was told to change.
func installed(t *testing.T, row []any) (*rq.DB, *[]string) {
	t.Helper()
	var sent []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		result := map[string]any{}
		switch {
		case !strings.Contains(r.URL.Path, "query"):
			sent = append(sent, string(body))
		case strings.Contains(string(body), "FROM odin_install"):
			result = map[string]any{"columns": []string{"version", "upgrading_to"}, "types": []string{"text", "text"},
				"values": [][]any{row}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{result}})
	}))
	t.Cleanup(s.Close)
	db, err := rq.Open(s.URL)
	require.NoError(t, err)
	return db, &sent
}

func TestRQLite_NextMinorBeforeExpand_AppliesNothing(t *testing.T) {
	was := version.Release
	t.Cleanup(func() { version.Release = was })
	version.Release = "0.5.0"
	files := fstest.MapFS{"0001_new.sql": {Data: []byte("CREATE TABLE brought (id TEXT) STRICT;")}}

	db, sent := installed(t, []any{"0.4.0", ""})
	_, err := migrate.RQLite(t.Context(), db, "odin", files)
	require.ErrorContains(t, err, "has not begun")
	require.NotContains(t, strings.Join(*sent, " "), "brought")

	for _, row := range [][]any{{"0.4.0", "0.5.0"}, {"0.4.0", "0.5.1"}, {"0.5.0", ""}} {
		db, _ = installed(t, row)
		applied, _ := migrate.RQLite(t.Context(), db, "odin", fstest.MapFS{})
		require.Empty(t, applied)
		db, sent = installed(t, row)
		_, _ = migrate.RQLite(t.Context(), db, "odin", files)
		require.Contains(t, strings.Join(*sent, " "), "brought", row)
	}
}
