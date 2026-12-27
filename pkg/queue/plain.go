package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
)

// Plain subjects are kept by no stream: a message reaches who listens at that moment, and nobody else.
const plainPrefix = "odin.live."

var errPlain = errors.New("queue: a plain subject begins with odin.live")

// PublishPlain sends a message that no stream keeps.
func (c *Conn) PublishPlain(ctx context.Context, subject string, data any) error {
	if !strings.HasPrefix(subject, plainPrefix) {
		return errPlain
	}
	m, err := envelope(c.tenant, subject, Actor{}, data, c.clock.Now())
	if err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := c.nc.Publish(subject, b); err != nil {
		return unavailable()
	}
	return nil
}

// SubscribePlain gives h every message of this installation that is published on the plain subject from now on,
// one at a time, until the returned function is called.
func (c *Conn) SubscribePlain(subject string, h func(m Message)) (func(), error) {
	if !strings.HasPrefix(subject, plainPrefix) {
		return nil, errPlain
	}
	sub, err := c.nc.Subscribe(subject, func(raw *nats.Msg) {
		var m Message
		if err := json.Unmarshal(raw.Data, &m); err != nil || m.V != Form || m.Tenant != c.tenant {
			return
		}
		h(m)
	})
	if err != nil {
		return nil, unavailable()
	}
	// The server knows of the subscription when this returns.
	if err := c.nc.Flush(); err != nil {
		_ = sub.Unsubscribe()
		return nil, unavailable()
	}
	return func() { _ = sub.Unsubscribe() }, nil
}
