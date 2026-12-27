//go:build integration

package migrate_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func product(t *testing.T, db *rq.DB) (string, fstest.MapFS) {
	t.Helper()
	p := "it" + strings.TrimPrefix(ids.New("tst"), "tst_")
	t.Cleanup(func() {
		for _, s := range []string{"_schema_migration", "_a", "_b"} {
			_, _ = db.Exec(context.Background(), rq.Stmt{SQL: "DROP TABLE IF EXISTS " + p + s})
		}
	})
	return p, fstest.MapFS{
		// No IF NOT EXISTS: a file applied twice would fail.
		"migrations/0001_a.sql": {Data: []byte("CREATE TABLE " + p + "_a (id TEXT) STRICT;\nINSERT INTO " + p + "_a VALUES ('x;y');")},
		"migrations/0002_b.sql": {Data: []byte("CREATE TABLE " + p + "_b (id TEXT) STRICT;")},
	}
}

func TestTwice_Same(t *testing.T) {
	db := testkit.Stack(t).DB()
	p, files := product(t, db)
	behind, err := migrate.Behind(context.Background(), db, p, files)
	require.NoError(t, err)
	require.True(t, behind)
	got, err := migrate.RQLite(context.Background(), db, p, files)
	require.NoError(t, err)
	require.Equal(t, []int{1, 2}, got)
	got, err = migrate.RQLite(context.Background(), db, p, files)
	require.NoError(t, err)
	require.Empty(t, got)
	behind, err = migrate.Behind(context.Background(), db, p, files)
	require.NoError(t, err)
	require.False(t, behind)
}

func TestTwoRunners_OneApplies(t *testing.T) {
	db := testkit.Stack(t).DB()
	p, files := product(t, db)
	var mu sync.Mutex
	var all []int
	var wg sync.WaitGroup
	failed := make([]error, 6)
	for i := range failed {
		wg.Go(func() {
			got, err := migrate.RQLite(context.Background(), db, p, files)
			mu.Lock()
			defer mu.Unlock()
			failed[i] = err
			all = append(all, got...)
		})
	}
	wg.Wait()
	for _, err := range failed {
		require.NoError(t, err)
	}
	require.ElementsMatch(t, []int{1, 2}, all)
	var n int
	require.NoError(t, db.QueryOne(context.Background(), rq.Weak, rq.Stmt{SQL: "SELECT count(*) FROM " + p + "_a"}, &n))
	require.Equal(t, 1, n)
}

func TestMigrationFile_ChangedAfterApplied_Refused(t *testing.T) {
	db := testkit.Stack(t).DB()
	p, files := product(t, db)
	_, err := migrate.RQLite(context.Background(), db, p, files)
	require.NoError(t, err)
	files["migrations/0001_a.sql"] = &fstest.MapFile{Data: []byte("SELECT 1")}
	_, err = migrate.RQLite(context.Background(), db, p, files)
	require.ErrorIs(t, err, migrate.ErrChanged)
}

func TestFailedFile_LeavesNothing(t *testing.T) {
	db := testkit.Stack(t).DB()
	p, files := product(t, db)
	files["migrations/0002_b.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE " + p + "_b (id TEXT) STRICT; INSERT INTO no_such_table VALUES (1);")}
	got, err := migrate.RQLite(context.Background(), db, p, files)
	require.Error(t, err)
	require.Equal(t, []int{1}, got)
	_, err = db.Query(context.Background(), rq.Weak, rq.Stmt{SQL: "SELECT * FROM " + p + "_b"})
	require.Error(t, err)
}

func TestRecordOfNumbers(t *testing.T) {
	db := testkit.Stack(t).DB()
	p, files := product(t, db)
	_, err := migrate.RQLite(context.Background(), db, p, files)
	require.NoError(t, err)
	rows, err := db.Query(context.Background(), rq.Weak, rq.Stmt{SQL: "SELECT number, name, sha256, applied_at FROM " + p + "_schema_migration ORDER BY number"})
	require.NoError(t, err)
	require.Equal(t, 2, rows.Len())
	for n, name := range []string{"a", "b"} {
		require.True(t, rows.Next())
		var number int
		var got, sum string
		var at int64
		require.NoError(t, rows.Scan(&number, &got, &sum, &at))
		require.Equal(t, n+1, number)
		require.Equal(t, name, got)
		require.Len(t, sum, 64)
		require.Positive(t, at)
	}
}
