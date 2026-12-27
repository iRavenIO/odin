//go:build integration

package queue_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/queue"
)

func TestConsumeEach_ASlowOneHoldsUpNone(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	for n := range 5 {
		require.NoError(t, o.publish(s, "a", n))
	}
	var mu sync.Mutex
	times := map[string]int{}
	ended := 0
	block := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = o.q.ConsumeEach(ctx, s.Name, "odin-test", []string{subject(s, "a")}, 2,
			func(_ context.Context, m queue.Message) time.Duration {
				mu.Lock()
				times[string(m.Data)]++
				n := times[string(m.Data)]
				mu.Unlock()
				if string(m.Data) == "0" {
					<-block
				}
				if string(m.Data) == "1" && n == 1 {
					return time.Second
				}
				mu.Lock()
				ended++
				mu.Unlock()
				return 0
			})
	}()
	t.Cleanup(func() { cancel(); <-done })
	// The first one hangs; the others are done, and the one that was left comes again.
	o.eventually(func() bool { mu.Lock(); defer mu.Unlock(); return ended == 4 && times["1"] == 2 })
	close(block)
	o.eventually(func() bool { mu.Lock(); defer mu.Unlock(); return ended == 5 })
}

func TestPublishAs_OneOfAnID(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	s.Subjects = []string{"odin.cmd.t" + o.name + ".>"}
	require.NoError(t, o.q.Ensure(t.Context(), s))
	for range 2 {
		require.NoError(t, o.q.PublishAs(t.Context(), "odin.cmd.t"+o.name+".go", "evt_1:whk_1", queue.Actor{}, 1))
	}
	require.Equal(t, uint64(1), o.info(s).State.Msgs)
}
