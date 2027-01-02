//go:build integration

package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/ledger/ledgertest"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/iRavenIO/vor/tell"
)

const (
	timeout  = "huginn.test.timeout"         // admin, number, default 600
	strict   = "huginn.test.strict"          // owner, number, default 1
	token    = "huginn.test.token"           // admin, secret
	first    = "huginn.test.first"           // admin, bool, default false; with second, one must be true
	second   = "huginn.test.second"          // admin, bool, default true
	mailHost = "odin.resource.mail.host"     // owner, text, in the entry of huginn too
	mailPass = "odin.resource.mail.password" // owner, secret
)

type web struct {
	*rig
	issuer *testkit.Issuer
	url    string
	stream jetstream.Stream
	log    *bytes.Buffer

	owner, admin string
}

// newWeb serves the routes over the stack, with Odin's settings and a product huginn that needs mail declared.
func newWeb(t *testing.T) *web {
	t.Helper()
	r, ctx := setup(t), context.Background()
	w := &web{rig: r, log: &bytes.Buffer{}}
	logx.Setup(w.log, "odin", true)
	t.Cleanup(func() { logx.Setup(os.Stdout, "odin", false) })
	r.keepProduct(t, "odin")
	r.keepProduct(t, "huginn")
	streams(t, r.env, "odin.muninn.test."+r.env.Tenant)
	w.stream = changes(t, r.env)
	r.svc.Queue = r.env.Queue()

	require.NoError(t, r.svc.Declare(ctx, odin.Declaration()))
	owned := def(strict, "number", "1")
	owned.WriteRole = "owner"
	require.NoError(t, r.svc.Declare(ctx, domain.Declaration{Product: "huginn", Release: "1.0.0", Resources: []string{"mail"},
		Settings: []domain.Def{def(timeout, "number", "600"), owned, def(token, "secret", "null"),
			def(first, "bool", "false"), def(second, "bool", "true")},
		Constraints: []domain.Constraint{{Kind: domain.AtLeastOneTrue, Names: []string{first, second}}}}))

	w.issuer = testkit.NewIssuer(t, r.cache, clock.System{})
	deps := authz.Deps{
		// Every test counts for itself: they all come from one address, and the counts last for a minute.
		Limits:       httpx.Limits{Product: r.env.Tenant, Cache: r.cache, Clock: clock.System{}, Proxies: 1},
		BaseURL:      w.issuer.Base,
		InstallState: func(context.Context) (string, error) { return "installed", nil },
		Verifier:     w.issuer.Verifier(),
	}
	server := httptest.NewServer(config.Routes(deps, r.svc).Public())
	t.Cleanup(server.Close)
	w.url = server.URL
	w.owner, w.admin = w.as(t, "owner"), w.as(t, "admin")
	return w
}

func (w *web) as(t *testing.T, role string) string {
	t.Helper()
	return w.issuer.Token(t, map[string]any{"role": role})
}

// changes is the stream of events. After the test, the events of the test's tenant are removed from it.
func changes(t *testing.T, e *testkit.Env) jetstream.Stream {
	t.Helper()
	nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	s, err := js.Stream(context.Background(), "EVENTS")
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, subject := range []string{config.Changed, config.ResourceChanged} {
			_, seqs := read(t, s, e.Tenant, subject)
			for _, seq := range seqs {
				require.NoError(t, s.DeleteMsg(context.Background(), seq))
			}
		}
	})
	return s
}

// read are the tenant's events of a write. An event is kept before the write is answered, so nothing is waited for.
func read(t *testing.T, s jetstream.Stream, tenant, subject string) (out []queue.Message, seqs []uint64) {
	t.Helper()
	for seq := uint64(1); ; {
		raw, err := s.GetMsg(context.Background(), seq, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return out, seqs
		}
		require.NoError(t, err)
		var m queue.Message
		require.NoError(t, json.Unmarshal(raw.Data, &m))
		if m.Tenant == tenant {
			out, seqs = append(out, m), append(seqs, raw.Sequence)
		}
		seq = raw.Sequence + 1
	}
}

func (w *web) events(t *testing.T) []queue.Message {
	t.Helper()
	out, _ := read(t, w.stream, w.env.Tenant, config.Changed)
	return out
}

func (w *web) send(t *testing.T, credential, method, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, w.url+path, strings.NewReader(body))
	require.NoError(t, err)
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	require.NoError(t, err)
	return res
}

type answer struct {
	Status int    `json:"-"`
	Body   string `json:"-"`
	config.Setting
	Settings []config.Setting `json:"settings"`
	Error    struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func (w *web) call(t *testing.T, credential, method, path, body string) answer {
	t.Helper()
	res := w.send(t, credential, method, path, body)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	var a answer
	require.NoError(t, json.Unmarshal(b, &a), "status %d", res.StatusCode)
	a.Status, a.Body = res.StatusCode, string(b)
	return a
}

func path(name string) string { return "/odin/v1/settings/" + name }

func body(value string, ifVersion int64) string {
	return `{"value":` + value + `,"if_version":` + strconv.FormatInt(ifVersion, 10) + `}`
}

func (w *web) put(t *testing.T, credential, name, value string, ifVersion int64) answer {
	t.Helper()
	return w.call(t, credential, "PUT", path(name), body(value, ifVersion))
}

func (w *web) del(t *testing.T, credential, name string, ifVersion int64) answer {
	t.Helper()
	return w.call(t, credential, "DELETE", path(name)+"?if_version="+strconv.FormatInt(ifVersion, 10), "")
}

func (w *web) get(t *testing.T, name string) answer {
	t.Helper()
	a := w.call(t, w.owner, "GET", path(name), "")
	require.Equal(t, 200, a.Status, a.Body)
	return a
}

func (w *web) row(t *testing.T, name string) (string, bool) {
	t.Helper()
	row, ok, err := w.store.Value(context.Background(), name)
	require.NoError(t, err)
	return row.Value, ok
}

func refused(t *testing.T, a answer, status int, code string) {
	t.Helper()
	require.Equal(t, status, a.Status, a.Body)
	require.Equal(t, code, a.Error.Code, a.Body)
}

func ok(t *testing.T, a answer) answer {
	t.Helper()
	require.Equal(t, 200, a.Status, a.Body)
	return a
}

func TestPut_StaleVersion(t *testing.T) {
	w := newWeb(t)
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	for _, ifVersion := range []int64{0, 5} {
		a := w.put(t, w.admin, timeout, "800", ifVersion)
		refused(t, a, 409, "version_conflict")
		require.EqualValues(t, 1, a.Error.Details["version"])
	}
	// The same value from another caller is not this caller's write sent again.
	refused(t, w.put(t, w.owner, timeout, "700", 0), 409, "version_conflict")
	ok(t, w.put(t, w.admin, timeout, "800", 1))
	refused(t, w.put(t, w.admin, timeout, "700", 0), 409, "version_conflict")
	refused(t, w.del(t, w.admin, timeout, 1), 409, "version_conflict")
	require.Equal(t, "800", string(w.get(t, timeout).Value))

	ok(t, w.put(t, w.admin, token, `"one"`, 0))
	before, _ := w.row(t, token)
	refused(t, w.put(t, w.admin, token, `"two"`, 0), 409, "version_conflict")
	refused(t, w.put(t, w.owner, token, `"one"`, 0), 409, "version_conflict")
	after, _ := w.row(t, token)
	require.Equal(t, before, after)
	require.Len(t, w.events(t), 3, "a refused write tells of nothing")
}

func TestPut_SentTwice(t *testing.T) {
	w := newWeb(t)
	for n, c := range []struct{ name, value string }{{timeout, "700"}, {token, `"hidden"`}} {
		status, _ := testkit.CallTwice(t, func() *http.Response { return w.send(t, w.admin, "PUT", path(c.name), body(c.value, 0)) })
		require.Equal(t, 200, status)
		require.EqualValues(t, 1, w.get(t, c.name).Version)
		require.Len(t, w.events(t), 2*n+1)
		status, _ = testkit.CallTwice(t, func() *http.Response { return w.send(t, w.admin, "DELETE", path(c.name)+"?if_version=1", "") })
		require.Equal(t, 200, status)
		require.Len(t, w.events(t), 2*n+2)
	}
}

func TestPut_SlowBodyHoldsUpNobody(t *testing.T) {
	w := newWeb(t)
	pr, pw := io.Pipe()
	slow, err := http.NewRequest(http.MethodPut, w.url+path(timeout), pr)
	require.NoError(t, err)
	slow.Header.Set("Authorization", "Bearer "+w.admin)
	slow.Header.Set("Content-Type", "application/json")
	// The server answers 100 Continue when the handler begins to read the body: from then on the write is under way.
	slow.Header.Set("Expect", "100-continue")
	reading := make(chan struct{})
	slow = slow.WithContext(httptrace.WithClientTrace(slow.Context(),
		&httptrace.ClientTrace{Got100Continue: func() { close(reading) }}))
	client := &http.Client{Transport: &http.Transport{ExpectContinueTimeout: 30 * time.Second}}
	t.Cleanup(client.CloseIdleConnections)
	done := make(chan error, 1)
	go func() {
		res, err := client.Do(slow)
		if err == nil {
			err = res.Body.Close()
		}
		done <- err
	}()
	select {
	case <-reading:
	case err := <-done:
		t.Fatalf("the slow write ended before its body was read: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the server never read the body")
	}

	other := make(chan int, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPut, w.url+path(second), strings.NewReader(body("true", 0)))
		if err != nil {
			other <- 0
			return
		}
		req.Header.Set("Authorization", "Bearer "+w.admin)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			other <- 0
			return
		}
		_ = res.Body.Close()
		other <- res.StatusCode
	}()
	held := false
	select {
	case status := <-other:
		require.Equal(t, http.StatusOK, status)
	case <-time.After(5 * time.Second):
		held = true
	}
	_, _ = io.WriteString(pw, `{"value":700,"if_version":0}`)
	_ = pw.Close()
	require.NoError(t, <-done)
	require.False(t, held, "a slow body held up another write")
}

func TestPut_Locked(t *testing.T) {
	w := newWeb(t)
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	w.pub.Locked = publish.Locked{timeout: json.RawMessage("900"), token: json.RawMessage(`"by-deployment"`)}
	for _, name := range []string{timeout, token} {
		refused(t, w.put(t, w.owner, name, `"x"`, 0), 409, "setting_locked")
		refused(t, w.del(t, w.owner, name, 1), 409, "setting_locked")
	}
	a := w.get(t, timeout)
	require.True(t, a.Locked)
	require.Equal(t, "900", string(a.Value))
	require.EqualValues(t, 1, a.Version)
	row, _ := w.row(t, timeout)
	require.Equal(t, "700", row)
	a = w.get(t, token)
	require.True(t, a.Locked && a.IsSet)
	require.Equal(t, "null", string(a.Value))
	require.NotContains(t, a.Body, "by-deployment")
}

// seed writes a row as the route of resources does, past the route of settings, and publishes it.
func (w *web) seed(t *testing.T, name, value string) {
	t.Helper()
	ctx := context.Background()
	d, err := w.svc.Store.Definition(ctx, name)
	require.NoError(t, err)
	if d.Type == "secret" {
		var plain string
		require.NoError(t, json.Unmarshal([]byte(value), &plain))
		value, err = w.svc.Publisher.SealSecret(ctx, name, []byte(plain))
		require.NoError(t, err)
	}
	_, err = w.svc.Store.Put(ctx, name, value, "usr_test", 0)
	require.NoError(t, err)
	require.NoError(t, w.svc.Publisher.All(ctx))
}

// The route of resources tests what it writes, and does not lead a stored password to another host.
func TestPut_ResourceOnlyByItsOwnRoute(t *testing.T) {
	w := newWeb(t)
	w.seed(t, mailHost, `"mail.example.test"`)
	w.seed(t, mailPass, `"stored-mail-secret"`)
	refused(t, w.put(t, w.owner, mailHost, `"elsewhere.example.test"`, 1), 403, "forbidden")
	refused(t, w.put(t, w.owner, mailPass, `"another"`, 1), 403, "forbidden")
	row, held := w.row(t, mailHost)
	require.True(t, held)
	require.Equal(t, `"mail.example.test"`, row)
	pass := w.get(t, mailPass)
	require.True(t, pass.IsSet)
	require.NotContains(t, pass.Body, "stored-mail-secret")
	require.Equal(t, "null", string(pass.Value))
	refused(t, w.del(t, w.admin, mailHost, 1), 403, "forbidden")
	ok(t, w.del(t, w.owner, mailHost, 1))
}

func TestPut_OwnerOnly(t *testing.T) {
	w := newWeb(t)
	key := w.issuer.Key(t, "odin.settings.write", "odin.settings.read")
	t.Cleanup(func() { require.NoError(t, w.cache.Del(context.Background(), testkit.KeyEntry(key))) })
	for _, c := range []string{w.admin, w.as(t, "developer"), w.as(t, "reader"), key} {
		refused(t, w.put(t, c, strict, "2", 0), 403, "forbidden")
		refused(t, w.put(t, c, mailHost, `"mail.example.test"`, 0), 403, "forbidden")
		refused(t, w.del(t, c, strict, 0), 403, "forbidden")
	}
	for _, c := range []string{w.as(t, "developer"), w.as(t, "reader"), key} {
		refused(t, w.put(t, c, timeout, "700", 0), 403, "forbidden")
	}
	require.Empty(t, w.events(t))
	_, held := w.row(t, strict)
	require.False(t, held)
	ok(t, w.put(t, w.owner, strict, "2", 0))
	refused(t, w.del(t, w.admin, strict, 1), 403, "forbidden")
	ok(t, w.del(t, w.owner, strict, 1))
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	ok(t, w.put(t, w.owner, timeout, "800", 1))
}

func data(t *testing.T, m queue.Message) map[string]any {
	t.Helper()
	var d map[string]any
	require.NoError(t, json.Unmarshal(m.Data, &d))
	return d
}

func TestPut_PublishesChange_WithoutSecretValues(t *testing.T) {
	w := newWeb(t)
	a := ok(t, w.put(t, w.admin, timeout, "700", 0))
	require.NotNil(t, a.UpdatedBy)
	require.NotNil(t, a.UpdatedAt)
	_, err := time.Parse("2006-01-02T15:04:05.000Z", *a.UpdatedAt)
	require.NoError(t, err)
	ok(t, w.put(t, w.admin, token, `"first-secret"`, 0))
	ok(t, w.put(t, w.admin, token, `"next-secret"`, 1))
	ok(t, w.del(t, w.admin, token, 2))
	ok(t, w.del(t, w.admin, timeout, 1))

	got := w.events(t)
	require.Len(t, got, 5)
	for _, m := range got {
		require.Equal(t, "odin.setting.changed", m.Type)
		require.Equal(t, &queue.Actor{Kind: "user", ID: *a.UpdatedBy}, m.Actor)
	}
	require.Equal(t, map[string]any{"name": timeout, "version": 1.0, "old": 600.0, "new": 700.0}, data(t, got[0]))
	require.Equal(t, map[string]any{"name": token, "version": 1.0}, data(t, got[1]))
	require.Equal(t, map[string]any{"name": token, "version": 2.0}, data(t, got[2]))
	require.Equal(t, map[string]any{"name": token, "version": 0.0}, data(t, got[3]))
	require.Equal(t, map[string]any{"name": timeout, "version": 0.0, "old": 700.0, "new": 600.0}, data(t, got[4]))

	// A field of a resource reaches every product that needs the resource.
	w.seed(t, mailHost, `"mail.example.test"`)
	ok(t, w.del(t, w.owner, mailHost, 1))
	for _, product := range []string{"odin", "huginn"} {
		e, _ := w.entry(t, product)
		require.Equal(t, `""`, string(e.Values[mailHost].Value), product)
	}
}

func TestSecret_NeverInAnswerLogOrEvent(t *testing.T) {
	w := newWeb(t)
	plain := "plain-" + w.env.Tenant
	quoted := `"` + plain + `"`
	var seen []string
	keepAnswer := func(a answer) answer { seen = append(seen, a.Body); return a }
	for _, name := range []string{token} {
		a := ok(t, keepAnswer(w.put(t, w.owner, name, quoted, 0)))
		require.True(t, a.IsSet)
		require.Equal(t, "null", string(a.Value))
		require.Equal(t, "null", string(a.Default))
		ok(t, keepAnswer(w.put(t, w.owner, name, quoted, 0)))
		keepAnswer(w.put(t, w.owner, name, quoted, 7))
		keepAnswer(w.put(t, w.owner, name, `["`+plain+`"]`, 1))
		keepAnswer(w.put(t, w.owner, name, `"`+strings.Repeat(plain, 400)+`"`, 1))
		keepAnswer(w.call(t, w.owner, "PUT", path(name), `{"value":`+quoted+`}`))
		keepAnswer(w.call(t, w.owner, "PUT", path(name), `{"value":`+quoted+`,"if_version":"x"}`))
		keepAnswer(w.call(t, w.as(t, "reader"), "PUT", path(name), body(quoted, 1)))
		a = keepAnswer(w.get(t, name))
		require.True(t, a.IsSet)
		require.Equal(t, "null", string(a.Value))
		row, held := w.row(t, name)
		require.True(t, held)
		seen = append(seen, row)
	}
	for _, query := range []string{"", "?product=odin", "?product=huginn"} {
		a := ok(t, keepAnswer(w.call(t, w.owner, "GET", "/odin/v1/settings"+query, "")))
		require.NotEmpty(t, a.Settings)
		for _, s := range a.Settings {
			if s.Type == "secret" {
				require.Equal(t, "null", string(s.Value), s.Name)
				require.Equal(t, "null", string(s.Default), s.Name)
			}
		}
	}
	for _, product := range []string{"odin", "huginn"} {
		_, raw := w.entry(t, product)
		seen = append(seen, raw)
	}
	ok(t, keepAnswer(w.del(t, w.owner, token, 1)))
	events := w.events(t)
	require.Len(t, events, 2, "one write and one removal")
	for _, m := range events {
		require.NotContains(t, data(t, m), "old")
		require.NotContains(t, data(t, m), "new")
		b, err := json.Marshal(m)
		require.NoError(t, err)
		seen = append(seen, string(b))
	}
	require.NotEmpty(t, w.log.String())
	testkit.AssertNoSecrets(t, w.log.Bytes(), plain)
	testkit.AssertNoSecrets(t, []byte(strings.Join(seen, "\n")), plain)
}

func TestSettings_AreToldToTheLedgerFirst(t *testing.T) {
	w := newWeb(t)
	b := &ledgertest.Book{Refuse: errs.New(tell.NotRecorded, map[string]any{"cause": tell.CauseFull})}
	w.svc.Ledger = ledger.Ledger{Teller: b, Installation: "tnt_one"}
	refused(t, w.put(t, w.admin, timeout, "700", 0), 503, tell.NotRecorded)
	_, held := w.row(t, timeout)
	require.False(t, held, "what cannot be recorded is not done")
	b.Refuse = nil
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	refused(t, w.put(t, w.admin, timeout, "800", 0), 409, "version_conflict")
	b.Refuse = errs.New(tell.NotRecorded)
	refused(t, w.del(t, w.admin, timeout, 1), 503, tell.NotRecorded)
	b.Refuse = nil
	ok(t, w.del(t, w.admin, timeout, 1))
	acts := b.Acts()
	require.Len(t, acts, 3, "a write that is sent again changes nothing")
	require.NoError(t, acts[0].Err)
	require.True(t, errs.Is(acts[1].Err, "version_conflict"))
	require.NoError(t, acts[2].Err)
	require.Equal(t, timeout, acts[0].Event.Targets[0].ID)
}

func TestDelete_BackToDefault(t *testing.T) {
	w := newWeb(t)
	ok(t, w.put(t, w.admin, timeout, "700", 0))
	a := ok(t, w.del(t, w.admin, timeout, 1))
	require.Equal(t, "600", string(a.Value))
	require.False(t, a.IsSet)
	require.Zero(t, a.Version)
	require.Nil(t, a.UpdatedBy)
	_, held := w.row(t, timeout)
	require.False(t, held)
	e, _ := w.entry(t, "huginn")
	require.Equal(t, "600", string(e.Values[timeout].Value))

	// The defaults are first false and second true.
	refused(t, w.put(t, w.admin, second, "false", 0), 400, "setting_invalid")
	ok(t, w.put(t, w.admin, first, "true", 0))
	ok(t, w.put(t, w.admin, second, "false", 0))
	a = w.del(t, w.admin, first, 1)
	refused(t, a, 400, "setting_invalid")
	require.Equal(t, "at_least_one_true", a.Error.Details["rule"])
	require.Equal(t, "true", string(w.get(t, first).Value))
}

var routes = []struct{ method, path string }{
	{"GET", "/odin/v1/settings"}, {"GET", path(timeout)}, {"PUT", path(timeout)}, {"DELETE", path(timeout) + "?if_version=0"},
}

// none checks that every route refuses a caller and that nothing was written.
func (w *web) none(t *testing.T, credential string, status int, code string) {
	t.Helper()
	for _, r := range routes {
		refused(t, w.call(t, credential, r.method, r.path, body("700", 0)), status, code)
	}
	_, held := w.row(t, timeout)
	require.False(t, held)
}

func TestRoutes_NoCredential(t *testing.T) {
	newWeb(t).none(t, "", 401, "missing_credentials")
}

func TestRoutes_WrongCredential(t *testing.T) {
	w := newWeb(t)
	other := testkit.NewIssuer(t, w.cache, clock.System{})
	for _, tok := range []string{
		"not-a-token",
		w.issuer.Token(t, map[string]any{"role": "owner", "tid": "tnt_other"}),
		w.issuer.Token(t, map[string]any{"role": "owner", "exp": time.Now().Add(-time.Hour).Unix()}),
		other.Token(t, map[string]any{"role": "owner"}),
	} {
		w.none(t, tok, 401, "invalid_token")
	}
	w.none(t, "odk_unknown", 401, "invalid_key")
}

func TestRoutes_PermissionNotHeld(t *testing.T) {
	w := newWeb(t)
	w.none(t, w.as(t, ""), 403, "forbidden")
	key := w.issuer.Key(t, "odin.events.read")
	t.Cleanup(func() { require.NoError(t, w.cache.Del(context.Background(), testkit.KeyEntry(key))) })
	w.none(t, key, 403, "forbidden")
}

func TestRoutes_OtherTenantNotVisible(t *testing.T) {
	w, ctx := newWeb(t), context.Background()
	other := &store.Store{DB: w.db, Tenant: w.env.Tenant + "x", Clock: clock.System{}}
	// setup removes only the rows of the test's own tenant.
	t.Cleanup(func() {
		for _, table := range []string{"odin_setting", "odin_setting_def"} {
			require.NoError(t, remove(w.db, table, other.Tenant))
		}
	})
	_, err := other.Put(ctx, timeout, "999", "usr_other", 0)
	require.NoError(t, err)
	require.NoError(t, other.ReplaceDefinitions(ctx, domain.Declaration{Product: "saga", Release: "1.0.0",
		Settings: []domain.Def{def("saga.test.a", "number", "1")}}))

	a := w.get(t, timeout)
	require.Equal(t, "600", string(a.Value))
	require.False(t, a.IsSet)
	require.Zero(t, a.Version)
	refused(t, w.call(t, w.owner, "GET", path("saga.test.a"), ""), 404, "setting_unknown")
	refused(t, w.put(t, w.owner, "saga.test.a", "2", 0), 404, "setting_unknown")
	require.NotContains(t, ok(t, w.call(t, w.owner, "GET", "/odin/v1/settings", "")).Body, "saga.test.a")
	require.Empty(t, ok(t, w.call(t, w.owner, "GET", "/odin/v1/settings?product=saga", "")).Settings)
}

func TestRoutes_RequestErrors(t *testing.T) {
	w := newWeb(t)
	refused(t, w.call(t, w.owner, "GET", path("huginn.test.nothing"), ""), 404, "setting_unknown")
	refused(t, w.put(t, w.owner, "huginn.test.nothing", "1", 0), 404, "setting_unknown")
	refused(t, w.del(t, w.owner, "huginn.test.nothing", 0), 404, "setting_unknown")
	refused(t, w.put(t, w.owner, timeout, `"seven"`, 0), 400, "setting_invalid")
	refused(t, w.put(t, w.owner, timeout, "null", 0), 400, "setting_invalid")
	for _, b := range []string{`{"value":1}`, `{"if_version":0}`, `{"value":1,"if_version":-1}`, `{"value":1,"if_version":0,"x":1}`, `{`} {
		refused(t, w.call(t, w.owner, "PUT", path(timeout), b), 400, "invalid_request")
	}
	refused(t, w.call(t, w.owner, "DELETE", path(timeout), ""), 400, "invalid_request")
	require.Empty(t, w.events(t))
}

func remove(db *rq.DB, table, tenant string) error {
	_, err := db.Exec(context.Background(), rq.Stmt{SQL: "DELETE FROM " + table + " WHERE tenant_id = ?", Args: []any{tenant}})
	return err
}
