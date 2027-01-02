//go:build integration

package config_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iRavenIO/odin/pkg/settings"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/ledger/ledgertest"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// outside is the routes with the resources. The testers connect without netguard, because the stack listens on
// this machine, and every address they connect to is noted.
type outside struct {
	*web
	mu     sync.Mutex
	dialed []string
	// before runs ahead of every connection.
	before func()
}

func newOutside(t *testing.T) *outside {
	t.Helper()
	o := &outside{web: newWeb(t)}
	for _, name := range []string{"object_store", "trace_store", "mail", "key_service", "rqlite", "cache", "queue"} {
		keep(t, o.cache, cache.Key("odin", "resource_test", name))
	}
	o.keepProduct(t, "muninn")
	require.NoError(t, o.svc.Declare(context.Background(), domain.Declaration{Product: "muninn", Release: "1.0.0",
		Resources: []string{"object_store"}}))
	o.svc.AllowPrivate = func() bool { return true }
	o.svc.Pause(func(time.Duration) {})
	q := o.env.Queue()
	o.svc.Tests = &resources.Tester{
		Databases: []string{o.env.Name().Database("odin"), o.env.Name().Database("huginn"), o.env.Name().Database("saga")},
		Dial: func(bool, bool) resources.DialFunc {
			return func(ctx context.Context, network, address string) (net.Conn, error) {
				o.mu.Lock()
				o.dialed = append(o.dialed, address)
				before := o.before
				o.mu.Unlock()
				if before != nil {
					before()
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
		},
		Boot: resources.Boot{DB: o.db, Tenant: o.env.Tenant, Cache: o.cache, Queue: q, Sealer: o.pub.Sealer,
			DBURL: o.env.Var("ODIN_ODIN_DB_URL"), CacheURL: o.env.Var("ODIN_CACHE_URL"), QueueURL: "nats://the-token@queue:4222",
			KeyURL: "http://user:the-password@keys:8200?token=x", KeyRole: "odin"},
	}
	return o
}

func (o *outside) connections() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.dialed)
}

func object(fields map[string]any) string {
	b, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// storeFields are all fields of the object store of the stack.
func (o *outside) storeFields() map[string]any {
	return map[string]any{"endpoint": o.env.Var("DEV_OBJECT_STORE_ENDPOINT"), "region": o.env.Var("DEV_OBJECT_STORE_REGION"),
		"bucket": o.env.Var("DEV_OBJECT_STORE_BUCKET"), "access_key": o.env.Var("DEV_OBJECT_STORE_ACCESS_KEY"),
		"secret_key": o.env.Var("DEV_OBJECT_STORE_SECRET_KEY"), "path_style": true}
}

// mailFields are all fields of the mail catcher of the stack, which takes no sign-in.
func (o *outside) mailFields(t *testing.T) map[string]any {
	t.Helper()
	host, port, err := net.SplitHostPort(o.env.Var("DEV_MAIL_SMTP"))
	require.NoError(t, err)
	n, err := strconv.Atoi(port)
	require.NoError(t, err)
	return map[string]any{"host": host, "port": n, "user": "", "encryption": "none", "from_address": "odin@example.org",
		"from_name": "Odin"}
}

// known publishes the mail record of a user, as Heimdall will, and returns the user's token and address.
func (o *outside) known(t *testing.T, role string) (token, address string) {
	t.Helper()
	user := ids.New("usr")
	address = ids.New("tst") + "@example.org"
	sealed, err := o.pub.Sealer.Seal(context.Background(), "odin-mail-address", []byte(address), config.MailAAD(user))
	require.NoError(t, err)
	key := cache.Key("heimdall", "mail", user)
	keep(t, o.cache, key)
	require.NoError(t, o.cache.Set(context.Background(), key, object(map[string]any{"address_sealed": sealed, "locale": "en"}), 0))
	return o.issuer.Token(t, map[string]any{"role": role, "sub": user}), address
}

func (o *outside) test(t *testing.T, credential, name string, fields map[string]any) answer {
	t.Helper()
	return o.call(t, credential, "POST", "/odin/v1/resources/"+name+"/test", object(fields))
}

func (o *outside) save(t *testing.T, credential, name string, fields map[string]any) answer {
	t.Helper()
	return o.call(t, credential, "PUT", "/odin/v1/resources/"+name, object(fields))
}

func (o *outside) one(t *testing.T, name string) (config.Resource, string) {
	t.Helper()
	a := o.call(t, o.owner, "GET", "/odin/v1/resources", "")
	require.Equal(t, 200, a.Status, a.Body)
	var list struct {
		Resources []config.Resource `json:"resources"`
	}
	require.NoError(t, json.Unmarshal([]byte(a.Body), &list))
	i := slices.IndexFunc(list.Resources, func(r config.Resource) bool { return r.Name == name })
	require.GreaterOrEqual(t, i, 0)
	return list.Resources[i], a.Body
}

func (o *outside) resourceEvents(t *testing.T) int {
	t.Helper()
	out, _ := read(t, o.stream, o.env.Tenant, config.ResourceChanged)
	return len(out)
}

func field(resource, name string) string { return "odin.resource." + resource + "." + name }

func (o *outside) rows(t *testing.T) map[string]store.Row {
	t.Helper()
	rows, err := o.store.Values(context.Background())
	require.NoError(t, err)
	return rows
}

func cause(t *testing.T, a answer, want string) {
	t.Helper()
	refused(t, a, 422, "resource_test_failed")
	require.Equal(t, want, a.Error.Details["cause"], a.Body)
}

func TestPut_SavesOnlyAfterPassingTest(t *testing.T) {
	o := newOutside(t)
	fields := o.storeFields()
	fields["secret_key"] = "not-the-secret-key"
	cause(t, o.save(t, o.owner, "object_store", fields), "wrong_credentials")
	require.Empty(t, o.rows(t))
	require.Empty(t, o.events(t))
	require.Zero(t, o.resourceEvents(t))
	r, _ := o.one(t, "object_store")
	require.Equal(t, "unset", r.Status)

	b := &ledgertest.Book{}
	o.svc.Ledger = ledger.Ledger{Teller: b, Installation: "tnt_one"}
	a := ok(t, o.save(t, o.owner, "object_store", o.storeFields()))
	require.Len(t, b.Acts(), 7)
	var saved config.Resource
	require.NoError(t, json.Unmarshal([]byte(a.Body), &saved))
	require.Equal(t, "ok", saved.Status)
	require.True(t, saved.LastTest.OK)
	// Every field has its row, the one the test sets among them.
	require.Len(t, o.rows(t), 7)
	require.Len(t, o.events(t), 7)
	require.Equal(t, 1, o.resourceEvents(t))
	require.Contains(t, []any{true, false}, saved.Fields["conditional_writes"])
}

func TestPut_SentTwiceHasTheEffectOfOnce(t *testing.T) {
	o := newOutside(t)
	ok(t, o.save(t, o.owner, "object_store", o.storeFields()))
	before, events := o.rows(t), len(o.events(t))
	ok(t, o.save(t, o.owner, "object_store", o.storeFields()))
	require.Equal(t, before, o.rows(t))
	require.Len(t, o.events(t), events)
	require.Equal(t, 1, o.resourceEvents(t))
}

func TestSecretField_NeverAnswered(t *testing.T) {
	o := newOutside(t)
	secret := o.env.Var("DEV_OBJECT_STORE_SECRET_KEY")
	saved := ok(t, o.save(t, o.owner, "object_store", o.storeFields()))
	tried := ok(t, o.test(t, o.admin, "object_store", map[string]any{}))
	_, listed := o.one(t, "object_store")
	require.Contains(t, listed, `"secret_key":{"is_set":true}`)
	require.Contains(t, listed, `"password":{"is_set":false}`)
	sealed := o.rows(t)[field("object_store", "secret_key")].Value
	var row publish.Sealed
	require.NoError(t, json.Unmarshal([]byte(sealed), &row))
	require.NotEmpty(t, row.Sealed)
	events, err := json.Marshal(o.events(t))
	require.NoError(t, err)
	for _, text := range []string{saved.Body, tried.Body, listed, string(events), o.log.String()} {
		require.False(t, strings.Contains(text, secret), "the secret is told")
		require.False(t, strings.Contains(text, row.Sealed), "the sealed secret is told")
	}
	require.NotContains(t, listed, "the-password")
	require.NotContains(t, listed, "the-token")
	require.Contains(t, listed, `"address":"http://keys:8200"`)
}

// Someone who may test a resource but not see its secret must not get the stored secret sent to a server of his.
func TestStoredSecret_NotSentToAnotherPlace(t *testing.T) {
	o := newOutside(t)
	ok(t, o.save(t, o.owner, "object_store", o.storeFields()))
	o.seed(t, field("trace_store", "endpoint"), `"store.invalid:9000"`)
	o.seed(t, field("trace_store", "password"), `"stored-trace-secret"`)
	o.seed(t, mailHost, `"mail.invalid"`)
	o.seed(t, mailPass, `"stored-mail-secret"`)
	mine, _ := o.known(t, "admin")
	before := len(o.connections())

	for name, c := range map[string]struct {
		resource, secret string
		fields           map[string]any
	}{
		"another host":    {"object_store", "secret_key", map[string]any{"endpoint": "http://theirs.invalid:9000"}},
		"another port":    {"object_store", "secret_key", map[string]any{"endpoint": "http://127.0.0.1:1"}},
		"another scheme":  {"object_store", "secret_key", map[string]any{"endpoint": "https://127.0.0.1:9000"}},
		"bucket as host":  {"object_store", "secret_key", map[string]any{"path_style": false}},
		"trace host":      {"trace_store", "password", map[string]any{"endpoint": "theirs.invalid:9000"}},
		"trace port":      {"trace_store", "password", map[string]any{"endpoint": "store.invalid:9001"}},
		"trace in clear":  {"trace_store", "password", map[string]any{"secure": false}},
		"mail host":       {"mail", "password", map[string]any{"host": "theirs.invalid"}},
		"mail port":       {"mail", "password", map[string]any{"port": 2525}},
		"mail encryption": {"mail", "password", map[string]any{"encryption": "none"}},
	} {
		for _, who := range []string{mine, o.owner} {
			a := o.test(t, who, c.resource, c.fields)
			refused(t, a, 400, "invalid_request")
			require.Equal(t, c.secret, a.Error.Details["field"], name)
		}
	}
	moved := o.storeFields()
	delete(moved, "secret_key")
	moved["endpoint"] = "http://theirs.invalid:9000"
	refused(t, o.save(t, o.owner, "object_store", moved), 400, "invalid_request")
	require.Len(t, o.connections(), before, "something was connected to")

	// The stored secret goes to the stored place, and a secret the caller knows goes where the caller says.
	ok(t, o.test(t, mine, "object_store", map[string]any{}))
	cause(t, o.test(t, mine, "object_store", map[string]any{"endpoint": "http://theirs.invalid:9000", "secret_key": "my-own"}), "failed")
}

func TestResource_LockedField(t *testing.T) {
	o := newOutside(t)
	all := o.storeFields()
	endpoint, secret := all["endpoint"].(string), all["secret_key"].(string)
	o.pub.Locked = publish.Locked{field("object_store", "endpoint"): json.RawMessage(strconv.Quote(endpoint)),
		field("object_store", "secret_key"): json.RawMessage(strconv.Quote(secret))}
	delete(all, "endpoint")
	delete(all, "secret_key")

	for _, fields := range []map[string]any{{"endpoint": "http://theirs.invalid:9000"}, {"secret_key": secret}} {
		refused(t, o.test(t, o.admin, "object_store", fields), 409, "setting_locked")
	}
	require.Empty(t, o.connections())
	all["endpoint"] = endpoint
	refused(t, o.save(t, o.owner, "object_store", all), 409, "setting_locked")
	delete(all, "endpoint")
	ok(t, o.test(t, o.admin, "object_store", map[string]any{"endpoint": endpoint, "region": all["region"], "bucket": all["bucket"],
		"access_key": all["access_key"]}))
	ok(t, o.save(t, o.owner, "object_store", all))
	require.NotContains(t, o.rows(t), field("object_store", "endpoint"))
	require.NotContains(t, o.rows(t), field("object_store", "secret_key"))
}

func TestNeed_CopiedIntoProductEntry(t *testing.T) {
	o := newOutside(t)
	ok(t, o.save(t, o.owner, "object_store", o.storeFields()))
	e, _ := o.entry(t, "muninn")
	require.JSONEq(t, strconv.Quote(o.env.Var("DEV_OBJECT_STORE_ENDPOINT")), string(e.Values[field("object_store", "endpoint")].Value))
	var sealed publish.Sealed
	require.NoError(t, json.Unmarshal(e.Values[field("object_store", "secret_key")].Value, &sealed))
	plain, err := as(t, o.env, "muninn").Open(context.Background(), "odin-muninn-settings", sealed.Sealed,
		"settings/"+field("object_store", "secret_key"))
	require.NoError(t, err)
	require.True(t, string(plain) == o.env.Var("DEV_OBJECT_STORE_SECRET_KEY"), "another secret")
	other, _ := o.entry(t, "huginn")
	require.NotContains(t, other.Values, field("object_store", "endpoint"))
}

// A field saved here and one written by the route of settings are the same rows.
func TestResource_SameRowsAsTheRouteOfSettings(t *testing.T) {
	o := newOutside(t)
	owner, to := o.known(t, "owner")
	ok(t, o.save(t, owner, "mail", o.mailFields(t)))
	removeMail(t, o.env, to)
	name := field("mail", "from_name")
	require.Equal(t, `"Odin"`, o.rows(t)[name].Value)
	require.EqualValues(t, 1, o.get(t, name).Version)
	ok(t, o.del(t, o.owner, field("mail", "host"), 1))
	r, _ := o.one(t, "mail")
	require.Equal(t, "", r.Fields["host"])
	require.Equal(t, "Odin", r.Fields["from_name"])
	require.Nil(t, r.LastTest, "the test was of other values")
}

// Two saves at once: the one that comes second is refused, and no field of it is written.
func TestPut_TwoAtOnceDoNotMix(t *testing.T) {
	o := newOutside(t)
	first, to := o.known(t, "owner")
	both := make(chan struct{})
	var arrived sync.WaitGroup
	arrived.Add(2)
	go func() { arrived.Wait(); close(both) }()
	o.before = func() { arrived.Done(); <-both }
	answers := make([]answer, 2)
	var done sync.WaitGroup
	for i, who := range []string{"a", "b"} {
		fields := o.mailFields(t)
		fields["from_name"], fields["from_address"] = who, who+"@example.org"
		done.Go(func() { answers[i] = o.save(t, first, "mail", fields) })
	}
	done.Wait()
	statuses := []int{answers[0].Status, answers[1].Status}
	require.ElementsMatch(t, []int{200, 409}, statuses, "%s %s", answers[0].Body, answers[1].Body)
	rows := o.rows(t)
	name, address := rows[field("mail", "from_name")], rows[field("mail", "from_address")]
	require.Equal(t, strings.Trim(name.Value, `"`)+"@example.org", strings.Trim(address.Value, `"`))
	require.EqualValues(t, 1, name.Version)
	require.EqualValues(t, 1, address.Version)
	// Both tests passed, so both sent their message.
	removeAll(t, o.env, to)
}

// The store writes all of several values or none.
func TestPutAll_StaleVersionWritesNothing(t *testing.T) {
	r, ctx := setup(t), context.Background()
	require.NoError(t, r.store.PutAll(ctx, []store.Write{{Name: "odin.a", Value: "1"}, {Name: "odin.b", Value: "1"}}, "u"))
	err := r.store.PutAll(ctx, []store.Write{{Name: "odin.a", Value: "2", IfVersion: 1}, {Name: "odin.b", Value: "2"}}, "v")
	require.ErrorIs(t, err, store.ErrChanged)
	err = r.store.PutAll(ctx, []store.Write{{Name: "odin.a", Value: "3", IfVersion: 1}, {Name: "odin.b"}}, "v")
	require.ErrorIs(t, err, store.ErrChanged, "a row that is only checked counts too")
	rows, err := r.store.Values(ctx)
	require.NoError(t, err)
	require.Equal(t, "1", rows["odin.a"].Value)
	require.Equal(t, "1", rows["odin.b"].Value)
	// The same write sent twice succeeds once and is then already made.
	again := []store.Write{{Name: "odin.a", Value: "4", IfVersion: 1}}
	require.NoError(t, r.store.PutAll(ctx, again, "u"))
	require.NoError(t, r.store.PutAll(ctx, again, "u"))
}

func TestResource_mail_OK_ToTheCallersOwnAddress(t *testing.T) {
	o := newOutside(t)
	cause(t, o.test(t, o.admin, "mail", o.mailFields(t)), "no_address")
	require.Empty(t, o.connections(), "there is no one to send to, so nothing is connected to")
	token, address := o.known(t, "admin")
	ok(t, o.test(t, token, "mail", o.mailFields(t)))
	require.Len(t, o.connections(), 1)
	require.NotContains(t, o.log.String(), address)
	removeMail(t, o.env, address)
}

func TestResource_mail_LineBreakRefused(t *testing.T) {
	o := newOutside(t)
	fields := o.mailFields(t)
	fields["from_name"] = "Odin\r\nBcc: someone@example.org"
	token, _ := o.known(t, "admin")
	refused(t, o.test(t, token, "mail", fields), 400, "setting_invalid")
	fields = o.mailFields(t)
	fields["user"] = "u"
	refused(t, o.test(t, token, "mail", fields), 400, "setting_invalid")
	require.Empty(t, o.connections())
}

func bootOK(t *testing.T, name string) {
	o := newOutside(t)
	a := ok(t, o.test(t, o.admin, name, map[string]any{}))
	require.JSONEq(t, `{"ok":true,"notes":{}}`, a.Body)
	r, _ := o.one(t, name)
	require.Equal(t, "boot", r.Kind)
	require.True(t, r.LastTest.OK)
	for n := range o.rows(t) {
		require.NotContains(t, n, "selftest")
	}
}

func TestResource_key_service_OK(t *testing.T) { bootOK(t, "key_service") }
func TestResource_rqlite_OK(t *testing.T)      { bootOK(t, "rqlite") }
func TestResource_cache_OK(t *testing.T)       { bootOK(t, "cache") }
func TestResource_queue_OK(t *testing.T)       { bootOK(t, "queue") }

// The policy of another product may not seal with Odin's key.
func TestResource_key_service_refused_ByPolicy(t *testing.T) {
	o := newOutside(t)
	o.svc.Tests.Boot.Sealer = as(t, o.env, "huginn")
	cause(t, o.test(t, o.owner, "key_service", map[string]any{}), "refused")
	r, _ := o.one(t, "key_service")
	require.Equal(t, "failing", r.Status)
	require.Equal(t, "refused", r.LastTest.Cause)
}

func TestResourceRoutes_Refusals(t *testing.T) {
	o := newOutside(t)
	routes := [][2]string{{"GET", "/odin/v1/resources"}, {"POST", "/odin/v1/resources/mail/test"}, {"PUT", "/odin/v1/resources/mail"}}
	for _, r := range routes {
		refused(t, o.call(t, "", r[0], r[1], `{}`), 401, "missing_credentials")
		refused(t, o.call(t, "not-a-token", r[0], r[1], `{}`), 401, "invalid_token")
		refused(t, o.call(t, o.issuer.Token(t, map[string]any{"role": "owner", "tid": ids.New("tnt")}), r[0], r[1], `{}`),
			401, "invalid_token")
		refused(t, o.call(t, o.issuer.Token(t, map[string]any{"role": "owner", "exp": 1}), r[0], r[1], `{}`), 401, "invalid_token")
	}
	developer := o.as(t, "developer")
	for _, who := range []string{o.as(t, "reader"), developer} {
		refused(t, o.test(t, who, "mail", map[string]any{}), 403, "forbidden")
		refused(t, o.save(t, who, "mail", map[string]any{}), 403, "forbidden")
	}
	refused(t, o.save(t, o.admin, "mail", o.mailFields(t)), 403, "forbidden")
	refused(t, o.test(t, o.owner, "nothing", map[string]any{}), 404, "not_found")
	refused(t, o.save(t, o.owner, "nothing", map[string]any{}), 404, "not_found")
	refused(t, o.save(t, o.owner, "rqlite", map[string]any{}), 409, "setting_locked")
	refused(t, o.test(t, o.owner, "rqlite", map[string]any{"address": "x"}), 400, "invalid_request")
	refused(t, o.test(t, o.owner, "mail", map[string]any{"nothing": 1}), 400, "invalid_request")
	refused(t, o.test(t, o.owner, "mail", map[string]any{"port": 0}), 400, "setting_invalid")
	refused(t, o.save(t, o.owner, "mail", map[string]any{"host": "mail.invalid"}), 400, "invalid_request")
	require.Empty(t, o.connections())
	require.Empty(t, o.rows(t))
}

// removeMail removes the one message to address from the mail catcher of the stack.
func removeMail(t *testing.T, e *testkit.Env, address string) {
	t.Helper()
	require.Equal(t, 1, removeAll(t, e, address), "the message did not reach the caller's address")
}

// removeAll removes what was sent to address, and nothing else, and tells how many messages that were.
func removeAll(t *testing.T, e *testkit.Env, address string) int {
	t.Helper()
	base := e.Var("DEV_MAIL_API")
	call := func(method, path, body string) []byte {
		req, err := http.NewRequestWithContext(context.Background(), method, base+path, strings.NewReader(body))
		require.NoError(t, err)
		res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, 200, res.StatusCode)
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return b
	}
	var found struct {
		Messages []struct{ ID string } `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(call("GET", "/api/v1/search?query="+url.QueryEscape("to:"+address), ""), &found))
	ids := []string{}
	for _, m := range found.Messages {
		ids = append(ids, m.ID)
	}
	// An empty list would remove every message.
	if len(ids) > 0 {
		call("DELETE", "/api/v1/messages", object(map[string]any{"IDs": ids}))
	}
	return len(ids)
}

// Only the field that says where a resource is may be taken back: that switches the resource off.
func TestResource_OnlyTheSwitchIsDeleted(t *testing.T) {
	o := newOutside(t)
	off := map[string]string{"object_store": "endpoint", "trace_store": "endpoint", "mail": "host"}
	for resource, switched := range off {
		for _, d := range settings.Resource(resource) {
			value := `"kept"`
			switch d.Type {
			case "bool":
				value = "false"
			case "number":
				value = "2525"
			}
			was := o.rows(t)[d.Name].Version
			_, err := o.store.Put(context.Background(), d.Name, value, "usr_x", was)
			require.NoError(t, err)
			a := o.call(t, o.owner, "DELETE", path(d.Name)+"?if_version="+strconv.FormatInt(was+1, 10), "")
			if d.Name == field(resource, switched) {
				ok(t, a)
				require.NotContains(t, o.rows(t), d.Name)
				continue
			}
			refused(t, a, 403, "forbidden")
			require.Contains(t, o.rows(t), d.Name)
		}
	}
}
