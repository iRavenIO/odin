//go:build integration

package queue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func consumer(t *testing.T, e *testkit.Env) string {
	name := "odin-test-" + strings.TrimPrefix(ids.New("tst"), "tst_")
	t.Cleanup(func() {
		nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
		if err != nil {
			return
		}
		defer nc.Close()
		if js, err := jetstream.New(nc); err == nil {
			_ = js.DeleteConsumer(context.Background(), "EVENTS", name)
		}
	})
	return name
}

func TestConsume_RedeliveredUntilAck(t *testing.T) {
	e := testkit.Stack(t)
	q := e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	require.NoError(t, q.EnsureStreams(context.Background()))
	subject := "odin.odin.selftest." + strings.TrimPrefix(e.Tenant, "tnt_")
	require.NoError(t, q.Publish(context.Background(), subject, queue.Actor{Kind: "user", ID: "usr_1"}, map[string]int{"n": 1}))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var seen []string
	err := q.Consume(ctx, "EVENTS", consumer(t, e), []string{subject}, func(_ context.Context, m queue.Message) error {
		seen = append(seen, m.ID)
		if len(seen) < 2 {
			return errors.New("not yet")
		}
		time.AfterFunc(2*time.Second, cancel) // long enough to see a wrong third delivery
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, seen, 2)
	require.Equal(t, seen[0], seen[1])
}

func TestPublish_DedupeId(t *testing.T) {
	e := testkit.Stack(t)
	q := e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	subject := "odin.odin.selftest." + strings.TrimPrefix(e.Tenant, "tnt_")
	require.NoError(t, q.Publish(context.Background(), subject, queue.Actor{}, nil))
	s, err := js.Stream(context.Background(), "EVENTS")
	require.NoError(t, err)
	m, err := s.GetLastMsgForSubject(context.Background(), subject)
	require.NoError(t, err)
	id := m.Header.Get("Nats-Msg-Id")
	require.True(t, ids.Valid(id, "evt"))
	require.Contains(t, string(m.Data), id)
	ack, err := js.Publish(context.Background(), subject, m.Data, jetstream.WithMsgID(id))
	require.NoError(t, err)
	require.True(t, ack.Duplicate)
}

func TestPublish_EventsOfTheNewProductsAreKept(t *testing.T) {
	e := testkit.Stack(t)
	q := e.Queue()
	require.NoError(t, q.EnsureStreams(t.Context()))
	nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	s, err := js.Stream(t.Context(), "EVENTS")
	require.NoError(t, err)
	for _, subject := range []string{"odin.forseti.document.changed", "odin.brokkr.version.blocked"} {
		next := s.CachedInfo().State.LastSeq + 1
		require.NoError(t, q.Publish(t.Context(), subject, queue.Actor{}, nil))
		// Another test may publish on the subject at the same moment, so the test looks for its own message.
		for {
			m, err := s.GetMsg(t.Context(), next, jetstream.WithGetMsgSubject(subject))
			require.NoError(t, err, subject)
			if strings.Contains(string(m.Data), e.Tenant) {
				break
			}
			next = m.Sequence + 1
		}
	}
}

func TestConsume_OtherTenantIsNotHandled(t *testing.T) {
	e, other := testkit.Stack(t), testkit.Stack(t)
	q := e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	subject := "odin.odin.selftest." + strings.TrimPrefix(e.Tenant, "tnt_")
	require.NoError(t, other.Queue().Publish(context.Background(), subject, queue.Actor{}, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = q.Consume(ctx, "EVENTS", consumer(t, e), []string{subject}, func(context.Context, queue.Message) error {
		t.Error("a message of another tenant was handled")
		return nil
	})
}

func TestEnsureStreams_OneCopyWithoutACluster(t *testing.T) {
	e := testkit.Stack(t)
	require.NoError(t, e.Queue().EnsureStreams(context.Background(), every...))
	nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	for _, want := range queue.Streams {
		s, err := js.Stream(context.Background(), want.Name)
		require.NoError(t, err)
		require.Equal(t, 1, s.CachedInfo().Config.Replicas)
		require.Equal(t, want.Kept, s.CachedInfo().Config.MaxAge)
		require.Equal(t, want.MaxBytes, s.CachedInfo().Config.MaxBytes)
		require.Equal(t, jetstream.DiscardNew, s.CachedInfo().Config.Discard)
	}
}

func TestEvents_KeepWhatLaterProductsPublish(t *testing.T) {
	e := testkit.Stack(t)
	q := e.Queue()
	require.NoError(t, q.EnsureStreams(context.Background()))
	mark := strings.TrimPrefix(e.Tenant, "tnt_")
	for _, event := range []string{"sleipnir.run.ended", "gleipnir.run.ended", "dagr.run.ended", "mimir.code.learnt", "mimir.code.behind",
		"mimir.code.verdict"} {
		product, _, _ := strings.Cut(event, ".")
		subject := "odin." + event + "." + mark
		require.NoError(t, q.Publish(context.Background(), subject, queue.Actor{Kind: "service", ID: product}, map[string]string{"run": "run_1"}))

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		seen := 0
		err := q.Consume(ctx, "EVENTS", consumer(t, e), []string{subject}, func(context.Context, queue.Message) error {
			seen++
			cancel()
			return nil
		})
		cancel()
		require.ErrorIs(t, err, context.Canceled, product)
		require.Equal(t, 1, seen, product)
	}
}
