package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Event makes the message that tells of a change. It is given to the write of the change, which keeps it for
// internal/outbox.
func (s *Store) Event(subject string, actor queue.Actor, data any) (queue.Message, error) {
	return queue.Envelope(s.Tenant, subject, actor, data, s.Clock.Now())
}

// with adds the events of a change to its write. They follow the statement that decides whether there is a change,
// and are kept only if it changed a row: each statement looks at the one before it. A write that rq sends twice keeps
// them once.
func (s *Store) with(write rq.Stmt, events []queue.Message) ([]rq.Stmt, error) {
	return s.held(write, events, 0)
}

// EventHeld is how long the events of a setting wait for Release. A copy that stops in between holds them no longer.
const EventHeld = 30 * time.Second

// held is with for a change that is in effect only later: its events wait for Release, and later ones behind them.
func (s *Store) held(write rq.Stmt, events []queue.Message, wait time.Duration) ([]rq.Stmt, error) {
	now, until := s.Clock.Now(), int64(0)
	if wait > 0 {
		until = now.Add(wait).UnixMilli()
	}
	out, drop := []rq.Stmt{write}, false
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		out = append(out, rq.Stmt{SQL: "INSERT INTO odin_event_out (id, tenant_id, message, held_until, created_at) " +
			"SELECT ?, ?, ?, ?, ? WHERE changes() > 0 ON CONFLICT(id) DO NOTHING",
			Args: []any{e.ID, s.Tenant, string(b), until, now.UnixMilli()}})
		change, is, err := s.kept(e, string(b), now)
		if err != nil {
			return nil, err
		}
		if is {
			out, drop = append(out, change), true
		}
	}
	if drop {
		out = append(out, s.dropChanges(now))
	}
	return out, nil
}

// Release lets events go whose change is in effect.
func (s *Store) Release(ctx context.Context, events []queue.Message) error {
	if len(events) == 0 {
		return nil
	}
	marks, args := make([]string, len(events)), []any{s.Tenant}
	for i, e := range events {
		marks[i], args = "?", append(args, e.ID)
	}
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "UPDATE odin_event_out SET held_until = 0 WHERE tenant_id = ? AND id IN (" +
		strings.Join(marks, ", ") + ")", Args: args})
	return err
}

// Waiting is how many events are in the table: those that may be sent and those that are held.
func (s *Store) Waiting(ctx context.Context) (int64, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT COUNT(*) FROM odin_event_out WHERE tenant_id = ?", Args: []any{s.Tenant}})
	if err != nil {
		return 0, err
	}
	var n int64
	if rows.Next() {
		err = rows.Scan(&n)
	}
	return n, err
}

// Unsent are the first events that the queue has not taken, in the order of the changes, up to one that is held.
func (s *Store) Unsent(ctx context.Context, most int) ([]queue.Message, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT message FROM odin_event_out AS e WHERE tenant_id = ? AND NOT EXISTS " +
		"(SELECT 1 FROM odin_event_out WHERE tenant_id = e.tenant_id AND seq <= e.seq AND held_until > ?) ORDER BY seq LIMIT ?",
		Args: []any{s.Tenant, s.Clock.Now().UnixMilli(), int64(most)}})
	if err != nil {
		return nil, err
	}
	var out []queue.Message
	for rows.Next() {
		var (
			text string
			m    queue.Message
		)
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(text), &m) != nil {
			return nil, errors.New("store: an event cannot be read")
		}
		out = append(out, m)
	}
	return out, nil
}

// EventSent removes an event that the queue has.
func (s *Store) EventSent(ctx context.Context, id string) error {
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "DELETE FROM odin_event_out WHERE id = ? AND tenant_id = ?", Args: []any{id, s.Tenant}})
	return err
}
