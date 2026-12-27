package migrate

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/iRavenIO/odin/pkg/version"
)

// The cache has lost odin:install: the row in the database still says that no upgrade has begun.
func TestTraceStore_EntryLost_TheRowDecides(t *testing.T) {
	was := version.Release
	t.Cleanup(func() { version.Release = was })
	version.Release = "0.5.0"
	row := []any{"0.4.0", ""}
	down := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{
			"columns": []string{"version", "upgrading_to"}, "types": []string{"text", "text"}, "values": [][]any{row}}}})
	}))
	t.Cleanup(s.Close)
	db, err := rq.Open(s.URL)
	require.NoError(t, err)

	with := &TraceStore{product: "odin", cache: testkit.Cache(testkit.Clock(time.Unix(1_800_000_000, 0))), db: db}
	require.ErrorContains(t, with.may(t.Context()), "has not begun")
	row = []any{"0.4.0", "0.5.0"}
	require.NoError(t, with.may(t.Context()))
	down = true
	require.Error(t, with.may(t.Context()), "a row that cannot be read")

	without := &TraceStore{product: "saga", cache: testkit.Cache(testkit.Clock(time.Unix(1_800_000_000, 0)))}
	require.ErrorContains(t, without.may(t.Context()), "not published")
}
