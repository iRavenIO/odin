package version

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestReport_ReadyAndNewerInstalled(t *testing.T) {
	was, stop, every := Release, Stop, reportEvery
	t.Cleanup(func() { Release, Stop, reportEvery = was, stop, every })
	Release, reportEvery = "0.4.0", time.Millisecond
	stopped := make(chan struct{}, 1)
	Stop = func() {
		select {
		case stopped <- struct{}{}:
		default:
		}
	}
	c := testkit.Cache(testkit.Clock(time.Unix(1_800_000_000, 0)))
	require.NoError(t, c.Set(t.Context(), cache.Key("odin", "install"), `{"v":1,"state":"installed","version":"0.4.3"}`, 0))
	done := make(chan struct{})
	ctx, end := context.WithCancel(t.Context())
	go func() {
		defer close(done)
		Report(ctx, c, "odin", "config", "c1", func() bool { return false })
	}()
	defer func() { end(); <-done }()

	require.Eventually(t, func() bool {
		all, err := c.HGetAll(ctx, ServicesKey())
		var e Entry
		return err == nil && json.Unmarshal([]byte(all["odin:config:c1"]), &e) == nil && e.Release == "0.4.0" && !e.Ready
	}, time.Second, time.Millisecond)
	_, old, err := c.Get(ctx, cache.Key("odin", "service", "odin", "config", "c1"))
	require.NoError(t, err)
	require.False(t, old, "a copy that is not ready says nothing to the releases that count every entry")
	// A later patch is no reason to stop, a later minor release is.
	require.Never(t, func() bool { return len(stopped) > 0 }, 50*time.Millisecond, time.Millisecond)
	require.NoError(t, c.Set(ctx, cache.Key("odin", "install"), `{"v":1,"state":"installed","version":"0.5.0"}`, 0))
	require.Eventually(t, func() bool { return len(stopped) > 0 }, time.Second, time.Millisecond)
}
