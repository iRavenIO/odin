//go:build integration

package events

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// keep changes odin.events.keep_days as a member would.
func (f *fakeSettings) keep(days int64) {
	f.mu.Lock()
	f.days = days
	f.mu.Unlock()
	f.onDays()
}

type locked struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *locked) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type rig struct {
	env      *testkit.Env
	svc      *Service
	settings *fakeSettings
	queue    *queue.Conn
	js       jetstream.JetStream
	stream   jetstream.Stream
	issuer   *testkit.Issuer
	url      string
	log      *locked
	// name keeps this test's subjects and consumer apart from everyone else's.
	name, consumer, subject string
}

// newRig is the service over the development stack, with the test's own tenant. address, if given, is where the
// trace store is reached instead of at the stack's.
func newRig(t *testing.T, address string) *rig {
	t.Helper()
	ctx := context.Background()
	env := testkit.Stack(t)
	admin := env.ClickHouse("default")
	_, err := migrate.ClickHouse(ctx, admin, testkit.Stack(t).Name(), "odin", odin.Migrations)
	require.NoError(t, err)

	r := &rig{env: env, queue: env.Queue(), log: &locked{}, name: strings.ToLower(env.Tenant[4:])}
	r.consumer, r.subject = Consumer+"-test-"+r.name, "odin.muninn."+r.name+"."
	logx.Setup(r.log, "odin", true)
	t.Cleanup(func() { logx.Setup(io.Discard, "odin", false) })
	if address == "" {
		address = env.Var("DEV_TRACE_STORE_NATIVE")
	}
	r.settings = &fakeSettings{endpoint: address, user: env.Var("DEV_TRACE_STORE_USER"),
		password: env.Var("DEV_TRACE_STORE_PASSWORD"), days: 400}
	cache := env.Cache()
	r.svc = New(env.Tenant, "odin", r.settings, cache)
	t.Cleanup(r.svc.Close)

	nc, err := nats.Connect(env.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	r.js, err = jetstream.New(nc)
	require.NoError(t, err)
	require.NoError(t, r.queue.EnsureStreams(ctx))
	r.stream, err = r.js.Stream(ctx, Stream)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, admin.Exec(ctx, "DELETE FROM odin.event WHERE tenant = ?", env.Tenant))
		require.NoError(t, r.stream.Purge(ctx, jetstream.WithPurgeSubject(r.subject+">")))
		if err := r.stream.DeleteConsumer(ctx, r.consumer); err != nil {
			require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
		}
	})

	r.issuer = testkit.NewIssuer(t, cache, clock.System{})
	server := httptest.NewServer(Routes(authz.Deps{
		Limits:       httpx.Limits{Product: env.Tenant, Cache: cache, Clock: clock.System{}, Proxies: 1},
		BaseURL:      r.issuer.Base,
		InstallState: func(context.Context) (string, error) { return "installed", nil },
		Verifier:     r.issuer.Verifier(),
	}, r.svc).Public())
	t.Cleanup(server.Close)
	r.url = server.URL
	return r
}

// record runs the recorder until the test ends.
func (r *rig) record(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.svc.Record(ctx, r.queue, r.consumer, []string{r.subject + ">"}, func() bool { return true })
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func (r *rig) message(at time.Time, what, data string) queue.Message {
	return queue.Message{V: queue.Form, ID: ids.New("evt"), At: at.UTC().Format("2006-01-02T15:04:05.000Z"),
		Tenant: r.env.Tenant, Type: "muninn." + r.name + "." + what,
		Actor: &queue.Actor{Kind: "user", ID: "usr_01j00000000000000000000000"}, Data: []byte(data)}
}

// send puts bytes on the queue with no id of the queue's own, so that the same bytes are two messages.
func (r *rig) send(t *testing.T, b []byte) {
	t.Helper()
	_, err := r.js.Publish(context.Background(), r.subject+"thing", b)
	require.NoError(t, err)
}

func (r *rig) publish(t *testing.T, m queue.Message) {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	r.send(t, b)
}

// waiting is how many messages the consumer has not yet ended.
func (r *rig) waiting(t *testing.T) (int, bool) {
	t.Helper()
	c, err := r.stream.Consumer(context.Background(), r.consumer)
	if err != nil {
		return 0, false
	}
	info, err := c.Info(context.Background())
	require.NoError(t, err)
	return int(info.NumPending) + info.NumAckPending, true
}

// settle waits until every message was acknowledged or ended. It has no limit of its own: a message that is never
// ended is seen by the limit of the test run.
func (r *rig) settle(t *testing.T) {
	t.Helper()
	for {
		if n, ok := r.waiting(t); ok && n == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *rig) get(t *testing.T, ctx context.Context, token, query string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", r.url+"/odin/v1/events?"+query, nil)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	agrees(t, resp.StatusCode, b)
	return resp.StatusCode, b
}

// agrees holds a real answer to openapi.yaml.
func agrees(t *testing.T, status int, body []byte) {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile("../../openapi.yaml")
	require.NoError(t, err)
	answer := doc.Paths.Value("/odin/v1/events").Get.Responses.Status(status)
	require.NotNil(t, answer, "openapi.yaml does not name the status %d", status)
	var v any
	require.NoError(t, json.Unmarshal(body, &v))
	require.NoError(t, answer.Value.Content.Get("application/json").Schema.Value.VisitJSON(v), string(body))
}

func (r *rig) list(t *testing.T, query string) Page {
	t.Helper()
	status, b := r.get(t, context.Background(), r.issuer.Token(t, map[string]any{"role": "reader"}), query)
	require.Equal(t, http.StatusOK, status, string(b))
	var p Page
	require.NoError(t, json.Unmarshal(b, &p))
	return p
}

func (r *rig) refused(t *testing.T, query, field string) {
	t.Helper()
	status, b := r.get(t, context.Background(), r.issuer.Token(t, map[string]any{"role": "reader"}), query)
	require.Equal(t, http.StatusBadRequest, status, "%s: %s", query, b)
	require.Contains(t, string(b), `"`+field+`"`, query)
}

func found(p Page) []string {
	out := []string{}
	for _, e := range p.Events {
		out = append(out, e.ID)
	}
	return out
}

// put writes rows as the recorder would, without the queue.
func (r *rig) put(t *testing.T, messages ...queue.Message) {
	t.Helper()
	var rows [][]any
	for _, m := range messages {
		row, ok := rowOf(m)
		require.True(t, ok)
		rows = append(rows, row)
	}
	require.NoError(t, r.svc.Insert(context.Background(), rows))
}

// gate holds the first insert until it is let go, and then fails it.
type gate struct {
	to             Inserter
	entered, leave chan struct{}
	calls          atomic.Int64
	failed         atomic.Int64
}

func (g *gate) Insert(ctx context.Context, rows [][]any) error {
	if g.calls.Add(1) == 1 && g.entered != nil {
		g.entered <- struct{}{}
		<-g.leave
		return errStore
	}
	err := g.to.Insert(ctx, rows)
	if err != nil {
		g.failed.Add(1)
	}
	return err
}

func TestRecord_BatchAckOnlyAfterInsert(t *testing.T) {
	r := newRig(t, "")
	g := &gate{to: r.svc, entered: make(chan struct{}), leave: make(chan struct{})}
	r.svc.recorder.Store = g
	a, b := r.message(time.Now(), "a", `{}`), r.message(time.Now(), "b", `{}`)
	r.publish(t, a)
	r.publish(t, b)
	r.record(t)

	<-g.entered
	n, ok := r.waiting(t)
	require.True(t, ok)
	require.Equal(t, 2, n, "nothing is acknowledged while the insert runs")
	close(g.leave)

	r.settle(t)
	require.ElementsMatch(t, []string{a.ID, b.ID}, found(r.list(t, "")), "a failed insert loses nothing")
}

func TestRecord_RepeatedMessageOnce(t *testing.T) {
	r := newRig(t, "")
	r.record(t)
	m := r.message(time.Now(), "a", `{}`)
	r.publish(t, m)
	r.settle(t)
	r.publish(t, m)
	r.publish(t, m)
	r.settle(t)
	require.Equal(t, []string{m.ID}, found(r.list(t, "")))
}

func TestRecord_UnreadableCostsOnlyItself(t *testing.T) {
	r := newRig(t, "")
	r.record(t)
	r.send(t, []byte("not an envelope"))
	for _, change := range []func(*queue.Message){
		func(m *queue.Message) { m.At = "yesterday" },
		func(m *queue.Message) { m.At = "3000-01-01T00:00:00Z" },
		func(m *queue.Message) { m.ID = "" },
	} {
		m := r.message(time.Now(), "bad", `{}`)
		change(&m)
		r.publish(t, m)
	}
	good := r.message(time.Now(), "good", `{}`)
	r.publish(t, good)
	r.settle(t)
	require.Equal(t, []string{good.ID}, found(r.list(t, "")))
	require.EqualValues(t, 4, r.svc.Malformed())
}

func TestRecord_StoreDown_NothingLost(t *testing.T) {
	env := testkit.Stack(t)
	way := newRelay(t, env.Var("DEV_TRACE_STORE_NATIVE"))
	r := newRig(t, way.address)
	g := &gate{to: r.svc}
	r.svc.recorder.Store = g
	way.down()

	// No store: the route says so and names nothing of it.
	status, body := r.get(t, context.Background(), r.issuer.Token(t, map[string]any{"role": "reader"}), "")
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Contains(t, string(body), "store_unavailable")
	require.NotContains(t, string(body), way.address)

	var want []string
	r.record(t)
	for range 5 {
		m := r.message(time.Now(), "a", `{}`)
		want = append(want, m.ID)
		r.publish(t, m)
	}
	for g.failed.Load() == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	n, _ := r.waiting(t)
	require.Equal(t, 5, n, "the record waits in the queue")

	way.up()
	r.settle(t)
	require.ElementsMatch(t, want, found(r.list(t, "")))
}

func TestEvents_FilterByIdInData(t *testing.T) {
	r := newRig(t, "")
	const who, other = "usr_01j00000000000000000000007", "usr_01j00000000000000000000008"
	now := time.Now()
	in := r.message(now, "one.made", `{"deep":[{"member":"`+who+`"}]}`)
	key := r.message(now.Add(-time.Second), "two.made", `{"`+who+`":"`+other+`"}`)
	in.Actor = &queue.Actor{Kind: "key", ID: "key_01j00000000000000000000009"}
	nobody := r.message(now.Add(-2*time.Second), "three.made", `{"n":1}`)
	nobody.Actor = nil
	r.put(t, in, key, nobody)

	require.Equal(t, []string{in.ID, key.ID, nobody.ID}, found(r.list(t, "")), "newest first")
	require.Equal(t, []string{in.ID}, found(r.list(t, "id="+who)))
	require.Equal(t, []string{key.ID}, found(r.list(t, "id="+other)))
	require.Equal(t, []string{in.ID}, found(r.list(t, "actor=key_01j00000000000000000000009")))
	require.Equal(t, []string{key.ID}, found(r.list(t, "type=muninn."+r.name+".two.")))
	require.Empty(t, r.list(t, "type=two.").Events, "the beginning, not any part")

	p := r.list(t, "")
	require.JSONEq(t, `{"deep":[{"member":"`+who+`"}]}`, string(p.Events[0].Data))
	require.Equal(t, &Actor{Kind: "key", ID: "key_01j00000000000000000000009"}, p.Events[0].Actor)
	require.Nil(t, p.Events[2].Actor)
	require.Equal(t, in.At, p.Events[0].At)

	for query, field := range map[string]string{"id=who": "id", "type=a%27+OR+1%3D1": "type",
		"actor=a%27+OR+%271": "actor", "limit=201": "limit", "limit=0": "limit"} {
		r.refused(t, query, field)
	}
}

func TestEvents_RangeLimits(t *testing.T) {
	r := newRig(t, "")
	now := time.Now()
	recent, older := r.message(now.Add(-time.Hour), "a", `{}`), r.message(now.Add(-25*time.Hour), "b", `{}`)
	r.put(t, recent, older)
	at := func(t time.Time) string { return url.QueryEscape(t.UTC().Format(time.RFC3339Nano)) }

	require.Equal(t, []string{recent.ID}, found(r.list(t, "")), "the last 24 hours by default")
	require.Equal(t, []string{recent.ID, older.ID}, found(r.list(t, "from="+at(now.Add(-26*time.Hour)))))
	require.Equal(t, []string{older.ID}, found(r.list(t, "to="+at(now.Add(-2*time.Hour)))), "24 hours before to")
	require.Len(t, r.list(t, "from="+at(now.Add(-31*24*time.Hour))+"&to="+at(now)).Events, 2)

	r.refused(t, "from="+at(now.Add(-31*24*time.Hour-time.Second))+"&to="+at(now), "from")
	r.refused(t, "from="+at(now.Add(-32*24*time.Hour)), "from")
	r.refused(t, "from="+at(now)+"&to="+at(now.Add(-time.Hour)), "from")
	r.refused(t, "from=yesterday", "from")
	r.refused(t, "to=2000000000", "to")
	r.refused(t, "from=0001-01-01T00:00:00Z&to=0001-01-02T00:00:00Z", "from")
}

func TestEvents_RowsPastTheirTimeAreNotShown(t *testing.T) {
	r := newRig(t, "")
	then := time.Now().Add(-40 * 24 * time.Hour)
	m := r.message(then, "a", `{}`)
	r.put(t, m)
	query := "from=" + url.QueryEscape(then.Add(-time.Hour).UTC().Format(time.RFC3339)) +
		"&to=" + url.QueryEscape(then.Add(time.Hour).UTC().Format(time.RFC3339))
	require.Equal(t, []string{m.ID}, found(r.list(t, query)))
	r.settings.keep(30)
	require.Empty(t, r.list(t, query).Events, "the store still has the row")
}

func TestEvents_OnlyTheInstallationsOwn(t *testing.T) {
	r := newRig(t, "")
	mine, theirs := r.message(time.Now(), "a", `{}`), r.message(time.Now(), "a", `{}`)
	theirs.Tenant = ids.New("tnt")
	r.put(t, mine, theirs)
	t.Cleanup(func() {
		require.NoError(t, r.env.ClickHouse("odin").Exec(context.Background(), "DELETE FROM odin.event WHERE tenant = ?",
			theirs.Tenant))
	})
	require.Equal(t, []string{mine.ID}, found(r.list(t, "")))
}

func TestEvents_Pages(t *testing.T) {
	r := newRig(t, "")
	now := time.Now().Add(-time.Minute)
	// Three share a millisecond, so that a page can end between them.
	messages := []queue.Message{r.message(now, "a", `{}`), r.message(now, "a", `{}`), r.message(now, "a", `{}`),
		r.message(now.Add(-time.Second), "a", `{}`), r.message(now.Add(-2*time.Second), "a", `{}`)}
	r.put(t, messages...)

	var got []string
	query, pages := "limit=2", 0
	for {
		p := r.list(t, query)
		got, pages = append(got, found(p)...), pages+1
		require.LessOrEqual(t, pages, 3)
		if p.NextCursor == nil {
			break
		}
		query = "limit=2&cursor=" + *p.NextCursor
	}
	together := []string{messages[0].ID, messages[1].ID, messages[2].ID}
	slices.Sort(together)
	slices.Reverse(together)
	require.Equal(t, append(together, messages[3].ID, messages[4].ID), got)

	for _, cursor := range []string{"!!!", httpx.EncodeCursor(map[string]any{"a": 1, "i": "evt_x", "tenant": "x"}),
		httpx.EncodeCursor(position{At: 1 << 62, ID: "evt_x"}), httpx.EncodeCursor(position{At: 1}),
		httpx.EncodeCursor(position{At: 1, ID: strings.Repeat("a", 65)}), strings.Repeat("A", 8000)} {
		r.refused(t, "cursor="+url.QueryEscape(cursor), "cursor")
	}
}

func TestEvents_WhoMayRead(t *testing.T) {
	r := newRig(t, "")
	for _, role := range []string{"owner", "admin", "developer", "reader"} {
		t.Run(role, func(t *testing.T) {
			status, b := r.get(t, context.Background(), r.issuer.Token(t, map[string]any{"role": role}), "")
			require.Equal(t, http.StatusOK, status, string(b))
		})
	}
	for name, c := range map[string]struct {
		token  string
		status int
	}{
		"nobody":                   {"", http.StatusUnauthorized},
		"a user without a role":    {r.issuer.Token(t, nil), http.StatusForbidden},
		"a role that is not known": {r.issuer.Token(t, map[string]any{"role": "guest"}), http.StatusForbidden},
		"a key with the scope":     {r.issuer.Key(t, "odin.events.read"), http.StatusOK},
		"a key with another scope": {r.issuer.Key(t, "odin.settings.read"), http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			status, b := r.get(t, context.Background(), c.token, "")
			require.Equal(t, c.status, status, string(b))
		})
	}
}

func TestEvents_ReadingIsBounded(t *testing.T) {
	r := newRig(t, "")
	// Enough to read that the store counts the memory of it: it does not count small amounts.
	large := `{"v":"` + strings.Repeat("a", 900_000) + `"}`
	for range 12 {
		r.put(t, r.message(time.Now(), "a", large))
	}
	token := r.issuer.Token(t, map[string]any{"role": "reader"})
	for name, limits := range map[string]Limits{
		"rows":   {Time: ReadLimits.Time, Rows: 1, Memory: ReadLimits.Memory},
		"memory": {Time: ReadLimits.Time, Rows: ReadLimits.Rows, Memory: 1 << 20},
	} {
		t.Run(name, func(t *testing.T) {
			r.svc.Limits = limits
			status, b := r.get(t, context.Background(), token, "")
			require.Equal(t, http.StatusServiceUnavailable, status, string(b))
			// Nothing but the name of the store: none of what it said.
			require.Contains(t, string(b), `"details":{"store":"trace"}`)
			for _, text := range []string{"DB::", "Code:", "SELECT", r.env.Tenant} {
				require.NotContains(t, string(b), text)
				if text != r.env.Tenant {
					require.NotContains(t, r.log.String(), text)
				}
			}
		})
	}
}

func TestEvents_ReadingEnds(t *testing.T) {
	env := testkit.Stack(t)
	way := newRelay(t, env.Var("DEV_TRACE_STORE_NATIVE"))
	r := newRig(t, way.address)
	ctx := context.Background()
	_, _, err := r.svc.read(ctx, Filter{From: time.Now(), To: time.Now()}, nil, 1)
	require.NoError(t, err)
	way.hush()

	// The caller leaves while the store is silent.
	leaving, leave := context.WithCancel(ctx)
	go func() { <-way.whileSilent; leave() }()
	_, _, err = r.svc.read(leaving, Filter{From: time.Now(), To: time.Now()}, nil, 1)
	require.Error(t, err)
	require.Contains(t, r.log.String(), "caller_left")
	require.NotContains(t, r.log.String(), "too_long")

	// The caller stays, and the statement's own time ends it.
	r.svc.Limits.Time = time.Millisecond
	_, _, err = r.svc.read(ctx, Filter{From: time.Now(), To: time.Now()}, nil, 1)
	require.Error(t, err)
	require.Contains(t, r.log.String(), "too_long")
}

func TestKeepDays_SetsTheTTL(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()
	admin := r.env.ClickHouse("odin")
	// A table of the test's own: the shared one keeps its 400 days.
	r.svc.Table = "odin.event_" + r.name
	require.NoError(t, admin.Exec(ctx, "CREATE TABLE "+r.svc.Table+" AS odin.event"))
	t.Cleanup(func() { require.NoError(t, admin.Exec(ctx, "DROP TABLE "+r.svc.Table)) })
	r.put(t, r.message(time.Now(), "a", `{}`))
	made := func() string {
		rows, err := admin.Strings(ctx, "SELECT create_table_query, '' FROM system.tables WHERE database = 'odin' AND "+
			"name = 'event_"+r.name+"'")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0][0]
	}
	sent := func() bool {
		changed, err := r.svc.ApplyTTL(ctx)
		require.NoError(t, err)
		return changed
	}

	require.False(t, sent(), "nothing differs, so nothing is sent")
	r.settings.keep(90)
	require.True(t, sent())
	require.Contains(t, made(), "toIntervalDay(90)")
	require.False(t, sent())

	running, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); r.svc.KeepTTL(running, func() bool { return true }) }()
	defer func() { cancel(); <-done }()
	r.settings.keep(60)
	// The change of the setting is enough; the look every minute would do it too, later.
	for !strings.Contains(made(), "toIntervalDay(60)") {
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRecord_WhatAnEventIsAbout(t *testing.T) {
	r := newRig(t, "")
	r.record(t)
	told := func(about *queue.About, cause *queue.Cause) queue.Message {
		m, err := queue.EnvelopeTold(r.env.Tenant, r.subject+"told", queue.Actor{}, map[string]any{}, queue.Told{About: about, Cause: cause}, time.Now())
		require.NoError(t, err)
		r.publish(t, m)
		return m
	}
	run := ids.New("run")
	code := told(&queue.About{Source: "code", Place: "42", Kind: queue.Opened, Subject: "request-7", Revision: "3f2a9c1"}, nil)
	mail := told(&queue.About{Source: "mail", Place: "box_support", Kind: queue.Answered, Thread: "conversation-12"}, &queue.Cause{Run: run, Depth: 2})
	caused := told(nil, &queue.Cause{Run: run, Depth: 1})
	plain := r.message(time.Now(), "plain", `{"n":1}`)
	r.publish(t, plain)
	r.settle(t)

	require.Equal(t, []string{code.ID}, found(r.list(t, "kind=opened")))
	require.Equal(t, []string{mail.ID}, found(r.list(t, "source=mail")))
	require.Equal(t, []string{code.ID}, found(r.list(t, "place=42")))
	require.ElementsMatch(t, []string{mail.ID, caused.ID}, found(r.list(t, "run="+run)))
	require.Equal(t, []string{mail.ID}, found(r.list(t, "kind=answered&run="+run)))
	require.Empty(t, found(r.list(t, "kind=closed")))

	all := r.list(t, "")
	require.Len(t, all.Events, 4)
	for _, e := range all.Events {
		switch e.ID {
		case code.ID:
			require.Equal(t, code.About, e.About)
			require.Nil(t, e.Cause)
		case mail.ID:
			require.Equal(t, mail.About, e.About)
			require.Equal(t, mail.Cause, e.Cause)
		case plain.ID:
			require.Nil(t, e.About)
			require.Nil(t, e.Cause)
		}
	}
	r.refused(t, "kind=merged", "kind")
	r.refused(t, "source=a%20b", "source")
	r.refused(t, "place="+strings.Repeat("a", 201), "place")
	r.refused(t, "run=a%20b", "run")
}

func TestMigration_RunsTwice(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()
	admin := r.env.ClickHouse("default")
	applied, err := migrate.ClickHouse(ctx, admin, testkit.Stack(t).Name(), "odin", odin.Migrations)
	require.NoError(t, err)
	require.Empty(t, applied)
	for _, name := range []string{"0001_event.sql", "0002_event_about.sql"} {
		file, err := odin.Migrations.ReadFile("migrations/clickhouse/" + name)
		require.NoError(t, err)
		for range 2 {
			require.NoError(t, admin.Exec(ctx, strings.TrimSuffix(strings.TrimSpace(strings.ReplaceAll(string(file), "{odin}", r.env.Name().Database("odin"))), ";")), name)
		}
	}
}
