//go:build integration

package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/outbox"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// held is a queue that holds what is published, work items by their id as the real one does.
type held struct {
	*testkit.FakeQueue
	mu    sync.Mutex
	items []queue.Message
}

func (q *held) PublishAs(_ context.Context, subject, id string, actor queue.Actor, data any) error {
	m, err := queue.Envelope("t", WorkSubject, actor, data, time.Now())
	if err != nil {
		return err
	}
	m.ID = id
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, m)
	return nil
}

func (q *held) take() []queue.Message {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.items
	q.items = nil
	return out
}

// receiver is a tenant's server.
type receiver struct {
	mu     sync.Mutex
	status int
	calls  []call
	url    string
}

type call struct {
	header http.Header
	body   []byte
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{status: 200}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, call{req.Header.Clone(), b})
		if r.status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(r.status)
		_, _ = io.WriteString(w, "what-the-receiver-said")
	}))
	t.Cleanup(s.Close)
	r.url = s.URL
	return r
}

func (r *receiver) answer(status int) { r.mu.Lock(); defer r.mu.Unlock(); r.status = status }
func (r *receiver) got() []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]call(nil), r.calls...)
}

type allow bool

func (a allow) Bool(string) bool { return bool(a) }

type hookRig struct {
	t      *testing.T
	hooks  *Hooks
	queue  *held
	clock  *testkit.FakeClock
	cache  *testkit.FakeCache
	issuer *testkit.Issuer
	url    string
	logs   *locked
}

func newHooks(t *testing.T) *hookRig {
	t.Helper()
	env := testkit.Stack(t)
	db := env.DB()
	_, err := migrate.RQLite(context.Background(), db, "odin", odin.Migrations)
	require.NoError(t, err)
	seal, err := sealer.OpenWithTokenFile(env.Var("ODIN_KEYSERVICE_URL"), env.KeyServiceTokenFile(), env.Name())
	require.NoError(t, err)
	clk := testkit.Clock(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	r := &hookRig{t: t, clock: clk, cache: testkit.Cache(clk), logs: &locked{},
		queue: &held{FakeQueue: testkit.Queue(env.Tenant, clk)}}
	logx.Setup(r.logs, "odin", true)
	t.Cleanup(func() { logx.Setup(os.Stdout, "", false) })
	r.hooks = &Hooks{Store: &store.Store{DB: db, Tenant: env.Tenant, Clock: clk}, Queue: r.queue, Cache: r.cache,
		Sealer: seal, Settings: allow(true), Clock: clk, Client: &http.Client{},
		Check: func(context.Context, string, bool) error { return nil }}
	t.Cleanup(func() {
		_, err := db.Exec(context.Background(), rq.Stmt{SQL: "DELETE FROM odin_webhook WHERE tenant_id = ?",
			Args: []any{env.Tenant}})
		require.NoError(t, err)
	})
	r.issuer = testkit.NewIssuer(t, r.cache, clk)
	deps := authz.Deps{Limits: httpx.Limits{Product: env.Tenant, Cache: r.cache, Clock: clk, Proxies: 1}, BaseURL: r.issuer.Base,
		InstallState: func(context.Context) (string, error) { return "installed", nil }, Verifier: r.issuer.Verifier()}
	routes := authz.NewRouter(deps)
	r.hooks.Routes(routes)
	s := httptest.NewServer(routes.Public())
	t.Cleanup(s.Close)
	r.url = s.URL
	return r
}

// request calls a route and holds the answer to openapi.yaml.
func (r *hookRig) request(method, pattern, id, token, body string) (int, []byte) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method,
		r.url+strings.Replace(pattern, "{id}", id, 1), strings.NewReader(body))
	require.NoError(r.t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	require.NoError(r.t, err)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(r.t, err)
	doc, err := openapi3.NewLoader().LoadFromFile("../../openapi.yaml")
	require.NoError(r.t, err)
	answer := doc.Paths.Value(pattern).GetOperation(method).Responses.Status(res.StatusCode)
	require.NotNil(r.t, answer, "openapi.yaml does not name the status %d", res.StatusCode)
	if res.StatusCode != http.StatusNoContent {
		var v any
		require.NoError(r.t, json.Unmarshal(b, &v))
		require.NoError(r.t, answer.Value.Content.Get("application/json").Schema.Value.VisitJSON(v), string(b))
	}
	return res.StatusCode, b
}

func (r *hookRig) token(role, user string) string {
	claims := map[string]any{"role": role}
	if user != "" {
		claims["sub"] = user
	}
	return r.issuer.Token(r.t, claims)
}

func (r *hookRig) create(url, user string, types ...string) Webhook {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"url": url, "types": types})
	require.NoError(r.t, err)
	status, b := r.request("POST", "/odin/v1/webhooks", "", r.token("developer", user), string(body))
	require.Equal(r.t, 201, status, string(b))
	var w Webhook
	require.NoError(r.t, json.Unmarshal(b, &w))
	return w
}

func (r *hookRig) read(id string) store.Webhook {
	r.t.Helper()
	w, err := r.hooks.Store.Webhook(context.Background(), id)
	require.NoError(r.t, err)
	return w
}

func (r *hookRig) event(kind, data string) queue.Message {
	return queue.Message{V: queue.Form, ID: ids.New("evt"), At: r.clock.Now().Format(stampForm), Tenant: r.hooks.Store.Tenant,
		Type: kind, Data: json.RawMessage(data)}
}

// fan hands out events and returns the work items.
func (r *hookRig) fan(events ...queue.Message) []queue.Message {
	r.t.Helper()
	require.NoError(r.t, r.hooks.FanOut(context.Background(), events))
	return r.queue.take()
}

func (r *hookRig) one(kind string) queue.Message {
	r.t.Helper()
	items := r.fan(r.event(kind, `{"user":"usr_01j00000000000000000000000"}`))
	require.Len(r.t, items, 1)
	return items[0]
}

func (r *hookRig) handle(m queue.Message) time.Duration {
	return r.hooks.Handle(context.Background(), m)
}

func TestSignature_VerifiesInReceiver(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.user.")
	event := r.event("heimdall.user.created", `{"user":"usr_01j00000000000000000000000","text":"<a&b>"}`)
	items := r.fan(event)
	require.Zero(t, r.handle(items[0]))
	calls := to.got()
	require.Len(t, calls, 1)
	at := calls[0].header.Get("odin-webhook-timestamp")
	require.Equal(t, strconv.FormatInt(r.clock.Now().Unix(), 10), at)
	// As a receiver does it: the secret as it was shown, the timestamp, a dot and the bytes that came.
	mac := hmac.New(sha256.New, []byte(w.Secret))
	mac.Write([]byte(at + "." + string(calls[0].body)))
	require.Equal(t, "v1="+hex.EncodeToString(mac.Sum(nil)), calls[0].header.Get("odin-webhook-signature"))
	var sent queue.Message
	require.NoError(t, json.Unmarshal(calls[0].body, &sent))
	require.Equal(t, event.ID, sent.ID)
	id := calls[0].header.Get("odin-webhook-id")
	require.Equal(t, domain.DeliveryPrefix, ids.Prefix(id))

	// The same event handed out again has the same id, and is not sent again.
	again := r.fan(event)
	require.Contains(t, string(again[0].Data), id)
	require.Zero(t, r.handle(again[0]))
	require.Zero(t, r.handle(items[0]))
	require.Len(t, to.got(), 1)
}

func TestSecret_ShownOnce(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	require.True(t, strings.HasPrefix(w.Secret, "whs_"))
	require.Len(t, w.Secret, 4+43)
	require.NotContains(t, r.read(w.ID).SecretSealed, w.Secret)
	token := r.token("developer", "")
	_, list := r.request("GET", "/odin/v1/webhooks", "", r.token("reader", ""), "")
	require.Contains(t, string(list), w.ID)
	require.NotContains(t, string(list), "whs_")
	_, changed := r.request("PATCH", "/odin/v1/webhooks/{id}", w.ID, token, `{"version":1,"enabled":true}`)
	require.NotContains(t, string(changed), "whs_")

	// A new secret: the old one signs nothing more, not even a delivery that was waiting.
	item := r.one("heimdall.user.created")
	status, b := r.request("POST", "/odin/v1/webhooks/{id}/secret", w.ID, token, "")
	require.Equal(t, 200, status)
	var next struct{ Secret string }
	require.NoError(t, json.Unmarshal(b, &next))
	require.NotEqual(t, w.Secret, next.Secret)
	require.Zero(t, r.handle(item))
	c := to.got()[0]
	at := c.header.Get("odin-webhook-timestamp")
	require.Equal(t, Signature([]byte(next.Secret), at, c.body), c.header.Get("odin-webhook-signature"))
	require.NotContains(t, r.logs.String(), "whs_")
}

func TestTypes_PrefixMatch(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	r.create(to.url, "", "heimdall.user.", "muninn.space.deleted")
	for kind, n := range map[string]int{"heimdall.user.created": 1, "muninn.space.deleted": 1, "heimdall.group.created": 0,
		"muninn.space.created": 0, "cmd.mail.send": 0, "heimdall.users.created": 0} {
		require.Len(t, r.fan(r.event(kind, `{}`)), n, kind)
	}
	// What the record of events leaves out: a message that cannot be read.
	bad := r.event("heimdall.user.created", `{}`)
	bad.At = "yesterday"
	require.Empty(t, r.fan(bad))
	token := r.token("developer", "")
	for _, types := range []string{`[]`, `["heimdall"]`, `["cmd."]`, `["cmd.mail."]`, `["."]`, `["Heimdall."]`,
		`["heimdall..user"]`, `["heimdall.*"]`} {
		status, _ := r.request("POST", "/odin/v1/webhooks", "", token, `{"url":"https://a.example.test/","types":`+types+`}`)
		require.Equal(t, 400, status, types)
	}
}

func TestPermissions(t *testing.T) {
	r := newHooks(t)
	body := `{"url":"https://a.example.test/","types":["heimdall."]}`
	for _, token := range []string{r.token("reader", ""), r.issuer.Key(t, "odin.events.read")} {
		status, _ := r.request("POST", "/odin/v1/webhooks", "", token, body)
		require.Equal(t, 403, status)
	}
	// Whoever may give an endpoint events may read them.
	for _, role := range []string{"owner", "admin", "developer", "reader"} {
		if authz.RoleHolds(role, writeHooks) {
			require.True(t, authz.RoleHolds(role, readEvents), role)
		}
	}
}

func TestMaker_NoLongerAMember(t *testing.T) {
	for _, event := range []string{`heimdall.member.changed {"user":"%s","role":""}`, `heimdall.user.deleted {"user":"%s"}`} {
		r, to := newHooks(t), newReceiver(t)
		maker, other := ids.New("usr"), ids.New("usr")
		w := r.create(to.url, maker, "heimdall.")
		kept := r.create(to.url, other, "heimdall.")
		require.Len(t, r.fan(r.event("heimdall.member.changed", `{"user":"`+maker+`","role":"reader"}`)), 2, "still reads")
		kind, data, _ := strings.Cut(strings.Replace(event, "%s", maker, 1), " ")
		items := r.fan(r.event(kind, data))
		require.Len(t, items, 1, "not even the event of the removal")
		require.False(t, r.read(w.ID).Enabled)
		require.True(t, r.read(kept.ID).Enabled)
		require.Len(t, r.queue.Sent("odin.odin.alert.raised"), 1)
	}
}

func TestAddressChange_MovesResponsibility(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	maker, other := ids.New("usr"), ids.New("usr")
	w := r.create(to.url, maker, "heimdall.")
	status, _ := r.request("PATCH", "/odin/v1/webhooks/{id}", w.ID, r.token("developer", other),
		`{"version":1,"url":"`+to.url+`/new"}`)
	require.Equal(t, 200, status)
	r.fan(r.event("heimdall.user.deleted", `{"user":"`+other+`"}`))
	require.False(t, r.read(w.ID).Enabled)
}

func TestRetry_Schedule(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	to.answer(500)
	item := r.one("heimdall.user.created")
	began := r.clock.Now()
	waits := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour}
	for n, wait := range waits {
		require.Equal(t, wait, r.handle(item), "try %d", n+1)
		require.Len(t, to.got(), n+1)
		// The queue brings it back after 5 minutes at most: nothing is sent before its time.
		for left := wait; left > 0; left -= 5 * time.Minute {
			require.Equal(t, left, r.handle(item))
			require.Len(t, to.got(), n+1)
			r.clock.Add(min(left, 5*time.Minute))
		}
	}
	require.Zero(t, r.handle(item), "dropped after the eighth")
	require.Zero(t, r.handle(item))
	require.Len(t, to.got(), 8)
	_, _, dropped := r.hooks.Counts()
	require.Equal(t, float64(1), dropped)
	require.Equal(t, began.UnixMilli(), r.read(w.ID).FailingSince, "the first failure")
	require.Less(t, r.clock.Now().Sub(began), itemLife, "the queue keeps it long enough")
	ids := map[string]bool{}
	for _, c := range to.got() {
		ids[c.header.Get("odin-webhook-id")] = true
	}
	require.Len(t, ids, 1, "one id for all tries")
}

func TestSuccess_ClearsFailure(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	to.answer(503)
	item := r.one("heimdall.user.created")
	require.Positive(t, r.handle(item))
	require.NotZero(t, r.read(w.ID).FailingSince)
	to.answer(204)
	r.clock.Add(time.Minute)
	require.Zero(t, r.handle(item))
	require.Zero(t, r.read(w.ID).FailingSince)
}

func TestDisable_After3Days_RaisesAlert(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	to.answer(500)
	item := r.one("heimdall.user.created")
	require.Positive(t, r.handle(item))
	r.clock.Add(72 * time.Hour)
	require.NoError(t, r.hooks.DisableFailing(context.Background()))
	require.True(t, r.read(w.ID).Enabled, "not yet")
	r.clock.Add(time.Minute)
	require.NoError(t, r.hooks.DisableFailing(context.Background()))
	require.NoError(t, r.hooks.DisableFailing(context.Background()))
	require.False(t, r.read(w.ID).Enabled)
	require.Len(t, r.queue.Sent("odin.odin.webhook.disabled"), 1)
	raised := r.queue.Sent("odin.odin.alert.raised")
	require.Len(t, raised, 1)
	require.JSONEq(t, `{"key":"odin.webhook.disabled","severity":"warning","data":{"webhook":"`+w.ID+`"}}`, string(raised[0].Data))
	require.Zero(t, r.handle(item), "a waiting delivery of a switched off endpoint ends")
	require.Len(t, to.got(), 1)

	status, b := r.request("PATCH", "/odin/v1/webhooks/{id}", w.ID, r.token("admin", ""),
		`{"version":`+strconv.FormatInt(r.read(w.ID).Version, 10)+`,"enabled":true}`)
	require.Equal(t, 200, status, string(b))
	require.Zero(t, r.read(w.ID).FailingSince)
}

func TestDisable_QueueAway_TheAlertWaits(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	require.NoError(t, r.hooks.Store.WebhookFailed(context.Background(), w.ID))
	r.clock.Add(73 * time.Hour)
	r.queue.SetDown(true)
	require.NoError(t, r.hooks.DisableFailing(context.Background()))
	require.False(t, r.read(w.ID).Enabled)
	require.Empty(t, r.queue.Sent("odin.odin.alert.raised"))
	r.queue.SetDown(false)
	require.NoError(t, outbox.Flush(context.Background(), r.hooks.Store, r.queue))
	require.Len(t, r.queue.Sent("odin.odin.webhook.disabled"), 1)
	require.Len(t, r.queue.Sent("odin.odin.alert.raised"), 1)
}

func TestNetguard_AtSaveAndAtDelivery(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	saved := r.create(to.url, "", "heimdall.")
	item := r.one("heimdall.user.created")
	// What the program uses.
	r.hooks.Check, r.hooks.Client = nil, nil
	token := r.token("developer", "")
	for _, url := range []string{to.url, "http://127.0.0.1:1/", "https://169.254.169.254/", "https://[::1]/",
		"https://localhost/", "http://8.8.8.8/", "ftp://a.example.test/", "https://u:p@8.8.8.8/", "https://8.8.8.8:0/",
		"https://8.8.8.8:70000/", "https://8.8.8.8/#f", "https://2130706433/", "8.8.8.8", "https://8.8.8.8/" + strings.Repeat("a", 2100)} {
		status, b := r.request("POST", "/odin/v1/webhooks", "", token, `{"url":"`+url+`","types":["heimdall."]}`)
		require.Equal(t, 400, status, "%s %s", url, b)
		status, _ = r.request("PATCH", "/odin/v1/webhooks/{id}", saved.ID, token, `{"version":1,"url":"`+url+`x"}`)
		require.Equal(t, 400, status, url)
	}
	// The address was accepted when it was saved; the name now leads to this machine. Nothing reaches it.
	require.Equal(t, time.Minute, r.handle(item))
	require.Empty(t, to.got())
	status, b := r.request("POST", "/odin/v1/webhooks/{id}/test", saved.ID, token, "")
	require.Equal(t, 200, status)
	require.Contains(t, string(b), `"status":0`)
	require.Empty(t, to.got())
}

func TestRedirect_NotFollowed(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	r.create(to.url, "", "heimdall.")
	to.answer(http.StatusFound)
	require.Equal(t, time.Minute, r.handle(r.one("heimdall.user.created")))
	require.Len(t, to.got(), 1)
}

func TestAnswer_EndlessHugeOrSlow(t *testing.T) {
	stop := make(chan struct{})
	endless := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 64<<10))
		w.(http.Flusher).Flush()
		select {
		case <-stop:
		case <-req.Context().Done():
		}
	}))
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		select {
		case <-stop:
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(endless.Close)
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(stop) })
	r := newHooks(t)
	r.create(endless.URL, "", "heimdall.")
	r.hooks.Timeout = time.Hour // an answer that is read would never end
	require.Zero(t, r.handle(r.one("heimdall.user.created")), "the status is all that is read")

	r = newHooks(t)
	r.create(slow.URL, "", "heimdall.")
	r.hooks.Timeout = 200 * time.Millisecond
	require.Equal(t, time.Minute, r.handle(r.one("heimdall.user.created")))
}

func TestOneEndpoint_Bounded(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	inside := 0
	hang := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		inside++
		mu.Unlock()
		<-release
	}))
	t.Cleanup(hang.Close)
	r, to := newHooks(t), newReceiver(t)
	r.create(hang.URL, "", "heimdall.")
	r.create(to.url, "", "muninn.")
	var events []queue.Message
	for range perEndpoint + 1 {
		events = append(events, r.event("heimdall.user.created", `{}`))
	}
	items := r.fan(events...)
	var calls sync.WaitGroup
	for _, item := range items[:perEndpoint] {
		calls.Go(func() { r.handle(item) })
	}
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return inside == perEndpoint }, time.Minute, time.Millisecond)
	require.Equal(t, time.Second, r.handle(items[perEndpoint]), "left for later, not waited for")
	require.Zero(t, r.handle(r.one("muninn.space.created")), "another endpoint is not held up")
	require.Less(t, 20*perEndpoint, workers, "every endpoint can hang and one worker is still free")
	close(release)
	calls.Wait()
}

// Two copies that are given the same item make one call; a copy that stops before it wrote that the answer came
// makes it again, which "at least once" allows, under the same id.
func TestTwoCopies_AndACrash(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	r.create(to.url, "", "heimdall.")
	item := r.one("heimdall.user.created")
	var it struct{ Delivery string }
	require.NoError(t, json.Unmarshal(item.Data, &it))
	claim := cache.Key("odin", "whd_state", it.Delivery)
	require.NoError(t, r.cache.Set(context.Background(), claim, "sending", claimLife))
	require.Positive(t, r.handle(item), "another copy is sending it")
	require.Empty(t, to.got())
	r.clock.Add(2 * claimLife)
	require.Zero(t, r.handle(item))
	require.Len(t, to.got(), 1)
}

func TestDeliveries_KeepLast100_NoBody(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url+"/hook?token=address-secret", "", "heimdall.")
	to.answer(500)
	require.Positive(t, r.handle(r.one("heimdall.user.created")))
	to.answer(200)
	for range 104 {
		r.clock.Add(time.Second)
		require.Zero(t, r.handle(r.one("heimdall.user.created")))
	}
	status, b := r.request("GET", "/odin/v1/webhooks/{id}/deliveries", w.ID, r.token("reader", ""), "")
	require.Equal(t, 200, status)
	var list struct{ Deliveries []Attempt }
	require.NoError(t, json.Unmarshal(b, &list))
	require.Len(t, list.Deliveries, 100)
	require.Equal(t, r.clock.Now().Format(stampForm), list.Deliveries[0].At, "newest first")
	members, err := r.cache.SMembers(context.Background(), listKey(w.ID))
	require.NoError(t, err)
	require.Len(t, members, 100)
	published, err := json.Marshal(r.queue.Sent(""))
	require.NoError(t, err)
	for _, text := range []string{string(b), strings.Join(members, ""), r.logs.String(), string(published)} {
		for _, hidden := range []string{"address-secret", "127.0.0.1", "usr_01j", "what-the-receiver-said", w.Secret} {
			if hidden == "usr_01j" && text == string(published) {
				continue // the actor of a change
			}
			require.NotContains(t, text, hidden)
		}
	}
}

func TestNothingOfAFailureIsTold(t *testing.T) {
	r := newHooks(t)
	w := r.create("http://127.0.0.1:1/?token=address-secret", "", "heimdall.")
	require.Positive(t, r.handle(r.one("heimdall.user.created")))
	status, b := r.request("POST", "/odin/v1/webhooks/{id}/test", w.ID, r.token("developer", ""), "")
	require.Equal(t, 200, status)
	require.NotContains(t, string(b)+r.logs.String(), "address-secret")
	require.NotContains(t, r.logs.String(), "127.0.0.1:1")
}

func TestLimit20(t *testing.T) {
	r := newHooks(t)
	for range domain.MaxWebhooks - 1 {
		r.create("https://a.example.test/", "", "heimdall.")
	}
	token := r.token("developer", "")
	var all sync.WaitGroup
	statuses := make(chan int, 8)
	for range cap(statuses) {
		all.Go(func() {
			req, err := http.NewRequest("POST", r.url+"/odin/v1/webhooks",
				strings.NewReader(`{"url":"https://a.example.test/","types":["heimdall."]}`))
			if err != nil {
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			_ = res.Body.Close()
			statuses <- res.StatusCode
		})
	}
	all.Wait()
	close(statuses)
	got := map[int]int{}
	for s := range statuses {
		got[s]++
	}
	require.Equal(t, map[int]int{201: 1, 409: 7}, got)
	rows, err := r.hooks.Store.Webhooks(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, domain.MaxWebhooks)
	status, b := r.request("POST", "/odin/v1/webhooks", "", token, `{"url":"https://a.example.test/","types":["heimdall."]}`)
	require.Equal(t, 409, status)
	require.Contains(t, string(b), "webhook_limit")
}

func TestRoutes_VersionDeleteAndUnknown(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	token := r.token("developer", "")
	status, _ := r.request("PATCH", "/odin/v1/webhooks/{id}", w.ID, token, `{"version":1,"types":["muninn."]}`)
	require.Equal(t, 200, status)
	status, _ = r.request("PATCH", "/odin/v1/webhooks/{id}", w.ID, token, `{"version":1,"types":["saga."]}`)
	require.Equal(t, 409, status)
	require.Equal(t, []string{"muninn."}, r.read(w.ID).Types)
	item := r.one("muninn.space.created")
	status, _ = r.request("PATCH", "/odin/v1/webhooks/{id}", w.ID, token, `{"version":2,"types":["saga."]}`)
	require.Equal(t, 200, status)
	require.Zero(t, r.handle(item), "no longer asked for")
	require.Empty(t, to.got())
	status, _ = r.request("DELETE", "/odin/v1/webhooks/{id}", w.ID, token, "")
	require.Equal(t, 204, status)
	for _, c := range [][3]string{{"DELETE", "/odin/v1/webhooks/{id}", ""}, {"PATCH", "/odin/v1/webhooks/{id}", `{"version":1}`},
		{"POST", "/odin/v1/webhooks/{id}/secret", ""}, {"POST", "/odin/v1/webhooks/{id}/test", ""},
		{"GET", "/odin/v1/webhooks/{id}/deliveries", ""}} {
		status, _ = r.request(c[0], c[1], w.ID, token, c[2])
		require.Equal(t, 404, status, c)
	}
}

func TestWaiting_BoundedForOneEndpoint(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	for n := range mostWaiting - 1 {
		require.NoError(t, r.cache.SAdd(context.Background(), openKey(w.ID), strconv.Itoa(n)))
	}
	require.Len(t, r.fan(r.event("heimdall.user.created", `{}`), r.event("heimdall.user.created", `{}`)), 1)
	_, _, dropped := r.hooks.Counts()
	require.Equal(t, float64(1), dropped)
}

func TestHostileItem_Ends(t *testing.T) {
	r := newHooks(t)
	for _, data := range []string{`{}`, `[`, `{"delivery":"x","webhook":"y","event":{}}`} {
		require.Zero(t, r.handle(queue.Message{Data: json.RawMessage(data)}))
	}
}

// Over the real queue: an event on EVENTS reaches the receiver, while another receiver hangs.
func TestWebhooks_OverTheQueue(t *testing.T) {
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(hang.Close)
	r, to := newHooks(t), newReceiver(t)
	r.create(hang.URL, "", "muninn.")
	r.create(to.url, "", "muninn.")

	rig := newRig(t, "")
	own := "T_" + strings.ToUpper(rig.name)
	work := "odin.cmd.t" + rig.name + ".webhook"
	js := rig.js
	ctx := context.Background()
	_, err := js.CreateStream(ctx, streamOf(own, work))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, js.DeleteStream(ctx, own)) })
	r.hooks.Queue, r.hooks.WorkSubject = rig.queue, work
	running, stop := context.WithCancel(ctx)
	var all sync.WaitGroup
	all.Go(func() {
		_ = r.hooks.Fan(running, rig.queue, "odin-events-webhooks-test-"+rig.name, []string{rig.subject + ">"}, nil)
	})
	all.Go(func() { _ = r.hooks.Deliver(running, rig.queue, own, "odin-events-deliver-"+rig.name) })
	t.Cleanup(func() {
		stop()
		close(release)
		all.Wait()
		_ = rig.stream.DeleteConsumer(ctx, "odin-events-webhooks-test-"+rig.name)
	})
	rig.publish(t, rig.message(r.clock.Now(), "made", `{}`))
	require.Eventually(t, func() bool { return len(to.got()) == 1 }, time.Minute, 20*time.Millisecond)
}

func streamOf(name, subject string) jetstream.StreamConfig {
	return jetstream.StreamConfig{Name: name, Subjects: []string{subject}, Retention: jetstream.WorkQueuePolicy,
		Storage: jetstream.MemoryStorage, MaxAge: time.Hour, MaxBytes: 1 << 20}
}

// Not even an endpoint that a row names "cmd." is given a command: it can hold a code or a link.
func TestCommands_NeverDelivered(t *testing.T) {
	r, to := newHooks(t), newReceiver(t)
	w := r.create(to.url, "", "heimdall.")
	_, err := r.hooks.Store.PutWebhook(context.Background(), store.Webhook{ID: w.ID, URL: to.url, Types: []string{"cmd."},
		Enabled: true, CreatedBy: w.CreatedBy}, 1)
	require.NoError(t, err)
	command := r.event("cmd.mail.send", `{"code":"918273"}`)
	require.Empty(t, r.fan(command))
	data, err := json.Marshal(command)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"delivery": ids.New(domain.DeliveryPrefix), "webhook": w.ID,
		"event": json.RawMessage(data)})
	require.NoError(t, err)
	require.Zero(t, r.handle(queue.Message{Data: body}))
	require.Empty(t, to.got())
}

func TestAddress_WholeOnlyForWhoMayChangeIt(t *testing.T) {
	r := newHooks(t)
	const address = "https://hooks.example.test:8443/services/T0/path-secret?token=query-secret"
	r.create(address, "", "heimdall.")
	_, b := r.request("GET", "/odin/v1/webhooks", "", r.token("reader", ""), "")
	require.Contains(t, string(b), `"url_shortened":true`)
	require.NotContains(t, string(b), "-secret")
	_, b = r.request("GET", "/odin/v1/webhooks", "", r.token("developer", ""), "")
	require.Contains(t, string(b), "path-secret")
}
