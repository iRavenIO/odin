package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
)

func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	Setup(&b, "test", false)
	t.Cleanup(func() { Setup(os.Stdout, "", false) })
	return &b
}

func TestRequest_OneLineWithItsID(t *testing.T) {
	b := capture(t)
	ctx := WithRequestID(context.Background(), "rqs_x")
	Request(ctx, Route("GET /a/{id}"), Status(200), Duration(5*time.Millisecond), Caller("user"))
	var line map[string]any
	require.NoError(t, json.Unmarshal(b.Bytes(), &line))
	require.Equal(t, "rqs_x", line["request_id"])
	require.Equal(t, "test", line["service"])
	require.EqualValues(t, 5, line["duration_ms"])
}

func TestRedacts_NamedFields(t *testing.T) {
	b := capture(t)
	slog.Info("library", "password", "hunter2", "email", "a@example.com", slog.Group("status", "inner", "hunter2"))
	require.NotContains(t, b.String(), "hunter2")
	require.NotContains(t, b.String(), "a@example.com")
}

func TestNeverLogsAuthorizationHeader(t *testing.T) {
	b := capture(t)
	h := http.Header{"Authorization": {"Bearer secret-token"}}
	slog.Info("library", "headers", h, "Authorization", h.Get("Authorization"))
	require.NotContains(t, b.String(), "secret-token")
}

func TestID_RefusesWhatIsNotAnID(t *testing.T) {
	b := capture(t)
	id := ids.New("usr")
	Event(context.Background(), "tested", ID(id))
	Event(context.Background(), "tested", ID("a@example.com"))
	require.Contains(t, b.String(), id)
	require.NotContains(t, b.String(), "a@example.com")
}

func TestLibrary_NeitherMessageNorValuesAreWritten(t *testing.T) {
	b := capture(t)
	slog.Info("cannot reach redis://user:hunter2@host", "id", "a@example.com", "code", "hunter2", "level", "hunter2", "hunter2", 1)
	log.Print("hunter2")
	require.NotContains(t, b.String(), "hunter2")
	require.NotContains(t, b.String(), "a@example.com")
	require.Contains(t, b.String(), `"msg":"library"`)
	require.Contains(t, b.String(), `"level":"INFO"`)
}
