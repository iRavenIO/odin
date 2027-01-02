package events

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

// Where the recorder reads: every subject of the stream of events.
const (
	Stream   = "EVENTS"
	Consumer = "odin-events-record"

	// commandType begins the type of a command, whose subject is odin.cmd.<product>.<verb>.
	commandType = "cmd."
	// The longest id and type that are taken. The envelope's own are far shorter.
	longestID, longestType = 64, 200
)

// Inserter writes rows of the record. A Service is one.
type Inserter interface {
	Insert(ctx context.Context, rows [][]any) error
}

// Recorder writes batches of messages to the record.
type Recorder struct {
	Store     Inserter
	malformed atomic.Int64
}

// Malformed is how many messages were dropped because they cannot be read.
func (s *Service) Malformed() int64 { return s.recorder.malformed.Load() }

// Record takes messages from the queue into the record until ctx ends. While ready says no, they stay in the
// queue. consumer and subjects are Consumer and nil, which is every subject, except in a test.
func (s *Service) Record(ctx context.Context, q *queue.Conn, consumer string, subjects []string, ready func() bool) error {
	return q.ConsumeBatch(ctx, Stream, consumer, subjects, queue.BatchOptions{Ready: ready,
		// Every message that is ended without a row passes here: the queue's and the recorder's own.
		Refused: func(context.Context, uint64) { s.recorder.malformed.Add(1) }}, s.recorder.Write)
}

// Write inserts one batch. It returns nil only when the rows are in the store, and only then is the batch
// acknowledged.
func (r *Recorder) Write(ctx context.Context, batch []*queue.Delivery) error {
	rows := make([][]any, 0, len(batch))
	for _, d := range batch {
		// A command can hold a code or a link. It is never recorded.
		if strings.HasPrefix(d.Type, commandType) {
			continue
		}
		row, ok := rowOf(d.Message)
		if !ok {
			d.Refuse()
			continue
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}
	if err := r.Store.Insert(ctx, rows); err != nil {
		logx.Event(ctx, "events.not_written", logx.ErrorKind("store"), logx.Count(len(rows)))
		return err
	}
	return nil
}

// columns names what rowOf fills, in its order. The insert names them, so a column that the table gets later
// takes its default and breaks nothing.
var columns = []string{"id", "at", "type", "product", "actor_kind", "actor_id", "ids", "data", "tenant",
	"about_source", "about_place", "about_kind", "cause_run", "about", "cause"}

// rowOf makes the row of a message, in the order of columns. It refuses what the table cannot hold,
// because one such row would fail the whole insert again and again.
func rowOf(m queue.Message) ([]any, bool) {
	at, err := time.Parse(time.RFC3339Nano, m.At)
	if err != nil || !storable(at) || m.ID == "" || len(m.ID) > longestID || len(m.Type) > longestType {
		return nil, false
	}
	product, _, ok := strings.Cut(m.Type, ".")
	if !ok || product == "" {
		return nil, false
	}
	data := []byte(m.Data)
	if len(data) == 0 || string(data) == "null" {
		data = []byte("{}")
	}
	found, ok := idsIn(data)
	if !ok {
		return nil, false
	}
	var actor queue.Actor
	if m.Actor != nil {
		actor = *m.Actor
	}
	var about queue.About
	var cause queue.Cause
	var aboutText, causeText []byte
	if m.About != nil {
		about = *m.About
		if aboutText, err = json.Marshal(about); err != nil {
			return nil, false
		}
	}
	if m.Cause != nil {
		cause = *m.Cause
		if causeText, err = json.Marshal(cause); err != nil {
			return nil, false
		}
	}
	return []any{m.ID, at.UTC(), m.Type, product, actor.Kind, actor.ID, found, string(data), m.Tenant,
		about.Source, about.Place, about.Kind, cause.Run, string(aboutText), string(causeText)}, true
}

// storable tells whether the store can keep a time, and its TTL reckon with it.
func storable(t time.Time) bool { return t.UTC().Year() >= 1970 && t.UTC().Year() <= 2100 }

// idsIn lists every text value anywhere in data that has the form of an id, each once. Names of fields are not
// values.
func idsIn(data []byte) ([]string, bool) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil, false
	}
	out, seen := []string{}, map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if ids.Prefix(v) != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(v)
	return out, true
}
