// Package app starts Odin's services.
package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/events"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/internal/outbox"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/internal/upgrade"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/version"
	"github.com/iRavenIO/vor/send"
	"github.com/iRavenIO/vor/tell"
)

const (
	product    = "odin"
	checkEvery = 5 * time.Second
	drainFor   = 5 * time.Second
	finishIn   = 25 * time.Second
)

// Services are the run modes of the program.
var Services = []string{"config", "events", "mail"}

type boot struct {
	baseURL, tenant, dbURL, cacheURL, queueURL string
	keyURL, keyRole, keyTokenFile, lockedFile  string
	httpAddr, internalAddr                     string
	// Where Vör is, the folder in which the records for it wait, and the file with the key that sends them.
	vorURL, vorDir, vorTokenFile string
	name                         instance.Name
	// products are those that are on.
	products []string
	// named are the products of ODIN_PRODUCTS. Without the list it is empty, and migrate makes what EnsureStreams makes without names.
	named []string
}

func readBoot() (boot, error) {
	var (
		missing []string
		wrong   error
	)
	need := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			missing = append(missing, name)
		}
		return v
	}
	or := func(name, fallback string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return fallback
	}
	name := need("ODIN_NAME")
	b := boot{
		baseURL: need("ODIN_BASE_URL"), tenant: need("ODIN_TENANT_ID"), dbURL: need("ODIN_ODIN_DB_URL"),
		cacheURL: need("ODIN_CACHE_URL"), queueURL: need("ODIN_QUEUE_URL"), keyURL: need("ODIN_KEYSERVICE_URL"),
		keyTokenFile: os.Getenv("ODIN_KEYSERVICE_TOKEN_FILE"), lockedFile: os.Getenv("ODIN_LOCKED_SETTINGS_FILE"),
		vorURL: os.Getenv("ODIN_VOR_URL"), vorDir: or("ODIN_VOR_DIR", "/var/lib/odin/vor"), vorTokenFile: or("ODIN_VOR_TOKEN_FILE", "/var/run/odin/vor.token"),
		httpAddr: or("ODIN_HTTP_ADDR", ":8080"), internalAddr: or("ODIN_INTERNAL_ADDR", ":8081"),
	}
	if b.keyTokenFile == "" {
		b.keyRole = need("ODIN_KEYSERVICE_ROLE")
	}
	if len(missing) > 0 {
		return b, fmt.Errorf("missing boot settings: %s", strings.Join(missing, ", "))
	}
	if b.name, wrong = instance.Parse(name); wrong != nil {
		return b, wrong
	}
	// Without the list every product that has a release is on. An empty list is a mistake, and not everything.
	b.products = install.Default
	if list, set := os.LookupEnv("ODIN_PRODUCTS"); set {
		if b.products, wrong = install.ParseProducts(list); wrong != nil {
			return b, wrong
		}
		b.named = b.products
	}
	return b, nil
}

type app struct {
	serving atomic.Bool

	boot
	db      *rq.DB
	cache   cache.Client
	queue   *queue.Conn
	sealer  *sealer.Sealer
	install *install.Reader
	files   fs.FS
	// traceBehind is set by a service that uses the trace store.
	traceBehind func(context.Context) bool
}

func open(b boot) (a *app, err error) {
	a = &app{boot: b, files: odin.Migrations}
	if a.db, err = rq.Open(b.dbURL); err != nil {
		return nil, err
	}
	if a.cache, err = cache.Open(b.cacheURL, b.name); err != nil {
		return nil, err
	}
	if a.queue, err = queue.Open(b.queueURL, b.tenant); err != nil {
		_ = a.cache.Close()
		return nil, err
	}
	if b.keyTokenFile != "" {
		a.sealer, err = sealer.OpenWithTokenFile(b.keyURL, b.keyTokenFile, b.name)
	} else {
		a.sealer, err = sealer.Open(b.keyURL, b.keyRole, b.name)
	}
	if err != nil {
		a.close()
		return nil, err
	}
	a.install = install.NewReader(a.cache, clock.System{})
	return a, nil
}

func (a *app) close() {
	a.queue.Close()
	_ = a.cache.Close()
}

// start opens what every command needs and checks the installed release.
func start(ctx context.Context) (*app, error) {
	b, err := readBoot()
	if err != nil {
		return nil, err
	}
	a, err := open(b)
	if err != nil {
		return nil, err
	}
	state, err := a.install.State(ctx)
	if err == nil {
		err = version.CheckStart(state.Version, state.UpgradingTo)
		if err != nil {
			err = &refused{err}
		}
	}
	if err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

type refused struct{ error }

// ExitStatus is the status the program ends with after err.
func ExitStatus(err error) int {
	var r *refused
	var u *upgrade.Refused
	switch {
	case err == nil:
		return 0
	case errors.As(err, &u):
		return 2
	case errors.As(err, &r):
		return version.ExitRefused
	}
	return 1
}

// Migrate brings Odin's tables and the queue's streams to the form of this program.
func Migrate(ctx context.Context) error {
	a, err := start(ctx)
	if err != nil {
		return err
	}
	defer a.close()
	applied, err := migrate.RQLite(ctx, a.db, product, a.files)
	if err != nil {
		return err
	}
	logx.Event(ctx, "migrate.rqlite", logx.Count(len(applied)))
	if err := a.queue.EnsureStreams(ctx, a.named...); err != nil {
		return err
	}
	for _, name := range a.queue.OldForm() {
		fmt.Printf("odin: the stream %s keeps its old form, because messages in it wait for a reader. "+
			"Run migrate again when they are read or their time is over.\n", name)
	}
	return a.migrateTraceStore(ctx)
}

// migrateTraceStore applies the files of the trace store, if one is set. The events service applies them too.
func (a *app) migrateTraceStore(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	trace := migrate.NewTraceStore(a.name, product, a.files, odin.Settings.OpenWith(a.sealer), a.cache, a.db)
	if err := odin.Settings.Start(ctx, a.cache, a.queue); err != nil {
		return err
	}
	applied, err := trace.Apply(ctx)
	if errors.Is(err, migrate.ErrNoTraceStore) {
		logx.Event(ctx, "trace_store.not_set")
		return nil
	}
	if err != nil {
		return err
	}
	logx.Event(ctx, "migrate.clickhouse", logx.Count(len(applied)))
	return nil
}

// healthy tells whether the migration number is recorded and every store answers.
func (a *app) healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, checkEvery)
	defer cancel()
	behind, err := migrate.Behind(ctx, a.db, product, a.files)
	return err == nil && !behind && a.db.Ping(ctx) == nil && a.cache.Ping(ctx) == nil && a.queue.Ping(ctx) == nil
}

func (a *app) deps() authz.Deps {
	return authz.Deps{
		Limits:       httpx.Limits{Product: product, Cache: a.cache, Clock: clock.System{}, Proxies: 1},
		BaseURL:      a.baseURL,
		InstallState: a.install.Phase,
		Verifier:     credential.NewVerifier(credential.Config{BaseURL: a.baseURL, Tenant: a.tenant}, a.cache, clock.System{}),
	}
}

// ready is healthy, and for a service that uses the trace store with its files applied there. A trace store
// that does not answer changes nothing.
func (a *app) ready(ctx context.Context) bool {
	if !a.healthy(ctx) {
		return false
	}
	if a.traceBehind == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, checkEvery)
	defer cancel()
	return !a.traceBehind(ctx)
}

// traceDatabases are the databases of the products that are on, for the test of the trace store.
func (a *app) traceDatabases() []string {
	var out []string
	for _, p := range resources.TraceProducts {
		if slices.Contains(a.products, p) {
			out = append(out, a.name.Database(p))
		}
	}
	return out
}

// configService is what the config service and the command setup work with.
func (a *app) configService(ctx context.Context) (*config.Service, error) {
	locked, err := config.LoadLocked(a.lockedFile)
	if err != nil {
		return nil, err
	}
	st := &store.Store{DB: a.db, Tenant: a.tenant, Clock: clock.System{}}
	if err := config.CheckLocked(ctx, st, locked, odin.Declaration()); err != nil {
		return nil, err
	}
	pub := &publish.Publisher{Store: st, Cache: a.cache, Sealer: a.sealer, Locked: locked, Products: a.products}
	documents, err := config.LoadDocuments(os.Getenv("ODIN_DOCUMENTS_FILE"))
	if err != nil {
		return nil, err
	}
	return &config.Service{Store: st, Publisher: pub, Cache: a.cache, Queue: a.queue, Documents: documents,
		Tests: &resources.Tester{Databases: a.traceDatabases(), Boot: resources.Boot{DB: a.db, Tenant: a.tenant, Cache: a.cache, Queue: a.queue, Sealer: a.sealer,
			DBURL: a.dbURL, CacheURL: a.cacheURL, QueueURL: a.queueURL, KeyURL: a.keyURL, KeyRole: a.keyRole}},
		AllowPrivate: func() bool { return odin.Settings.Bool("odin.net.allow_private") },
		BaseURL:      a.baseURL, Out: os.Stdout}, nil
}

// teller tells Vör what this copy of a service did.
func (a *app) teller() (*tell.Teller, error) {
	return tell.New(tell.Options{Service: product, Dir: a.vorDir, Address: cmp.Or(a.vorURL, a.baseURL), Audience: a.baseURL,
		Credential: send.TokenFile(a.vorTokenFile), Install: a.install, Most: func() int64 { return odin.Settings.Int("odin.ledger.waiting") }})
}

func (a *app) ledger(t ledger.Teller) ledger.Ledger {
	return ledger.Ledger{Teller: t, Installation: a.tenant}
}

// settings makes the config service ready and returns its background work.
func (a *app) settings(ctx context.Context) (*config.Service, []func(context.Context) error, error) {
	svc, err := a.configService(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := svc.Declare(ctx, odin.Declaration()); err != nil {
		return nil, nil, err
	}
	if err := svc.Begin(ctx); err != nil {
		return nil, nil, err
	}
	return svc, []func(context.Context) error{
		func(ctx context.Context) error { svc.Publisher.Run(ctx); return nil },
		func(ctx context.Context) error {
			return a.queue.Consume(ctx, "EVENTS", "odin-config-declared", []string{config.Declared}, svc.Handle)
		},
		func(ctx context.Context) error {
			return a.queue.Consume(ctx, "EVENTS", "odin-config-owner", []string{config.MemberChanged}, svc.HandleMember)
		},
		func(ctx context.Context) error { a.keepExpiring(ctx); return nil },
	}, nil
}

// NewSetupCode replaces the setup code of a fresh installation and prints the new one, for an operator who lost it.
func NewSetupCode(ctx context.Context) error {
	a, err := start(ctx)
	if err != nil {
		return err
	}
	defer a.close()
	st := &store.Store{DB: a.db, Tenant: a.tenant, Clock: clock.System{}}
	svc := &config.Service{Store: st, Publisher: &publish.Publisher{Store: st, Cache: a.cache, Products: a.products}, Out: os.Stdout}
	return svc.NewSetupCode(ctx)
}

// Setup does a first installation from the file, beside the running services. On an installed system it changes
// nothing.
func Setup(ctx context.Context, file string) error {
	plan, err := config.LoadPlan(file)
	if err != nil {
		return err
	}
	a, err := start(ctx)
	if err != nil {
		return err
	}
	defer a.close()
	svc, err := a.configService(ctx)
	if err != nil {
		return err
	}
	return svc.Setup(ctx, plan)
}

// Run serves one service until ctx ends.
func Run(ctx context.Context, service string) error {
	a, err := start(ctx)
	if err != nil {
		return err
	}
	defer a.close()
	behind, err := migrate.Behind(ctx, a.db, product, a.files)
	if err != nil {
		return err
	}
	if behind {
		return errors.New("app: the tables are behind this program; run migrate first")
	}
	var (
		svc  *config.Service
		work []func(context.Context) error
	)
	metrics := &httpx.Metrics{}
	var routes *authz.Router
	switch service {
	case "config":
		if svc, work, err = a.settings(ctx); err != nil {
			return err
		}
		teller, err := a.teller()
		if err != nil {
			return err
		}
		defer func() { _ = teller.Close() }()
		svc.Ledger = a.ledger(teller)
		work = append(work, func(ctx context.Context) error { teller.Run(ctx); return nil })
		routes = config.Routes(a.deps(), svc)
	case "events":
		teller, err := a.teller()
		if err != nil {
			return err
		}
		defer func() { _ = teller.Close() }()
		var stop func()
		routes, work, stop = a.record(metrics, a.ledger(teller))
		defer stop()
		work = append(work, func(ctx context.Context) error { teller.Run(ctx); return nil })
	default:
		routes = config.Routes(a.deps(), nil)
		if service == "mail" {
			work = a.mail(metrics)
		}
	}
	// The services that read settings follow them, and are not ready before they have read them.
	var read func() bool
	if service == "config" || service == "events" || service == "mail" {
		if err := odin.Settings.OpenWith(a.sealer).Start(ctx, a.cache, a.queue); err != nil {
			return err
		}
		read = odin.Settings.Ready
	}
	work = append(work, func(ctx context.Context) error {
		version.Report(ctx, a.cache, product, service, ids.New("cpy"), a.serving.Load)
		return nil
	})
	return a.serve(ctx, routes, metrics, work, read)
}

// record makes the events service, before the settings are started, and returns its routes, its background work
// and what ends it. A trace store that is down does not make the service unready: the events wait in the queue.
// One that answers and lacks the files does.
func (a *app) record(metrics *httpx.Metrics, told ledger.Ledger) (*authz.Router, []func(context.Context) error, func()) {
	svc := events.New(a.tenant, a.name.Database(product), odin.Settings, a.cache)
	trace := migrate.NewTraceStore(a.name, product, a.files, odin.Settings, a.cache)
	a.traceBehind = trace.Behind
	metrics.Gauge("odin_trace_store_ready", func() float64 {
		if trace.Ready() {
			return 1
		}
		return 0
	})
	metrics.Gauge("odin_events_malformed_total", func() float64 { return float64(svc.Malformed()) })
	hooks := &events.Hooks{Store: &store.Store{DB: a.db, Tenant: a.tenant, Clock: clock.System{}}, Queue: a.queue,
		Cache: a.cache, Sealer: a.sealer, Settings: odin.Settings, Clock: clock.System{}}
	waiting := &outbox.Keeper{}
	metrics.Gauge("odin_events_waiting", waiting.Waiting)
	for n, name := range []string{"odin_webhook_delivered_total", "odin_webhook_failed_total", "odin_webhook_dropped_total"} {
		metrics.Gauge(name, func() float64 {
			delivered, failed, dropped := hooks.Counts()
			return []float64{delivered, failed, dropped}[n]
		})
	}
	alerts := &events.Alerts{Store: hooks.Store, Queue: a.queue, Cache: a.cache, Settings: odin.Settings,
		Clock: clock.System{}, BaseURL: a.baseURL, Ledger: told}
	releases := &events.Releases{Ledger: told, Products: a.products}
	routes := events.Routes(a.deps(), svc)
	hooks.Routes(routes)
	alerts.Routes(routes)
	return routes, []func(context.Context) error{
		func(ctx context.Context) error {
			return hooks.Fan(ctx, a.queue, events.FanConsumer, nil, odin.Settings.Ready)
		},
		func(ctx context.Context) error {
			// Before the settings are read, whether a private address may be called is not known.
			for !odin.Settings.Ready() {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(time.Second):
				}
			}
			return hooks.Deliver(ctx, a.queue, events.WorkStream, events.DeliverConsumer)
		},
		func(ctx context.Context) error { hooks.KeepDisabling(ctx); return nil },
		func(ctx context.Context) error { waiting.Keep(ctx, hooks.Store, a.queue); return nil },
		func(ctx context.Context) error {
			return alerts.Run(ctx, a.queue, events.AlertConsumer, events.AlertSubjects, odin.Settings.Ready)
		},
		func(ctx context.Context) error {
			return releases.Run(ctx, a.queue, events.ReleaseConsumer, odin.Settings.Ready)
		},
		func(ctx context.Context) error { trace.Keep(ctx); return nil },
		func(ctx context.Context) error {
			return svc.Record(ctx, a.queue, events.Consumer, nil, trace.Ready)
		},
		func(ctx context.Context) error { svc.KeepTTL(ctx, trace.Ready); return nil },
	}, svc.Close
}

// mail makes the mail service and returns its background work.
func (a *app) mail(metrics *httpx.Metrics) []func(context.Context) error {
	svc := &mail.Service{Cache: a.cache, Queue: a.queue, Sealer: a.sealer, Settings: odin.Settings, Clock: clock.System{},
		BaseURL: a.baseURL, Front: map[string]string{"draupnir": os.Getenv("ODIN_DRAUPNIR_INTERNAL_URL"),
			"yggdrasil": os.Getenv("ODIN_YGGDRASIL_INTERNAL_URL")},
		Off: func(front string) bool { return !slices.Contains(a.products, front) }}
	total := func(n int) func() float64 {
		return func() float64 {
			sent, retried, fallbacks, _, _ := svc.Counts()
			return []float64{sent, retried, fallbacks}[n]
		}
	}
	metrics.Gauge("odin_mail_sent_total", total(0))
	metrics.Gauge("odin_mail_retried_total", total(1))
	metrics.Gauge("odin_mail_template_fallback_total", total(2))
	metrics.Split("odin_mail_dropped_total", "reason", func() map[string]float64 {
		_, _, _, dropped, _ := svc.Counts()
		return dropped
	})
	metrics.Split("odin_mail_failed_total", "reason", func() map[string]float64 {
		_, _, _, _, failed := svc.Counts()
		return failed
	})
	return []func(context.Context) error{func(ctx context.Context) error {
		return svc.Run(ctx, a.queue, mail.Source{}, odin.Settings.Ready)
	}}
}

// serve listens and runs the background work until ctx ends, then drains.
func (a *app) serve(ctx context.Context, routes *authz.Router, metrics *httpx.Metrics,
	work []func(context.Context) error, read func() bool) error {
	var ready, stopping atomic.Bool
	ready.Store(a.ready(ctx))
	// What /readyz last answered is what this copy says of itself to an upgrade.
	a.serving.Store(ready.Load() && (read == nil || read()))

	internal := http.NewServeMux()
	internal.Handle("/", metrics.Count(routes.Internal()))
	internal.Handle("GET /metrics", metrics)
	internal.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	internal.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() || stopping.Load() || (read != nil && !read()) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	var servers []*http.Server
	failed := make(chan error, 2+len(work))
	defer func() {
		for _, s := range servers {
			_ = s.Close()
		}
	}()
	for _, s := range []*http.Server{
		{Addr: a.httpAddr, Handler: metrics.Count(routes.Public()), ReadHeaderTimeout: 5 * time.Second},
		{Addr: a.internalAddr, Handler: internal, ReadHeaderTimeout: 5 * time.Second},
	} {
		l, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return err
		}
		servers = append(servers, s)
		go func() {
			if err := s.Serve(l); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}

	// Background work outlives ctx: it is cancelled after the running requests have ended.
	background, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	for _, f := range work {
		running.Go(func() {
			if err := f(background); err != nil && background.Err() == nil {
				failed <- err
			}
		})
	}

	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for serving := true; serving; {
		select {
		case <-tick.C:
			ready.Store(a.ready(ctx))
			a.serving.Store(ready.Load() && (read == nil || read()))
		case err := <-failed:
			return err
		case <-ctx.Done():
			serving = false
		}
	}

	stopping.Store(true)
	a.serving.Store(false)
	time.Sleep(drainFor) // the entry stops sending requests here once /readyz fails
	end, stop := context.WithTimeout(context.Background(), finishIn)
	defer stop()
	var (
		wg     sync.WaitGroup
		faults = make([]error, len(servers))
	)
	for i, s := range servers {
		wg.Go(func() { faults[i] = s.Shutdown(end) })
	}
	wg.Wait()
	return errors.Join(faults...)
}
