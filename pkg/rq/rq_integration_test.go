//go:build integration

package rq_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func table(t *testing.T, db *rq.DB) string {
	t.Helper()
	name := "it_" + strings.TrimPrefix(ids.New("tst"), "tst_")
	_, err := db.Exec(context.Background(), rq.Stmt{SQL: "CREATE TABLE " + name + " (id TEXT PRIMARY KEY, b BLOB, n INTEGER) STRICT"})
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), rq.Stmt{SQL: "DROP TABLE " + name}) })
	return name
}

func TestExec_RepeatSafe(t *testing.T) {
	db := testkit.Stack(t).DB()
	name := table(t, db)
	s := rq.Stmt{SQL: "INSERT INTO " + name + " (id, b, n) VALUES (?, ?, ?) ON CONFLICT(id) DO NOTHING", Args: []any{"a", []byte{0, 255, 7}, int64(1) << 60}}
	for want := int64(1); want >= 0; want-- {
		res, err := db.Exec(context.Background(), s)
		require.NoError(t, err)
		require.Equal(t, want, res[0].RowsAffected)
	}
	var b []byte
	var n int64
	require.NoError(t, db.QueryOne(context.Background(), rq.Weak, rq.Stmt{SQL: "SELECT b, n FROM " + name}, &b, &n))
	require.Equal(t, []byte{0, 255, 7}, b)
	require.Equal(t, int64(1)<<60, n)
}

func TestExec_AllOrNothing(t *testing.T) {
	db := testkit.Stack(t).DB()
	name := table(t, db)
	insert := rq.Stmt{SQL: "INSERT INTO " + name + " (id) VALUES ('a')"}
	_, err := db.Exec(context.Background(), insert, insert)
	require.True(t, rq.IsConstraint(err), "%v", err)
	var n int
	require.NoError(t, db.QueryOne(context.Background(), rq.Weak, rq.Stmt{SQL: "SELECT count(*) FROM " + name}, &n))
	require.Zero(t, n)
}

func TestRead_Levels(t *testing.T) {
	db := testkit.Stack(t).DB()
	for _, l := range []rq.Level{rq.Weak, rq.None, rq.Strong} {
		var n int
		require.NoError(t, db.QueryOne(context.Background(), l, rq.Stmt{SQL: "SELECT 1"}, &n))
		require.Equal(t, 1, n)
	}
}
