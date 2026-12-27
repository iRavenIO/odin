//go:build integration

package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/queue"
)

// seen is what a handler was given, by the number in each message.
type seen struct {
	mu sync.Mutex
	n  []int
}

func (s *seen) add(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n = append(s.n, n)
	count := 0
	for _, v := range s.n {
		if v == n {
			count++
		}
	}
	return count
}

func (s *seen) times(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.n) - len(slices.DeleteFunc(slices.Clone(s.n), func(v int) bool { return v == n }))
}

func number(t *testing.T, d *queue.Delivery) (n int) {
	t.Helper()
	require.NoError(t, json.Unmarshal(d.Data, &n))
	return n
}

// consume runs ConsumeBatch until the test ends.
func (o *own) consume(s queue.Stream, max int, h func(context.Context, []*queue.Delivery) error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = o.q.ConsumeBatch(ctx, s.Name, "odin-test", []string{subject(s, "a")},
			queue.BatchOptions{Max: max, Wait: 100 * time.Millisecond, Delay: 200 * time.Millisecond}, h)
	}()
	o.t.Cleanup(func() { cancel(); <-done })
}

func (o *own) eventually(what func() bool) {
	require.Eventually(o.t, what, 60*time.Second, 20*time.Millisecond)
}

func TestLater_OneOfThreeComesAgain(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	for n := range 3 {
		require.NoError(t, o.publish(s, "a", n))
	}
	got := &seen{}
	again := make(chan struct{})
	o.consume(s, 3, func(_ context.Context, batch []*queue.Delivery) error {
		for _, d := range batch {
			n := number(t, d)
			// Postponed twice: a message may be left as often as it has to be.
			if times := got.add(n); n == 1 && times < 3 {
				d.Later(time.Second)
			} else if n == 1 {
				<-again
			}
		}
		return nil
	})
	o.eventually(func() bool { return o.info(s).State.Msgs == 1 })
	close(again)
	o.eventually(func() bool { return o.info(s).State.Msgs == 0 })
	require.Equal(t, []int{1, 3, 1}, []int{got.times(0), got.times(1), got.times(2)})
}

func TestLater_RefusedWins_AndAFailedBatchComesWhole(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	for n := range 2 {
		require.NoError(t, o.publish(s, "a", n))
	}
	got := &seen{}
	o.consume(s, 2, func(_ context.Context, batch []*queue.Delivery) error {
		fail := false
		for _, d := range batch {
			n := number(t, d)
			times := got.add(n)
			if n == 0 {
				d.Later(time.Hour)
				d.Refuse()
			} else if times == 1 {
				// The delay of a failure, not the five minutes.
				d.Later(time.Hour)
				fail = true
			}
		}
		if fail {
			return errors.New("the batch failed")
		}
		return nil
	})
	o.eventually(func() bool { return o.info(s).State.Msgs == 0 })
	require.Equal(t, []int{1, 2}, []int{got.times(0), got.times(1)})
}

func TestLater_ManyDoNotHoldUpNewOnes(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	const left = 50
	for range left {
		require.NoError(t, o.publish(s, "a", 0))
	}
	got := &seen{}
	o.consume(s, 2, func(_ context.Context, batch []*queue.Delivery) error {
		for _, d := range batch {
			n := number(t, d)
			got.add(n)
			if n == 0 {
				d.Later(time.Hour)
			}
		}
		return nil
	})
	o.eventually(func() bool { return got.times(0) == left })
	require.NoError(t, o.publish(s, "a", 1))
	o.eventually(func() bool { return got.times(1) == 1 })
}

func TestLater_WaitIsHeldInBounds(t *testing.T) {
	for wait, want := range map[time.Duration]time.Duration{-time.Second: time.Second, 0: time.Second,
		time.Minute: time.Minute, time.Hour: 5 * time.Minute} {
		d := &queue.Delivery{}
		d.Later(wait)
		require.Equal(t, want, d.Postponed(), wait)
	}
}
