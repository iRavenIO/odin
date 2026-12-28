//go:build integration

package queue_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// own is a test's own streams on the shared server. The installation's streams are never touched.
type own struct {
	t   *testing.T
	env *testkit.Env
	q   *queue.Conn
	js  jetstream.JetStream

	name string
	log  *safeBuffer
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newOwn(t *testing.T) *own {
	t.Helper()
	env := testkit.Stack(t)
	o := &own{t: t, env: env, name: strings.ToLower(env.Tenant[4:]), log: &safeBuffer{}}
	logx.Setup(o.log, "odin", true)
	t.Cleanup(func() { logx.Setup(io.Discard, "odin", false) })
	o.q = o.conn()
	nc, err := nats.Connect(env.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	o.js, err = jetstream.New(nc)
	require.NoError(t, err)
	t.Cleanup(func() {
		err := o.js.DeleteKeyValue(context.Background(), "test_"+o.name)
		if err != nil {
			require.ErrorIs(t, err, jetstream.ErrBucketNotFound)
		}
	})
	return o
}

func (o *own) conn() *queue.Conn {
	q, err := queue.Open(o.env.Var("ODIN_QUEUE_URL"), o.env.Tenant)
	require.NoError(o.t, err)
	o.t.Cleanup(q.Close)
	q.UseLocks("test_" + o.name)
	return q
}

// stream describes a stream of commands of the test's own, and removes it at the end.
func (o *own) stream(part string, most int64) queue.Stream {
	s := queue.Stream{Name: "T" + part + "_" + o.name, Subjects: []string{"odintest." + o.name + "." + part + ".>"},
		Kept: time.Hour, MaxBytes: most, Commands: true}
	o.t.Cleanup(func() {
		if err := o.js.DeleteStream(context.Background(), s.Name); err != nil {
			require.ErrorIs(o.t, err, jetstream.ErrStreamNotFound)
		}
	})
	return s
}

// old makes the stream as the release 0.1.0 made it: it keeps every message for its whole time, with no bound.
func (o *own) old(s queue.Stream) {
	_, err := o.js.CreateStream(context.Background(), jetstream.StreamConfig{Name: s.Name, Subjects: s.Subjects,
		MaxAge: s.Kept, Duplicates: 2 * time.Minute})
	require.NoError(o.t, err)
}

func subject(s queue.Stream, last string) string {
	return strings.TrimSuffix(s.Subjects[0], ">") + last
}

// publish puts a message on the stream's subject, with no id of the queue's own.
func (o *own) publish(s queue.Stream, last string, data any) error {
	m, err := queue.Envelope(o.env.Tenant, "odin.cmd.saga.trace", queue.Actor{}, data, time.Now())
	require.NoError(o.t, err)
	b, err := json.Marshal(m)
	require.NoError(o.t, err)
	_, err = o.js.Publish(context.Background(), subject(s, last), b)
	return err
}

func (o *own) send(s queue.Stream, n int) {
	for range n {
		require.NoError(o.t, o.publish(s, "a", nil))
	}
}

func (o *own) info(s queue.Stream) *jetstream.StreamInfo {
	found, err := o.js.Stream(context.Background(), s.Name)
	require.NoError(o.t, err)
	return found.CachedInfo()
}

func (o *own) consumer(s queue.Stream, last string) jetstream.Consumer {
	c, err := o.js.CreateOrUpdateConsumer(context.Background(), s.Name, jetstream.ConsumerConfig{Durable: "odin-test",
		FilterSubject: subject(s, last), AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(o.t, err)
	return c
}

// ack reads n messages and acknowledges them, and returns when the server has taken that.
func (o *own) ack(c jetstream.Consumer, n int) {
	batch, err := c.Fetch(n)
	require.NoError(o.t, err)
	got := 0
	for m := range batch.Messages() {
		require.NoError(o.t, m.DoubleAck(context.Background()))
		got++
	}
	require.Equal(o.t, n, got)
}

// read runs ConsumeBatch, one message at a time, until the handler has been given n and the stream holds left.
func (o *own) read(s queue.Stream, n int, left uint64, h func(i int) error) {
	ctx, cancel := context.WithCancel(context.Background())
	done, enough := make(chan struct{}), make(chan struct{})
	given := 0
	go func() {
		defer close(done)
		_ = o.q.ConsumeBatch(ctx, s.Name, "odin-test", []string{subject(s, "a")},
			queue.BatchOptions{Max: 1, Wait: 100 * time.Millisecond, Delay: 200 * time.Millisecond},
			func(context.Context, []*queue.Delivery) error {
				given++
				if given == n {
					defer close(enough)
				}
				if given > n {
					return errors.New("more than the test reads")
				}
				return h(given)
			})
	}()
	<-enough
	cancel()
	<-done
	require.Eventually(o.t, func() bool { return o.info(s).State.Msgs == left }, 30*time.Second, 20*time.Millisecond,
		"the stream holds %d", o.info(s).State.Msgs)
}

func TestCommands_AcknowledgedIsGone_TheOthersStay(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	o.send(s, 3)
	o.read(s, 2, 2, func(i int) error {
		if i == 1 {
			return nil
		}
		return errors.New("not handled")
	})
}

func TestCommands_ARestartedReaderGetsWhatWasNotAcknowledged(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	o.send(s, 3)
	o.read(s, 1, 2, func(int) error { return nil })
	o.read(s, 2, 0, func(int) error { return nil })
}

func TestFullStream_RefusesWhileAnotherStillTakes(t *testing.T) {
	o := newOwn(t)
	full, other := o.stream("full", 8<<10), o.stream("other", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), full, other))
	var err error
	sent := 0
	for ; err == nil && sent < 100; sent++ {
		err = o.publish(full, "a", strings.Repeat("x", 1000))
	}
	require.Error(t, err, "the publisher is told")
	require.Contains(t, err.Error(), "maximum bytes exceeded")
	// The old messages stay: it is the new one that is refused.
	require.EqualValues(t, 1, o.info(full).State.FirstSeq)
	require.EqualValues(t, sent-1, o.info(full).State.Msgs)
	require.NoError(t, o.publish(other, "a", strings.Repeat("x", 1000)))
}

func TestOldStream_IsMadeAnewOnlyWhenNothingWaits(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	o.old(s)
	o.send(s, 2)
	kept := func(msgs uint64) {
		t.Helper()
		require.NoError(t, o.q.Ensure(t.Context(), s))
		require.Equal(t, []string{s.Name}, o.q.OldForm())
		i := o.info(s)
		require.Equal(t, jetstream.LimitsPolicy, i.Config.Retention)
		require.Equal(t, msgs, i.State.Msgs, "nothing is lost")
		require.Equal(t, s.Subjects, i.Config.Subjects)
		require.EqualValues(t, s.MaxBytes, i.Config.MaxBytes, "what can be changed is")
		require.Equal(t, jetstream.DiscardNew, i.Config.Discard)
	}
	// Nobody reads yet.
	kept(2)
	// One is acknowledged and one waits.
	c := o.consumer(s, "a")
	o.ack(c, 1)
	kept(2)
	require.Contains(t, o.log.String(), "queue.stream_kept_old_form")
	// One is delivered and not acknowledged.
	batch, err := c.Fetch(1)
	require.NoError(t, err)
	var held jetstream.Msg
	for m := range batch.Messages() {
		held = m
	}
	require.NotNil(t, held)
	kept(2)
	require.NoError(t, held.DoubleAck(t.Context()))
	// A message on a subject that no consumer reads waits too.
	require.NoError(t, o.publish(s, "b", nil))
	kept(3)
	other, err := o.js.Stream(t.Context(), s.Name)
	require.NoError(t, err)
	require.NoError(t, other.Purge(t.Context(), jetstream.WithPurgeSubject(subject(s, "b"))))

	require.NoError(t, o.q.Ensure(t.Context(), s))
	require.Empty(t, o.q.OldForm())
	i := o.info(s)
	require.Equal(t, jetstream.WorkQueuePolicy, i.Config.Retention)
	require.Zero(t, i.State.Msgs)
	require.Equal(t, s.Subjects, i.Config.Subjects)
}

func TestOldStream_ARunningReaderGoesOnAfterItIsMadeAnew(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	o.old(s)
	o.send(s, 1)
	ctx, cancel := context.WithCancel(context.Background())
	got, done := make(chan struct{}, 10), make(chan struct{})
	go func() {
		defer close(done)
		_ = o.q.ConsumeBatch(ctx, s.Name, "odin-test", []string{subject(s, "a")},
			queue.BatchOptions{Wait: 100 * time.Millisecond, Delay: 100 * time.Millisecond},
			func(_ context.Context, b []*queue.Delivery) error {
				for range b {
					got <- struct{}{}
				}
				return nil
			})
	}()
	defer func() { cancel(); <-done }()
	<-got
	other := o.conn()
	require.Eventually(t, func() bool {
		return other.Ensure(t.Context(), s) == nil && len(other.OldForm()) == 0
	}, 30*time.Second, 50*time.Millisecond)
	require.Equal(t, jetstream.WorkQueuePolicy, o.info(s).Config.Retention)
	o.send(s, 1)
	<-got
	require.Eventually(t, func() bool { return o.info(s).State.Msgs == 0 }, 30*time.Second, 20*time.Millisecond)
}

func TestExistingStream_IsBroughtToItsSettings_NotBelowWhatItHolds(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	for range 10 {
		require.NoError(t, o.publish(s, "a", strings.Repeat("x", 1000)))
	}
	s.MaxBytes, s.Kept = 2<<20, 2*time.Hour
	require.NoError(t, o.q.Ensure(t.Context(), s))
	require.EqualValues(t, 2<<20, o.info(s).Config.MaxBytes)
	require.Equal(t, 2*time.Hour, o.info(s).Config.MaxAge)
	require.Empty(t, o.q.OldForm())
	s.MaxBytes = 4 << 10
	require.NoError(t, o.q.Ensure(t.Context(), s))
	require.EqualValues(t, 10, o.info(s).State.Msgs, "a smaller bound would have removed some")
	require.Equal(t, []string{s.Name}, o.q.OldForm())
}

// A newer product added a subject. An older one that brings the stream to its settings leaves it there.
func TestExistingStream_KeepsASubjectItDoesNotKnow(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	added := "odintest." + o.name + ".added.>"
	newer := s
	newer.Subjects = append([]string{added}, s.Subjects...)
	require.NoError(t, o.q.Ensure(t.Context(), newer))
	takes := func(msgs uint64) {
		t.Helper()
		fits, err := s.Fits(o.q, t.Context())
		require.NoError(t, err)
		require.True(t, fits, "a second run changes nothing")
		require.ElementsMatch(t, newer.Subjects, o.info(s).Config.Subjects)
		require.NoError(t, o.publish(newer, "a", nil))
		require.NoError(t, o.publish(s, "a", nil))
		require.Equal(t, msgs, o.info(s).State.Msgs)
	}
	s.Kept = 2 * time.Hour
	require.NoError(t, o.q.Ensure(t.Context(), s))
	require.Equal(t, 2*time.Hour, o.info(s).Config.MaxAge)
	takes(2)
	// One that lacks a subject of its own gets it and keeps the other.
	short := o.info(s).Config
	short.Subjects = []string{added}
	_, err := o.js.UpdateStream(t.Context(), short)
	require.NoError(t, err)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	takes(4)
}

func TestOldStream_MadeAnew_KeepsASubjectItDoesNotKnow(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	newer := s
	newer.Subjects = append([]string{"odintest." + o.name + ".added.>"}, s.Subjects...)
	o.old(newer)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	require.Empty(t, o.q.OldForm())
	require.Equal(t, jetstream.WorkQueuePolicy, o.info(s).Config.Retention)
	require.ElementsMatch(t, newer.Subjects, o.info(s).Config.Subjects)
}

// Between the removal and the making, another copy that knows fewer subjects may have made the stream.
func TestMakeAnew_AnotherCopyWasFirst(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	newer := s
	newer.Subjects = append([]string{"odintest." + o.name + ".added.>"}, s.Subjects...)
	require.NoError(t, o.q.MakeAnew(t.Context(), newer))
	require.ElementsMatch(t, newer.Subjects, o.info(s).Config.Subjects)
	require.NoError(t, o.publish(newer, "a", nil))
	require.NoError(t, o.q.MakeAnew(t.Context(), newer))
	require.EqualValues(t, 1, o.info(s).State.Msgs)
}

// A program that died while it made the stream anew left it listening where nobody publishes.
func TestSealedStream_GetsItsOwnSubjectsBack(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	sealed := s
	sealed.Subjects = []string{"odinsealed." + s.Name}
	o.old(sealed)
	require.NoError(t, o.q.Ensure(t.Context(), s))
	require.Equal(t, s.Subjects, o.info(s).Config.Subjects)
	require.Equal(t, jetstream.WorkQueuePolicy, o.info(s).Config.Retention)
}

func TestEnsure_TwoServicesAtOnce(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	one, two := o.conn(), o.conn()
	for round := range 12 {
		// Every other round the stream is as the release before made it, and drained.
		if round%2 == 1 {
			require.NoError(t, o.js.DeleteStream(t.Context(), s.Name))
			o.old(s)
			o.send(s, 1)
			o.ack(o.consumer(s, "a"), 1)
		}
		var wg sync.WaitGroup
		faults := make([]error, 2)
		for i, q := range []*queue.Conn{one, two} {
			wg.Go(func() { faults[i] = q.Ensure(t.Context(), s) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(faults...), "round %d", round)
		fits, err := s.Fits(o.q, t.Context())
		require.NoError(t, err)
		require.True(t, fits, "round %d", round)
	}
}

// versions gives a stream as an older and as a newer version of this package know it.
func versions(o *own) (older, newer queue.Stream) {
	older = o.stream("a", 1<<20).InForm(1)
	newer = older.InForm(2)
	newer.Subjects = append([]string{"odintest." + o.name + ".added.>"}, older.Subjects...)
	newer.Kept, newer.MaxBytes, newer.Commands = 2*time.Hour, 2<<20, !older.Commands
	return older, newer
}

func isNewer(t *testing.T, o *own, older, newer queue.Stream) {
	t.Helper()
	cfg := o.info(newer).Config
	require.ElementsMatch(t, newer.Subjects, cfg.Subjects)
	require.Equal(t, newer.Kept, cfg.MaxAge)
	require.Equal(t, newer.MaxBytes, cfg.MaxBytes)
	require.Equal(t, newer.Commands, cfg.Retention == jetstream.WorkQueuePolicy)
	for _, s := range []queue.Stream{older, newer} {
		fits, err := s.Fits(o.q, t.Context())
		require.NoError(t, err)
		require.True(t, fits, "a second run of either changes nothing")
	}
}

func TestForms_OldAfterNew(t *testing.T) {
	o := newOwn(t)
	older, newer := versions(o)
	require.NoError(t, o.q.Ensure(t.Context(), newer))
	require.NoError(t, o.publish(newer, "a", nil))
	for range 2 {
		require.NoError(t, o.q.Ensure(t.Context(), older))
		require.Empty(t, o.q.OldForm())
		isNewer(t, o, older, newer)
	}
	require.EqualValues(t, 1, o.info(newer).State.Msgs)
}

func TestForms_OldWithASubjectOfItsOwnAfterNew(t *testing.T) {
	o := newOwn(t)
	older, newer := versions(o)
	require.NoError(t, o.q.Ensure(t.Context(), newer))
	older.Subjects = append([]string{"odintest." + o.name + ".more.>"}, older.Subjects...)
	require.NoError(t, o.q.Ensure(t.Context(), older))
	newer.Subjects = append(newer.Subjects, older.Subjects[0])
	isNewer(t, o, older, newer)
}

func TestForms_NewAfterOld(t *testing.T) {
	o := newOwn(t)
	older, newer := versions(o)
	require.NoError(t, o.q.Ensure(t.Context(), older))
	require.NoError(t, o.q.Ensure(t.Context(), newer))
	require.Empty(t, o.q.OldForm())
	isNewer(t, o, older, newer)
}

// The older one makes the stream while the newer one makes it anew.
func TestForms_TheOlderOneWasFirst(t *testing.T) {
	o := newOwn(t)
	older, newer := versions(o)
	require.NoError(t, o.q.Ensure(t.Context(), older))
	require.NoError(t, o.q.MakeAnew(t.Context(), newer))
	isNewer(t, o, older, newer)
}

func TestForms_BothAtOnce(t *testing.T) {
	o := newOwn(t)
	older, newer := versions(o)
	one, two := o.conn(), o.conn()
	for round := range 12 {
		// The stream is not there, or it is there as the older one makes it.
		if round > 0 {
			require.NoError(t, o.js.DeleteStream(t.Context(), newer.Name))
		}
		if round%2 == 1 {
			require.NoError(t, o.q.Ensure(t.Context(), older))
		}
		var wg sync.WaitGroup
		var first, second error
		wg.Go(func() { first = one.Ensure(t.Context(), older) })
		wg.Go(func() { second = two.Ensure(t.Context(), newer) })
		wg.Wait()
		require.NoError(t, errors.Join(first, second), "round %d", round)
		isNewer(t, o, older, newer)
	}
}

// The size of an installation can be changed in both directions, and a newer version can lower a limit.
func TestForms_ASizeGoesBothWays(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	for _, c := range []queue.Stream{s.InForm(1), s.InForm(1), s.InForm(1), s.InForm(2)} {
		for _, size := range []int64{2 << 20, 1 << 20} {
			c.MaxBytes = size
			require.NoError(t, o.q.Ensure(t.Context(), c))
			require.Equal(t, size, o.info(s).Config.MaxBytes)
		}
	}
}

func TestWaiting_NoLossSeenInAcknowledging(t *testing.T) {
	o := newOwn(t)
	s := o.stream("a", 1<<20)
	s.Kept = 2 * time.Second
	require.NoError(t, o.q.Ensure(t.Context(), s))
	o.send(s, 3)
	c := o.consumer(s, "a")
	o.ack(c, 1)
	w, err := o.q.Waiting(t.Context(), s.Name, "odin-test", subject(s, "a"))
	require.NoError(t, err)
	require.Zero(t, w.First, "the first moved on because it was acknowledged")
	require.EqualValues(t, 2, w.OldestSequence)
	// The other two end with their time, unread.
	require.Eventually(t, func() bool { return o.info(s).State.Msgs == 0 }, 30*time.Second, 100*time.Millisecond)
	w, err = o.q.Waiting(t.Context(), s.Name, "odin-test", subject(s, "a"))
	require.NoError(t, err)
	require.EqualValues(t, 4, w.First)
}

func TestCovers(t *testing.T) {
	for _, c := range []struct {
		filter, subject string
		want            bool
	}{{">", "a.b", true}, {"a.>", "a.b.c", true}, {"a.>", "a", false}, {"a.*", "a.b", true}, {"a.*", "a.b.c", false},
		{"a.b", "a.b", true}, {"a.b", "a.c", false}, {"a.b.c", "a.b", false},
		{"a.>", "a.b.>", true}, {"a.>", "a.*", true}, {"a.*", "a.>", false}, {"a.b", "a.*", false}, {"a.>", "a.>", true}} {
		require.Equal(t, c.want, queue.Covers(c.filter, c.subject), "%s %s", c.filter, c.subject)
	}
}

func TestStreams_AreAsTheSpecificationSays(t *testing.T) {
	var sum int64
	for _, s := range queue.Streams {
		require.Positive(t, s.MaxBytes, s.Name)
		require.Equal(t, s.Name != "EVENTS", s.Commands, s.Name)
		sum += s.MaxBytes
	}
	// What a queue with 9 GiB of free disk, of which the server takes three quarters, can hold.
	require.LessOrEqual(t, sum, int64(9<<30)*3/4)
}
