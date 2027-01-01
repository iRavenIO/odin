package rq

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
)

func node(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func open(t *testing.T, urls string) *DB {
	t.Helper()
	d, err := Open(urls)
	require.NoError(t, err)
	d.waits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	return d
}

func TestExec_SentAgainAfterNoLeader(t *testing.T) {
	var n atomic.Int32
	d := open(t, node(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != `[["INSERT INTO a VALUES (?, ?)","x",1]]` {
			t.Errorf("body: %s", b)
		}
		if n.Add(1) < 3 {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, `{"results":[{"last_insert_id":1,"rows_affected":1}]}`)
	}))
	res, err := d.Exec(context.Background(), Stmt{"INSERT INTO a VALUES (?, ?)", []any{"x", true}})
	require.NoError(t, err)
	require.EqualValues(t, 1, res[0].RowsAffected)
	require.EqualValues(t, 3, n.Load())
}

func TestExec_GivesUpAfterThreeWaits(t *testing.T) {
	var n atomic.Int32
	d := open(t, node(t, func(w http.ResponseWriter, _ *http.Request) { n.Add(1); w.WriteHeader(503) }))
	_, err := d.Exec(context.Background(), Stmt{SQL: "x"})
	require.True(t, errs.Is(err, "store_unavailable"))
	require.EqualValues(t, 4, n.Load())
}

func TestExec_TriesTheNextNode(t *testing.T) {
	good := node(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"results":[{}]}`) })
	_, err := open(t, "http://127.0.0.1:1,"+good).Exec(context.Background(), Stmt{SQL: "x"})
	require.NoError(t, err)
}

func TestExec_RefusedStatementIsNotRepeated(t *testing.T) {
	var n atomic.Int32
	d := open(t, node(t, func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		_, _ = io.WriteString(w, `{"results":[{"error":"UNIQUE constraint failed: a.id"}]}`)
	}))
	_, err := d.Exec(context.Background(), Stmt{SQL: "x"})
	require.True(t, IsConstraint(err))
	require.EqualValues(t, 1, n.Load())
}

// A node that cannot hand a request on to the leader says so where it reports the error of a statement. Nothing is
// wrong with the statement: the store is away.
func TestExec_AnErrorOfTheClusterIsStoreUnavailable(t *testing.T) {
	for _, text := range []string{
		"dial tcp: lookup rqlite3 on 127.0.0.11:53: no such host",
		"dial tcp: lookup rqlite3 on 127.0.0.11:53: server misbehaving",
		"dial tcp 10.0.0.3:4002: connect: connection refused",
		"read tcp 10.0.0.2:51234->10.0.0.3:4002: i/o timeout",
		"context deadline exceeded",
		"leader not found",
		"not leader",
		"store is not open",
		"node is not ready",
	} {
		for _, place := range []string{`{"results":[{"error":%q}]}`, `{"error":%q}`, `{"results":[{"rows_affected":1},{"error":%q}]}`} {
			var n atomic.Int32
			d := open(t, node(t, func(w http.ResponseWriter, _ *http.Request) {
				n.Add(1)
				_, _ = fmt.Fprintf(w, place, text)
			}))
			_, err := d.Exec(context.Background(), Stmt{SQL: "x"})
			require.True(t, errs.Is(err, "store_unavailable"), "%s: %v", text, err)
			var refused *SQLError
			require.NotErrorAs(t, err, &refused, text)
			require.NotContains(t, err.Error(), "rqlite3", "the text is not told")
			require.EqualValues(t, 4, n.Load(), "%s: tried again as an answer that never came", text)
		}
	}

	// The cluster comes back: the same request then passes.
	var n atomic.Int32
	d := open(t, node(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) < 3 {
			_, _ = io.WriteString(w, `{"results":[{"error":"dial tcp: lookup rqlite3 on 127.0.0.11:53: no such host"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"results":[{"rows_affected":1}]}`)
	}))
	res, err := d.Exec(context.Background(), Stmt{SQL: "x"})
	require.NoError(t, err)
	require.EqualValues(t, 1, res[0].RowsAffected)
}

// An error of the statement itself stays one, also when a name in it holds a word of the cluster.
func TestExec_AnErrorOfTheStatementStays(t *testing.T) {
	for text, constraint := range map[string]bool{
		"UNIQUE constraint failed: a.id":                  true,
		"UNIQUE constraint failed: no_leader.id":          true,
		"NOT NULL constraint failed: dial_tcp.not_ready":  true,
		"CHECK constraint failed: stale read":             true,
		`near "SELEC": syntax error`:                      false,
		"no such table: not_leader":                       false,
		"no such column: i/o timeout":                     false,
		"table leader_not_found already exists":           false,
		"datatype mismatch":                               false,
		"cannot start a transaction within a transaction": false,
		"something that no list names":                    false,
	} {
		var n atomic.Int32
		d := open(t, node(t, func(w http.ResponseWriter, _ *http.Request) {
			n.Add(1)
			_, _ = fmt.Fprintf(w, `{"results":[{"error":%q}]}`, text)
		}))
		_, err := d.Exec(context.Background(), Stmt{SQL: "x"})
		var refused *SQLError
		require.ErrorAs(t, err, &refused, text)
		require.False(t, errs.Is(err, "store_unavailable"), text)
		require.Equal(t, constraint, IsConstraint(err), text)
		require.EqualValues(t, 1, n.Load(), "%s: not sent again", text)
	}
}

func TestRead_LevelIsSent(t *testing.T) {
	var got string
	d := open(t, node(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("level")
		_, _ = io.WriteString(w, `{"results":[{"columns":["n","s","z"],"values":[[9007199254740993,"a",null]]}]}`)
	}))
	for level, want := range map[Level]string{Weak: "weak", None: "none", Strong: "strong"} {
		var i int64
		var s string
		var z *string
		require.NoError(t, d.QueryOne(context.Background(), level, Stmt{SQL: "x"}, &i, &s, &z))
		require.Equal(t, want, got)
		require.EqualValues(t, 9007199254740993, i)
		require.Nil(t, z)
	}
}

func TestQueryOne_NoRowIsNotFound(t *testing.T) {
	d := open(t, node(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"results":[{"columns":["n"]}]}`)
	}))
	var i int
	require.True(t, errs.Is(d.QueryOne(context.Background(), Weak, Stmt{SQL: "x"}, &i), "not_found"))
}

func TestScan_NullIntoAPlainValueIsRefused(t *testing.T) {
	r := &Rows{columns: []string{"a"}, values: [][]any{{nil}}, at: -1}
	require.True(t, r.Next())
	var s string
	require.Error(t, r.Scan(&s))
}

func TestOpen_RefusesABadAddress(t *testing.T) {
	_, err := Open("127.0.0.1:4001")
	require.Error(t, err)
}
