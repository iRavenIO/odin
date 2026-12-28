package once_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/once"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// place is a service with one route that makes a thing, on SQLite behind the two requests of rqlite.
type place struct {
	t      *testing.T
	raw    *sql.DB
	db     *rq.DB
	cache  *testkit.FakeCache
	clock  *testkit.FakeClock
	keeper *once.Keeper
	who    httpx.CallerInfo
	// down makes the database silent, and twice has it do each transaction two times and answer for the second.
	down, twice bool
	// late has the database hold back the next thing, which arrive then writes.
	late bool
	held [][]any
	// before and after run in the handler around its write, once each.
	before, after func()
	// found runs in a handler that has Found, once.
	found func()
	// id is of the next thing, when it is not empty.
	id   string
	runs int
	h    http.Handler
}

func newPlace(t *testing.T, opts ...httpx.Option) *place {
	t.Helper()
	raw, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "d.sqlite"))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	tables, err := once.Tables("demo_")
	require.NoError(t, err)
	_, err = raw.Exec(tables + "CREATE TABLE demo_thing (id TEXT PRIMARY KEY) STRICT;")
	require.NoError(t, err)
	p := &place{t: t, raw: raw, clock: testkit.Clock(time.Unix(1_800_000_000, 0)), who: httpx.CallerInfo{Kind: "user", Subject: "usr_1"}}
	srv := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(srv.Close)
	p.db, err = rq.Open(srv.URL)
	require.NoError(t, err)
	p.cache = testkit.Cache(p.clock)
	p.keeper, err = once.Open(p.db, "demo_", p.clock)
	require.NoError(t, err)
	l := httpx.Limits{Product: "demo", Cache: p.cache, Clock: p.clock, Keys: p.keeper,
		Caller: func(context.Context) httpx.CallerInfo { return p.who }}
	p.h = l.IdempotencyOf(httpx.Options(opts...))(httpx.Handle(p.make))
	return p
}

func take(f *func()) {
	if g := *f; g != nil {
		*f = nil
		g()
	}
}

func (p *place) make(w http.ResponseWriter, r *http.Request) error {
	p.runs++
	ctx := context.WithoutCancel(r.Context())
	id, found := once.Found(ctx)
	if !found {
		take(&p.before)
		if id = p.id; id == "" {
			id = ids.New("thg")
		}
		_, err := p.db.Exec(ctx, append([]rq.Stmt{{SQL: "INSERT INTO demo_thing (id) VALUES (?) ON CONFLICT(id) DO NOTHING", Args: []any{id}}},
			once.Made(ctx, id)...)...)
		if once.TakenOver(err) {
			return httpx.InProgress()
		}
		if err != nil {
			return err
		}
		take(&p.after)
	} else {
		take(&p.found)
		if !slices.Contains(p.things(), id) {
			return errs.New("not_found")
		}
	}
	return httpx.JSON(w, http.StatusCreated, map[string]string{"id": id, "secret": "s3cret"})
}

func (p *place) serve(w http.ResponseWriter, r *http.Request) {
	var stmts [][]any
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if p.down || dec.Decode(&stmts) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	write := !strings.Contains(r.URL.Path, "query")
	if p.late && strings.HasPrefix(stmts[0][0].(string), "INSERT INTO demo_thing") {
		p.held = stmts
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var results []any
	if write && p.twice {
		p.do(stmts, write)
	}
	results = p.do(stmts, write)
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
}

func (p *place) do(stmts [][]any, write bool) (out []any) {
	tx, err := p.raw.Begin()
	if err != nil {
		return []any{map[string]any{"error": err.Error()}}
	}
	defer func() { _ = tx.Rollback() }()
	for _, s := range stmts {
		args := s[1:]
		for i, a := range args {
			if n, ok := a.(json.Number); ok {
				args[i], _ = n.Int64()
			}
		}
		if write {
			res, err := tx.Exec(s[0].(string), args...)
			if err != nil {
				return append(out, map[string]any{"error": err.Error()})
			}
			n, _ := res.RowsAffected()
			out = append(out, map[string]any{"rows_affected": n})
			continue
		}
		rows, err := tx.Query(s[0].(string), args...)
		if err != nil {
			return append(out, map[string]any{"error": err.Error()})
		}
		columns, _ := rows.Columns()
		values := [][]any{}
		for rows.Next() {
			row, at := make([]any, len(columns)), make([]any, len(columns))
			for i := range row {
				at[i] = &row[i]
			}
			if err := rows.Scan(at...); err != nil {
				return append(out, map[string]any{"error": err.Error()})
			}
			values = append(values, row)
		}
		_ = rows.Close()
		out = append(out, map[string]any{"columns": columns, "types": make([]string, len(columns)), "values": values})
	}
	_ = tx.Commit()
	return out
}

func (p *place) call(body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/things", strings.NewReader(body))
	r.Header.Set("Idempotency-Key", "the-key-of-the-caller")
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w
}

// refused is the reason of an answer that is a conflict.
func (p *place) refused(w *httptest.ResponseRecorder) (reason, id string) {
	p.t.Helper()
	var a struct {
		Error struct {
			Code    string            `json:"code"`
			Details map[string]string `json:"details"`
		} `json:"error"`
	}
	require.Equal(p.t, 409, w.Code, w.Body.String())
	require.NoError(p.t, json.Unmarshal(w.Body.Bytes(), &a))
	require.Equal(p.t, "idempotency_conflict", a.Error.Code)
	return a.Error.Details["reason"], a.Error.Details["id"]
}

func (p *place) things() (ids []string) {
	p.t.Helper()
	rows, err := p.raw.Query("SELECT id FROM demo_thing")
	require.NoError(p.t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		require.NoError(p.t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(p.t, rows.Err())
	return ids
}

func (p *place) rows() int {
	p.t.Helper()
	var n int
	require.NoError(p.t, p.raw.QueryRow("SELECT COUNT(*) FROM demo_request_key WHERE place NOT LIKE 'gone:%'").Scan(&n))
	return n
}

// lose empties the cache.
func (p *place) lose() {
	p.t.Helper()
	keys, err := p.cache.Keys(p.t.Context(), "")
	require.NoError(p.t, err)
	for _, k := range keys {
		require.NoError(p.t, p.cache.Del(p.t.Context(), k))
	}
}

// arrive has the database do what it held back.
func (p *place) arrive() { p.do(p.held, true) }

// stop has the service vanish: nothing that it still does reaches a store.
func (p *place) stop() { p.down = true; p.cache.SetDown(true) }

func (p *place) start() { p.down = false; p.cache.SetDown(false) }

func TestKeeper_ALostCache(t *testing.T) {
	p := newPlace(t)
	one := p.call("a")
	require.Equal(t, 201, one.Code, one.Body.String())
	p.lose()
	two := p.call("a")
	require.Equal(t, 201, two.Code)
	require.Equal(t, one.Body.String(), two.Body.String())
	require.Equal(t, one.Header().Get("Content-Type"), two.Header().Get("Content-Type"))
	require.Equal(t, 1, p.runs)
	require.Len(t, p.things(), 1)

	p.lose()
	reason, _ := p.refused(p.call("another body"))
	require.Empty(t, reason)
	p.who.Subject = "usr_2"
	require.Equal(t, 201, p.call("a").Code)
	require.Len(t, p.things(), 2, "another caller has keys of its own")

	p.who.Subject = "usr_1"
	p.clock.Add(24 * time.Hour)
	require.Equal(t, 201, p.call("another body").Code, "the key is over, though nobody removed it")
	require.Len(t, p.things(), 3)
}

func TestKeeper_AStopBeforeTheWrite(t *testing.T) {
	p := newPlace(t)
	p.before = p.stop
	require.Equal(t, 503, p.call("a").Code)
	p.start()
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	p.lose()
	reason, _ = p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	p.clock.Add(time.Minute)
	require.Equal(t, 201, p.call("a").Code)
	require.Len(t, p.things(), 1)
}

func TestKeeper_AStopAfterTheWrite(t *testing.T) {
	p := newPlace(t)
	p.after = p.stop
	p.call("a")
	p.start()
	p.clock.Add(time.Minute)
	reason, _ := p.refused(p.call("another body"))
	require.Empty(t, reason, "the key belongs to what was made")
	again := p.call("a")
	require.Equal(t, 201, again.Code)
	made := p.things()
	require.Len(t, made, 1)
	require.Contains(t, again.Body.String(), made[0])
	p.lose()
	require.Equal(t, again.Body.String(), p.call("a").Body.String())
	require.Equal(t, 2, p.runs)
}

func TestKeeper_AFailureAfterTheWrite(t *testing.T) {
	p := newPlace(t)
	p.after = func() { panic("boom") }
	func() {
		defer func() { require.NotNil(t, recover()) }()
		p.call("a")
	}()
	again := p.call("a")
	require.Equal(t, 201, again.Code, "at once: the run is over")
	require.Contains(t, again.Body.String(), p.things()[0])
	require.Len(t, p.things(), 1)
}

func TestKeeper_TwoRunsWriteOnce(t *testing.T) {
	p := newPlace(t)
	var second *httptest.ResponseRecorder
	p.before = func() {
		p.clock.Add(time.Minute) // the first run stands still for longer than its claim
		second = p.call("a")
	}
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	require.Equal(t, 201, second.Code)
	require.Len(t, p.things(), 1)
	p.lose()
	require.Equal(t, second.Body.String(), p.call("a").Body.String(), "the first run took nothing from the second")
}

// The second run breaks off before its write, so the key is free again when the first one writes.
func TestKeeper_ASlowRunAfterOneThatBrokeOff(t *testing.T) {
	p := newPlace(t)
	p.before = func() {
		p.clock.Add(time.Minute)
		p.before = func() { panic("boom") }
		func() {
			defer func() { require.NotNil(t, recover()) }()
			p.call("a")
		}()
	}
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	require.Empty(t, p.things())
	require.Equal(t, 201, p.call("a").Code, "at once: nobody is at work")
	require.Len(t, p.things(), 1)
}

// A transaction that its run has given up arrives after all: before the next run, and after it.
func TestKeeper_ATransactionThatArrivesLate(t *testing.T) {
	for _, before := range []bool{true, false} {
		p := newPlace(t)
		p.late = true
		require.Equal(t, 503, p.call("a").Code)
		p.late = false
		if before {
			p.arrive()
			require.Len(t, p.things(), 1)
		}
		one := p.call("a")
		require.Equal(t, 201, one.Code, one.Body.String())
		if !before {
			p.arrive()
		}
		made := p.things()
		require.Len(t, made, 1)
		require.Contains(t, one.Body.String(), made[0])
	}
}

func TestKeeper_AKeyThatWasForgottenMeanwhile(t *testing.T) {
	p := newPlace(t)
	p.before = func() { require.NoError(t, p.keeper.Forget(t.Context(), "usr_1")) }
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	require.Empty(t, p.things())
	require.Equal(t, 201, p.call("a").Code)
}

// The second run finished and the cache lost its answer: the refusal of the first must not take its place.
func TestKeeper_ALostRunLeavesTheCacheAlone(t *testing.T) {
	p := newPlace(t)
	var second *httptest.ResponseRecorder
	p.before = func() {
		p.clock.Add(time.Minute)
		second = p.call("a")
		p.lose()
	}
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	again := p.call("a")
	require.Equal(t, 201, again.Code, again.Body.String())
	require.Equal(t, second.Body.String(), again.Body.String())
	require.Equal(t, 2, p.runs)
}

func TestKeeper_ARenewedClaimIsKept(t *testing.T) {
	p := newPlace(t)
	key := httpx.RequestKey{Place: "place", Request: "request"}
	take := func() (httpx.Claim, error) {
		c, _, err := p.keeper.Take(t.Context(), key, time.Minute, 24*time.Hour)
		return c, err
	}
	held, err := take()
	require.NoError(t, err)
	for range 5 {
		p.clock.Add(45 * time.Second)
		require.NoError(t, held.Renew(t.Context(), time.Minute))
		_, err = take()
		require.True(t, errs.Is(err, "idempotency_conflict"))
	}
	p.clock.Add(time.Minute)
	next, err := take()
	require.NoError(t, err)
	// The first one can do nothing to the second any more.
	require.NoError(t, held.Renew(t.Context(), time.Hour))
	require.NoError(t, held.Free(t.Context()))
	was, err := held.Keep(t.Context(), httpx.Answer{Status: 200}, time.Hour)
	require.NoError(t, err)
	require.False(t, was)
	_, err = take()
	require.True(t, errs.Is(err, "idempotency_conflict"))
	was, err = next.Keep(t.Context(), httpx.Answer{Status: 201}, time.Hour)
	require.NoError(t, err)
	require.True(t, was)
	_, kept, err := p.keeper.Take(t.Context(), key, time.Minute, 24*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 201, kept.Status)
}

func TestKeeper_ATransactionThatIsSentTwice(t *testing.T) {
	p := newPlace(t)
	p.twice = true
	one := p.call("a")
	require.Equal(t, 201, one.Code, one.Body.String())
	p.lose()
	require.Equal(t, one.Body.String(), p.call("a").Body.String())
	require.Len(t, p.things(), 1)
}

func TestKeeper_KeysOfTheReleaseBefore(t *testing.T) {
	p := newPlace(t)
	old := httpx.Limits{Product: "demo", Cache: p.cache, Clock: p.clock, Caller: func(context.Context) httpx.CallerInfo { return p.who }}
	now := p.h
	p.h = old.Idempotency(0)(httpx.Handle(p.make))
	one := p.call("a")
	p.h = now
	require.Equal(t, one.Body.String(), p.call("a").Body.String())
	require.Equal(t, 1, p.runs)
}

func TestKeeper_NothingSecretIsInTheTable(t *testing.T) {
	p := newPlace(t, httpx.ShownOnce())
	require.Contains(t, p.call("a").Body.String(), "s3cret")
	for range 2 {
		reason, id := p.refused(p.call("a"))
		require.Equal(t, "answer_shown_once", reason)
		require.Equal(t, p.things()[0], id)
		p.lose()
	}
	var all []string
	rows, err := p.raw.Query("SELECT place || user || request || run || made || COALESCE(answer, '') FROM demo_request_key")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		all = append(all, s)
	}
	require.NoError(t, rows.Err())
	require.Len(t, all, 1)
	for _, not := range []string{"s3cret", "the-key-of-the-caller", "usr_1"} {
		require.NotContains(t, all[0], not)
	}
}

func TestKeeper_ForgetAndSweep(t *testing.T) {
	p := newPlace(t)
	p.call("a")
	p.who = httpx.CallerInfo{Kind: "key", Key: "key_1", Subject: "key_1+usr_1"}
	p.call("a")
	p.who = httpx.CallerInfo{Kind: "key", Key: "key_1", Subject: "key_1"}
	p.call("a")
	require.Equal(t, 3, p.rows())
	require.Error(t, p.keeper.Forget(t.Context(), ""))
	require.NoError(t, p.keeper.Forget(t.Context(), "usr_1"))
	require.Equal(t, 1, p.rows())
	require.NoError(t, p.keeper.Sweep(t.Context()))
	require.Equal(t, 1, p.rows())
	p.clock.Add(24 * time.Hour)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	p.keeper.Run(ctx)
	require.NoError(t, p.keeper.Sweep(t.Context()))
	require.Zero(t, p.rows())
}

func TestMade_WithoutAKey(t *testing.T) {
	require.Empty(t, once.Made(t.Context(), "thg_1"))
	_, found := once.Found(t.Context())
	require.False(t, found)
	require.False(t, once.TakenOver(errs.New("store_unavailable")))
	for _, bad := range []string{"", "a", "A_", "a; DROP TABLE x_"} {
		_, err := once.Tables(bad)
		require.Error(t, err, fmt.Sprintf("%q", bad))
		_, err = once.Open(nil, bad, nil)
		require.Error(t, err)
	}
}
