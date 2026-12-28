package migrate

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/instance"
)

func files(dir string, texts ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for i, s := range texts {
		m[dir+"/000"+string(rune('1'+i))+"_step.sql"] = &fstest.MapFile{Data: []byte(s)}
	}
	return m
}

func TestSplit_QuotesCommentsTriggers(t *testing.T) {
	got, err := split(`-- a; comment
CREATE TABLE a (v TEXT DEFAULT 'x;''y'); /* b; */
CREATE TRIGGER t AFTER INSERT ON a BEGIN
  UPDATE a SET v = CASE WHEN 1 THEN 'p' ELSE 'q' END;
  DELETE FROM a;
END;
INSERT INTO a VALUES ("k;")`)
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.Equal(t, `CREATE TABLE a (v TEXT DEFAULT 'x;''y')`, got[0])
	require.True(t, strings.HasSuffix(got[1], "END"))
	for _, bad := range []string{"SELECT 'a", "/* a", "CREATE TRIGGER t AFTER INSERT ON a BEGIN SELECT 1;"} {
		_, err := split(bad)
		require.Error(t, err, bad)
	}
}

func TestFiles_NoGapAndGoodNames(t *testing.T) {
	for _, bad := range []string{"migrations/0002_a.sql", "migrations/1_a.sql", "migrations/0001-a.sql"} {
		_, err := read(fstest.MapFS{bad: &fstest.MapFile{}}, "migrations")
		require.Error(t, err, bad)
	}
}

func TestChangedFile_Refused(t *testing.T) {
	old, err := read(files("migrations", "SELECT 1"), "migrations")
	require.NoError(t, err)
	now, err := read(files("migrations", "SELECT 2"), "migrations")
	require.NoError(t, err)
	_, err = pending(now, map[int]string{1: old[0].sum})
	require.ErrorIs(t, err, ErrChanged)
}

func called(t *testing.T, name string) instance.Name {
	t.Helper()
	n, err := instance.Parse(name)
	require.NoError(t, err)
	return n
}

// A file that was applied with the bare name may be written with the place for the name: on a development stack it
// is the same file.
func TestNamed_TheSameFileForDev(t *testing.T) {
	old, err := read(files("migrations/clickhouse", "CREATE TABLE odin.event"), "migrations/clickhouse")
	require.NoError(t, err)
	now, err := read(files("migrations/clickhouse", "CREATE TABLE {odin}.event"), "migrations/clickhouse")
	require.NoError(t, err)
	todo, err := pending(named(now, called(t, "dev")), map[int]string{1: old[0].sum})
	require.NoError(t, err)
	require.Empty(t, todo)
	_, err = pending(named(now, called(t, "north")), map[int]string{1: old[0].sum})
	require.ErrorIs(t, err, ErrChanged)
}

func TestUnnamed_AFixedDatabaseIsRefused(t *testing.T) {
	for text, refused := range map[string]bool{
		"CREATE TABLE huginn.usage":             true,
		"GRANT SELECT ON saga.span_facts TO x":  true,
		"SELECT * FROM a, odin.event":           true,
		"CREATE TABLE {huginn}.usage":           false,
		"CREATE TABLE vor.records":              true,
		"CREATE TABLE {vor}.records":            false,
		"-- odin.events.keep_days\nSELECT 1":    false,
		"SELECT 'odin.heimdall.user'":           false,
		"CREATE TABLE {saga}.span -- saga.span": false,
	} {
		all, err := read(files("migrations/clickhouse", text), "migrations/clickhouse")
		require.NoError(t, err)
		require.Equal(t, refused, unnamed(all, called(t, "north")) != nil, text)
		require.NoError(t, unnamed(all, called(t, "dev")))
	}
}

type fakeHouse struct {
	ran  []string
	done [][2]string
}

func (f *fakeHouse) Exec(_ context.Context, q string, args ...any) error {
	f.ran = append(f.ran, q)
	if len(args) == 4 {
		f.done = append(f.done, [2]string{"1", args[2].(string)})
	}
	return nil
}
func (f *fakeHouse) Strings(context.Context, string) ([][2]string, error) { return f.done, nil }

func TestClickHouse_CutsAtNextAndRecordsTheNumber(t *testing.T) {
	f := &fakeHouse{}
	fsys := files("migrations/clickhouse", "CREATE TABLE {saga}.a;\n-- +next\nCREATE VIEW {saga}.b AS SELECT * FROM {huginn}.usage\n")
	got, err := ClickHouse(context.Background(), f, called(t, "north"), "saga", fsys)
	require.NoError(t, err)
	require.Equal(t, []int{1}, got)
	require.Equal(t, []string{"CREATE TABLE north_saga.a", "CREATE VIEW north_saga.b AS SELECT * FROM north_huginn.usage"}, f.ran[2:4])
	got, err = ClickHouse(context.Background(), f, called(t, "north"), "saga", fsys)
	require.NoError(t, err)
	require.Empty(t, got)
}
