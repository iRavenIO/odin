//go:build integration

package migrate_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// Two installations on one trace store. The database of each is there already, and its user has rights on that
// one only and may not make another (trap 5).
func TestTwoInstallations_OneTraceStore(t *testing.T) {
	ctx, e := context.Background(), testkit.Stack(t)
	admin := e.ClickHouse("")
	files := fstest.MapFS{"migrations/clickhouse/0001_a.sql": {Data: []byte(
		"CREATE TABLE IF NOT EXISTS {huginn}.usage (v String) ENGINE = MergeTree ORDER BY v;\n-- +next\n" +
			"INSERT INTO {huginn}.usage VALUES ('one')")}}
	start := func() (instance.Name, *chosen) {
		id := ids.New("tst")
		name, err := instance.Parse("t" + id[len(id)-14:])
		require.NoError(t, err)
		user, database := name.String(), name.Database("huginn")
		t.Cleanup(func() {
			require.NoError(t, admin.Exec(ctx, "DROP USER IF EXISTS "+user))
			require.NoError(t, admin.Exec(ctx, "DROP DATABASE IF EXISTS "+database))
		})
		password := ids.New("tst")
		require.NoError(t, admin.Exec(ctx, "CREATE DATABASE "+database))
		require.NoError(t, admin.Exec(ctx, "CREATE USER "+user+" IDENTIFIED WITH sha256_password BY '"+password+"'"))
		require.NoError(t, admin.Exec(ctx, "GRANT CREATE TABLE, INSERT, SELECT ON "+database+".* TO "+user))
		return name, &chosen{e.Var("DEV_TRACE_STORE_NATIVE"), user, password}
	}
	north, asNorth := start()
	south, asSouth := start()
	for name, as := range map[instance.Name]*chosen{north: asNorth, south: asSouth} {
		store := migrate.NewTraceStore(name, "huginn", files, as, e.Cache())
		require.True(t, store.Behind(ctx))
		applied, err := store.Apply(ctx)
		require.NoError(t, err)
		require.Equal(t, []int{1}, applied)
		require.False(t, store.Behind(ctx))
		rows, err := admin.Strings(ctx, "SELECT v, '' FROM "+name.Database("huginn")+".usage")
		require.NoError(t, err)
		require.Equal(t, [][2]string{{"one", ""}}, rows)
	}
	_, err := migrate.NewTraceStore(north, "huginn", files, asSouth, e.Cache()).Apply(ctx)
	require.Error(t, err, "the user of one wrote into the other's database")
}

func TestClickHouse_TheDatabaseOfVor(t *testing.T) {
	ctx, e := context.Background(), testkit.Stack(t)
	admin := e.ClickHouse("")
	id := ids.New("tst")
	name, err := instance.Parse("t" + id[len(id)-14:])
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name.Database("vor"))) })
	files := fstest.MapFS{"migrations/clickhouse/0001_a.sql": {Data: []byte(
		"CREATE TABLE IF NOT EXISTS {vor}.records (v String) ENGINE = MergeTree ORDER BY v;\n-- +next\n" +
			"INSERT INTO {vor}.records VALUES ('one')")}}
	applied, err := migrate.ClickHouse(ctx, admin, name, "vor", files)
	require.NoError(t, err)
	require.Equal(t, []int{1}, applied)
	rows, err := admin.Strings(ctx, "SELECT v, '' FROM "+name.Database("vor")+".records")
	require.NoError(t, err)
	require.Equal(t, [][2]string{{"one", ""}}, rows)
}
