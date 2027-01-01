package outbox

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/queue"
)

// slow is a store whose database answers late, or not before the caller gives up.
type slow struct {
	release, unsent time.Duration
	asked           []int
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (s *slow) Release(ctx context.Context, _ []queue.Message) error { return wait(ctx, s.release) }

func (s *slow) Unsent(ctx context.Context, most int) ([]queue.Message, error) {
	s.asked = append(s.asked, most)
	return nil, wait(ctx, s.unsent)
}

func (s *slow) EventSent(context.Context, string) error { return nil }

func (s *slow) Waiting(context.Context) (int64, error) { return 0, nil }

func TestAfter_ASlowDatabaseHoldsUpARequestForFiveSecondsAtMost(t *testing.T) {
	for name, s := range map[string]*slow{
		"the release never answers":    {release: time.Hour},
		"the release takes most of it": {release: 4 * time.Second, unsent: time.Hour},
	} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			err := After(t.Context(), s, nil, make([]queue.Message, 3))
			require.ErrorIs(t, err, context.DeadlineExceeded, name)
			require.Equal(t, 5*time.Second, time.Since(start), name)
		})
	}
}

func TestAfter_AsksForItsOwnEventsAndAFewMore(t *testing.T) {
	s := &slow{}
	require.NoError(t, After(t.Context(), s, nil, make([]queue.Message, 3)))
	require.Equal(t, []int{13}, s.asked)
	s = &slow{}
	require.NoError(t, After(t.Context(), s, nil, nil))
	require.Equal(t, []int{10}, s.asked)
	s = &slow{}
	require.NoError(t, After(t.Context(), s, nil, make([]queue.Message, 500)))
	require.Equal(t, []int{100}, s.asked, "never more than a batch at once")
	s = &slow{}
	require.NoError(t, Flush(t.Context(), s, nil))
	require.Equal(t, []int{100}, s.asked)
}
