//go:build integration

package config_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/events"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// The program as it is deployed: migrate applies the trace store's files, and the events service records what is
// on the queue and answers it. It is here because the tests that make Odin's tables run one after the other.
func TestProgram_EventsAreRecordedAndRead(t *testing.T) {
	w, ctx := newWeb(t), context.Background()
	keep(t, w.cache, cache.Key("odin", "install"))
	keep(t, w.cache, cache.Key("odin", "lock", "trace_store"))
	installed, err := json.Marshal(map[string]any{"v": 1, "state": "installed", "version": "0.0.0", "upgrading_to": "", "tenant": w.env.Tenant})
	require.NoError(t, err)
	require.NoError(t, w.cache.Set(ctx, cache.Key("odin", "install"), string(installed), 0))

	quoted := func(v string) string { b, err := json.Marshal(v); require.NoError(t, err); return string(b) }
	w.seed(t, "odin.resource.trace_store.endpoint", quoted(w.env.Var("DEV_TRACE_STORE_NATIVE")))
	w.seed(t, "odin.resource.trace_store.user", quoted(w.env.Var("DEV_TRACE_STORE_USER")))
	w.seed(t, "odin.resource.trace_store.password", quoted(w.env.Var("DEV_TRACE_STORE_PASSWORD")))
	w.seed(t, "odin.resource.trace_store.secure", "false")
	require.NoError(t, w.pub.Publish(ctx, "odin"))

	// The program's consumer is removed again, unless it was there before.
	_, err = w.stream.Consumer(ctx, events.Consumer)
	if err != nil {
		require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
		t.Cleanup(func() { require.NoError(t, w.stream.DeleteConsumer(ctx, events.Consumer)) })
	}
	admin := w.env.ClickHouse("default")
	t.Cleanup(func() {
		require.NoError(t, admin.Exec(ctx, "DELETE FROM odin.event WHERE tenant = ?", w.env.Tenant))
	})

	program := filepath.Join(t.TempDir(), "odin")
	// With the race detector: a program that touches one thing from two sides at once fails here, and not some day.
	out, err := exec.Command("go", "build", "-race", "-o", program, "../../cmd/odin").CombinedOutput()
	require.NoError(t, err, string(out))
	env(t, w.env, `{}`)
	public, internal := freeAddress(t), freeAddress(t)
	out, err = exec.Command(program, "migrate").CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "migrate.clickhouse")

	log, err := os.CreateTemp(t.TempDir(), "log")
	require.NoError(t, err)
	defer func() { _ = log.Close() }()
	cmd := exec.Command(program, "events")
	cmd.Env = append(os.Environ(), "ODIN_HTTP_ADDR="+public, "ODIN_INTERNAL_ADDR="+internal)
	cmd.Stdout, cmd.Stderr = log, log
	require.NoError(t, cmd.Start())
	var ended error
	exited := make(chan struct{})
	go func() {
		ended = cmd.Wait()
		close(exited)
	}()
	stop := func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-exited
	}
	// It ends before its consumer is removed.
	t.Cleanup(stop)

	require.NoError(t, w.env.Queue().Publish(ctx, "odin.muninn.test."+w.env.Tenant, queue.Actor{}, map[string]any{"n": 1}))
	key := testkit.NewIssuer(t, w.cache, clock.System{}).Key(t, "odin.events.read")
	t.Cleanup(func() { require.NoError(t, w.cache.Del(context.Background(), testkit.KeyEntry(key))) })
	get := func(url, key string) (int, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		require.NoError(t, err)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, ""
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return res.StatusCode, string(b)
	}
	// Until the program listens, has read its settings and has taken the event. It ends by itself if it ends.
	for {
		select {
		case <-exited:
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("the program ended: %v\n%s", ended, b)
		case <-time.After(100 * time.Millisecond):
		}
		if status, body := get("http://"+public+"/odin/v1/events", key); status == http.StatusOK &&
			strings.Contains(body, `"type":"muninn.test.`+w.env.Tenant+`"`) {
			break
		}
	}
	status, _ := get("http://"+internal+"/readyz", "")
	require.Equal(t, http.StatusOK, status)
	status, _ = get("http://"+public+"/odin/v1/events", "")
	require.Equal(t, http.StatusUnauthorized, status)
	_, metrics := get("http://"+internal+"/metrics", "")
	require.Contains(t, metrics, "odin_trace_store_ready 1")
	require.Contains(t, metrics, "odin_events_malformed_total ")
	require.Contains(t, metrics, "odin_events_waiting ")

	stop()
	require.NoError(t, ended)
	b, err := os.ReadFile(log.Name())
	require.NoError(t, err)
	testkit.AssertNoSecrets(t, b, key)
}
