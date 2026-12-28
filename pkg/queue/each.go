package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/iRavenIO/odin/pkg/logx"
)

// PublishAs is Publish with an id of the caller's own. The queue keeps one message of an id it was given in the
// last two minutes, so that a publisher that is run again does not send it twice.
func (c *Conn) PublishAs(ctx context.Context, subject, id string, actor Actor, data any) error {
	m, err := envelope(c.tenant, subject, actor, data, c.clock.Now())
	if err != nil {
		return err
	}
	m.ID = id
	return c.send(ctx, subject, m)
}

// ErrTooLarge says that the queue takes no message of this size, now or later.
var ErrTooLarge = errors.New("queue: the message is too large")

// tooLarge is told as a queue that is away, as every message that was not taken.
type tooLarge struct{ error }

func (e *tooLarge) Unwrap() []error { return []error{e.error, ErrTooLarge} }

// Send sends a message of Envelope as it is, with its id and its time, and waits until the queue has kept it. It is for
// a message that was kept elsewhere first and may be sent again.
func (c *Conn) Send(ctx context.Context, m Message) error { return c.send(ctx, "odin."+m.Type, m) }

// ConsumeEach handles up to workers messages at once until ctx ends, each acknowledged by itself, so that a slow
// one holds up no other. The handler answers 0 to end a message, or how long to leave it, as Later does. It must
// end well inside a minute and be safe for a repeated message.
func (c *Conn) ConsumeEach(ctx context.Context, stream, consumer string, subjects []string, workers int,
	h func(ctx context.Context, m Message) time.Duration) error {
	free := make(chan struct{}, workers)
	var cons jetstream.Consumer
	pause := func() {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	// What was begun is finished.
	defer func() {
		for range workers {
			free <- struct{}{}
		}
	}()
	for ctx.Err() == nil {
		if cons == nil {
			// What is left for later stays unacknowledged; the stream's size is what bounds it.
			made, err := c.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: consumer,
				FilterSubjects: subjects, AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait, MaxDeliver: -1,
				MaxAckPending: -1})
			if err != nil {
				pause()
				continue
			}
			cons = made
		}
		select {
		case free <- struct{}{}:
		case <-ctx.Done():
			continue
		}
		got, err := cons.Fetch(1, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			<-free
			cons = nil
			pause()
			continue
		}
		taken := false
		for raw := range got.Messages() {
			taken = true
			go func() {
				defer func() { <-free }()
				c.each(context.WithoutCancel(ctx), raw, h)
			}()
		}
		if !taken {
			<-free
			if got.Error() != nil {
				cons = nil
				pause()
			}
		}
	}
	return ctx.Err()
}

func (c *Conn) each(ctx context.Context, raw jetstream.Msg, h func(context.Context, Message) time.Duration) {
	var m Message
	if err := json.Unmarshal(raw.Data(), &m); err != nil || m.V != Form || m.Tenant != c.tenant {
		logx.Event(ctx, "queue.message_refused", logx.ErrorKind("envelope"))
		c.dropped.Add(1)
		_ = raw.Term()
		return
	}
	var wait time.Duration
	err := guard(ctx, m, func(ctx context.Context, m Message) error { wait = h(ctx, m); return nil })
	switch {
	case err != nil:
		_ = raw.NakWithDelay(longestLater)
	case wait > 0:
		_ = raw.NakWithDelay(min(max(wait, shortestLater), longestLater))
	default:
		_ = raw.Ack()
	}
}
