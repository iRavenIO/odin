//go:build integration

package queue

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
)

// own makes a stream of this test alone and removes it at the end.
func own(t *testing.T, maxAge time.Duration) (c *Conn, stream, subject string) {
	t.Helper()
	tenant := ids.New("tnt")
	c, err := Open("nats://127.0.0.1:4222", tenant)
	require.NoError(t, err)
	t.Cleanup(c.Close)
	name := strings.ToLower(tenant[len(tenant)-10:])
	stream, subject = "T"+name, "odin.cmd."+name+".batch"
	_, err = c.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{subject},
		MaxAge: maxAge, Duplicates: min(maxAge, time.Second)})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.js.DeleteStream(context.Background(), stream)) })
	return c, stream, subject
}

func TestConsumeBatch_AcknowledgesOnlyWhatWasHandled(t *testing.T) {
	c, stream, subject := own(t, time.Hour)
	for range 250 {
		require.NoError(t, c.Publish(t.Context(), subject, Actor{}, map[string]int{"n": 1}))
	}
	// A message of another installation and one that is no envelope.
	other, err := Envelope(ids.New("tnt"), subject, Actor{}, nil, time.Now())
	require.NoError(t, err)
	require.NoError(t, c.send(t.Context(), subject, other))
	_, err = c.js.Publish(t.Context(), subject, []byte("not json"))
	require.NoError(t, err)

	ctx, stop := context.WithCancel(t.Context())
	var mu sync.Mutex
	handled, calls, refused := map[uint64]int{}, 0, 0
	arrived, began := map[uint64]time.Time{}, time.Now()
	o := BatchOptions{Max: 120, Delay: 10 * time.Millisecond, Refused: func(context.Context, uint64) { refused++ }}
	err = c.ConsumeBatch(ctx, stream, "test-batch", []string{subject}, o, func(_ context.Context, batch []*Delivery) error {
		mu.Lock()
		defer mu.Unlock()
		require.LessOrEqual(t, len(batch), 120)
		calls++
		for _, d := range batch {
			require.False(t, d.Arrived.IsZero(), "message %d", d.Sequence)
			require.WithinDuration(t, began, d.Arrived, time.Minute)
			if first, seen := arrived[d.Sequence]; seen {
				require.True(t, first.Equal(d.Arrived), "message %d arrived at %s, and at %s when it came again", d.Sequence, first, d.Arrived)
			}
			arrived[d.Sequence] = d.Arrived
		}
		if calls == 1 {
			batch[0].Refuse()
			return errors.New("not now")
		}
		for _, d := range batch {
			handled[d.Sequence]++
		}
		if len(handled) == 249 {
			stop()
		}
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, handled, 249, "all but the refused one, also those of the batch that failed")
	require.NotContains(t, handled, uint64(1))
	require.Equal(t, 3, refused)
	require.Len(t, arrived, 250, "the first batch came twice, so its messages were compared")
	w, err := c.Waiting(t.Context(), stream, "test-batch", subject)
	require.NoError(t, err)
	require.True(t, w.Oldest.IsZero(), "%+v", w)
}

func TestWaiting_TellsTheOldestAndWhatAgeRemoved(t *testing.T) {
	c, stream, subject := own(t, 2*time.Second)
	for range 3 {
		require.NoError(t, c.Publish(t.Context(), subject, Actor{}, nil))
	}
	cons, err := c.js.CreateOrUpdateConsumer(t.Context(), stream, jetstream.ConsumerConfig{Durable: "test-waiting",
		AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: subject})
	require.NoError(t, err)
	w, err := c.Waiting(t.Context(), stream, "test-waiting", subject)
	require.NoError(t, err)
	require.False(t, w.Oldest.IsZero())
	require.Equal(t, uint64(1), w.OldestSequence)
	require.NotNil(t, cons)
	for w.First <= 3 {
		time.Sleep(100 * time.Millisecond)
		w, err = c.Waiting(t.Context(), stream, "test-waiting", subject)
		require.NoError(t, err)
	}
	require.True(t, w.Oldest.IsZero())
	require.Greater(t, w.First-1, w.Delivered, "three messages left unread")
}

func TestPlain_ReachesWhoListensAndNoStream(t *testing.T) {
	tenant := ids.New("tnt")
	c, err := Open("nats://127.0.0.1:4222", tenant)
	require.NoError(t, err)
	defer c.Close()
	other, err := Open("nats://127.0.0.1:4222", ids.New("tnt"))
	require.NoError(t, err)
	defer other.Close()
	subject := "odin.live." + strings.ToLower(tenant[len(tenant)-10:]) + ".spans"
	got := make(chan Message, 2)
	stop, err := c.SubscribePlain(subject, func(m Message) { got <- m })
	require.NoError(t, err)
	defer stop()
	require.NoError(t, other.PublishPlain(t.Context(), subject, map[string]string{"from": "other"}))
	require.NoError(t, other.nc.Flush())
	require.NoError(t, c.PublishPlain(t.Context(), subject, map[string]string{"from": "mine"}))
	require.JSONEq(t, `{"from":"mine"}`, string((<-got).Data))
	_, err = c.js.StreamNameBySubject(t.Context(), subject)
	require.ErrorIs(t, err, jetstream.ErrStreamNotFound)

	require.Error(t, c.PublishPlain(t.Context(), "odin.cmd.saga.trace", nil))
	_, err = c.SubscribePlain("odin.saga.alert.raised", func(Message) {})
	require.Error(t, err)
}
