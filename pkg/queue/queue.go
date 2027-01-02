// Package queue publishes and consumes the messages between products. Delivery is at least once: a handler is
// written so that a repeated message does no harm.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

const (
	ackWait     = 60 * time.Second
	giveUpAfter = 24 * time.Hour

	streamCopies = 3
	// notClustered is the server's error "replicas > 1 not supported in non-clustered mode".
	notClustered jetstream.ErrorCode = 10074
)

// Form is the number in every envelope. A reader drops a message with another one.
const Form = 1

// Contract is the version of the contract event-envelope that this package writes and reads.
const Contract = 2

// Actor is who caused a message. An empty Kind means nobody did: a timer.
type Actor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Message is the envelope every message has.
type Message struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	At     string          `json:"at"`
	Tenant string          `json:"tenant"`
	Type   string          `json:"type"`
	Actor  *Actor          `json:"actor,omitempty"`
	About  *About          `json:"about,omitempty"`
	Cause  *Cause          `json:"cause,omitempty"`
	Data   json.RawMessage `json:"data"`
}

// Publisher sends messages. Conn is one; tests have another.
type Publisher interface {
	Publish(ctx context.Context, subject string, actor Actor, data any) error
}

// Conn is a connection to the queue.
type Conn struct {
	nc      *nats.Conn
	js      jetstream.JetStream
	tenant  string
	clock   clock.Clock
	dropped atomic.Int64
	// locks is the bucket of the locks on the streams; old is what the last EnsureStreams left short.
	locks string
	old   []string
}

// Open connects. tenant is put into every message sent, and a message of another tenant is not handled.
func Open(url, tenant string) (*Conn, error) {
	nc, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(time.Second), nats.Timeout(2*time.Second),
		// Without this, publishing while disconnected would seem to succeed.
		nats.ReconnectBufSize(-1),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {
			logx.Event(context.Background(), "queue.error", logx.ErrorKind("queue"))
		}))
	if err != nil {
		return nil, unavailable()
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, unavailable()
	}
	return &Conn{nc: nc, js: js, tenant: tenant, clock: clock.System{}, locks: lockBucket}, nil
}

func unavailable() error { return errs.New("queue_unavailable") }

var errSubject = errors.New("queue: a subject is odin.<product>.<thing>.<what happened> or odin.cmd.<product>.<verb>")

// Envelope builds the message that Publish sends.
func Envelope(tenant, subject string, actor Actor, data any, now time.Time) (Message, error) {
	return envelope(tenant, subject, actor, data, now)
}

// envelope builds a message. Its type is the subject without the leading "odin.".
func envelope(tenant, subject string, actor Actor, data any, now time.Time) (Message, error) {
	parts := strings.Split(subject, ".")
	if len(parts) < 4 || parts[0] != "odin" || slices.Contains(parts, "") || strings.ContainsAny(subject, "*> \t\r\n") {
		return Message{}, errSubject
	}
	if data == nil {
		data = struct{}{}
	}
	b, err := json.Marshal(data)
	if err != nil {
		return Message{}, err
	}
	m := Message{V: Form, ID: ids.New("evt"), At: now.UTC().Format("2006-01-02T15:04:05.000Z"), Tenant: tenant,
		Type: strings.TrimPrefix(subject, "odin."), Data: b}
	if actor.Kind != "" {
		m.Actor = &actor
	}
	return m, nil
}

// Publish sends a message and waits until the queue has kept it.
func (c *Conn) Publish(ctx context.Context, subject string, actor Actor, data any) error {
	m, err := envelope(c.tenant, subject, actor, data, c.clock.Now())
	if err != nil {
		return err
	}
	return c.send(ctx, subject, m)
}

func (c *Conn) send(ctx context.Context, subject string, m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The message's id is what the queue knows a repeat by, so a second try here is not a second message.
	if _, err := c.js.Publish(ctx, subject, b, jetstream.WithMsgID(m.ID)); err != nil {
		if errors.Is(err, nats.ErrMaxPayload) {
			return &tooLarge{unavailable()}
		}
		return unavailable()
	}
	return nil
}

// retryWait is how long to wait after a message failed for the n-th time.
func retryWait(n uint64) time.Duration {
	waits := []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 120 * time.Second}
	if n >= 1 && n <= uint64(len(waits)) {
		return waits[n-1]
	}
	return 10 * time.Minute
}

// giveUp tells whether a message was tried for a day. Its age alone does not say so: it may have waited a day
// for its first try. The number of tries alone does not either: a service that keeps dying is given it every minute.
func giveUp(tries uint64, age time.Duration) bool {
	var waited time.Duration
	for n := uint64(1); n < tries && waited < giveUpAfter; n++ {
		waited += retryWait(n)
	}
	return waited >= giveUpAfter && age >= giveUpAfter
}

// Consume handles messages until ctx ends. A handler that returns an error is given the message again later;
// after 24 hours of tries the message is dropped and the alert <product>.consumer.stuck is raised.
func (c *Conn) Consume(ctx context.Context, stream, consumer string, subjects []string, h func(ctx context.Context, m Message) error) error {
	product, _, ok := strings.Cut(consumer, "-")
	if !ok {
		return errors.New("queue: a consumer is named <product>-<service>-<purpose>")
	}
	cons, err := c.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: consumer, FilterSubjects: subjects,
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait, MaxDeliver: -1})
	if err != nil {
		return unavailable()
	}
	run, err := cons.Consume(func(m jetstream.Msg) { c.handle(ctx, product, m, h) })
	if err != nil {
		return unavailable()
	}
	<-ctx.Done()
	run.Stop()
	<-run.Closed()
	return ctx.Err()
}

func (c *Conn) handle(ctx context.Context, product string, m jetstream.Msg, h func(ctx context.Context, m Message) error) {
	var msg Message
	if err := json.Unmarshal(m.Data(), &msg); err != nil || msg.V != Form || msg.Tenant != c.tenant {
		// It will never become readable, so it is not tried again.
		logx.Event(ctx, "queue.message_refused", logx.ErrorKind("envelope"))
		_ = m.Term()
		return
	}
	// A handler that works longer than the queue waits is not given the message twice.
	busy, stop := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(ackWait / 3)
		defer t.Stop()
		for {
			select {
			case <-busy.Done():
				return
			case <-t.C:
				_ = m.InProgress()
			}
		}
	}()
	err := guard(ctx, msg, h)
	stop()
	if err == nil {
		_ = m.Ack()
		return
	}
	meta, metaErr := m.Metadata()
	if metaErr != nil {
		_ = m.Nak()
		return
	}
	if giveUp(meta.NumDelivered, c.clock.Now().Sub(meta.Timestamp)) {
		c.dropped.Add(1)
		logx.Event(ctx, "queue.message_dropped", logx.ID(msg.ID), logx.Attempt(int(meta.NumDelivered)))
		if err := c.Publish(ctx, "odin."+product+".alert.raised", Actor{}, map[string]any{
			"key": product + ".consumer.stuck", "severity": "warning", "data": map[string]any{"message": msg.ID}}); err != nil {
			logx.Event(ctx, "queue.alert_not_raised", logx.ErrorKind("queue"))
		}
		_ = m.Term()
		return
	}
	logx.Event(ctx, "queue.message_failed", logx.ID(msg.ID), logx.Attempt(int(meta.NumDelivered)))
	_ = m.NakWithDelay(retryWait(meta.NumDelivered))
}

// guard turns a panic of a handler into a failure, so that one message does not stop the service.
func guard(ctx context.Context, m Message, h func(ctx context.Context, m Message) error) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("queue: the handler panicked")
		}
	}()
	return h(ctx, m)
}

// Dropped is how many messages were given up since the start.
func (c *Conn) Dropped() int64 { return c.dropped.Load() }

// Ping tells whether the queue answers.
func (c *Conn) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := c.js.AccountInfo(ctx); err != nil {
		return unavailable()
	}
	return nil
}

// Close ends the connection.
func (c *Conn) Close() { c.nc.Close() }

// RoundTrip sends one value to a name of its own and reads it back. It touches no stream.
func (c *Conn) RoundTrip(ctx context.Context) error {
	name, want := "odin-selftest."+nats.NewInbox(), ids.New("tst")
	sub, err := c.nc.SubscribeSync(name)
	if err != nil {
		return unavailable()
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := c.nc.Publish(name, []byte(want)); err != nil {
		return unavailable()
	}
	m, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return err
	}
	if string(m.Data) != want {
		return unavailable()
	}
	return nil
}
