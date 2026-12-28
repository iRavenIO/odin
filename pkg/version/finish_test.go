package version

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestOnFinish_OneCopy_Reports_Retries(t *testing.T) {
	old := Release
	Release = "0.5.0"
	t.Cleanup(func() { Release = old; OnFinish(nil) })
	c := testkit.Cache(testkit.Clock(time.Now()))
	ctx, cancel := context.WithCancel(context.Background())
	// The copies have ended before Release gets its old value again.
	var copies sync.WaitGroup
	defer func() { cancel(); copies.Wait() }()
	entry := func() (e FinishEntry) {
		raw, _, _ := c.Get(ctx, FinishKey("muninn"))
		_ = json.Unmarshal([]byte(raw), &e)
		return e
	}
	var runs, at atomic.Int32
	goOn := make(chan struct{})
	OnFinish(func(ctx context.Context, report func(int, int)) error {
		assert := at.Add(1)
		defer at.Add(-1)
		if assert > 1 {
			return errors.New("two at once")
		}
		if runs.Add(1) == 1 {
			return errors.New("the first try fails")
		}
		report(2, 7)
		select {
		case <-goOn:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	require.NoError(t, c.Set(ctx, "odin:install", `{"v":1,"state":"installed","version":"0.4.0","upgrading_to":"0.5.0","finishing":"0.5.0"}`, 0))
	for _, id := range []string{"copy1", "copy2", "copy3"} {
		f := newFinisher(c, "muninn", id)
		f.settle = 2 * time.Millisecond
		f.look, f.every, f.retry, f.retryMost = time.Millisecond, time.Millisecond, time.Millisecond, 4*time.Millisecond
		copies.Go(func() { f.run(ctx) })
	}
	require.Eventually(t, func() bool { e := entry(); return e.State == FinishRunning && e.Done == 2 && e.Total == 7 },
		2*time.Second, time.Millisecond)
	require.Equal(t, int32(2), runs.Load())
	close(goOn)
	require.Eventually(t, func() bool { return entry().State == FinishDone }, 2*time.Second, time.Millisecond)
	require.Equal(t, "0.5.0", entry().Release)
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, int32(2), runs.Load(), "done work is not done again")
}

func TestOnFinish_NoWork_DoneAtOnce(t *testing.T) {
	old := Release
	Release = "0.5.0"
	t.Cleanup(func() { Release = old })
	c := testkit.Cache(testkit.Clock(time.Now()))
	require.NoError(t, newFinisher(c, "saga", "copy1").once(context.Background()))
	raw, _, _ := c.Get(context.Background(), FinishKey("saga"))
	require.JSONEq(t, `{"release":"0.5.0","state":"done","done":0,"total":0}`, raw)
}
