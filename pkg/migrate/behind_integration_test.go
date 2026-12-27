//go:build integration

package migrate_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// chosen are the settings of a trace store, as an owner saved them.
type chosen struct{ endpoint, user, password string }

func (c *chosen) Ready() bool { return true }
func (c *chosen) Text(name string) string {
	if strings.HasSuffix(name, ".user") {
		return c.user
	}
	return c.endpoint
}
func (c *chosen) Bool(string) bool        { return false }
func (c *chosen) OnChange(string, func()) {}
func (c *chosen) Secret(context.Context, string) ([]byte, error) {
	return []byte(c.password), nil
}

func TestTraceStore_Behind(t *testing.T) {
	ctx := context.Background()
	e := testkit.Stack(t)
	admin := e.ClickHouse("")
	name := "tst" + strings.ToLower(strings.TrimPrefix(ids.New("tst"), "tst_"))
	t.Cleanup(func() { require.NoError(t, admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name)) })
	c := &chosen{e.Var("DEV_TRACE_STORE_NATIVE"), e.Var("DEV_TRACE_STORE_USER"), e.Var("DEV_TRACE_STORE_PASSWORD")}
	files := fstest.MapFS{"migrations/clickhouse/0001_a.sql": {Data: []byte("CREATE TABLE IF NOT EXISTS " + name + ".a (v String) ENGINE = MergeTree ORDER BY v")}}
	older := migrate.NewTraceStore(e.Name(), name, files, c, e.Cache())

	require.True(t, older.Behind(ctx), "a store with no database of the product")
	require.NoError(t, admin.Exec(ctx, "CREATE DATABASE "+name))
	require.True(t, older.Behind(ctx), "a database with no record")
	_, err := older.Apply(ctx)
	require.NoError(t, err)
	require.False(t, older.Behind(ctx))

	// A newer program, over the tables of the older one.
	files2 := fstest.MapFS{"migrations/clickhouse/0001_a.sql": files["migrations/clickhouse/0001_a.sql"],
		"migrations/clickhouse/0002_b.sql": {Data: []byte("CREATE TABLE IF NOT EXISTS " + name + ".b (v String) ENGINE = MergeTree ORDER BY v")}}
	newer := migrate.NewTraceStore(e.Name(), name, files2, c, e.Cache())
	require.True(t, newer.Behind(ctx))

	// None of these says anything about the files, so none takes a service out of use.
	for what, other := range map[string]chosen{
		"does not answer": {"127.0.0.1:1", c.user, c.password},
		"wrong password":  {c.endpoint, c.user, "not-the-password"},
		"not set":         {"", c.user, c.password},
	} {
		require.False(t, migrate.NewTraceStore(e.Name(), name, files2, &other, e.Cache()).Behind(ctx), what)
	}
}
