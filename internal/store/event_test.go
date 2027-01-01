package store_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/outbox"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

const changed = "odin.odin.settings.changed"

func migrated(t *testing.T, address string) (*store.Store, *testkit.FakeQueue) {
	t.Helper()
	db, err := rq.Open(address)
	require.NoError(t, err)
	_, err = migrate.RQLite(t.Context(), db, "odin", odin.Migrations)
	require.NoError(t, err)
	clk := testkit.Clock(time.Unix(1_800_000_000, 0))
	return &store.Store{DB: db, Tenant: "tnt_1", Clock: clk}, testkit.Queue("tnt_1", clk)
}

func event(t *testing.T, s *store.Store, what string) queue.Message {
	t.Helper()
	m, err := s.Event(changed, queue.Actor{Kind: "user", ID: "usr_a"}, map[string]string{"what": what})
	require.NoError(t, err)
	return m
}

// waiting are the events that may be sent, after those of settings were let go.
func waiting(t *testing.T, s *store.Store, held ...queue.Message) []queue.Message {
	t.Helper()
	require.NoError(t, s.Release(t.Context(), held))
	out, err := s.Unsent(t.Context(), 100)
	require.NoError(t, err)
	return out
}

// writes are all the writes that carry events. again is the same write once more, which must find its place taken.
func writes(s *store.Store, m ...queue.Message) []struct {
	name string
	do   func(ctx context.Context) error
} {
	hook := store.Webhook{ID: "whk_1", URL: "https://example.com", SecretSealed: "x", Types: []string{"a."}, CreatedBy: "usr_a", Enabled: true}
	return []struct {
		name string
		do   func(ctx context.Context) error
	}{
		{"a first value", func(ctx context.Context) error { _, err := s.Put(ctx, "odin.a", "1", "usr_a", 0, m...); return err }},
		{"another value", func(ctx context.Context) error { _, err := s.Put(ctx, "odin.a", "2", "usr_a", 1, m...); return err }},
		{"back to the default", func(ctx context.Context) error { return s.Delete(ctx, "odin.a", 2, m...) }},
		{"several values", func(ctx context.Context) error {
			return s.PutAll(ctx, []store.Write{{Name: "odin.b", Value: "1"}, {Name: "odin.c", Value: "1"}, {Name: "odin.d"}}, "usr_a", m...)
		}},
		{"a document", func(ctx context.Context) error {
			_, _, err := s.PutDocument(ctx, store.Document{Name: "doc", MediaType: "text/plain", Content: []byte("a")}, "usr_a", 0, 0, m...)
			return err
		}},
		{"a webhook", func(ctx context.Context) error { _, err := s.AddWebhook(ctx, hook, 20, m...); return err }},
		{"a changed webhook", func(ctx context.Context) error { _, err := s.PutWebhook(ctx, hook, 1, m...); return err }},
		{"a new secret", func(ctx context.Context) error { _, err := s.SetWebhookSecret(ctx, hook.ID, "y", m...); return err }},
		{"a webhook that is switched off", func(ctx context.Context) error { _, err := s.SwitchWebhook(ctx, hook.ID, false, m...); return err }},
		{"a webhook that is gone", func(ctx context.Context) error { _, err := s.DeleteWebhook(ctx, hook.ID, m...); return err }},
	}
}

func TestEvents_AreKeptWithTheirChange(t *testing.T) {
	s, _ := migrated(t, serve(t))
	for i := range writes(s) {
		first, second := event(t, s, "first"), event(t, s, "second")
		w := writes(s, first, second)[i]
		require.NoError(t, w.do(t.Context()), w.name)
		require.Equal(t, []queue.Message{first, second}, waiting(t, s, first, second), w.name)
		require.NoError(t, s.EventSent(t.Context(), first.ID))
		require.NoError(t, s.EventSent(t.Context(), second.ID))
		if w.name == "a new secret" {
			continue // it is written over whatever is there
		}
		again := event(t, s, "again")
		_ = writes(s, again)[i].do(t.Context())
		require.Empty(t, waiting(t, s, again), "%s: a write that changes nothing leaves no event", w.name)
	}
}

func TestEvents_AWriteThatFailsLeavesNone(t *testing.T) {
	s, _ := migrated(t, serve(t))
	ctx, m := t.Context(), event(t, s, "no")
	_, err := s.Put(ctx, "odin.a", "1", "usr_a", 7, m)
	require.Error(t, err)
	require.Error(t, s.PutAll(ctx, []store.Write{{Name: "odin.a", Value: "1"}, {Name: "odin.b", Value: "1", IfVersion: 3}}, "usr_a", m))
	_, _, err = s.PutDocument(ctx, store.Document{Name: "doc", Content: []byte("a")}, "usr_a", 4, 0, m)
	require.Error(t, err)
	_, err = s.AddWebhook(ctx, store.Webhook{ID: "whk_1"}, 0, m)
	require.Error(t, err)
	require.Empty(t, waiting(t, s, m))
}

// The client of the database sends a write again when it got no answer, though the first one was done.
func TestEvents_AWriteThatIsSentTwice(t *testing.T) {
	behind := serve(t)
	ask := func(r *http.Request, body []byte) (*http.Response, error) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, behind+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header = r.Header
		return http.DefaultClient.Do(req)
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "odin_event_out (id") {
			if res, err := ask(r, body); err == nil {
				_ = res.Body.Close()
			}
		}
		res, err := ask(r, body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = res.Body.Close() }()
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	defer front.Close()
	s, _ := migrated(t, front.URL)
	for i := range writes(s) {
		first, second := event(t, s, "first"), event(t, s, "second")
		w := writes(s, first, second)[i]
		require.NoError(t, w.do(t.Context()), w.name)
		require.Equal(t, []queue.Message{first, second}, waiting(t, s, first, second), w.name)
		require.NoError(t, s.EventSent(t.Context(), first.ID))
		require.NoError(t, s.EventSent(t.Context(), second.ID))
	}
}

func TestOutbox_WaitsForTheQueue(t *testing.T) {
	s, q := migrated(t, serve(t))
	ctx := t.Context()
	q.SetDown(true)
	a, b := event(t, s, "a"), event(t, s, "b")
	_, err := s.Put(ctx, "odin.a", "1", "usr_a", 0, a)
	require.NoError(t, err)
	require.NoError(t, s.Delete(ctx, "odin.a", 1, b))
	require.NoError(t, s.Release(ctx, []queue.Message{a, b}))
	require.Error(t, outbox.Flush(ctx, s, q))
	require.Len(t, waiting(t, s), 2)

	q.SetDown(false)
	require.NoError(t, outbox.Flush(ctx, s, q))
	require.Equal(t, []testkit.Sent{{Subject: changed, Message: a}, {Subject: changed, Message: b}}, q.Sent(""), "with their own id and time")
	require.Empty(t, waiting(t, s))
	require.NoError(t, outbox.Flush(ctx, s, q))
	require.Len(t, q.Sent(""), 2)
}

// sender notes what it is given, and may answer with an error or do something first.
type sender struct {
	got  []string
	each func(m queue.Message) error
}

func (s *sender) Send(_ context.Context, m queue.Message) error {
	s.got = append(s.got, m.ID)
	return s.each(m)
}

func TestOutbox_ACopyThatStopsAfterTheSending(t *testing.T) {
	s, q := migrated(t, serve(t))
	a := event(t, s, "a")
	_, err := s.Put(t.Context(), "odin.a", "1", "usr_a", 0, a)
	require.NoError(t, err)
	require.NoError(t, s.Release(t.Context(), []queue.Message{a}))
	ctx, stop := context.WithCancel(t.Context())
	stopping := &sender{each: func(m queue.Message) error { stop(); return q.Send(ctx, m) }}
	require.Error(t, outbox.Flush(ctx, s, stopping))
	require.Len(t, waiting(t, s), 1)
	require.NoError(t, outbox.Flush(t.Context(), s, q))
	require.Len(t, q.Sent(""), 1, "the second one has the same id")
	require.Empty(t, waiting(t, s))
}

func TestOutbox_TwoAtOnceKeepTheOrder(t *testing.T) {
	s, q := migrated(t, serve(t))
	var want []string
	for i := range 5 {
		m := event(t, s, "x")
		_, err := s.Put(t.Context(), "odin.a", strings.Repeat("1", i+1), "usr_a", int64(i), m)
		require.NoError(t, err)
		require.NoError(t, s.Release(t.Context(), []queue.Message{m}))
		want = append(want, m.ID)
	}
	// Another copy sends all of them while the first one is at its second.
	other := &sender{each: func(m queue.Message) error { return q.Send(t.Context(), m) }}
	one := &sender{}
	one.each = func(m queue.Message) error {
		if len(one.got) == 2 {
			require.NoError(t, outbox.Flush(t.Context(), s, other))
		}
		return q.Send(t.Context(), m)
	}
	require.NoError(t, outbox.Flush(t.Context(), s, one))
	var got []string
	for _, m := range q.Sent("") {
		got = append(got, m.Message.ID)
	}
	require.Equal(t, want, got)
	require.Empty(t, waiting(t, s))
}

func TestOutbox_OneThatIsTooLargeHoldsUpNone(t *testing.T) {
	s, _ := migrated(t, serve(t))
	a, b := event(t, s, "a"), event(t, s, "b")
	_, err := s.Put(t.Context(), "odin.a", "1", "usr_a", 0, a, b)
	require.NoError(t, err)
	require.NoError(t, s.Release(t.Context(), []queue.Message{a, b}))
	q := &sender{each: func(m queue.Message) error {
		if m.ID == a.ID {
			return errors.Join(queue.ErrTooLarge)
		}
		return nil
	}}
	require.NoError(t, outbox.Flush(t.Context(), s, q))
	require.Equal(t, []string{a.ID, b.ID}, q.got)
	require.Empty(t, waiting(t, s))
}

func TestOutbox_KeepSendsWhatIsLeft(t *testing.T) {
	s, q := migrated(t, serve(t))
	a := event(t, s, "a")
	_, err := s.Put(t.Context(), "odin.a", "1", "usr_a", 0, a)
	require.NoError(t, err)
	require.NoError(t, s.Release(t.Context(), []queue.Message{a}))
	ctx, stop := context.WithCancel(t.Context())
	(&outbox.Keeper{}).Keep(ctx, s, &sender{each: func(m queue.Message) error { defer stop(); return q.Send(ctx, m) }})
	require.Len(t, q.Sent(""), 1)
}

// After a long outage many events wait. A request sends a few, the pass sends the rest, and the order stays.
func TestOutbox_ARequestSendsAFewOfManyThatWait(t *testing.T) {
	s, q := migrated(t, serve(t))
	ctx := t.Context()
	var all []queue.Message
	for i := range 1000 {
		all = append(all, event(t, s, strconv.Itoa(i)))
	}
	_, err := s.Put(ctx, "odin.a", "1", "usr_a", 0, all...)
	require.NoError(t, err)
	require.NoError(t, s.Release(ctx, all))

	keeper := &outbox.Keeper{}
	stopped, stop := context.WithCancel(ctx)
	keeper.Keep(stopped, s, &sender{each: func(queue.Message) error { stop(); return errors.New("away") }})
	require.EqualValues(t, 1000, keeper.Waiting())
	require.Empty(t, q.Sent(""))

	require.NoError(t, outbox.After(ctx, s, q, nil))
	require.Len(t, q.Sent(""), 10, "a request without an event of its own sends a few")

	own := event(t, s, "own")
	_, err = s.Put(ctx, "odin.a", "2", "usr_a", 1, own)
	require.NoError(t, err)
	all = append(all, own)
	require.NoError(t, outbox.After(ctx, s, q, []queue.Message{own}))
	require.Len(t, q.Sent(""), 21, "and one with an event sends one more")
	n, err := s.Waiting(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 980, n)

	passing, done := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); keeper.Keep(passing, s, q) }()
	require.Eventually(t, func() bool { return keeper.Waiting() == 0 }, 30*time.Second, 10*time.Millisecond)
	done()
	<-ended
	sent := q.Sent("")
	require.Len(t, sent, len(all))
	for i, m := range all {
		require.Equal(t, m.ID, sent[i].Message.ID, "in the order of the changes")
	}
	n, err = s.Waiting(ctx)
	require.NoError(t, err)
	require.Zero(t, n, "the gauge is at zero when none waits")
}

// A service that gets the event reads the entry in the cache at once, so the event must not overtake the entry.
func TestOutbox_ASettingWaitsUntilItIsInEffect(t *testing.T) {
	s, _ := migrated(t, serve(t))
	ctx := t.Context()
	a, b, c := event(t, s, "a"), event(t, s, "b"), event(t, s, "c")
	_, err := s.AddWebhook(ctx, store.Webhook{ID: "whk_1"}, 20, a)
	require.NoError(t, err)
	_, err = s.Put(ctx, "odin.a", "1", "usr_a", 0, b)
	require.NoError(t, err)
	_, err = s.SwitchWebhook(ctx, "whk_1", false, c)
	require.NoError(t, err)
	require.Equal(t, []queue.Message{a}, waiting(t, s), "the later one waits behind it")
	require.Equal(t, []queue.Message{a, b, c}, waiting(t, s, b))
}

func TestOutbox_ACopyThatStopsBeforeASettingIsInEffect(t *testing.T) {
	s, q := migrated(t, serve(t))
	ctx := t.Context()
	_, err := s.Put(ctx, "odin.a", "1", "usr_a", 0, event(t, s, "a"))
	require.NoError(t, err)
	require.NoError(t, outbox.Flush(ctx, s, q))
	require.Empty(t, q.Sent(""))
	s.Clock.(*testkit.FakeClock).Add(store.EventHeld)
	require.NoError(t, outbox.Flush(ctx, s, q))
	require.Len(t, q.Sent(""), 1)
}
