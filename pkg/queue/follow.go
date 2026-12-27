package queue

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/iRavenIO/odin/pkg/logx"
)

const timeoutFlush = 2 * time.Second

// Follow gives h every message sent on the subject from now until ctx ends. Each caller gets each message, unlike
// Consume, where the copies of a service share them. Nothing is kept for a caller that is away: a message sent
// while the connection is down is not given later. h runs on the connection's goroutine and does not block.
func (c *Conn) Follow(ctx context.Context, subject string, h func(Message)) error {
	sub, err := c.nc.Subscribe(subject, func(m *nats.Msg) {
		var msg Message
		if err := json.Unmarshal(m.Data, &msg); err != nil || msg.V != Form || msg.Tenant != c.tenant {
			logx.Event(ctx, "queue.message_refused", logx.ErrorKind("envelope"))
			return
		}
		if err := guard(ctx, msg, func(_ context.Context, m Message) error { h(m); return nil }); err != nil {
			logx.Event(ctx, "queue.message_failed", logx.ID(msg.ID), logx.ErrorKind("panic"))
		}
	})
	if err != nil {
		return unavailable()
	}
	// The server knows of the subscription when this returns. Without a connection it is told at the next one.
	_ = c.nc.FlushTimeout(timeoutFlush)
	context.AfterFunc(ctx, func() { _ = sub.Unsubscribe() })
	return nil
}
