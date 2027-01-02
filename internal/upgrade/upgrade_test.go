package upgrade

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/iRavenIO/odin/pkg/version"
)

// database is a real file of SQLite that holds an installation's row of that release.
func database(t *testing.T, installed string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "d.sqlite")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	for _, q := range []string{"CREATE TABLE odin_install (id INTEGER PRIMARY KEY, version TEXT) STRICT",
		"INSERT INTO odin_install VALUES (1, '" + installed + "')", "CREATE TABLE fill (x TEXT)",
		"INSERT INTO fill VALUES (hex(randomblob(3000)))"} {
		_, err := db.ExecContext(t.Context(), q)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

// rows keeps the row and counts what changed it.
type rows struct {
	applied map[string]int
	asked   int64
	row     store.Installation
	marks   store.Upgrade
	writes  []string
}

func (r *rows) Installation(context.Context) (store.Installation, bool, error) {
	out := r.row
	b, err := marshal(r.marks)
	out.Steps = b
	return out, true, err
}
func (r *rows) Declared(context.Context) ([]string, error)      { return []string{"odin", "heimdall"}, nil }
func (r *rows) Applied(context.Context) (map[string]int, error) { return r.applied, nil }
func (r *rows) Settle(_ context.Context, from, to string) (bool, error) {
	if r.row.Version != from || r.row.UpgradingTo != "" {
		return false, nil
	}
	r.writes, r.row.Version = append(r.writes, "settle"), to
	return true, nil
}
func (r *rows) TakeOver(_ context.Context, was, to string) (bool, error) {
	if r.row.UpgradingTo != was {
		return false, nil
	}
	r.writes, r.row.UpgradingTo, r.marks.Finishing = append(r.writes, "takeover"), to, nil
	return true, nil
}
func (r *rows) SaveBackup(_ context.Context, b store.Backup) (bool, error) {
	r.writes, r.marks.Backup = append(r.writes, "backup"), &b
	return true, nil
}
func (r *rows) BeginUpgrade(_ context.Context, _, to string) (bool, error) {
	r.writes, r.row.UpgradingTo = append(r.writes, "begin"), to
	return true, nil
}
func (r *rows) BeginFinishing(_ context.Context, to string) (bool, error) {
	r.asked++
	r.writes, r.marks.Finishing = append(r.writes, "finishing"), &store.Finishing{To: to, At: r.asked}
	return true, nil
}
func (r *rows) EndUpgrade(_ context.Context, to string) (bool, error) {
	if r.row.UpgradingTo != to {
		return false, nil
	}
	r.writes, r.row.Version, r.row.UpgradingTo, r.marks.Finishing = append(r.writes, "end"), to, "", nil
	return true, nil
}

type objects struct {
	m     map[string][]byte
	at    map[string]time.Time
	clock func() time.Time
	// spoil changes what is stored.
	spoil func([]byte) []byte
}

func (o *objects) Put(_ context.Context, key string, r io.Reader, _ int64) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if o.spoil != nil {
		b = o.spoil(b)
	}
	o.m[key] = b
	o.at[key] = o.clock()
	return nil
}
func (o *objects) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := o.m[key]
	if !ok {
		return nil, errors.New("not_found")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (o *objects) Delete(_ context.Context, key string) error { delete(o.m, key); return nil }
func (o *objects) List(_ context.Context, prefix, after string) (out []blob.Object, err error) {
	for k := range o.m {
		if strings.HasPrefix(k, prefix) && k > after {
			out = append(out, blob.Object{Key: k, Modified: o.at[k]})
		}
	}
	slices.SortFunc(out, func(a, b blob.Object) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

type world struct {
	*Job
	rows    *rows
	objects *objects
	cache   *testkit.FakeCache
	queue   *testkit.FakeQueue
	clock   time.Time
	dump    []byte
	out     bytes.Buffer
}

func newWorld(t *testing.T, installed, release string) *world {
	t.Helper()
	old := version.Release
	version.Release = release
	t.Cleanup(func() { version.Release = old })
	clk := testkit.Clock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	w := &world{rows: &rows{row: store.Installation{State: "installed", Version: installed}},
		objects: &objects{m: map[string][]byte{}, at: map[string]time.Time{}}, cache: testkit.Cache(clk), queue: testkit.Queue("tnt_1", clk),
		clock: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), dump: database(t, installed)}
	w.Job = &Job{Rows: w.rows, Cache: w.cache, Queue: w.queue, Products: []string{"odin", "heimdall"}, Out: &w.out,
		Pending: func(context.Context) (bool, error) { return false, nil },
		Database: func(_ context.Context, to io.Writer) (int64, error) {
			n, err := to.Write(w.dump)
			return int64(n), err
		},
		Objects:   func(context.Context) (Objects, error) { return w.objects, nil },
		Publish:   func(context.Context) error { return nil },
		Look:      time.Millisecond,
		Hold:      time.Minute,
		WaitLimit: 5 * time.Minute,
		Now:       func() time.Time { w.clock = w.clock.Add(time.Second); return w.clock },
	}
	w.objects.clock = func() time.Time { return w.clock }
	return w
}

func (w *world) run(t *testing.T, step string) error {
	t.Helper()
	return w.Run(context.Background(), step)
}

func (w *world) alerts() (out []string) {
	for _, m := range w.queue.Sent("odin.odin.alert.raised") {
		out = append(out, string(m.Data))
	}
	return out
}

// report makes one copy of every service of both products report a release.
func (w *world) report(t *testing.T, release string) {
	t.Helper()
	for _, p := range []string{"odin", "heimdall"} {
		for _, s := range Services[p] {
			require.NoError(t, w.cache.Set(context.Background(), "odin:service:"+p+":"+s+":c1", release, 0))
		}
	}
}

// finished answers the next request of the job, as the products do.
func (w *world) finished(t *testing.T, state string) {
	t.Helper()
	w.answered(t, state, w.rows.asked+1)
}

func (w *world) answered(t *testing.T, state string, asking int64) {
	t.Helper()
	for _, p := range []string{"odin", "heimdall"} {
		entry := fmt.Sprintf(`{"release":"0.5.0","state":%q,"asking":%d}`, state, asking)
		require.NoError(t, w.cache.Set(context.Background(), version.FinishKey(p), entry, 0))
	}
}

func TestCheck_SkippedReleaseRefused_NothingChanged(t *testing.T) {
	w := newWorld(t, "0.3.1", "0.5.0")
	for _, step := range Steps {
		err := w.run(t, step)
		var r *Refused
		require.ErrorAs(t, err, &r, step)
		require.Contains(t, err.Error(), "install 0.4.x first", step)
	}
	require.Empty(t, w.rows.writes)
	require.Empty(t, w.objects.m)
	for _, c := range []struct{ installed, release, upgradingTo, says string }{
		{"0.5.0", "0.4.0", "", "nothing goes back"}, {"0.4.0", "0.5.0", "0.4.9", "is not finished"}} {
		w := newWorld(t, c.installed, c.release)
		w.rows.row.UpgradingTo = c.upgradingTo
		require.ErrorContains(t, w.run(t, "check"), c.says)
		require.Empty(t, w.rows.writes)
	}
}

func TestNothingToDo_SameMinorWithoutMigration(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.4.1")
	for _, step := range Steps {
		require.NoError(t, w.run(t, step), step)
	}
	require.Empty(t, w.rows.writes)
	require.Empty(t, w.objects.m)
	require.Contains(t, w.out.String(), "nothing to do")
}

func TestBackup_HeaderAndSizeChecked(t *testing.T) {
	for name, c := range map[string]struct {
		dump   []byte
		spoil  func([]byte) []byte
		broken bool
	}{
		"not sqlite":         {dump: bytes.Repeat([]byte("x"), 1024)},
		"short":              {dump: database(t, "0.4.0")[:1000]},
		"empty":              {dump: []byte{}},
		"cut by the store":   {dump: database(t, "0.4.0"), spoil: func(b []byte) []byte { return b[:512] }},
		"changed in place":   {dump: database(t, "0.4.0"), spoil: func(b []byte) []byte { b[600] = 1; return b }},
		"the database broke": {dump: database(t, "0.4.0"), broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "0.4.0", "0.5.0")
			w.dump, w.objects.spoil = c.dump, c.spoil
			if c.broken {
				w.Database = func(_ context.Context, to io.Writer) (int64, error) {
					_, _ = to.Write(c.dump[:600])
					return 600, errors.New("broke off")
				}
			}
			require.Error(t, w.run(t, "backup"))
			require.Empty(t, w.objects.m, "a failed copy is removed")
			require.Empty(t, w.rows.writes)
			require.ErrorContains(t, w.run(t, "expand"), "no checked backup")
			require.Empty(t, w.rows.row.UpgradingTo)
			require.Len(t, w.alerts(), 2)
		})
	}
	w := newWorld(t, "0.4.0", "0.5.0")
	require.NoError(t, w.run(t, "backup"))
	require.Len(t, w.objects.m, 1)
	require.Contains(t, w.rows.marks.Backup.Key, "backup/0.4.0-to-0.5.0-20261201T")
	require.Equal(t, int64(len(w.dump)), w.rows.marks.Backup.Size)
}

func TestExpand_ReadsTheBackupAgain(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	require.NoError(t, w.run(t, "backup"))
	key := w.rows.marks.Backup.Key
	whole := w.objects.m[key]
	w.objects.m[key] = whole[:512]
	require.Error(t, w.run(t, "expand"))
	delete(w.objects.m, key)
	require.Error(t, w.run(t, "expand"))
	w.objects.m[key] = whole
	w.clock = w.clock.Add(25 * time.Hour)
	require.ErrorContains(t, w.run(t, "expand"), "older than a day")
	require.Empty(t, w.rows.row.UpgradingTo)
	require.NoError(t, w.run(t, "backup"))
	require.NoError(t, w.run(t, "expand"))
	require.Equal(t, "0.5.0", w.rows.row.UpgradingTo)
	// Twice: once the tables of the new release may be there, one more copy is made under a name of its own, and the
	// one from before stays the recorded one.
	n, first := len(w.objects.m), w.rows.marks.Backup.Key
	require.NoError(t, w.run(t, "backup"))
	require.NoError(t, w.run(t, "expand"))
	require.Len(t, w.objects.m, n+1)
	require.Equal(t, first, w.rows.marks.Backup.Key)
}

func TestBackup_KeepsFive(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	// Names of an upgrade to a later number sort after, and are older.
	w.objects.m["backup/0.9.0-to-0.10.0-20250101T000000.000Z.sqlite"] = database(t, "0.4.0")
	w.objects.m["backup/kept-by-hand.sqlite"] = database(t, "0.4.0")
	for range 7 {
		require.NoError(t, w.run(t, "backup"))
	}
	require.Len(t, w.objects.m, 6)
	require.Contains(t, w.objects.m, w.rows.marks.Backup.Key)
	require.Contains(t, w.objects.m, "backup/kept-by-hand.sqlite")
	require.NotContains(t, w.objects.m, "backup/0.9.0-to-0.10.0-20250101T000000.000Z.sqlite")
}

func TestWait_TimesOut(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	require.ErrorContains(t, w.run(t, "wait"), "expand has not run")
	w.rows.row.UpgradingTo = "0.5.0"
	w.WaitLimit = 3 * time.Second
	w.report(t, "0.5.0")
	require.NoError(t, w.cache.Set(context.Background(), "odin:service:huginn:meter:old", "0.4.0", 0))
	require.NoError(t, w.cache.Del(context.Background(), "odin:service:heimdall:keys:c1"))
	err := w.run(t, "wait")
	require.ErrorContains(t, err, "heimdall keys: no copy runs")
	require.ErrorContains(t, err, "huginn meter: 1 of 1 copies are old")
	require.Contains(t, w.alerts()[1], `"reason":"timeout"`)
	require.NoError(t, w.cache.Del(context.Background(), "odin:service:huginn:meter:old"))
	w.report(t, "0.5.0")
	require.NoError(t, w.run(t, "wait"))
	require.NoError(t, w.run(t, "wait"))
}

func TestFinish_WaitsForFinishingWork_OneExec(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	w.rows.row.UpgradingTo = "0.5.0"
	require.ErrorContains(t, w.run(t, "finish"), "run the step wait first")
	w.report(t, "0.5.0")
	w.finished(t, "failed")
	looks := 0
	w.Publish = func(context.Context) error {
		if looks++; looks == 4 {
			require.Equal(t, "0.4.0", w.rows.row.Version, "not before the work is done")
			w.answered(t, "done", w.rows.asked)
		}
		return nil
	}
	require.NoError(t, w.run(t, "finish"))
	require.Len(t, w.queue.Sent(InstalledSubject), 1)
	require.Equal(t, []string{"finishing", "end"}, w.rows.writes, "version and upgrading_to change in one statement")
	require.Equal(t, "0.5.0", w.rows.row.Version)
	require.Len(t, w.alerts(), 3, "the refusal before, then once for each product whose work failed")
	require.NoError(t, w.run(t, "finish"))
	require.Equal(t, []string{"finishing", "end"}, w.rows.writes)
}

func TestFailedStep_RaisesAlert(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	w.Objects = func(context.Context) (Objects, error) { return nil, errors.New("not set") }
	require.Error(t, w.run(t, "backup"))
	require.Equal(t, []string{`{"data":{"reason":"object_store","step":"backup"},"key":"odin.upgrade.failed","severity":"critical"}`}, w.alerts())
}

func TestTwoJobs_OneRuns(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	started, goOn := make(chan struct{}), make(chan struct{})
	dump := w.Database
	w.Database = func(ctx context.Context, to io.Writer) (int64, error) {
		close(started)
		<-goOn
		return dump(ctx, to)
	}
	first := make(chan error, 1)
	go func() { first <- w.Run(context.Background(), "backup") }()
	<-started
	require.ErrorContains(t, w.run(t, "expand"), "another upgrade job runs")
	close(goOn)
	require.NoError(t, <-first)
	require.Empty(t, w.alerts())
}

func marshal(u store.Upgrade) (string, error) {
	b, err := json.Marshal(u)
	return string(b), err
}

func TestExpand_From03_SagaMustBeStopped(t *testing.T) {
	w := newWorld(t, "0.3.1", "0.4.0")
	require.NoError(t, w.run(t, "check"))
	require.Contains(t, w.out.String(), "stop every copy of saga")
	require.NoError(t, w.run(t, "backup"))
	require.NoError(t, w.cache.Set(context.Background(), "odin:service:saga:ingest:c1", "0.3.1", 0))
	require.ErrorContains(t, w.run(t, "expand"), "copies of saga still run")
	require.Empty(t, w.rows.row.UpgradingTo)
	require.NoError(t, w.cache.Del(context.Background(), "odin:service:saga:ingest:c1"))
	require.NoError(t, w.run(t, "expand"))
	// Started again after expand, by a supervisor: the step run again says so.
	require.NoError(t, w.cache.Set(context.Background(), "odin:service:saga:ingest:c2", "0.3.1", 0))
	require.ErrorContains(t, w.run(t, "expand"), "copies of saga still run")
}

func TestBackup_DatabaseAlreadyNew_Refused(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	w.rows.applied = map[string]int{"odin": 2, "muninn": 5}
	err := w.run(t, "backup")
	require.ErrorContains(t, err, "muninn")
	require.Empty(t, w.rows.writes)
	require.Empty(t, w.objects.m)

	w.rows.applied = map[string]int{"odin": 2, "muninn": 4}
	require.NoError(t, w.run(t, "backup"))
}

// The numbers are written out: what the tags of 0.6.2 and 0.7.0 hold.
func TestBackup_TheFilesOfTheReleasesBefore(t *testing.T) {
	for _, c := range []struct {
		installed, next string
		files           map[string]int
	}{
		{"0.6.2", "0.7.0", map[string]int{"odin": 3, "heimdall": 5, "huginn": 4, "saga": 6, "muninn": 8}},
		{"0.7.0", "0.8.0", map[string]int{"odin": 4, "heimdall": 8, "huginn": 5, "saga": 9, "muninn": 9}},
		{"0.8.0", "0.9.0", map[string]int{"odin": 4, "heimdall": 13, "huginn": 6, "saga": 9, "muninn": 9}},
	} {
		w := newWorld(t, c.installed, c.next)
		w.rows.applied = c.files
		require.NoError(t, w.run(t, "backup"), c.installed)
		for product := range c.files {
			w := newWorld(t, c.installed, c.next)
			w.rows.applied = maps.Clone(c.files)
			w.rows.applied[product]++
			require.ErrorContains(t, w.run(t, "backup"), product, c.installed)
			require.Empty(t, w.objects.m)
		}
	}
}

// noScan is a cache whose user may not list keys, as in an installation that shares its server.
type noScan struct{ *testkit.FakeCache }

func (noScan) Keys(context.Context, string) ([]string, error) { return nil, cache.ErrNoScan }

// entries writes every service's one copy into the hash, as Report does.
func (w *world) entries(t *testing.T, release string, ready bool) {
	t.Helper()
	for _, p := range []string{"odin", "heimdall"} {
		for _, s := range Services[p] {
			now, err := w.cache.Time(t.Context())
			require.NoError(t, err)
			b, err := json.Marshal(version.Entry{Release: release, Ready: ready, At: now.UnixMilli()})
			require.NoError(t, err)
			require.NoError(t, w.cache.HSet(t.Context(), version.ServicesKey(), p+":"+s+":c1", string(b)))
		}
	}
}

func expanded(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, "0.4.0", "0.5.0")
	require.NoError(t, w.run(t, "backup"))
	require.NoError(t, w.run(t, "expand"))
	return w
}

func TestWait_CacheThatListsNoKeys_AsksTheOperator(t *testing.T) {
	w := expanded(t)
	w.entries(t, "0.5.0", true)
	w.Cache = noScan{w.cache}
	require.ErrorContains(t, w.run(t, "wait"), "--old-copies-checked")
	require.ErrorContains(t, w.run(t, "finish"), "--old-copies-checked")
	w.OldCopiesChecked = true
	require.NoError(t, w.run(t, "wait"))
}

func TestWait_CopyThatIsNotReady_DoesNotCount(t *testing.T) {
	w := expanded(t)
	w.entries(t, "0.5.0", false)
	require.ErrorContains(t, w.run(t, "wait"), "not ready")
}

func TestWait_OldCopySilentForAMoment_Seen(t *testing.T) {
	w := expanded(t)
	w.entries(t, "0.5.0", true)
	looks := 0
	now := w.Now
	w.Now = func() time.Time {
		// The old copy says nothing at the first looks and is heard again before the minute is over.
		if looks++; looks == 20 {
			require.NoError(t, w.cache.Set(context.Background(), "odin:service:odin:config:old", "0.4.0", 0))
		}
		return now()
	}
	require.ErrorContains(t, w.run(t, "wait"), "1 of 2 copies are old")
}

func TestSettle_RowOlderThanWhatRuns(t *testing.T) {
	four := map[string]int{"odin": 2, "heimdall": 4}
	w := newWorld(t, "0.3.1", "0.5.0")
	w.rows.applied = four
	require.ErrorContains(t, w.run(t, "check"), "odin upgrade settle")

	w.rows.applied = map[string]int{"odin": 2, "heimdall": 3}
	require.ErrorContains(t, w.run(t, "settle"), "heimdall")
	w.rows.applied = four
	w.Traced = func(context.Context) (map[string]int, bool, error) { return map[string]int{}, true, nil }
	require.ErrorContains(t, w.run(t, "settle"), "odin")
	w.Traced = func(context.Context) (map[string]int, bool, error) { return map[string]int{"odin": 1}, true, nil }
	require.NoError(t, w.cache.Set(t.Context(), "odin:service:heimdall:auth:c9", "0.3.1", 0))
	require.ErrorContains(t, w.run(t, "settle"), "runs release 0.3.1")
	require.Empty(t, w.rows.writes)

	require.NoError(t, w.cache.Set(t.Context(), "odin:service:heimdall:auth:c9", "0.4.0", 0))
	require.NoError(t, w.run(t, "settle"))
	require.Equal(t, "0.4.0", w.rows.row.Version)
	require.NoError(t, w.run(t, "settle"))
	require.NoError(t, w.run(t, "check"))
}

func TestPatch_TakesOverABegunUpgrade_FirstBackupKept(t *testing.T) {
	w := expanded(t)
	first := w.rows.marks.Backup.Key
	version.Release = "0.5.1"
	require.ErrorContains(t, w.run(t, "wait"), "step expand")
	require.NoError(t, w.run(t, "backup"))
	require.Len(t, w.objects.m, 2)
	require.Equal(t, first, w.rows.marks.Backup.Key)
	require.Contains(t, strings.Join(slices.Collect(maps.Keys(w.objects.m)), " "), "after-expand")
	require.NoError(t, w.run(t, "expand"))
	require.Equal(t, "0.5.1", w.rows.row.UpgradingTo)

	// An earlier patch and another release are still refused.
	for _, other := range []string{"0.5.0", "0.6.0"} {
		version.Release = other
		require.ErrorContains(t, w.run(t, "expand"), "not finished", other)
	}
}

func TestBackup_LoadedAndChecked(t *testing.T) {
	broken := database(t, "0.4.0")
	for i := 4096; i < 4200; i++ {
		broken[i] = 0xff
	}
	for name, dump := range map[string][]byte{"a damaged page": broken, "the row of another release": database(t, "0.3.1")} {
		w := newWorld(t, "0.4.0", "0.5.0")
		w.dump = dump
		require.Error(t, w.run(t, "backup"), name)
		require.Empty(t, w.objects.m, name)
		require.Empty(t, w.rows.writes, name)
	}
}

func TestBackup_DatabaseThatBreaksOff_IsNamed(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	w.Database = func(context.Context, io.Writer) (int64, error) { return 0, errors.New("broke off") }
	require.Error(t, w.run(t, "backup"))
	require.Contains(t, w.alerts()[0], `"database"`)
}

func TestBackup_TimeAndAge(t *testing.T) {
	w := newWorld(t, "0.4.0", "0.5.0")
	require.NoError(t, w.run(t, "backup"))
	first := w.rows.marks.Backup.Key
	w.rows.marks.Backup.At = w.clock.Add(time.Hour).UnixMilli()
	require.ErrorContains(t, w.run(t, "expand"), "future")

	w.clock = w.clock.Add(91 * 24 * time.Hour)
	require.NoError(t, w.run(t, "backup"))
	require.NotContains(t, w.objects.m, first, "a copy older than 90 days goes")
	require.Len(t, w.objects.m, 1)
}

func TestFinish_OldCopyWhileTheWorkRuns_AsksAnew(t *testing.T) {
	w := expanded(t)
	w.entries(t, "0.5.0", true)
	old := "odin:service:odin:config:old"
	// The work is done and an old copy is there again, which would write what the work brought forward.
	w.Publish = func(context.Context) error {
		if w.rows.marks.Finishing != nil && w.rows.asked == 1 {
			w.answered(t, "done", 1)
			require.NoError(t, w.cache.Set(context.Background(), old, "0.4.0", 0))
		}
		return nil
	}
	require.ErrorContains(t, w.run(t, "finish"), "services changed while the work ran")
	require.Equal(t, "0.4.0", w.rows.row.Version)

	require.NoError(t, w.cache.Del(context.Background(), old))
	looks := 0
	w.Publish = func(context.Context) error {
		// What was answered to the first request still stands in the cache and does not count.
		if w.rows.asked == 2 {
			if looks++; looks == 5 {
				require.Equal(t, "0.4.0", w.rows.row.Version)
				w.answered(t, "done", 2)
			}
		}
		return nil
	}
	require.NoError(t, w.run(t, "finish"))
	require.Equal(t, "0.5.0", w.rows.row.Version)
	require.GreaterOrEqual(t, looks, 5, "the work was asked for again")
}

func TestFinish_WorkThatStandsStill_AlertsOnce(t *testing.T) {
	w := expanded(t)
	w.entries(t, "0.5.0", true)
	now, looks := w.Now, 0
	w.Now = func() time.Time { w.clock = w.clock.Add(10 * time.Second); return now() }
	w.Publish = func(context.Context) error {
		w.entries(t, "0.5.0", true)
		if looks++; looks == 100 {
			w.answered(t, "done", 1)
		}
		return nil
	}
	w.Hold = 0
	require.NoError(t, w.run(t, "finish"))
	require.Len(t, w.alerts(), 2, "once for each product that stood still")
	require.Contains(t, w.out.String(), "has not moved")
}

func TestCopiesPastTheirTimeGoWithoutAnUpgrade(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const (
		old    = "backup/0.4.0-to-0.5.0-20260801T000000.000Z.sqlite"
		marked = "backup/0.5.0-to-0.6.0-20260802T000000.000Z.sqlite"
		young  = "backup/0.4.0-to-0.5.0-20261120T000000.000Z.sqlite"
		other  = "backup/rqlite/keeper.sqlite"
	)
	fill := func() *objects {
		o := &objects{m: map[string][]byte{}, at: map[string]time.Time{}}
		for key, days := range map[string]int{old: 122, marked: 121, young: 11, other: 400} {
			o.m[key], o.at[key] = []byte("x"), now.AddDate(0, 0, -days)
		}
		return o
	}
	row := store.Installation{State: "installed", Version: "0.5.0", Steps: `{"upgrade_backup":{"key":"` + marked + `"}}`}

	o := fill()
	require.NoError(t, Expire(t.Context(), o, row, now))
	require.ElementsMatch(t, []string{young, other}, slices.Collect(maps.Keys(o.m)))

	// While an upgrade runs, its copy is the one to go back to.
	row.UpgradingTo = "0.6.0"
	o = fill()
	require.NoError(t, Expire(t.Context(), o, row, now))
	require.ElementsMatch(t, []string{marked, young, other}, slices.Collect(maps.Keys(o.m)))
}

func TestWaited_VorOnlyWhenItIsOn(t *testing.T) {
	declared := []string{"heimdall", "odin", "saga", "vor"}
	require.Equal(t, []string{"heimdall", "odin", "saga"}, Waited(declared, install.Default), "one that is not on is not asked for")
	require.Equal(t, []string{"heimdall", "odin", "vor"}, Waited(declared, []string{"heimdall", "odin", "vor"}))
	require.Equal(t, []string{"heimdall", "odin"}, Waited([]string{"heimdall", "odin"}, []string{"heimdall", "odin", "vor"}),
		"one that never started is not waited for")
}

func TestWaited_TheRunnerAndDagrOnlyWhenTheyAreOn(t *testing.T) {
	declared := []string{"dagr", "gleipnir", "heimdall", "odin"}
	require.Equal(t, []string{"heimdall", "odin"}, Waited(declared, install.Default), "one that is not on is not asked for")
	for _, name := range []string{"gleipnir", "dagr"} {
		require.Equal(t, []string{"heimdall", "odin", name}, Waited(declared, []string{"heimdall", "odin", name}), name)
		require.Equal(t, []string{"api", map[string]string{"gleipnir": "follow", "dagr": "tick"}[name]}, Services[name], name)
	}
}
