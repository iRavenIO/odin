// Package rq is the client of rqlite's HTTP interface.
//
// A write may be sent more than once: Exec repeats it when the network fails. Every statement a product sends
// is therefore written so that a repeat changes nothing.
package rq

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/iRavenIO/odin/pkg/errs"
)

// Level says how fresh a read must be.
type Level int

// Weak is for an answer that decides a write. None is for lists and may be a few milliseconds behind.
// Strong is for the migration runner only.
const (
	Weak Level = iota
	None
	Strong
)

func (l Level) String() string {
	switch l {
	case None:
		return "none"
	case Strong:
		return "strong"
	default:
		return "weak"
	}
}

const (
	readTimeout  = 2 * time.Second
	writeTimeout = 5 * time.Second
	maxAnswer    = 64 << 20
)

// Stmt is one statement and its values.
type Stmt struct {
	SQL  string
	Args []any
}

// Result is what one statement of an Exec did.
type Result struct {
	LastInsertID int64 `json:"last_insert_id"`
	RowsAffected int64 `json:"rows_affected"`
}

// SQLError is a statement the database refused. Its text can hold names of tables, so it is not told to a caller.
type SQLError struct{ text string }

func (e *SQLError) Error() string { return "rq: the statement was refused: " + e.text }

// IsConstraint tells whether err is a broken constraint: a key that exists, or a rule of the table.
func IsConstraint(err error) bool {
	var e *SQLError
	return errors.As(err, &e) && strings.Contains(strings.ToLower(e.text), "constraint failed")
}

// DB is a connection to an rqlite cluster.
type DB struct {
	nodes []string
	next  atomic.Uint32
	http  *http.Client
	waits []time.Duration
}

// Open takes the nodes' addresses, separated by commas. It sends nothing.
func Open(urls string) (*DB, error) {
	d := &DB{
		http:  &http.Client{},
		waits: []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 900 * time.Millisecond},
	}
	for _, s := range strings.Split(urls, ",") {
		s = strings.TrimRight(strings.TrimSpace(s), "/")
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, errors.New("rq: an address of a node is not http:// or https://")
		}
		d.nodes = append(d.nodes, s)
	}
	return d, nil
}

// Exec runs the statements as one transaction: all or nothing.
func (d *DB) Exec(ctx context.Context, stmts ...Stmt) ([]Result, error) {
	if len(stmts) == 0 {
		return nil, nil
	}
	body, err := encode(stmts)
	if err != nil {
		return nil, err
	}
	raw, err := d.send(ctx, "/db/execute?transaction", body, writeTimeout)
	if err != nil {
		return nil, err
	}
	out := make([]Result, len(raw))
	for i, r := range raw {
		if err := json.Unmarshal(r, &out[i]); err != nil {
			return nil, unavailable()
		}
	}
	if len(out) != len(stmts) {
		return nil, unavailable()
	}
	return out, nil
}

// Query runs one reading statement.
func (d *DB) Query(ctx context.Context, level Level, s Stmt) (*Rows, error) {
	body, err := encode([]Stmt{s})
	if err != nil {
		return nil, err
	}
	raw, err := d.send(ctx, "/db/query?level="+level.String(), body, readTimeout)
	if err != nil {
		return nil, err
	}
	if len(raw) != 1 {
		return nil, unavailable()
	}
	var r struct {
		Columns []string `json:"columns"`
		Types   []string `json:"types"`
		Values  [][]any  `json:"values"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw[0]))
	dec.UseNumber()
	if err := dec.Decode(&r); err != nil {
		return nil, unavailable()
	}
	return &Rows{columns: r.Columns, types: r.Types, values: r.Values, at: -1}, nil
}

// QueryOne reads one row into dest. No row is the error not_found.
func (d *DB) QueryOne(ctx context.Context, level Level, s Stmt, dest ...any) error {
	rows, err := d.Query(ctx, level, s)
	if err != nil {
		return err
	}
	if !rows.Next() {
		return errs.New("not_found")
	}
	return rows.Scan(dest...)
}

// Ping tells whether the cluster has a leader and answers.
func (d *DB) Ping(ctx context.Context) error {
	_, err := d.Query(ctx, Weak, Stmt{SQL: "SELECT 1"})
	return err
}

func unavailable() error { return errs.New("store_unavailable", map[string]any{"store": "small"}) }

func encode(stmts []Stmt) ([]byte, error) {
	out := make([][]any, len(stmts))
	for i, s := range stmts {
		out[i] = append(out[i], s.SQL)
		for _, a := range s.Args {
			v, err := value(a)
			if err != nil {
				return nil, err
			}
			out[i] = append(out[i], v)
		}
	}
	return json.Marshal(out)
}

func value(a any) (any, error) {
	switch v := a.(type) {
	case nil, string, int, int32, int64, float64:
		return v, nil
	case *string:
		if v == nil {
			return nil, nil
		}
		return *v, nil
	case *int64:
		if v == nil {
			return nil, nil
		}
		return *v, nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case []byte:
		if v == nil {
			return nil, nil
		}
		// rqlite takes a blob as an array of numbers.
		n := make([]int, len(v))
		for i, b := range v {
			n[i] = int(b)
		}
		return n, nil
	default:
		return nil, fmt.Errorf("rq: a value of type %T cannot be stored", a)
	}
}

// errAgain is a failure after which the same request is sent again.
var errAgain = errors.New("rq: try again")

func (d *DB) send(ctx context.Context, path string, body []byte, limit time.Duration) ([]json.RawMessage, error) {
	for attempt := 0; ; attempt++ {
		// Each node is asked once before a wait.
		for range d.nodes {
			node := d.nodes[int(d.next.Load())%len(d.nodes)]
			out, err := d.once(ctx, node+path, body, limit)
			if !errors.Is(err, errAgain) {
				return out, err
			}
			d.next.Add(1)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		if attempt == len(d.waits) {
			return nil, unavailable()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(d.waits[attempt]):
		}
	}
}

func (d *DB) once(ctx context.Context, address string, body []byte, limit time.Duration) ([]json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("rq: the request cannot be made")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := d.http.Do(req)
	if err != nil {
		return nil, errAgain
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return nil, errAgain
	}
	if len(b) > maxAnswer {
		return nil, errors.New("rq: the answer is too large")
	}
	if res.StatusCode >= 500 {
		return nil, errAgain
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rq: the node answered %d", res.StatusCode)
	}
	var a struct {
		Results []json.RawMessage `json:"results"`
		Error   string            `json:"error"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, errAgain
	}
	if a.Error != "" {
		return nil, refusal(a.Error)
	}
	for _, r := range a.Results {
		var e struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(r, &e); err != nil {
			return nil, errAgain
		}
		if e.Error != "" {
			return nil, refusal(e.Error)
		}
	}
	return a.Results, nil
}

// ofTheStatement are words of an error that the database gives for the statement itself. They are looked for first: a
// name of a table in such an error could hold a word of the other list.
var ofTheStatement = []string{"constraint failed", "syntax error", "no such table", "no such column", "already exists"}

// ofTheCluster are words of an error that tells of the cluster and not of the statement: there is no leader, or the
// node could not reach it to hand the request on. A node reports that in the place of a statement's error.
var ofTheCluster = []string{"not leader", "leader not found", "no leader", "leadership lost", "stale read", "not ready",
	"not open", "dial tcp", "no such host", "server misbehaving", "connection refused", "connection reset", "broken pipe",
	"i/o timeout", "deadline exceeded", "unexpected eof"}

// refusal reads the error that a node gave for a statement. One that tells of the cluster is tried again, as an
// answer that never came, and ends as store_unavailable. Every other one is the statement's own.
func refusal(text string) error {
	low := strings.ToLower(text)
	for _, s := range ofTheStatement {
		if strings.Contains(low, s) {
			return &SQLError{text}
		}
	}
	for _, s := range ofTheCluster {
		if strings.Contains(low, s) {
			return errAgain
		}
	}
	return &SQLError{text}
}

// Rows is the answer of a Query, held in memory.
type Rows struct {
	columns, types []string
	values         [][]any
	at             int
}

// Next moves to the next row and tells whether there is one.
func (r *Rows) Next() bool { r.at++; return r.at < len(r.values) }

// Len is the number of rows.
func (r *Rows) Len() int { return len(r.values) }

// Columns are the names of the columns.
func (r *Rows) Columns() []string { return r.columns }

// Scan copies the present row. A column that can be NULL needs a pointer to a pointer.
func (r *Rows) Scan(dest ...any) error {
	if r.at < 0 || r.at >= len(r.values) {
		return errors.New("rq: Scan without a row")
	}
	row := r.values[r.at]
	if len(row) != len(dest) {
		return fmt.Errorf("rq: %d columns for %d places", len(row), len(dest))
	}
	for i := range row {
		if err := scan(row[i], dest[i]); err != nil {
			return fmt.Errorf("rq: column %s: %w", r.columns[i], err)
		}
	}
	return nil
}

var errType = errors.New("the value has another type")

func scan(v, dest any) error {
	switch d := dest.(type) {
	case *any:
		*d = v
		return nil
	case **string:
		if v == nil {
			*d = nil
			return nil
		}
		*d = new(string)
		return scan(v, *d)
	case **int64:
		if v == nil {
			*d = nil
			return nil
		}
		*d = new(int64)
		return scan(v, *d)
	case *string:
		s, ok := v.(string)
		if !ok {
			return errType
		}
		*d = s
		return nil
	case *[]byte:
		if v == nil {
			*d = nil
			return nil
		}
		s, ok := v.(string)
		if !ok {
			return errType
		}
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return errType
		}
		*d = b
		return nil
	}
	n, ok := v.(json.Number)
	if !ok {
		return errType
	}
	switch d := dest.(type) {
	case *float64:
		f, err := n.Float64()
		*d = f
		return err
	case *int64:
		i, err := n.Int64()
		*d = i
		return err
	case *int:
		i, err := n.Int64()
		*d = int(i)
		return err
	case *bool:
		i, err := n.Int64()
		if err != nil || (i != 0 && i != 1) {
			return errType
		}
		*d = i == 1
		return nil
	}
	return fmt.Errorf("cannot scan into %T", dest)
}

// backupTime bounds one copy of the whole database.
const backupTime = 15 * time.Minute

// Backup writes a copy of the whole database, a file of SQLite, to w and returns its length. Another node is asked
// only while nothing was written yet. After an error what w holds is not a copy.
func (d *DB) Backup(ctx context.Context, w io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, backupTime)
	defer cancel()
	for range d.nodes {
		node := d.nodes[int(d.next.Load())%len(d.nodes)]
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, node+"/db/backup", nil)
		if err != nil {
			return 0, errors.New("rq: the request cannot be made")
		}
		res, err := d.http.Do(req)
		if err == nil && res.StatusCode != http.StatusOK {
			_ = res.Body.Close()
			err = fmt.Errorf("rq: the node answered %d", res.StatusCode)
		}
		if err != nil {
			d.next.Add(1)
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			continue
		}
		n, err := io.Copy(w, res.Body)
		_ = res.Body.Close()
		if err != nil {
			return n, errors.New("rq: the copy of the database broke off")
		}
		return n, nil
	}
	return 0, unavailable()
}
