//go:build integration

package config_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/app"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

type rig struct {
	env   *testkit.Env
	db    *rq.DB
	cache cache.Client
	store *store.Store
	pub   *publish.Publisher
	svc   *config.Service
}

func tables(t *testing.T, db *rq.DB) []string {
	t.Helper()
	rows, err := db.Query(context.Background(), rq.Strong, rq.Stmt{SQL: "SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'odin!_%' ESCAPE '!'"})
	require.NoError(t, err)
	var out []string
	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		out = append(out, n)
	}
	return out
}

// setup makes Odin's tables. Afterwards it drops those it made, and from those that were there it removes only the
// rows of the test's tenant.
func setup(t *testing.T) *rig {
	t.Helper()
	e := testkit.Stack(t)
	r := &rig{env: e, db: e.DB(), cache: e.Cache()}
	before := tables(t, r.db)
	t.Cleanup(func() {
		for _, name := range tables(t, r.db) {
			s := rq.Stmt{SQL: "DROP TABLE " + name}
			if slices.Contains(before, name) {
				if name == "odin_schema_migration" {
					continue
				}
				s = rq.Stmt{SQL: "DELETE FROM " + name + " WHERE tenant_id = ?", Args: []any{e.Tenant}}
			}
			_, err := r.db.Exec(context.Background(), s)
			require.NoError(t, err)
		}
	})
	_, err := migrate.RQLite(context.Background(), r.db, "odin", odin.Migrations)
	require.NoError(t, err)
	r.store = &store.Store{DB: r.db, Tenant: e.Tenant, Clock: clock.System{}}
	r.pub = &publish.Publisher{Store: r.store, Cache: r.cache, Sealer: as(t, e, "odin")}
	r.svc = &config.Service{Store: r.store, Publisher: r.pub, Cache: r.cache}
	return r
}

// as signs in with one product's policy, which dev/init/keyservice.sh made.
func as(t *testing.T, e *testkit.Env, product string) *sealer.Sealer {
	t.Helper()
	root, err := os.ReadFile(e.KeyServiceTokenFile())
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"policies": []string{"odin-" + product}, "ttl": "5m"})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, e.Var("ODIN_KEYSERVICE_URL")+"/v1/auth/token/create", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("X-Vault-Token", strings.TrimSpace(string(root)))
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var a struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&a))
	require.True(t, a.Auth.Token != "", "no token for the policy")
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(a.Auth.Token), 0o600))
	s, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), file, e.Name())
	require.NoError(t, err)
	return s
}

// keep puts a key of the cache back as it was before the test.
func keep(t *testing.T, c cache.Client, key string) {
	t.Helper()
	ctx := context.Background()
	was, found, err := c.Get(ctx, key)
	require.NoError(t, err)
	got, err := c.Run(ctx, cache.NewScript("return redis.call('PTTL', KEYS[1])"), []string{key})
	require.NoError(t, err)
	left := got.(int64)
	t.Cleanup(func() {
		if found {
			require.NoError(t, c.Set(ctx, key, was, time.Duration(max(left, 0))*time.Millisecond))
		} else {
			require.NoError(t, c.Del(ctx, key))
		}
	})
	require.NoError(t, c.Del(ctx, key))
}

// product is a name no other test has, and its keys of the cache are removed afterwards.
func (r *rig) product(t *testing.T) string {
	t.Helper()
	b := []byte("tttttttttttt")
	_, err := rand.Read(b[1:])
	require.NoError(t, err)
	for i := 1; i < len(b); i++ {
		b[i] = 'a' + b[i]%26
	}
	r.keepProduct(t, string(b))
	return string(b)
}

func (r *rig) keepProduct(t *testing.T, p string) {
	t.Helper()
	keep(t, r.cache, publish.EntryKey(p))
	keep(t, r.cache, cache.Key("odin", "declared", p))
	if p == "odin" {
		keep(t, r.cache, publish.BrandKey)
		keep(t, r.cache, publish.PortalKey)
		keep(t, r.cache, publish.ProductsKey)
	}
}

func def(name, typ, value string) domain.Def {
	return domain.Def{Name: name, Type: typ, Default: json.RawMessage(value), WriteRole: "admin"}
}

type entry struct {
	V       int   `json:"v"`
	Version int64 `json:"version"`
	Values  map[string]struct {
		Value   json.RawMessage `json:"value"`
		Version int64           `json:"version"`
	} `json:"values"`
}

func (r *rig) entry(t *testing.T, product string) (entry, string) {
	t.Helper()
	raw, ok, err := r.cache.Get(context.Background(), publish.EntryKey(product))
	require.NoError(t, err)
	require.True(t, ok, "no entry")
	var e entry
	require.NoError(t, json.Unmarshal([]byte(raw), &e))
	return e, raw
}

func TestDeclare_ReplacesDefs_KeepsValues(t *testing.T) {
	r, ctx := setup(t), context.Background()
	p := r.product(t)
	a, b, c := p+".a", p+".b", p+".c"
	first := domain.Declaration{Product: p, Release: "0.1.0", Resources: []string{"mail"},
		Settings:    []domain.Def{def(a, "number", "1"), def(b, "bool", "true")},
		Constraints: []domain.Constraint{{Kind: domain.AtLeastOneTrue, Names: []string{b}}}}
	require.NoError(t, r.svc.Declare(ctx, first))
	require.NoError(t, r.svc.Declare(ctx, first), "a declaration may come twice")
	_, err := r.store.Put(ctx, a, "7", "usr_x", 0)
	require.NoError(t, err)
	row, err := r.store.Put(ctx, a, "7", "usr_x", 0)
	require.NoError(t, err, "a write sent twice is one write")
	require.EqualValues(t, 1, row.Version)
	_, err = r.store.Put(ctx, a, "8", "usr_x", 0)
	require.True(t, errs.Is(err, "version_conflict"))
	_, err = r.store.Put(ctx, b, "false", "usr_x", 0)
	require.NoError(t, err)

	require.NoError(t, r.svc.Declare(ctx, domain.Declaration{Product: p, Release: "0.2.0",
		Settings: []domain.Def{def(a, "number", "2"), def(c, "text", `"new"`)}}))
	defs, err := r.store.Definitions(ctx, p)
	require.NoError(t, err)
	require.Len(t, defs, 2)
	require.Equal(t, "2", string(defs[0].Default))
	for _, gone := range []func() (int, error){
		func() (int, error) { l, err := r.store.Constraints(ctx, p); return len(l), err },
		func() (int, error) { l, err := r.store.Needs(ctx, p); return len(l), err },
	} {
		n, err := gone()
		require.NoError(t, err)
		require.Zero(t, n)
	}
	rows, err := r.store.Values(ctx)
	require.NoError(t, err)
	require.Equal(t, "false", rows[b].Value, "the value of a setting that is gone is kept")
	got, _ := r.entry(t, p)
	require.Equal(t, "7", string(got.Values[a].Value))
	require.NotContains(t, got.Values, b)
	require.Equal(t, `"new"`, string(got.Values[c].Value))
}

func TestDeclare_OlderReleaseIgnored(t *testing.T) {
	r, ctx := setup(t), context.Background()
	p := r.product(t)
	declare := func(release, value string) {
		require.NoError(t, r.svc.Declare(ctx, domain.Declaration{Product: p, Release: release,
			Settings: []domain.Def{def(p+".a", "number", value)}}))
	}
	now := func() string { got, _ := r.entry(t, p); return string(got.Values[p+".a"].Value) }
	declare("0.10.0", "1")
	declare("0.9.9", "2")
	require.Equal(t, "1", now())
	defs, err := r.store.Definitions(ctx, p)
	require.NoError(t, err)
	require.Equal(t, "1", string(defs[0].Default))
	declare("0.10.0", "3")
	require.Equal(t, "3", now())
	declare("0.10.1", "4")
	require.Equal(t, "4", now())
}

func TestEntry_Precedence(t *testing.T) {
	r, ctx := setup(t), context.Background()
	p := r.product(t)
	locked, row, none := p+".locked", p+".row", p+".none"
	r.pub.Locked = publish.Locked{locked: json.RawMessage("30")}
	require.NoError(t, r.svc.Declare(ctx, domain.Declaration{Product: p, Release: "1.0.0",
		Settings: []domain.Def{def(locked, "number", "10"), def(row, "number", "10"), def(none, "number", "10")}}))
	for _, name := range []string{locked, row} {
		_, err := r.store.Put(ctx, name, "20", "usr_x", 0)
		require.NoError(t, err)
	}
	_, err := r.store.Put(ctx, row, "21", "usr_x", 1)
	require.NoError(t, err)
	require.NoError(t, r.pub.Publish(ctx, p))
	got, _ := r.entry(t, p)
	require.Equal(t, publish.Form, got.V)
	require.EqualValues(t, 2, got.Version)
	require.Equal(t, "30", string(got.Values[locked].Value))
	require.Equal(t, "21", string(got.Values[row].Value))
	require.EqualValues(t, 2, got.Values[row].Version)
	require.Equal(t, "10", string(got.Values[none].Value))
}

func TestSecret_ResealedForProduct(t *testing.T) {
	r, ctx := setup(t), context.Background()
	r.keepProduct(t, "huginn")
	var log bytes.Buffer
	logx.Setup(&log, "odin", true)
	t.Cleanup(func() { logx.Setup(os.Stdout, "odin", false) })
	name, unset := "huginn.test.token", "huginn.test.unset"
	require.NoError(t, r.svc.Declare(ctx, domain.Declaration{Product: "huginn", Release: "1.0.0",
		Settings: []domain.Def{def(name, "secret", "null"), def(unset, "secret", "null")}}))
	plain := "plain-" + r.env.Tenant
	stored, err := r.pub.SealSecret(ctx, name, []byte(plain))
	require.NoError(t, err)
	require.NotContains(t, stored, plain)
	_, err = r.store.Put(ctx, name, stored, "usr_x", 0)
	require.NoError(t, err)
	require.NoError(t, r.pub.Publish(ctx, "huginn"))

	got, raw := r.entry(t, "huginn")
	require.NotContains(t, raw, plain)
	require.Equal(t, "null", string(got.Values[unset].Value))
	var sealed publish.Sealed
	require.NoError(t, json.Unmarshal(got.Values[name].Value, &sealed))
	opened, err := as(t, r.env, "huginn").Open(ctx, "odin-huginn-settings", sealed.Sealed, "settings/"+name)
	require.NoError(t, err)
	require.True(t, string(opened) == plain, "the entry does not open to the value")
	_, err = as(t, r.env, "saga").Open(ctx, "odin-huginn-settings", sealed.Sealed, "settings/"+name)
	require.ErrorIs(t, err, sealer.ErrRefused)

	require.NoError(t, r.pub.Publish(ctx, "huginn"))
	_, again := r.entry(t, "huginn")
	require.Equal(t, raw, again, "the sealed value is kept, not made again")

	// Removed and written again, the row is at version 1 once more and must not be answered from memory.
	require.NoError(t, r.store.Delete(ctx, name, 1))
	stored, err = r.pub.SealSecret(ctx, name, []byte("second"))
	require.NoError(t, err)
	_, err = r.store.Put(ctx, name, stored, "usr_x", 0)
	require.NoError(t, err)
	require.NoError(t, r.pub.Publish(ctx, "huginn"))
	got, _ = r.entry(t, "huginn")
	require.NoError(t, json.Unmarshal(got.Values[name].Value, &sealed))
	opened, err = as(t, r.env, "huginn").Open(ctx, "odin-huginn-settings", sealed.Sealed, "settings/"+name)
	require.NoError(t, err)
	require.Equal(t, "second", string(opened))
	require.NotContains(t, log.String(), plain)
}

// env gives a program the stack's addresses, the test's tenant and ports of its own.
func env(t *testing.T, e *testkit.Env, locked string) {
	t.Helper()
	for _, n := range []string{"ODIN_BASE_URL", "ODIN_ODIN_DB_URL", "ODIN_CACHE_URL", "ODIN_QUEUE_URL", "ODIN_KEYSERVICE_URL"} {
		t.Setenv(n, e.Var(n))
	}
	t.Setenv("ODIN_TENANT_ID", e.Tenant)
	t.Setenv("ODIN_NAME", e.Name().String())
	t.Setenv("ODIN_KEYSERVICE_TOKEN_FILE", e.KeyServiceTokenFile())
	t.Setenv("ODIN_HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("ODIN_INTERNAL_ADDR", "127.0.0.1:0")
	path := filepath.Join(t.TempDir(), "locked.json")
	require.NoError(t, os.WriteFile(path, []byte(locked), 0o600))
	t.Setenv("ODIN_LOCKED_SETTINGS_FILE", path)
}

func TestLockedFile_WrongValueStopsStart(t *testing.T) {
	r, ctx := setup(t), context.Background()
	r.keepProduct(t, "odin")
	// Another product's setting: only the check at start can see this one.
	p := r.product(t)
	require.NoError(t, r.svc.Declare(ctx, domain.Declaration{Product: p, Release: "1.0.0",
		Settings:    []domain.Def{def(p+".a", "bool", "true")},
		Constraints: []domain.Constraint{{Kind: domain.AtLeastOneTrue, Names: []string{p + ".a"}}}}))
	for locked, name := range map[string]string{
		`{"` + p + `.a": "hunter2"}`:                   p + ".a",
		`{"` + p + `.a": false}`:                       p + ".a",
		`{"odin.events.keep_days": 5}`:                 "odin.events.keep_days",
		`{"odin.brand.color": "hunter2"}`:              "odin.brand.color",
		`{"odin.resource.mail.password": ["hunter2"]}`: "odin.resource.mail.password",
	} {
		env(t, r.env, locked)
		// A start that went on would serve until the context ends and then answer no error.
		limit, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := app.Run(limit, "config")
		cancel()
		require.Error(t, err, name)
		require.Contains(t, err.Error(), name)
		require.NotContains(t, err.Error(), "hunter2")
		_, ok, err := r.cache.Get(ctx, publish.EntryKey("odin"))
		require.NoError(t, err)
		require.False(t, ok, "nothing is published before the file is checked")
	}
}

// streams makes the queue's streams and, after the test, removes what the test added to the queue.
func streams(t *testing.T, e *testkit.Env, subject string) {
	t.Helper()
	ctx := context.Background()
	nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	var made []string
	for _, s := range queue.Streams {
		if _, err := js.Stream(ctx, s.Name); err != nil {
			require.ErrorIs(t, err, jetstream.ErrStreamNotFound)
			made = append(made, s.Name)
		}
	}
	consumers := []string{"odin-config-declared", "odin-config-owner"}
	had := map[string]bool{}
	for _, c := range consumers {
		_, err = js.Consumer(ctx, "EVENTS", c)
		had[c] = err == nil
	}
	t.Cleanup(func() {
		if s, err := js.Stream(ctx, "EVENTS"); err == nil {
			require.NoError(t, s.Purge(ctx, jetstream.WithPurgeSubject(subject)))
			for _, c := range consumers {
				if !had[c] {
					_ = s.DeleteConsumer(ctx, c)
				}
			}
		}
		for _, name := range made {
			// A stream that waits for the name of its product was never made here.
			if err := js.DeleteStream(ctx, name); !errors.Is(err, jetstream.ErrStreamNotFound) {
				require.NoError(t, err)
			}
		}
	})
	require.NoError(t, e.Queue().EnsureStreams(ctx, install.Products...))
}

func TestRun_TakesADeclarationFromTheQueue(t *testing.T) {
	r, ctx := setup(t), context.Background()
	r.keepProduct(t, "odin")
	keep(t, r.cache, cache.Key("odin", "lock", "publish"))
	// The stream of events takes only the products' own subjects.
	p := "muninn"
	r.keepProduct(t, p)
	subject := "odin." + p + ".settings.declared"
	streams(t, r.env, subject)
	env(t, r.env, `{"odin.events.keep_days": 90}`)

	running, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.Run(running, "config") }()
	defer func() {
		cancel()
		require.NoError(t, <-done)
	}()
	published := func(product string) func() bool {
		return func() bool { _, ok, err := r.cache.Get(ctx, publish.EntryKey(product)); return err == nil && ok }
	}
	require.Eventually(t, published("odin"), 10*time.Second, 50*time.Millisecond)
	got, _ := r.entry(t, "odin")
	require.Equal(t, "90", string(got.Values["odin.events.keep_days"].Value))

	require.NoError(t, r.env.Queue().Publish(ctx, subject, queue.Actor{}, domain.Declaration{Product: p, Release: "1.0.0",
		Settings: []domain.Def{def(p+".a", "bool", "true")}, Resources: []string{"mail"}}))
	require.Eventually(t, published(p), 20*time.Second, 50*time.Millisecond)
	got, _ = r.entry(t, p)
	require.Equal(t, "true", string(got.Values[p+".a"].Value))
	require.Equal(t, "587", string(got.Values["odin.resource.mail.port"].Value), "the resource it needs is in its entry")
	require.NotContains(t, got.Values, "odin.resource.trace_store.endpoint")
}
