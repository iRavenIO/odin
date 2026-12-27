package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/iRavenIO/odin/pkg/logx"
)

// Delivery is one message of a batch.
type Delivery struct {
	Message
	// Sequence is the message's place in the stream.
	Sequence uint64
	// Arrived is when the queue took the message. It is the queue's own time, and the same each time the
	// message is delivered. It is zero when the queue did not say it.
	Arrived time.Time
	raw     jetstream.Msg
	refused bool
	later   time.Duration
}

// Refuse says that this message can never be handled. It is ended, whatever becomes of the rest of the batch.
func (d *Delivery) Refuse() { d.refused = true }

// The shortest and the longest wait of a message that is left for later.
const (
	shortestLater = time.Second
	longestLater  = 5 * time.Minute
)

// Later leaves this message for another batch, no sooner than wait, which is held between 1 second and 5
// minutes. The others of the batch are acknowledged. It comes again as often as this is said, for as long as the
// stream keeps it. It counts as waiting meanwhile. Refuse wins over Later, and a batch that fails comes again
// whole, after the delay of a failure.
func (d *Delivery) Later(wait time.Duration) { d.later = min(max(wait, shortestLater), longestLater) }

// BatchOptions bound a batch consumer. Zero values take the defaults.
type BatchOptions struct {
	// Max is the most messages of one batch; 1,000 by default.
	Max int
	// MaxBytes ends a batch early once its messages hold this much; 64 MiB by default.
	MaxBytes int
	// MaxLater is how many messages may be left for later at once without keeping new ones from being read;
	// 10,000 by default.
	MaxLater int
	// Wait is how long a batch is gathered; one second by default.
	Wait time.Duration
	// Delay is how long a failed message waits before it comes again; 5 seconds by default.
	Delay time.Duration
	// Ready, if set, is asked before each batch. While it says no, the messages stay in the queue.
	Ready func() bool
	// Refused, if set, is told of every message that was ended without being handled.
	Refused func(ctx context.Context, sequence uint64)
}

func (o BatchOptions) filled() BatchOptions {
	if o.Max <= 0 {
		o.Max = 1000
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 64 << 20
	}
	if o.MaxLater <= 0 {
		o.MaxLater = 10_000
	}
	if o.Wait <= 0 {
		o.Wait = time.Second
	}
	if o.Delay <= 0 {
		o.Delay = 5 * time.Second
	}
	return o
}

// fetchStep is the most messages asked for at once, so that the bytes of a batch are looked at between.
const fetchStep = 100

// ConsumeBatch handles messages in batches until ctx ends. When the handler returns nil, the batch is
// acknowledged; when it returns an error, every message of it that was not refused comes again after a delay, for
// as long as the stream keeps it. A handler must be safe for a repeated message. It is given a context that does
// not end with ctx, so that a batch that was begun is finished.
func (c *Conn) ConsumeBatch(ctx context.Context, stream, consumer string, subjects []string, o BatchOptions,
	h func(ctx context.Context, batch []*Delivery) error) error {
	o = o.filled()
	var cons jetstream.Consumer
	pause := func() {
		select {
		case <-ctx.Done():
		case <-time.After(o.Delay):
		}
	}
	failing := false
	for ctx.Err() == nil {
		var err error
		if cons == nil {
			cons, err = c.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: consumer,
				FilterSubjects: subjects, AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait, MaxDeliver: -1,
				MaxAckPending: 4*o.Max + o.MaxLater})
		}
		// The consumer is made first, so that Waiting can tell what waits also while nothing is taken.
		if err == nil && o.Ready != nil && !o.Ready() {
			pause()
			continue
		}
		if err == nil {
			err = c.batch(ctx, cons, o, h)
		}
		if err == nil {
			failing = false
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if !failing {
			logx.Event(ctx, "queue.batch_failed", logx.ErrorKind("queue"))
		}
		failing, cons = true, nil
		pause()
	}
	return ctx.Err()
}

func (c *Conn) batch(ctx context.Context, cons jetstream.Consumer, o BatchOptions,
	h func(ctx context.Context, batch []*Delivery) error) error {
	var taken []*Delivery
	got, size, deadline := 0, 0, time.Now().Add(o.Wait)
	for got < o.Max && size < o.MaxBytes && ctx.Err() == nil {
		left := time.Until(deadline)
		if left < time.Millisecond {
			break
		}
		fetched, err := cons.Fetch(min(fetchStep, o.Max-got), jetstream.FetchMaxWait(left))
		if err != nil {
			return err
		}
		for m := range fetched.Messages() {
			got++
			size += len(m.Data())
			d := &Delivery{raw: m}
			if meta, err := m.Metadata(); err == nil {
				d.Sequence, d.Arrived = meta.Sequence.Stream, meta.Timestamp
			}
			if err := json.Unmarshal(m.Data(), &d.Message); err != nil || d.V != Form || d.Tenant != c.tenant {
				logx.Event(ctx, "queue.message_refused", logx.ErrorKind("envelope"))
				c.end(ctx, d, o)
				continue
			}
			taken = append(taken, d)
		}
		if err := fetched.Error(); err != nil && len(taken) == 0 {
			return err
		}
	}
	if len(taken) == 0 {
		return nil
	}
	work := context.WithoutCancel(ctx)
	busy, stop := context.WithCancel(work)
	go func() {
		t := time.NewTicker(ackWait / 3)
		defer t.Stop()
		for {
			select {
			case <-busy.Done():
				return
			case <-t.C:
				for _, d := range taken {
					_ = d.raw.InProgress()
				}
			}
		}
	}()
	err := guardBatch(work, taken, h)
	stop()
	var failed error
	for _, d := range taken {
		switch {
		case d.refused:
			c.end(work, d, o)
		case err != nil:
			_ = d.raw.NakWithDelay(o.Delay)
		case d.later > 0:
			_ = d.raw.NakWithDelay(d.later)
		default:
			failed = errors.Join(failed, d.raw.Ack())
		}
	}
	if err != nil {
		logx.Event(ctx, "queue.batch_not_handled", logx.Count(len(taken)))
		return nil
	}
	return failed
}

// end takes one message out for good.
func (c *Conn) end(ctx context.Context, d *Delivery, o BatchOptions) {
	c.dropped.Add(1)
	if o.Refused != nil {
		o.Refused(ctx, d.Sequence)
	}
	_ = d.raw.Term()
}

func guardBatch(ctx context.Context, batch []*Delivery, h func(context.Context, []*Delivery) error) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("queue: the handler failed")
		}
	}()
	return h(ctx, batch)
}

// Waiting says where a durable consumer stands in its stream.
type Waiting struct {
	// Oldest is when the oldest message that was not yet acknowledged was published; zero when none waits.
	Oldest time.Time
	// OldestSequence is its place in the stream, First that of the oldest message the stream still keeps, and
	// Delivered the highest one the consumer was ever given. In a stream of commands, which removes what was
	// acknowledged, First is zero while nothing was removed unread.
	OldestSequence, First, Delivered uint64
}

// Waiting reads the place of a consumer of one subject and takes nothing from it.
func (c *Conn) Waiting(ctx context.Context, stream, consumer, subject string) (Waiting, error) {
	var w Waiting
	s, err := c.js.Stream(ctx, stream)
	if err != nil {
		return w, unavailable()
	}
	cons, err := s.Consumer(ctx, consumer)
	if err != nil {
		return w, unavailable()
	}
	info, err := cons.Info(ctx)
	if err != nil {
		return w, unavailable()
	}
	all, err := s.Info(ctx)
	if err != nil {
		return w, unavailable()
	}
	w.First, w.Delivered = all.State.FirstSeq, info.Delivered.Stream
	// A stream of commands removes what was acknowledged. Its first message moving on says that one was removed
	// unread only when it passes what this consumer has acknowledged.
	if all.Config.Retention == jetstream.WorkQueuePolicy && all.State.FirstSeq <= info.AckFloor.Stream+1 {
		w.First = 0
	}
	if info.NumPending == 0 && info.NumAckPending == 0 {
		return w, nil
	}
	m, err := s.GetMsg(ctx, max(info.AckFloor.Stream+1, all.State.FirstSeq, 1), jetstream.WithGetMsgSubject(subject))
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return w, nil
	}
	if err != nil {
		return w, unavailable()
	}
	w.Oldest, w.OldestSequence = m.Time, m.Sequence
	return w, nil
}
