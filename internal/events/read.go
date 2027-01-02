package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

// Limits bound a reading statement: how long it runs, how many rows it reads and how much memory it takes.
type Limits struct {
	Time         time.Duration
	Rows, Memory uint64
}

// ReadLimits are the bounds of the route.
var ReadLimits = Limits{Time: 20 * time.Second, Rows: 50_000_000, Memory: 1 << 30}

// Filter says which events are asked for. From and To are both set, and both are inside the range.
type Filter struct {
	Type, Actor, ID string
	// Kind, Source and Place are those of what the event is about, and Run is the run that caused it.
	Kind, Source, Place, Run string
	From, To                 time.Time
}

// position is where a page ended: the time and the id of its last event.
type position struct {
	At int64  `json:"a"`
	ID string `json:"i"`
}

// Event is one event of the record.
type Event struct {
	ID    string          `json:"id"`
	At    string          `json:"at"`
	Type  string          `json:"type"`
	Actor *Actor          `json:"actor,omitempty"`
	About *queue.About    `json:"about,omitempty"`
	Cause *queue.Cause    `json:"cause,omitempty"`
	Data  json.RawMessage `json:"data"`
}

// Actor is who caused an event.
type Actor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// args collects the parameters of one statement. No value is ever part of the text.
type args []any

func (a *args) add(value any, form string) string {
	name := fmt.Sprintf("p%d", len(*a)+1)
	*a = append(*a, clickhouse.Named(name, value))
	return "{" + name + ":" + form + "}"
}

func (a *args) text(v string) string { return a.add(v, "String") }

func (a *args) instant(t time.Time) string {
	return "fromUnixTimestamp64Milli(" + a.add(t.UnixMilli(), "Int64") + ", 'UTC')"
}

// statement gives the query of one page, newest first, with one row more than limit so that the caller knows
// whether there is a next page. The tenant is always the first condition. A row whose time to be kept has passed
// at now is left out: the store removes it only when it next merges.
func (s *Service) statement(f Filter, after *position, limit int, now time.Time) (string, args) {
	var a args
	c := []string{"tenant = " + a.text(s.Tenant),
		"at > " + a.instant(now.Add(-time.Duration(s.days())*24*time.Hour)),
		"at >= " + a.instant(f.From), "toDate(at) >= toDate(" + a.instant(f.From) + ")",
		"at <= " + a.instant(f.To), "toDate(at) <= toDate(" + a.instant(f.To) + ")"}
	if f.Type != "" {
		c = append(c, "startsWith(type, "+a.text(f.Type)+")")
	}
	if f.Actor != "" {
		c = append(c, "actor_id = "+a.text(f.Actor))
	}
	if f.ID != "" {
		c = append(c, "has(ids, "+a.text(f.ID)+")")
	}
	for _, one := range []struct{ column, value string }{{"about_kind", f.Kind}, {"about_source", f.Source},
		{"about_place", f.Place}, {"cause_run", f.Run}} {
		if one.value != "" {
			c = append(c, one.column+" = "+a.text(one.value))
		}
	}
	if after != nil {
		at := time.UnixMilli(after.At)
		c = append(c, "(at < "+a.instant(at)+" OR (at = "+a.instant(at)+" AND id < "+a.text(after.ID)+"))")
	}
	return "SELECT id, at, type, actor_kind, actor_id, data, about, cause FROM " + s.Table + " FINAL WHERE " +
		strings.Join(c, " AND ") + " ORDER BY at DESC, id DESC LIMIT " + a.add(uint64(limit+1), "UInt64"), a
}

// read returns a page of events and, when more follow, the position of the last one.
func (s *Service) read(ctx context.Context, f Filter, after *position, limit int) ([]Event, *position, error) {
	conn, err := s.store(ctx)
	if err != nil {
		return nil, nil, unavailable(ctx, err)
	}
	// The server ends the statement at its limit. The wait here is a little longer, for a server that is silent.
	ctx, cancel := context.WithTimeout(ctx, s.Limits.Time+2*time.Second)
	defer cancel()
	query, a := s.statement(f, after, limit, s.Clock.Now())
	rows, err := conn.Query(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": s.Limits.Time.Seconds(),
		"max_rows_to_read":   s.Limits.Rows,
		"max_memory_usage":   s.Limits.Memory,
	})), query, a...)
	if err != nil {
		return nil, nil, unavailable(ctx, err)
	}
	defer func() { _ = rows.Close() }()
	out, positions := []Event{}, []position{}
	for rows.Next() {
		var (
			e                   Event
			at                  time.Time
			kind, actor, stored string
			about, cause        string
		)
		if err := rows.Scan(&e.ID, &at, &e.Type, &kind, &actor, &stored, &about, &cause); err != nil {
			return nil, nil, unavailable(ctx, err)
		}
		e.At, e.Data = at.UTC().Format("2006-01-02T15:04:05.000Z"), json.RawMessage(stored)
		if !json.Valid(e.Data) {
			e.Data = json.RawMessage("{}")
		}
		if kind != "" {
			e.Actor = &Actor{Kind: kind, ID: actor}
		}
		if about != "" {
			// A part that cannot be read is left out, as data that is no JSON.
			if part := new(queue.About); json.Unmarshal([]byte(about), part) == nil {
				e.About = part
			}
		}
		if cause != "" {
			if part := new(queue.Cause); json.Unmarshal([]byte(cause), part) == nil {
				e.Cause = part
			}
		}
		out, positions = append(out, e), append(positions, position{At: at.UnixMilli(), ID: e.ID})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, unavailable(ctx, err)
	}
	if len(out) > limit {
		return out[:limit], &positions[limit-1], nil
	}
	return out, nil, nil
}

// nearDeadline is how close to its deadline a read that failed is taken to have run out of time.
const nearDeadline = 100 * time.Millisecond

// unavailable is what a failed read becomes. What the store says is dropped here: it can hold the values of the
// statement, so it goes neither to the caller nor to a log.
func unavailable(ctx context.Context, err error) error {
	kind, number := logx.Word("refused"), 0
	var said *clickhouse.Exception
	// The connection's deadline is the context's, and can end a read a moment before it. The context says nothing
	// yet then, and the cause is no longer in err.
	deadline, timed := ctx.Deadline()
	switch {
	// The context is asked too: a driver that gave up may only say that the connection ran out of time.
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		kind = "caller_left"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		timed && deadline.Sub(clock.System{}.Now()) < nearDeadline:
		kind = "too_long"
	case errors.As(err, &said):
		number = int(said.Code)
	}
	// The number is the store's own for the kind of refusal.
	logx.Event(ctx, "trace_store.read_failed", logx.ErrorKind(kind), logx.Count(number))
	return errs.New("store_unavailable", map[string]any{"store": "trace"})
}
