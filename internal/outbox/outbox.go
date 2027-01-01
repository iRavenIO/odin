// Package outbox sends the events that were written into the database with the changes they tell of.
package outbox

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

const (
	batch = 100
	// flushFor is how long a caller may be held up: as long as sending one message may take.
	flushFor = 5 * time.Second
	every    = 10 * time.Second
	// few is how many waiting events a request sends beyond its own. After a long outage the rest is left to Keep, so a
	// request is not the one that sends thousands.
	few = 10
)

// Sender is the queue. A *queue.Conn is one.
type Sender interface {
	Send(ctx context.Context, m queue.Message) error
}

// Store is where the events wait. A *store.Store is one.
type Store interface {
	Release(ctx context.Context, events []queue.Message) error
	Unsent(ctx context.Context, most int) ([]queue.Message, error)
	EventSent(ctx context.Context, id string) error
	Waiting(ctx context.Context) (int64, error)
}

// Flush sends what the queue has not taken, the oldest first, and stops at the first one that it does not take. Several
// may run at once, in any copy: each sends every event that it saw before a later one, so the queue sees the
// events for the first time in their order. It knows one that is sent twice by its id.
func Flush(ctx context.Context, s Store, q Sender) error {
	ctx, cancel := context.WithTimeout(ctx, flushFor)
	defer cancel()
	return send(ctx, s, q, 0)
}

// After is for a request that wrote a change. It lets the events of the change go and sends the oldest that wait: as
// many as the change has, and a few more. Both steps together hold up the request for five seconds at most. What is
// left waits for Keep.
func After(ctx context.Context, s Store, q Sender, events []queue.Message) error {
	ctx, cancel := context.WithTimeout(ctx, flushFor)
	defer cancel()
	if err := s.Release(ctx, events); err != nil {
		return err
	}
	return send(ctx, s, q, len(events)+few)
}

// send sends up to most events, or all that wait when most is 0.
func send(ctx context.Context, s Store, q Sender, most int) error {
	for sent := 0; most == 0 || sent < most; {
		ask := batch
		if most > 0 {
			ask = min(batch, most-sent)
		}
		events, err := s.Unsent(ctx, ask)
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
			sent++
		}
	}
	return nil
}

// Keeper is the pass that sends what requests left, and that knows how many events wait.
type Keeper struct{ waiting atomic.Int64 }

// Keep runs Flush now and every ten seconds until ctx ends. It sends what a copy left that stopped, or that found the
// queue away, and after each pass it counts what still waits.
func (k *Keeper) Keep(ctx context.Context, s Store, q Sender) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	failing := false
	for {
		err := Flush(ctx, s, q)
		if err != nil && !failing && ctx.Err() == nil {
			logx.Event(ctx, "outbox.waiting", logx.ErrorKind("queue"))
		}
		failing = err != nil
		k.count(ctx, s)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// count reads how many events wait. A database that does not answer leaves the last number.
func (k *Keeper) count(ctx context.Context, s Store) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushFor)
	defer cancel()
	if n, err := s.Waiting(ctx); err == nil {
		k.waiting.Store(n)
	}
}

// Waiting is how many events waited after the last pass: those the queue did not take and those that are held.
func (k *Keeper) Waiting() float64 { return float64(k.waiting.Load()) }
