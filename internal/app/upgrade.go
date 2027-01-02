package app

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/internal/upgrade"
	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/migrate"
	products "github.com/iRavenIO/odin/pkg/product"
)

const objectStore = "odin.resource.object_store."

// Upgrade runs one step of the upgrade job. It does not check the installed release as the services do: the step
// check must be able to say which release to install first.
func Upgrade(ctx context.Context, step string, oldCopiesChecked bool) error {
	b, err := readBoot()
	if err != nil {
		return err
	}
	a, err := open(b)
	if err != nil {
		return err
	}
	defer a.close()
	locked, err := config.LoadLocked(a.lockedFile)
	if err != nil {
		return err
	}
	st := &store.Store{DB: a.db, Tenant: a.tenant, Clock: clock.System{}}
	pub := &publish.Publisher{Store: st, Cache: a.cache, Sealer: a.sealer, Locked: locked, Products: a.products}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var follow sync.Once
	var followed error
	job := &upgrade.Job{Rows: st, Cache: a.cache, Queue: a.queue, Publish: pub.Install, Products: a.products, Image: os.Getenv("ODIN_IMAGE_DIGEST"),
		Database: a.db.Backup, Out: os.Stdout, Look: 2 * time.Second, Hold: time.Minute, OldCopiesChecked: oldCopiesChecked, WaitLimit: 30 * time.Minute, Now: time.Now,
		Pending: func(ctx context.Context) (bool, error) { return migrate.Behind(ctx, a.db, product, a.files) },
		Objects: func(context.Context) (upgrade.Objects, error) {
			follow.Do(func() { followed = odin.Settings.OpenWith(a.sealer).Start(ctx, a.cache, a.queue) })
			if followed != nil {
				return nil, followed
			}
			return a.objects(ctx)
		}}
	job.Traced = func(ctx context.Context) (map[string]int, bool, error) {
		follow.Do(func() { followed = odin.Settings.OpenWith(a.sealer).Start(ctx, a.cache, a.queue) })
		if followed != nil {
			return nil, false, followed
		}
		if err := awaitSettings(ctx); err != nil {
			return nil, false, err
		}
		out := map[string]int{}
		for _, p := range products.Names(func(p products.Product) bool { return p.Judged && p.Traces }) {
			n, err := migrate.NewTraceStore(a.name, p, a.files, odin.Settings.OpenWith(a.sealer), a.cache).Applied(ctx)
			if errors.Is(err, migrate.ErrNoTraceStore) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			out[p] = n
		}
		return out, true, nil
	}
	return job.Run(ctx, step)
}

// awaitSettings waits until the published settings are read.
func awaitSettings(ctx context.Context) error {
	for end := time.Now().Add(30 * time.Second); !odin.Settings.Ready(); {
		if time.Now().After(end) {
			return errors.New("app: the settings are not published; is the config service running?")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

// objects opens the object store that the settings name.
func (a *app) objects(ctx context.Context) (*blob.Store, error) {
	if err := awaitSettings(ctx); err != nil {
		return nil, err
	}
	secret, err := odin.Settings.Secret(ctx, objectStore+"secret_key")
	if err != nil {
		return nil, errors.New("app: the key of the object store cannot be read")
	}
	defer clear(secret)
	text := func(name string) string { return odin.Settings.Text(objectStore + name) }
	return blob.Open(blob.Config{Endpoint: text("endpoint"), Region: text("region"), Bucket: text("bucket"),
		AccessKey: text("access_key"), SecretKey: string(secret), Tenant: a.tenant, Product: product,
		VirtualHost: !odin.Settings.Bool(objectStore + "path_style")})
}

// expireEvery is how often old copies are looked for.
const expireEvery = 6 * time.Hour

// keepExpiring removes the copies of earlier upgrades that are past their time, until ctx ends.
func (a *app) keepExpiring(ctx context.Context) {
	tick := time.NewTicker(expireEvery)
	defer tick.Stop()
	st := &store.Store{DB: a.db, Tenant: a.tenant, Clock: clock.System{}}
	for {
		if err := a.expire(ctx, st); err != nil && ctx.Err() == nil {
			logx.Event(ctx, "upgrade.backups_not_expired", logx.ErrorKind("object_store"))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *app) expire(ctx context.Context, st *store.Store) error {
	row, found, err := st.Installation(ctx)
	if err != nil || !found || row.State != install.Installed {
		return err // before the setup has ended there is no object store and no copy
	}
	objects, err := a.objects(ctx)
	if err != nil {
		return err
	}
	return upgrade.Expire(ctx, objects, row, time.Now())
}
