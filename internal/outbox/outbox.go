// Package outbox sends the events that were written into the database with the changes they tell of.
package outbox

import (
	"context"
	"errors"
	"time"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

const (
	batch = 100
	// flushFor is how long Flush may hold up a caller: as long as sending one message may take.
	flushFor = 5 * time.Second
	every    = 10 * time.Second
)

// Sender is the queue. A *queue.Conn is one.
type Sender interface {
	Send(ctx context.Context, m queue.Message) error
}

// Flush sends what the queue has not taken, the oldest first, and stops at the first one that it does not take. Several
// may run at once, in any copy: each sends every event that it saw before a later one, so the queue sees the
// events for the first time in their order. It knows one that is sent twice by its id.
func Flush(ctx context.Context, s *store.Store, q Sender) error {
	ctx, cancel := context.WithTimeout(ctx, flushFor)
	defer cancel()
	for {
		events, err := s.Unsent(ctx, batch)
		if err != nil || len(events) == 0 {
			return err
		}
		for _, e := range events {
			if err := q.Send(ctx, e); errors.Is(err, queue.ErrTooLarge) {
				// It would hold up all later ones for ever.
				logx.Event(ctx, "outbox.event_dropped", logx.ID(e.ID), logx.ErrorKind("queue"))
			} else if err != nil {
				return err
			}
			if err := s.EventSent(ctx, e.ID); err != nil {
				return err
			}
		}
	}
}

// Keep runs Flush now and every ten seconds until ctx ends. It sends what a copy left that stopped, or that found the
// queue away.
func Keep(ctx context.Context, s *store.Store, q Sender) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	failing := false
	for {
		err := Flush(ctx, s, q)
		if err != nil && !failing && ctx.Err() == nil {
			logx.Event(ctx, "outbox.waiting", logx.ErrorKind("queue"))
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
