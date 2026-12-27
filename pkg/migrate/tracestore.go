package migrate

// The trace store is chosen by the owner in the installer, so it may be absent when a product is first
// migrated and may change while a service runs. The upgrade job applies the files once, if the store is set;
// the service that writes to the store keeps them applied.

import (
	"context"
	_ "embed"
	"errors"
	"io/fs"
	"strconv"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ch"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/settings"
	"github.com/iRavenIO/odin/pkg/version"
)

// ErrNoTraceStore says that no trace store is published to the product.
var ErrNoTraceStore = errors.New("migrate: the trace store is not set up")

// TraceSettings is what a TraceStore reads: a product's settings, which need the resource trace_store.
type TraceSettings interface {
	Ready() bool
	Text(name string) string
	Bool(name string) bool
	Secret(ctx context.Context, name string) ([]byte, error)
	OnChange(name string, f func())
}

const (
	traceSetting = "odin.resource.trace_store."
	// The lock outlives the longest try, so that two copies do not apply at once.
	lockFor    = 5 * time.Minute
	tryFor     = lockFor - 30*time.Second
	lockPoll   = 250 * time.Millisecond
	firstRetry = time.Second
	lastRetry  = 30 * time.Second
)

//go:embed unlock.lua
var unlockText string

var unlock = cache.NewScript(unlockText)

// TraceStore brings one product's ClickHouse files up to date in the trace store that its settings name. The
// installation's name gives the database's.
type TraceStore struct {
	name     instance.Name
	product  string
	files    fs.FS
	settings TraceSettings
	cache    cache.Client
	kick     chan struct{}
	// db holds the installation's row. Without it the published entry is all there is to ask.
	db *rq.DB

	mu sync.Mutex
	// set counts the changes of the settings, applied is the count the files were last applied at.
	set, applied uint64
}

// NewTraceStore follows the settings of the trace store. It is made before the settings are started or while
// they run; it applies nothing until Apply or Keep is called. db is the database that holds the installation's row.
func NewTraceStore(name instance.Name, product string, files fs.FS, s TraceSettings, c cache.Client, db ...*rq.DB) *TraceStore {
	if err := name.Check(); err != nil {
		panic(err) // a fault of the program: Parse gives no such name
	}
	t := &TraceStore{name: name, product: product, files: files, settings: s, cache: c, kick: make(chan struct{}, 1), set: 1}
	if len(db) > 0 {
		t.db = db[0]
	}
	for _, f := range []string{"endpoint", "user", "password", "secure"} {
		s.OnChange(traceSetting+f, t.changed)
	}
	return t
}

// changed is called by the settings while they read, so it only takes note.
func (t *TraceStore) changed() {
	t.mu.Lock()
	t.set++
	t.mu.Unlock()
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// Ready tells whether the files are applied in the store that is set now. Only then is the store used.
func (t *TraceStore) Ready() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.applied == t.set
}

// connect opens a pool to the store that is set now. It is ErrNoTraceStore when there is none.
func (t *TraceStore) connect(ctx context.Context) (*ch.Conn, error) {
	if !t.settings.Ready() {
		return nil, ErrNoTraceStore
	}
	endpoint := t.settings.Text(traceSetting + "endpoint")
	if endpoint == "" {
		return nil, ErrNoTraceStore
	}
	password, err := t.settings.Secret(ctx, traceSetting+"password")
	// A store may have no password. One that cannot be read is not the same.
	if err != nil && !errors.Is(err, settings.ErrNotSet) {
		return nil, err
	}
	// No database is chosen for the connection: the product's may not exist yet, and the files name it.
	return ch.Open(ch.Config{Address: endpoint, User: t.settings.Text(traceSetting + "user"),
		Password: string(password), TLS: t.settings.Bool(traceSetting + "secure")})
}

// What ClickHouse answers for a table or a database that is not there.
const (
	unknownTable    = 60
	unknownDatabase = 81
)

// Behind tells whether the store answers and holds less than the program was built with. A service that uses
// the store is not ready then. A store that is not set, does not answer or does not let us look is not behind,
// so that its absence takes no service out of use. Nothing is asked while Keep has the files applied.
func (t *TraceStore) Behind(ctx context.Context) bool {
	if t.Ready() {
		return false
	}
	conn, err := t.connect(ctx)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	rows, err := conn.Strings(ctx, "SELECT toString(max(number)), '' FROM "+t.name.Database(t.product)+".schema_migration")
	var refused *clickhouse.Exception
	if errors.As(err, &refused) {
		return refused.Code == unknownTable || refused.Code == unknownDatabase
	}
	if err != nil || len(rows) != 1 {
		return false
	}
	n, err := strconv.Atoi(rows[0][0])
	all, bad := read(t.files, "migrations/clickhouse")
	return err == nil && bad == nil && n < len(all)
}

// stoppedFirst refuses Saga's files while a copy of Saga 0.3 reports: it writes spans without naming the columns, so
// a new column breaks its writes. Where the keys may not be listed, the upgrade job asks the operator instead.
func (t *TraceStore) stoppedFirst(ctx context.Context) error {
	lister, ok := t.cache.(cache.Lister)
	if t.product != "saga" || !ok {
		return nil
	}
	keys, err := lister.Keys(ctx, cache.Key("odin", "service", "saga", ""))
	if errors.Is(err, cache.ErrNoScan) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, k := range keys {
		release, ok, err := t.cache.Get(ctx, k)
		if err != nil {
			return err
		}
		if ok && version.Minor(release) == "0.3" {
			return errors.New("migrate: a copy of saga of release 0.3 still runs: stop it, so that the new files can be applied")
		}
	}
	return nil
}

// Applied returns the highest file of the product that the store has recorded, 0 when it has none. It is
// ErrNoTraceStore when there is no store.
func (t *TraceStore) Applied(ctx context.Context) (int, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	rows, err := conn.Strings(ctx, "SELECT toString(max(number)), '' FROM "+t.name.Database(t.product)+".schema_migration")
	var refused *clickhouse.Exception
	if errors.As(err, &refused) && (refused.Code == unknownTable || refused.Code == unknownDatabase) {
		return 0, nil
	}
	if err != nil || len(rows) != 1 {
		return 0, errors.Join(err, errors.New("migrate: the trace store did not say what it holds"))
	}
	return strconv.Atoi(rows[0][0])
}

// Apply brings the store that is set now up to date, one copy of the product at a time, and returns the numbers
// of the files it applied. It is ErrNoTraceStore when there is no store.
func (t *TraceStore) Apply(ctx context.Context) ([]int, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	release, err := t.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, tryFor)
	defer cancel()
	return clickHouse(ctx, conn, t.name, t.product, t.files, func() error {
		if err := t.may(ctx); err != nil {
			return err
		}
		return t.stoppedFirst(ctx)
	})
}

// may asks whether files may be added: see version.MayApply. The row in the database says it. Without a database the
// published entry does, and where that is lost nothing is applied: a lost entry is not a first installation.
func (t *TraceStore) may(ctx context.Context) error {
	if t.db != nil {
		return allowed(ctx, t.db)
	}
	// Read anew, not from a reader's memory: expand has just written it.
	s, err := install.NewReader(t.cache, clock.System{}).State(ctx)
	if err != nil {
		return err
	}
	if s.Version == "" {
		return errors.New("migrate: the installed release is not published, so nothing is applied until it is")
	}
	return version.MayApply(s.Version, s.UpgradingTo)
}

// lock waits for the product's turn.
func (t *TraceStore) lock(ctx context.Context) (func(), error) {
	key, mine := cache.Key(t.product, "lock", "trace_store"), ids.New("cpy")
	for {
		ok, err := t.cache.SetNX(ctx, key, mine, lockFor)
		if err != nil {
			return nil, err
		}
		if ok {
			return func() {
				// A lock that is not given up ends by itself.
				_, _ = t.cache.Run(context.WithoutCancel(ctx), unlock, []string{key}, mine)
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// Keep applies the files now and after every change of the store, until ctx ends. A failure is tried again,
// with growing waits.
func (t *TraceStore) Keep(ctx context.Context) {
	wait := firstRetry
	for {
		t.mu.Lock()
		at := t.set
		t.mu.Unlock()
		var again <-chan time.Time
		applied, err := t.Apply(ctx)
		switch {
		case err == nil:
			t.mu.Lock()
			t.applied = at
			t.mu.Unlock()
			wait = firstRetry
			logx.Event(ctx, "migrate.clickhouse", logx.Count(len(applied)))
			logx.Event(ctx, "trace_store.ready")
		case errors.Is(err, ErrNoTraceStore):
			logx.Event(ctx, "trace_store.not_set")
		case ctx.Err() == nil:
			logx.Event(ctx, "trace_store.not_applied", logx.ErrorKind("store"))
			again = time.After(wait)
			wait = min(2*wait, lastRetry)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.kick:
			wait = firstRetry
		case <-again:
		}
	}
}
