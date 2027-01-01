//go:build integration

package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

var codeLine = regexp.MustCompile(`(?m)^odin setup code: ((?:[2-9A-HJ-NP-Z]{4}-){4}[2-9A-HJ-NP-Z]{4})$`)

// keepInstall gives the test an empty odin_install. The table holds one row for the whole database, so the row
// that was there is put back after the test, and the tests that use the table run one after the other.
func keepInstall(t *testing.T, r *rig) {
	t.Helper()
	ctx := context.Background()
	const columns = "tenant_id, id, state, setup_code_hash, setup_code_used_at, steps, version, upgrading_to, " +
		"created_at, updated_at, installed_at"
	rows, err := r.db.Query(ctx, rq.Strong, rq.Stmt{SQL: "SELECT " + columns + " FROM odin_install"})
	require.NoError(t, err)
	var was []any
	if rows.Next() {
		var tenant, state, steps, version, upgrading string
		var id, created, updated int64
		var hash *string
		var used, installed *int64
		require.NoError(t, rows.Scan(&tenant, &id, &state, &hash, &used, &steps, &version, &upgrading, &created, &updated, &installed))
		was = []any{tenant, id, state, hash, used, steps, version, upgrading, created, updated, installed}
	}
	drop := func() {
		_, err := r.db.Exec(ctx, rq.Stmt{SQL: "DELETE FROM odin_install"})
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		drop()
		if was != nil {
			for i, v := range was {
				switch p := v.(type) {
				case *string:
					if was[i] = nil; p != nil {
						was[i] = *p
					}
				case *int64:
					if was[i] = nil; p != nil {
						was[i] = *p
					}
				}
			}
			_, err := r.db.Exec(ctx, rq.Stmt{SQL: "INSERT INTO odin_install (" + columns + ") VALUES (?,?,?,?,?,?,?,?,?,?,?)", Args: was})
			require.NoError(t, err)
		}
	})
	drop()
}

type installer struct {
	*web
	out    *bytes.Buffer
	sent   *testkit.FakeQueue
	reader *install.Reader
}

// newInstaller is the service over the stack, with no installation yet.
func newInstaller(t *testing.T) *installer {
	t.Helper()
	w := newWeb(t)
	keepInstall(t, w.rig)
	keep(t, w.cache, publish.InstallKey)
	i := &installer{web: w, out: &bytes.Buffer{}, sent: testkit.Queue(w.env.Tenant, testkit.Clock(time.Now())),
		reader: install.NewReader(w.cache, clock.System{})}
	w.svc.Queue, w.svc.Out, w.svc.BaseURL = i.sent, i.out, w.url
	w.svc.Tests = &resources.Tester{Boot: resources.Boot{Tenant: w.env.Tenant, Sealer: as(t, w.env, "odin")}}
	return i
}

// begun also has the row, and gives its setup code.
func begun(t *testing.T) (*installer, string) {
	t.Helper()
	i := newInstaller(t)
	require.NoError(t, i.svc.Begin(context.Background()))
	m := codeLine.FindStringSubmatch(i.out.String())
	require.NotNil(t, m, "no line with the code")
	return i, m[1]
}

func (i *installer) row(t *testing.T) store.Installation {
	t.Helper()
	row, ok, err := i.store.Installation(context.Background())
	require.NoError(t, err)
	require.True(t, ok)
	return row
}

func (i *installer) entryText(t *testing.T) string {
	t.Helper()
	raw, _, err := i.cache.Get(context.Background(), publish.InstallKey)
	require.NoError(t, err)
	return raw
}

func (i *installer) published(t *testing.T) install.Published {
	t.Helper()
	var p install.Published
	require.NoError(t, json.Unmarshal([]byte(i.entryText(t)), &p))
	return p
}

func member(t *testing.T, tenant, role string) queue.Message {
	t.Helper()
	m, err := queue.Envelope(tenant, config.MemberChanged, queue.Actor{}, map[string]string{
		"user": "usr_01aaaaaaaaaaaaaaaaaaaaaaaa", "role": role, "by": ""}, time.Now())
	require.NoError(t, err)
	return m
}

func (i *installer) takeOwner(t *testing.T) {
	t.Helper()
	require.NoError(t, i.svc.HandleMember(context.Background(), member(t, i.env.Tenant, "owner")))
}

type reply struct {
	Status          int
	Body            string
	Header          http.Header
	State           string                 `json:"state"`
	Steps           map[string]config.Step `json:"steps"`
	RequiredMissing []string               `json:"required_missing"`
	Error           struct {
		Code    string `json:"code"`
		Details struct {
			Missing []string `json:"missing"`
			Cause   string   `json:"cause"`
		} `json:"details"`
	} `json:"error"`
}

func (i *installer) ask(t *testing.T, credential, method, path, body string) reply {
	t.Helper()
	res := i.send(t, credential, method, path, body)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	var a reply
	require.NoError(t, json.Unmarshal(b, &a), "status %d: %s", res.StatusCode, b)
	a.Status, a.Body, a.Header = res.StatusCode, string(b), res.Header
	return a
}

func (i *installer) finish(t *testing.T) reply {
	t.Helper()
	return i.ask(t, i.owner, "POST", "/odin/v1/install/finish", "")
}

func (i *installer) steps(t *testing.T) map[string]config.Step {
	t.Helper()
	a := i.ask(t, i.owner, "GET", "/odin/v1/install", "")
	require.Equal(t, 200, a.Status, a.Body)
	return a.Steps
}

// The rows a saved resource and a chosen capture leave.
var saved = map[string]string{
	"odin.resource.object_store.endpoint": `"https://s3.example.org"`, "odin.resource.object_store.bucket": `"b"`,
	"odin.resource.object_store.access_key": `"a"`, "odin.resource.object_store.secret_key": `{"sealed":"x"}`,
	"odin.resource.trace_store.endpoint": `"ch.example.org:9440"`, "odin.resource.trace_store.database": `"odin"`,
	"saga.capture": `"facts"`,
}

var stepRows = map[string][]string{
	"object_store": {"odin.resource.object_store.endpoint", "odin.resource.object_store.bucket",
		"odin.resource.object_store.access_key", "odin.resource.object_store.secret_key"},
	"trace_store": {"odin.resource.trace_store.endpoint", "odin.resource.trace_store.database"},
	"capture":     {"saga.capture"},
}

func (i *installer) set(t *testing.T, name, value string) {
	t.Helper()
	row, _, err := i.store.Value(context.Background(), name)
	require.NoError(t, err)
	_, err = i.store.Put(context.Background(), name, value, "usr_test", row.Version)
	require.NoError(t, err)
}

func (i *installer) unset(t *testing.T, name string) {
	t.Helper()
	_, err := i.db.Exec(context.Background(), rq.Stmt{SQL: "DELETE FROM odin_setting WHERE tenant_id = ? AND name = ?",
		Args: []any{i.env.Tenant, name}})
	require.NoError(t, err)
}

func (i *installer) mark(t *testing.T, name string, done bool) {
	t.Helper()
	require.NoError(t, i.store.Mark(context.Background(), name, done))
}

// ready does every required step but the one named.
func (i *installer) ready(t *testing.T, but string) {
	t.Helper()
	if but != "owner" {
		i.takeOwner(t)
	}
	for step, fact := range map[string][]string{"base_address": {"base_address"},
		"key_service": {"key_service_test", "key_service_warning"}, "brand": {"brand"}} {
		for _, name := range fact {
			i.mark(t, name, step != but)
		}
	}
	for step, names := range stepRows {
		for _, name := range names {
			if step == but {
				i.unset(t, name)
			} else {
				i.set(t, name, saved[name])
			}
		}
	}
}

func TestSetupCode_PrintedOnce_TwoCopies(t *testing.T) {
	i, ctx := newInstaller(t), context.Background()
	for range 5 {
		_, err := i.db.Exec(ctx, rq.Stmt{SQL: "DELETE FROM odin_install"})
		require.NoError(t, err)
		var (
			out  [2]bytes.Buffer
			both sync.WaitGroup
			done sync.WaitGroup
			errs [2]error
		)
		both.Add(2)
		for n := range 2 {
			svc := &config.Service{Store: i.store, Publisher: &publish.Publisher{Store: i.store, Cache: i.cache},
				Cache: i.cache, Out: &out[n]}
			// Both found no row before either inserts one.
			svc.BeforeCreate(func() { both.Done(); both.Wait() })
			done.Go(func() { errs[n] = svc.Begin(ctx) })
		}
		done.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		printed := codeLine.FindAllStringSubmatch(out[0].String()+out[1].String(), -1)
		require.Len(t, printed, 1)
		require.Equal(t, "odin setup code: "+printed[0][1]+"\n", out[0].String()+out[1].String())
		require.True(t, i.reader.CheckSetupCode(ctx, printed[0][1]), "the printed code is not the one of the row")

		// A restart finds the fresh row: it prints nothing and the code stays.
		var again bytes.Buffer
		i.svc.Out = &again
		require.NoError(t, i.svc.Begin(ctx))
		require.Empty(t, again.String())
		require.True(t, i.reader.CheckSetupCode(ctx, printed[0][1]))
	}
}

func TestSetupCode_WorksOnce(t *testing.T) {
	i, first := begun(t)
	ctx := context.Background()
	require.True(t, i.reader.CheckSetupCode(ctx, first))
	i.out.Reset()
	require.NoError(t, i.svc.NewSetupCode(ctx))
	code := codeLine.FindStringSubmatch(i.out.String())[1]
	require.False(t, i.reader.CheckSetupCode(ctx, first), "a replaced code still works")
	require.True(t, i.reader.CheckSetupCode(ctx, code))

	answers := i.ask(t, "", "GET", "/odin/v1/install", "").Body + i.ask(t, i.owner, "GET", "/odin/v1/install", "").Body
	answers += i.entryText(t)
	i.takeOwner(t)
	require.False(t, i.reader.CheckSetupCode(ctx, code), "a used code still works")
	require.NotContains(t, i.entryText(t), "setup_code_hash")
	require.Empty(t, i.row(t).CodeHash)
	require.NotZero(t, i.row(t).CodeUsedAt)
	i.out.Reset()
	require.Error(t, i.svc.NewSetupCode(ctx))
	require.NoError(t, i.svc.Begin(ctx))
	require.Empty(t, i.out.String())

	// The code is nowhere but on its line.
	for _, m := range i.sent.Sent("") {
		answers += string(m.Data)
	}
	answers += i.entryText(t) + i.row(t).Steps
	testkit.AssertNoSecrets(t, []byte(answers+i.log.String()), first, code, strings.ReplaceAll(first, "-", ""),
		strings.ReplaceAll(code, "-", ""))
}

func TestOwnerEvent_MovesToSetup(t *testing.T) {
	i, code := begun(t)
	ctx := context.Background()
	other := member(t, i.env.Tenant, "owner")
	other.Type = "heimdall.user.deleted"
	nobody := member(t, i.env.Tenant, "owner")
	nobody.Data = json.RawMessage(`{"user":"","role":"owner"}`)
	broken := member(t, i.env.Tenant, "owner")
	broken.Data = json.RawMessage(`"owner"`)
	for _, m := range []queue.Message{member(t, i.env.Tenant, "admin"), member(t, i.env.Tenant, ""), other, nobody, broken} {
		require.NoError(t, i.svc.HandleMember(ctx, m))
	}
	require.Equal(t, "fresh", i.row(t).State)
	require.True(t, i.reader.CheckSetupCode(ctx, code))
	require.Empty(t, i.sent.Sent(""))

	first := member(t, i.env.Tenant, "owner")
	require.NoError(t, i.svc.HandleMember(ctx, first))
	require.Equal(t, "setup", i.row(t).State)
	require.Equal(t, "setup", i.published(t).State.State)
	require.True(t, i.steps(t)["owner"].Done)
	row := i.row(t)
	require.NoError(t, i.svc.HandleMember(ctx, first))
	require.NoError(t, i.svc.HandleMember(ctx, member(t, i.env.Tenant, "owner")))
	require.Equal(t, row, i.row(t))
	told := i.sent.Sent(config.InstallState)
	require.Len(t, told, 1)
	require.JSONEq(t, `{"state":"setup"}`, string(told[0].Data))
}

func TestOwnerEvent_ToldAfterAQueueThatWasDown(t *testing.T) {
	i, _ := begun(t)
	m := member(t, i.env.Tenant, "owner")
	i.sent.SetDown(true)
	require.Error(t, i.svc.HandleMember(context.Background(), m))
	i.sent.SetDown(false)
	require.NoError(t, i.svc.HandleMember(context.Background(), m))
	require.NoError(t, i.svc.HandleMember(context.Background(), m))
	require.Len(t, i.sent.Sent(config.InstallState), 1)
}

func TestFinish_RefusesWhileRequiredMissing(t *testing.T) {
	for _, step := range []string{"owner", "base_address", "key_service", "object_store", "trace_store", "capture", "brand"} {
		t.Run(step, func(t *testing.T) {
			i, _ := begun(t)
			i.ready(t, step)
			a := i.finish(t)
			require.Equal(t, 409, a.Status, a.Body)
			require.Equal(t, "install_step_missing", a.Error.Code)
			require.Equal(t, []string{step}, a.Error.Details.Missing)
			require.NotEqual(t, "installed", i.row(t).State)
			require.NotEqual(t, "installed", i.published(t).State.State)
			g := i.ask(t, i.owner, "GET", "/odin/v1/install", "")
			require.Equal(t, []string{step}, g.RequiredMissing)

			i.ready(t, "")
			a = i.finish(t)
			require.Equal(t, 200, a.Status, a.Body)
			require.JSONEq(t, `{"state":"installed"}`, a.Body)
		})
	}
	t.Run("half of the key service", func(t *testing.T) {
		i, _ := begun(t)
		for _, fact := range []string{"key_service_test", "key_service_warning"} {
			i.ready(t, "")
			i.mark(t, fact, false)
			require.Equal(t, []string{"key_service"}, i.finish(t).Error.Details.Missing, fact)
		}
	})
}

func TestFinish_AStepThatChangesAtTheSameMoment(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *installer){
		"a resource is unset": func(t *testing.T, i *installer) { i.unset(t, "odin.resource.trace_store.endpoint") },
		"a resource is emptied": func(t *testing.T, i *installer) {
			i.set(t, "odin.resource.trace_store.endpoint", `""`)
		},
		"a mark is taken back": func(t *testing.T, i *installer) { i.mark(t, "base_address", false) },
	} {
		t.Run(name, func(t *testing.T) {
			i, _ := begun(t)
			i.ready(t, "")
			i.svc.BeforeFinish(func() { change(t, i) })
			a := i.finish(t)
			require.Equal(t, 409, a.Status, a.Body)
			require.Equal(t, "install_step_missing", a.Error.Code)
			require.Equal(t, "setup", i.row(t).State)
		})
	}
}

func TestInstalled_NeverGoesBack(t *testing.T) {
	i, code := begun(t)
	ctx := context.Background()
	i.ready(t, "")
	i.sent.SetDown(true)
	require.Equal(t, 503, i.finish(t).Status)
	i.sent.SetDown(false)
	require.Equal(t, 200, i.finish(t).Status)
	require.Equal(t, 200, i.finish(t).Status)
	told := i.sent.Sent(config.InstallState)
	require.Len(t, told, 2)
	require.JSONEq(t, `{"state":"installed"}`, string(told[1].Data))

	i.takeOwner(t)
	i.unset(t, "saga.capture")
	i.mark(t, "base_address", false)
	require.Error(t, i.svc.NewSetupCode(ctx))
	require.NoError(t, i.svc.Begin(ctx))
	require.NoError(t, i.store.TakeOwner(ctx))
	require.NoError(t, i.store.ReplaceSetupCode(ctx, install.HashSetupCode(code)))
	require.Equal(t, 200, i.finish(t).Status)
	require.Equal(t, "installed", i.row(t).State)
	require.Empty(t, i.row(t).CodeHash, "an installed system was given a setup code")
	require.Equal(t, "installed", i.published(t).State.State)
	require.Empty(t, i.published(t).SetupCodeHash)
}

// late runs before the first write of the entry, as another writer would between a read of the row and the write.
type late struct {
	cache.Client
	first func()
	once  sync.Once
}

func (l *late) Set(ctx context.Context, key, value string, life time.Duration) error {
	if key == publish.InstallKey {
		l.once.Do(l.first)
	}
	return l.Client.Set(ctx, key, value, life)
}

func TestInstallState_AnOlderWriterDoesNotHaveTheLastWord(t *testing.T) {
	i, _ := begun(t)
	old := &publish.Publisher{Store: i.store, Cache: &late{Client: i.cache, first: func() { i.takeOwner(t) }}}
	require.NoError(t, old.Install(context.Background()))
	require.Equal(t, "setup", i.published(t).State.State)
	require.Empty(t, i.published(t).SetupCodeHash)
}

func TestInstallState_PublishedAndRefilled(t *testing.T) {
	i, code := begun(t)
	ctx := context.Background()
	want := `{"v":1,"state":"fresh","setup_code_hash":"` + install.HashSetupCode(code) + `","version":"` +
		i.row(t).Version + `","upgrading_to":"","tenant":"` + i.env.Tenant + `"}`
	require.JSONEq(t, want, i.entryText(t))
	brand := i.ask(t, "", "GET", "/odin/v1/brand", "").Body

	keep(t, i.cache, cache.Key("odin", "lock", "publish"))
	for _, k := range []string{publish.InstallKey, publish.BrandKey, publish.PortalKey} {
		require.NoError(t, i.cache.Del(ctx, k))
	}
	running, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { i.pub.Run(running); close(ended) }()
	defer func() { stop(); <-ended }()
	require.Eventually(t, func() bool {
		a, _, err := i.cache.Get(ctx, publish.InstallKey)
		b, _, err2 := i.cache.Get(ctx, publish.BrandKey)
		c, _, err3 := i.cache.Get(ctx, publish.PortalKey)
		return err == nil && err2 == nil && err3 == nil && a != "" && b != "" && c != ""
	}, 30*time.Second, 20*time.Millisecond)
	require.JSONEq(t, want, i.entryText(t))
	require.JSONEq(t, brand, i.ask(t, "", "GET", "/odin/v1/brand", "").Body)
}

func TestPublicRoutes_BrandAndPortal(t *testing.T) {
	i, _ := begun(t)
	ctx := context.Background()
	for _, path := range []string{"/odin/v1/brand", "/odin/v1/portal"} {
		a := i.ask(t, "", "GET", path, "")
		require.Equal(t, 200, a.Status, a.Body)
		require.Equal(t, "public, max-age=60", a.Header.Get("Cache-Control"))
	}
	require.JSONEq(t, `{"name":"Odin","logo_url":"","logo_dark_url":"","color":"#FF8A5C"}`,
		i.ask(t, "", "GET", "/odin/v1/brand", "").Body)
	require.Equal(t, 200, i.put(t, i.owner, "odin.brand.name", `"Acme"`, 0).Status)
	require.Contains(t, i.ask(t, "", "GET", "/odin/v1/brand", "").Body, `"name":"Acme"`, "not rewritten on change")

	var want []string
	for _, d := range odin.Declaration().Settings {
		if name, ok := strings.CutPrefix(d.Name, "odin.portal."); ok && d.Public {
			want = append(want, name)
		}
	}
	var portal map[string]any
	require.NoError(t, json.Unmarshal([]byte(i.ask(t, "", "GET", "/odin/v1/portal", "").Body), &portal))
	var got []string
	for name := range portal {
		got = append(got, name)
	}
	require.ElementsMatch(t, want, got)

	// The answer is the cache entry, and an emptied cache is filled by the request.
	require.NoError(t, i.cache.Set(ctx, publish.BrandKey, `{"name":"kept"}`, 0))
	require.JSONEq(t, `{"name":"kept"}`, i.ask(t, "", "GET", "/odin/v1/brand", "").Body)
	require.NoError(t, i.cache.Del(ctx, publish.BrandKey))
	require.Contains(t, i.ask(t, "", "GET", "/odin/v1/brand", "").Body, `"name":"Acme"`)
}

func TestPublicRoutes_Products(t *testing.T) {
	const forseti, brokkr, bifrost, dagr, mimir = "odin.forseti.enabled", "odin.brokkr.enabled", "odin.bifrost.enabled", "odin.dagr.enabled", "odin.mimir.enabled"
	const route = "/odin/v1/products"
	i, _ := begun(t)
	ctx := context.Background()
	answers := func(first, second bool) {
		t.Helper()
		a := i.ask(t, "", "GET", route, "")
		require.Equal(t, 200, a.Status, a.Body)
		require.Equal(t, "max-age=300", a.Header.Get("Cache-Control"))
		// Bifröst, Dagr and Mímir stay off in all of this: the route lists them so.
		require.JSONEq(t, fmt.Sprintf(`{"forseti":{"enabled":%t},"brokkr":{"enabled":%t},"bifrost":{"enabled":false},"dagr":{"enabled":false},`+
			`"mimir":{"enabled":false}}`, first, second), a.Body)
		b, _, err := i.cache.Get(ctx, publish.EntryKey("odin"))
		require.NoError(t, err)
		var e publish.Entry
		require.NoError(t, json.Unmarshal([]byte(b), &e))
		require.Equal(t, first, e.Values[forseti].Value)
		require.Equal(t, second, e.Values[brokkr].Value)
		require.Equal(t, false, e.Values[bifrost].Value)
		require.Equal(t, false, e.Values[dagr].Value)
		require.Equal(t, false, e.Values[mimir].Value)
	}
	away := func() {
		t.Helper()
		was, _, err := i.cache.Get(ctx, publish.ProductsKey)
		require.NoError(t, err)
		require.NoError(t, i.cache.Del(ctx, publish.ProductsKey))
		for _, broken := range []string{"", "nonsense", "{}", `{"forseti":{"enabled":true}}`, `{"forseti":{"enabled":true},"brokkr":{"enabled":true}}`} {
			if broken != "" {
				require.NoError(t, i.cache.Set(ctx, publish.ProductsKey, broken, 0))
			}
			for range 2 {
				a := i.ask(t, "", "GET", route, "")
				require.Equal(t, 503, a.Status, a.Body)
				require.NotContains(t, a.Body, "enabled")
				require.Empty(t, a.Header.Get("Cache-Control"))
			}
		}
		require.NoError(t, i.cache.Set(ctx, publish.ProductsKey, was, 0))
	}
	answers(false, false)
	away()

	refused := func() {
		t.Helper()
		for method, body := range map[string]string{"PUT": `{"value":true,"if_version":0}`, "DELETE": ""} {
			for _, name := range []string{forseti, brokkr, bifrost, dagr, mimir} {
				a := i.ask(t, i.owner, method, "/odin/v1/settings/"+name+"?if_version=0", body)
				require.Equal(t, 409, a.Status, a.Body)
				require.Contains(t, a.Body, "setting_locked")
			}
		}
	}
	refused()
	// A row that came there in another way does not count.
	for _, name := range []string{forseti, brokkr, bifrost, dagr, mimir} {
		_, err := i.store.Put(ctx, name, "true", "usr_a", 0)
		require.NoError(t, err)
	}
	require.NoError(t, i.pub.Publish(ctx, "odin"))
	answers(false, false)

	i.pub.Locked = publish.Locked{brokkr: json.RawMessage("true")}
	require.NoError(t, i.pub.Publish(ctx, "odin"))
	answers(false, true)
	i.pub.Locked[forseti] = json.RawMessage("true")
	require.NoError(t, i.pub.Publish(ctx, "odin"))
	answers(true, true)
	refused()
	away()
}

// An upgrade brings the new default to who never set a colour. A colour that was set stays, the old default too.
func TestBrand_DefaultAfterAnUpgrade(t *testing.T) {
	i, _ := begun(t)
	const old = `"#123456"`
	color := func() string {
		var brand map[string]string
		require.NoError(t, json.Unmarshal([]byte(i.ask(t, "", "GET", "/odin/v1/brand", "").Body), &brand))
		return `"` + brand["color"] + `"`
	}
	before := odin.Declaration()
	for n := range before.Settings {
		if before.Settings[n].Name == "odin.brand.color" {
			before.Settings[n].Default = json.RawMessage(old)
		}
	}
	require.NoError(t, i.svc.Declare(t.Context(), before))
	require.Equal(t, old, color())
	require.NoError(t, i.svc.Declare(t.Context(), odin.Declaration()))
	require.Equal(t, `"#FF8A5C"`, color())

	require.NoError(t, i.svc.Declare(t.Context(), before))
	ok(t, i.put(t, i.admin, "odin.brand.color", old, 0))
	require.NoError(t, i.svc.Declare(t.Context(), odin.Declaration()))
	require.Equal(t, old, color())
	require.True(t, i.get(t, "odin.brand.color").IsSet)
}

func TestBrand_BothLogosHaveTheSameRules(t *testing.T) {
	i, _ := begun(t)
	key := i.issuer.Key(t, "odin.settings.read")
	t.Cleanup(func() { require.NoError(t, i.cache.Del(context.Background(), testkit.KeyEntry(key))) })
	for _, field := range []string{"logo_url", "logo_dark_url"} {
		name := "odin.brand." + field
		for value, rule := range config.LogoAddresses {
			if rule == "" {
				continue
			}
			a := i.put(t, i.admin, name, value, 0)
			refused(t, a, 400, "setting_invalid")
			require.Equal(t, map[string]any{"name": name, "rule": rule}, a.Error.Details, "%.60s", value)
		}
		for _, c := range []string{i.as(t, "reader"), key} {
			refused(t, i.put(t, c, name, `"https://a.example/l.png"`, 0), 403, "forbidden")
		}
		_, held := i.web.row(t, name)
		require.False(t, held)

		address := "https://a.example/" + field + ".png"
		ok(t, i.put(t, i.admin, name, `"`+address+`"`, 0))
		require.Contains(t, i.ask(t, "", "GET", "/odin/v1/brand", "").Body, `"`+field+`":"`+address+`"`)
		ok(t, i.del(t, i.admin, name, 1))
		require.Contains(t, i.ask(t, "", "GET", "/odin/v1/brand", "").Body, `"`+field+`":""`)
	}
}

func TestInstallRoutes_Callers(t *testing.T) {
	i, _ := begun(t)
	i.takeOwner(t)
	stranger := testkit.NewIssuer(t, i.cache, clock.System{})
	key := i.issuer.Key(t, "odin.resources.write")
	t.Cleanup(func() { require.NoError(t, i.cache.Del(context.Background(), testkit.KeyEntry(key))) })
	revoked := i.issuer.Token(t, map[string]any{"role": "owner", "sid": "ses_revoked" + i.env.Tenant})
	require.NoError(t, i.cache.Set(context.Background(), cache.Key("heimdall", "revoked", "ses_revoked"+i.env.Tenant), "1", time.Minute))
	past := time.Now().Add(-time.Hour).Unix()

	refused := map[string]struct {
		credential string
		status     int
		code       string
	}{
		"nobody":         {"", 401, "missing_credentials"},
		"an admin":       {i.admin, 403, "forbidden"},
		"a developer":    {i.as(t, "developer"), 403, "forbidden"},
		"a reader":       {i.as(t, "reader"), 403, "forbidden"},
		"a key":          {key, 403, "forbidden"},
		"another issuer": {stranger.Token(t, map[string]any{"role": "owner"}), 401, "invalid_token"},
		"another tenant": {i.issuer.Token(t, map[string]any{"role": "owner", "tid": stranger.Tenant}), 401, "invalid_token"},
		"expired":        {i.issuer.Token(t, map[string]any{"role": "owner", "exp": past}), 401, "invalid_token"},
		"revoked":        {revoked, 401, "invalid_token"},
	}
	before := i.row(t)
	for who, c := range refused {
		for _, route := range [][2]string{{"/odin/v1/install/check-address", ""},
			{"/odin/v1/install/steps/brand", `{"done":true}`}, {"/odin/v1/install/finish", ""}} {
			a := i.ask(t, c.credential, "POST", route[0], route[1])
			require.Equal(t, c.status, a.Status, "%s %s: %s", who, route[0], a.Body)
			require.Equal(t, c.code, a.Error.Code, "%s %s", who, route[0])
		}
		a := i.ask(t, c.credential, "GET", "/odin/v1/install", "")
		if c.status == 401 && c.credential != "" {
			require.Equal(t, 401, a.Status, who)
		} else {
			require.Equal(t, 200, a.Status, who)
			require.Equal(t, "setup", a.State, who)
		}
		require.NotContains(t, a.Body, "steps", who)
		require.NotContains(t, a.Body, "required_missing", who)
	}
	require.Equal(t, before, i.row(t))
	a := i.ask(t, i.owner, "GET", "/odin/v1/install", "")
	require.Len(t, a.Steps, 9)
	require.Equal(t, "no-store", a.Header.Get("Cache-Control"))
}

func TestSteps_ConfirmationsOnly(t *testing.T) {
	i, _ := begun(t)
	i.takeOwner(t)
	at := func(step string) string { return "/odin/v1/install/steps/" + step }
	for _, step := range []string{"owner", "base_address", "key_service", "key_service_test", "object_store", "capture", "nothing"} {
		require.Equal(t, 404, i.ask(t, i.owner, "POST", at(step), `{"done":true}`).Status, step)
	}
	for _, body := range []string{`{}`, `{"done":false}`, `{"done":true,"x":1}`, `[]`} {
		require.Equal(t, 400, i.ask(t, i.owner, "POST", at("brand"), body).Status, body)
	}
	require.False(t, i.steps(t)["brand"].Done)
	first := i.ask(t, i.owner, "POST", at("brand"), `{"done":true}`)
	require.Equal(t, 200, first.Status, first.Body)
	require.True(t, first.Steps["brand"].Done)
	require.Equal(t, first.Body, i.ask(t, i.owner, "POST", at("brand"), `{"done":true}`).Body)
}

func TestKeyServiceStep_TestAndWarning(t *testing.T) {
	i, _ := begun(t)
	i.takeOwner(t)
	require.Equal(t, 200, i.ask(t, i.owner, "POST", "/odin/v1/install/steps/key_service_warning", `{"done":true}`).Status)
	require.False(t, i.steps(t)["key_service"].Done, "the warning alone")
	a := i.ask(t, i.owner, "POST", "/odin/v1/resources/key_service/test", `{}`)
	require.Equal(t, 200, a.Status, a.Body)
	require.True(t, i.steps(t)["key_service"].Done)
	// A later test that fails takes it back.
	i.svc.Tests.Boot.Sealer = as(t, i.env, "huginn")
	require.Equal(t, 422, i.ask(t, i.owner, "POST", "/odin/v1/resources/key_service/test", `{}`).Status)
	require.False(t, i.steps(t)["key_service"].Done)
}

func TestResourceUnsetLater_StepNotDone(t *testing.T) {
	i, _ := begun(t)
	i.ready(t, "")
	require.True(t, i.steps(t)["trace_store"].Done)
	require.False(t, i.steps(t)["mail"].Done)
	require.False(t, i.steps(t)["first_provider"].Done)
	a := i.del(t, i.owner, "odin.resource.trace_store.endpoint", 1)
	require.Equal(t, 200, a.Status, a.Body)
	require.False(t, i.steps(t)["trace_store"].Done)
	require.Equal(t, []string{"trace_store"}, i.finish(t).Error.Details.Missing)
}

func TestLockedStep_ShownDone(t *testing.T) {
	i, _ := begun(t)
	locked := publish.Locked{}
	for _, names := range stepRows {
		for _, name := range names {
			value := saved[name]
			if strings.HasSuffix(name, "secret_key") {
				value = `"locked-secret"`
			}
			locked[name] = json.RawMessage(value)
		}
	}
	// Without the logo for dark, which is optional: a deployment that locked these three before has nothing to do.
	for _, name := range []string{"name", "logo_url", "color"} {
		locked["odin.brand."+name] = json.RawMessage(`"x"`)
	}
	i.pub.Locked = locked
	steps := i.steps(t)
	for _, step := range []string{"object_store", "trace_store", "capture", "brand"} {
		require.Equal(t, config.Step{Done: true, Locked: true}, steps[step], step)
	}
	require.False(t, steps["base_address"].Done)
	a := i.ask(t, i.owner, "GET", "/odin/v1/install", "")
	require.NotContains(t, a.Body, "locked-secret")

	// A step of which only a part is locked is not locked, and is done only when the rest is saved.
	delete(locked, "odin.resource.object_store.bucket")
	delete(locked, "odin.brand.color")
	require.Equal(t, config.Step{}, i.steps(t)["object_store"])
	require.Equal(t, config.Step{}, i.steps(t)["brand"])
	i.set(t, "odin.resource.object_store.bucket", `"b"`)
	step := i.steps(t)["object_store"]
	require.True(t, step.Done)
	require.False(t, step.Locked)
}

func TestCheckAddress(t *testing.T) {
	i, _ := begun(t)
	i.takeOwner(t)
	check := func() reply { return i.ask(t, i.owner, "POST", "/odin/v1/install/check-address", "") }
	for range 2 {
		a := check()
		require.Equal(t, 200, a.Status, a.Body)
		require.JSONEq(t, `{"ok":true}`, a.Body)
		require.True(t, i.steps(t)["base_address"].Done)
	}

	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { followed.Add(1) }))
	defer target.Close()
	serve := func(h http.HandlerFunc) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	// pass hands the request to the real route, after what the case writes before its answer.
	pass := func(w http.ResponseWriter, r *http.Request, before string) {
		res := i.send(t, "", "GET", r.URL.RequestURI(), "")
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		_, _ = io.WriteString(w, before+string(b))
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	release := make(chan struct{})
	slow := serve(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	cases := map[string]struct{ base, cause string }{
		"nothing listens": {gone.URL, "no_address"},
		"no such name":    {"http://nowhere.invalid", "no_address"},
		"another service": {serve(http.NotFound), "refused"},
		"an echo": {serve(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"value":"`+r.URL.Query().Get("n")+`"}`)
		}), "refused"},
		"a redirect": {serve(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, i.url+r.URL.RequestURI(), http.StatusFound)
		}), "refused"},
		"a redirect away":    {serve(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }), "refused"},
		"too long an answer": {serve(func(w http.ResponseWriter, r *http.Request) { pass(w, r, strings.Repeat(" ", 2000)) }), "refused"},
		"an untrusted certificate": {func() string {
			s := httptest.NewTLSServer(http.NotFoundHandler())
			t.Cleanup(s.Close)
			return s.URL
		}(), "refused"},
		"no answer": {slow, "timeout"},
	}
	for name, c := range cases {
		require.Equal(t, 200, check().Status, name)
		i.svc.BaseURL, i.svc.CheckTimeout = c.base, 0
		if c.cause == "timeout" {
			i.svc.CheckTimeout = 200 * time.Millisecond
		}
		a := check()
		require.Equal(t, 422, a.Status, "%s: %s", name, a.Body)
		require.Equal(t, "resource_test_failed", a.Error.Code, name)
		require.Equal(t, c.cause, a.Error.Details.Cause, name)
		require.NotContains(t, a.Body, "://", name)
		require.NotContains(t, a.Body, "127.0.0.1", name)
		require.False(t, i.steps(t)["base_address"].Done, "%s: a failed check leaves the step done", name)
		i.svc.BaseURL, i.svc.CheckTimeout = i.url, 0
	}
	require.Zero(t, followed.Load(), "a redirect was followed")
}

func TestPing_OnlyWhatThisServiceMade(t *testing.T) {
	i, _ := begun(t)
	ctx := context.Background()
	n := strings.Repeat("a", 64)
	for _, k := range []string{cache.Key("odin", "ping", "not-a-name"), cache.Key("odin", "other", n)} {
		require.NoError(t, i.cache.Set(ctx, k, "private", time.Minute))
		t.Cleanup(func() { require.NoError(t, i.cache.Del(ctx, k)) })
	}
	for _, ask := range []string{"", "?n=", "?n=not-a-name", "?n=" + n, "?n=..%2Fother%2F" + n, "?n=install"} {
		a := i.ask(t, "", "GET", "/odin/v1/install/ping"+ask, "")
		require.Equal(t, 404, a.Status, ask)
		require.NotContains(t, a.Body, "private", ask)
	}
	require.NoError(t, i.cache.Set(ctx, cache.Key("odin", "ping", n), "made", time.Minute))
	t.Cleanup(func() { require.NoError(t, i.cache.Del(ctx, cache.Key("odin", "ping", n))) })
	a := i.ask(t, "", "GET", "/odin/v1/install/ping?n="+n, "")
	require.JSONEq(t, `{"value":"made"}`, a.Body)
}

// Without Huginn and Saga their steps are not there and nothing waits for them; everybody is told what is on.
func TestInstaller_OnlyHeimdallAndOdin(t *testing.T) {
	i := newInstaller(t)
	i.svc.Publisher.Products = []string{"heimdall", "odin"}
	require.NoError(t, i.svc.Begin(context.Background()))
	i.ready(t, "capture")
	require.Equal(t, []string{"heimdall", "odin"}, i.published(t).Products)
	require.Contains(t, i.ask(t, "", "GET", "/odin/v1/install", "").Body, `"products":["heimdall","odin"]`)
	steps := i.steps(t)
	require.NotContains(t, steps, "capture")
	require.NotContains(t, steps, "first_provider")
	require.Len(t, steps, 7)
	a := i.finish(t)
	require.Equal(t, 200, a.Status, a.Body)
	require.Equal(t, "installed", i.published(t).State.State)
}

// Vör has no release yet: only an installation that names it is told of it or waits for it in an upgrade.
func TestInstallation_VorOnlyWhenItIsNamed(t *testing.T) {
	r, _ := begun(t)
	r.keepProduct(t, "vor")
	require.NoError(t, r.svc.Declare(t.Context(), domain.Declaration{Product: "vor", Release: "1.0.0",
		Settings: []domain.Def{def("vor.test.on", "bool", "true")}}))
	asked := 0
	told := func(products ...string) (on, waited []string) {
		t.Helper()
		// Another release each time, because the progress of one is remembered for a while.
		asked++
		_, err := r.db.Exec(t.Context(), rq.Stmt{SQL: "UPDATE odin_install SET upgrading_to = ? WHERE tenant_id = ?",
			Args: []any{fmt.Sprintf("9.0.%d", asked), r.env.Tenant}})
		require.NoError(t, err)
		r.svc.Publisher.Products = products
		a := r.ask(t, r.owner, "GET", "/odin/v1/install", "")
		require.Equal(t, 200, a.Status, a.Body)
		var body config.Installation
		require.NoError(t, json.Unmarshal([]byte(a.Body), &body))
		require.NotNil(t, body.Upgrade)
		for _, s := range body.Upgrade.Services {
			waited = append(waited, s.Product)
		}
		return body.Products, waited
	}
	on, waited := told()
	require.Equal(t, []string{"heimdall", "odin", "huginn", "saga", "muninn", "yggdrasil", "draupnir"}, on)
	require.Contains(t, waited, "odin")
	require.NotContains(t, waited, "vor")
	on, waited = told("heimdall", "odin", "saga")
	require.Equal(t, []string{"heimdall", "odin", "saga"}, on)
	require.NotContains(t, waited, "vor")
	on, waited = told("heimdall", "odin", "vor")
	require.Equal(t, []string{"heimdall", "odin", "vor"}, on)
	require.Contains(t, waited, "vor")
}
