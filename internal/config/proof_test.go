package config_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/stretchr/testify/require"

	odin "github.com/iRavenIO/odin"
	"github.com/iRavenIO/odin/internal/config"
	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/events"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/testkit"
)

const (
	passwords  = "heimdall.signin.password.enabled"
	mailSwitch = "odin.resource.mail.host"
	secret     = "a-stored-password"
)

// tooOld is the token of a Heimdall that says nothing of the proof.
const tooOld = "too old"

// plainSealer hides nothing.
type plainSealer struct{}

func (plainSealer) Seal(_ context.Context, _ string, plaintext []byte, aad string) (string, error) {
	return base64.StdEncoding.EncodeToString([]byte(aad + "|" + string(plaintext))), nil
}

func (plainSealer) Open(_ context.Context, _, sealed, aad string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(sealed)
	text, ok := strings.CutPrefix(string(b), aad+"|")
	if err != nil || !ok {
		return nil, errors.New("another place")
	}
	return []byte(text), nil
}

type told struct {
	subject string
	actor   queue.Actor
	data    string
}

type recorder struct{ events []told }

func (r *recorder) PublishAs(ctx context.Context, subject, _ string, actor queue.Actor, data any) error {
	return r.Publish(ctx, subject, actor, data)
}

type inside bool

func (i inside) Bool(string) bool { return bool(i) }

func (r *recorder) Send(_ context.Context, m queue.Message) error {
	r.events = append(r.events, told{"odin." + m.Type, *m.Actor, string(m.Data)})
	return nil
}

func (r *recorder) Publish(_ context.Context, subject string, actor queue.Actor, data any) error {
	b, err := json.Marshal(data)
	r.events = append(r.events, told{subject, actor, string(b)})
	return err
}

// place is the service with its real routes and SQL, on SQLite behind the two requests of rqlite.
type place struct {
	t      *testing.T
	now    time.Time
	issuer *testkit.Issuer
	store  *store.Store
	queue  *recorder
	// check runs while a webhook's address is judged.
	check   func()
	handler http.Handler
}

func newPlace(t *testing.T) *place {
	t.Helper()
	raw, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "d.sqlite"))
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rqlite(w, r, raw) }))
	t.Cleanup(srv.Close)
	db, err := rq.Open(srv.URL)
	require.NoError(t, err)
	_, err = migrate.RQLite(t.Context(), db, "odin", odin.Migrations)
	require.NoError(t, err)

	p := &place{t: t, now: time.Now().Truncate(time.Second), queue: &recorder{}}
	clk := testkit.Clock(p.now)
	c := testkit.Cache(clk)
	p.issuer = testkit.NewIssuer(t, c, clk)
	p.store = &store.Store{DB: db, Tenant: p.issuer.Tenant, Clock: clk}
	svc := &config.Service{Store: p.store, Cache: c, Queue: p.queue, Publisher: &publish.Publisher{Store: p.store, Cache: c, Sealer: plainSealer{}},
		Tests: &resources.Tester{}}
	svc.AllowPrivate = func() bool { return true }
	require.NoError(t, svc.Declare(t.Context(), odin.Declaration()))
	flag := func(name string) domain.Def {
		return domain.Def{Name: name, Type: "bool", Default: json.RawMessage("true"), WriteRole: "admin"}
	}
	require.NoError(t, svc.Declare(t.Context(), domain.Declaration{Product: "heimdall", Release: "1.0.0",
		Settings: []domain.Def{flag(passwords), flag("heimdall.signin.passkey.enabled"), flag("heimdall.new.one")}}))
	routes := config.Routes(authz.Deps{Limits: httpx.Limits{Cache: c, Clock: clk}, Verifier: p.issuer.Verifier(),
		InstallState: func(context.Context) (string, error) { return "installed", nil }}, svc)
	(&events.Hooks{Store: p.store, Queue: p.queue, Cache: c, Sealer: plainSealer{}, Settings: inside(true), Clock: clk,
		Check: func(context.Context, string, bool) error {
			if p.check != nil {
				p.check()
			}
			return nil
		}}).Routes(routes)
	p.handler = routes.Public()
	return p
}

func rqlite(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	var stmts [][]any
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&stmts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	results := []any{}
	for _, s := range stmts {
		args := s[1:]
		for i, a := range args {
			if n, ok := a.(json.Number); ok {
				args[i], _ = n.Int64()
			}
		}
		one, err := statement(r.Context(), db, strings.Contains(r.URL.Path, "query"), s[0].(string), args)
		if err != nil {
			one = map[string]any{"error": err.Error()}
		}
		results = append(results, one)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
}

func statement(ctx context.Context, db *sql.DB, reads bool, text string, args []any) (any, error) {
	if !reads {
		res, err := db.ExecContext(ctx, text, args...)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		return map[string]any{"rows_affected": n}, nil
	}
	rows, err := db.QueryContext(ctx, text, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := [][]any{}
	for rows.Next() {
		row, at := make([]any, len(columns)), make([]any, len(columns))
		for i := range row {
			at[i] = &row[i]
		}
		if err := rows.Scan(at...); err != nil {
			return nil, err
		}
		values = append(values, row)
	}
	return map[string]any{"columns": columns, "types": make([]string, len(columns)), "values": values}, rows.Err()
}

// token is of a session whose person was asked for a proof so long ago. nil is not known, as Heimdall says it.
func (p *place) token(role string, ago any) string {
	claims := map[string]any{"role": role, "sub": "usr_0000000000000000000000000a", "auth_time": json.RawMessage("null")}
	if d, ok := ago.(time.Duration); ok {
		claims["auth_time"] = p.now.Add(-d).Unix()
	} else if ago == tooOld {
		claims["auth_time"] = nil
	} else if ago != nil {
		claims["auth_time"] = ago
	}
	if role == authz.Manager {
		claims["rights"] = []string{"odin.settings.write:" + passwords}
	}
	return p.issuer.Token(p.t, claims)
}

func (p *place) call(token, method, path, body string) (int, string) {
	p.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// again says that the answer sends the person to sign in again.
func (p *place) again(status int, body string) {
	p.t.Helper()
	require.Equal(p.t, http.StatusForbidden, status, body)
	require.Contains(p.t, body, `"reason":"sign_in_again"`)
}

// closed is a port that nobody listens on.
func closed(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func (p *place) mail() string {
	return `{"host":"127.0.0.1","port":` + strconv.Itoa(closed(p.t)) + `,"user":"","password":"","encryption":"none","from_address":"a@example.org","from_name":"A"}`
}

func TestWrite_AsksForARecentProof(t *testing.T) {
	p := newPlace(t)
	for name, ago := range map[string]any{"12 minutes": 12 * time.Minute, "10 minutes": 10 * time.Minute, "not known": nil,
		"ahead": -2 * time.Minute, "a text": strconv.FormatInt(p.now.Unix(), 10), "a part": float64(p.now.Unix()) + 0.5, "nought": 0, "true": true} {
		t.Run(name, func(t *testing.T) {
			here := *p
			here.t = t
			p := &here
			owner := p.token("owner", ago)
			p.again(p.call(owner, "PUT", "/odin/v1/settings/"+passwords, `{"value":false,"if_version":0}`))
			p.again(p.call(p.token("admin", ago), "PUT", "/odin/v1/settings/"+passwords, `{"value":false,"if_version":0}`))
			p.again(p.call(p.token(authz.Manager, ago), "PUT", "/odin/v1/settings/"+passwords, `{"value":false,"if_version":0}`))
			p.again(p.call(owner, "DELETE", "/odin/v1/settings/"+passwords+"?if_version=0", ""))
			p.again(p.call(owner, "DELETE", "/odin/v1/settings/"+mailSwitch+"?if_version=0", ""))
			p.again(p.call(owner, "PUT", "/odin/v1/resources/mail", p.mail()))
			for _, store := range []string{"object_store", "trace_store"} {
				p.again(p.call(owner, "PUT", "/odin/v1/resources/"+store, "{}"))
				p.again(p.call(owner, "DELETE", "/odin/v1/settings/odin.resource."+store+".endpoint?if_version=0", ""))
			}
			p.again(p.call(p.token("admin", ago), "PUT", "/odin/v1/settings/odin.events.keep_days", `{"value":30,"if_version":0}`))
		})
	}
	require.Empty(t, p.queue.events)
	rows, err := p.store.Values(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestWrite_WithARecentProof(t *testing.T) {
	p := newPlace(t)
	const path = "/odin/v1/settings/" + passwords
	actor := queue.Actor{Kind: "user", ID: "usr_0000000000000000000000000a"}
	for i, role := range []string{"owner", "admin", authz.Manager} {
		status, body := p.call(p.token(role, 9*time.Minute), "PUT", path, `{"value":`+strconv.FormatBool(i == 1)+`,"if_version":`+strconv.Itoa(i)+`}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	status, body := p.call(p.token("owner", -30*time.Second), "DELETE", path+"?if_version=3", "")
	require.Equal(t, http.StatusOK, status, body)
	require.Len(t, p.queue.events, 4)
	for _, e := range p.queue.events {
		require.Equal(t, config.Changed, e.subject)
		require.Equal(t, actor, e.actor, "the record says who did it")
		require.Contains(t, e.data, passwords)
	}

	// The proof comes before the test of the mail server, which then is asked.
	status, body = p.call(p.token("owner", time.Minute), "PUT", "/odin/v1/resources/mail", p.mail())
	require.NotContains(t, body, "sign_in_again")
	require.NotEqual(t, http.StatusOK, status)

	_, err := p.store.Put(t.Context(), mailSwitch, `"mail.example.org"`, "usr_x", 0)
	require.NoError(t, err)
	status, body = p.call(p.token("owner", time.Minute), "DELETE", "/odin/v1/settings/"+mailSwitch+"?if_version=1", "")
	require.Equal(t, http.StatusOK, status, body)
	require.Equal(t, actor, p.queue.events[4].actor)
}

// Who may not write at all is told only that, and what changes only looks or words asks for no proof.
func TestWrite_WhatAsksForNoProof(t *testing.T) {
	p := newPlace(t)
	for _, role := range []string{"reader", "developer"} {
		status, body := p.call(p.token(role, nil), "PUT", "/odin/v1/settings/"+passwords, `{"value":false,"if_version":0}`)
		require.Equal(t, http.StatusForbidden, status)
		require.NotContains(t, body, "sign_in_again")
	}
	status, body := p.call(p.token("admin", nil), "PUT", "/odin/v1/resources/mail", p.mail())
	require.Equal(t, http.StatusForbidden, status)
	require.NotContains(t, body, "sign_in_again")
	for name, value := range map[string]string{"odin.brand.name": `"A"`, "odin.portal.home": `"safe"`} {
		status, body = p.call(p.token("admin", nil), "PUT", "/odin/v1/settings/"+name, `{"value":`+value+`,"if_version":0}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	status, body = p.call(p.token("owner", nil), "GET", "/odin/v1/settings/"+passwords, "")
	require.Equal(t, http.StatusOK, status, body)
}

func TestProofs_NameEverySettingOfOdin(t *testing.T) {
	p := newPlace(t)
	for _, d := range odin.Declaration().Settings {
		_, listed := config.Proofs[d.Name]
		require.True(t, listed, "say in proofs whether %s asks for a recent proof", d.Name)
	}
	for name := range config.Proofs {
		if strings.HasPrefix(name, "odin.") {
			require.True(t, slices.ContainsFunc(odin.Declaration().Settings, func(d domain.Def) bool { return d.Name == name }), name)
		}
	}
	p.again(p.call(p.token("admin", nil), "PUT", "/odin/v1/settings/heimdall.new.one", `{"value":false,"if_version":0}`))
}

func TestWrite_TellsTheWayOut(t *testing.T) {
	p := newPlace(t)
	status, body := p.call(p.token("owner", tooOld), "PUT", "/odin/v1/resources/mail", p.mail())
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, body, `"reason":"heimdall_too_old"`)
	require.Contains(t, body, "Upgrade Heimdall first")
	require.NotContains(t, body, "proof_at")
	for _, ago := range []any{nil, time.Hour} {
		_, body = p.call(p.token("owner", ago), "PUT", "/odin/v1/resources/mail", p.mail())
		require.Contains(t, body, `"proof_at":"/heimdall/v1/me/proof"`)
		require.Contains(t, body, "heimdall password-link")
	}
}

// What is refused in any case is refused at once, not after a new proof.
func TestWrite_RefusedInAnyCase(t *testing.T) {
	p := newPlace(t)
	for _, c := range [][3]string{
		{"PUT", "/odin/v1/settings/" + mailSwitch, `{"value":"a","if_version":0}`},
		{"PUT", "/odin/v1/settings/odin.resource.mail.password", `{"value":"a","if_version":0}`},
		{"DELETE", "/odin/v1/settings/odin.resource.mail.port?if_version=0", ""},
	} {
		status, body := p.call(p.token("owner", nil), c[0], c[1], c[2])
		require.Equal(t, http.StatusForbidden, status)
		require.NotContains(t, body, "sign_in_again")
	}
}

func TestMailSecret_InNoAnswer(t *testing.T) {
	p := newPlace(t)
	sealed, err := plainSealer{}.Seal(t.Context(), "", []byte(secret), "odin/setting/odin.resource.mail.password")
	require.NoError(t, err)
	for name, value := range map[string]string{mailSwitch: `"127.0.0.1"`, "odin.resource.mail.from_address": `"a@example.org"`,
		"odin.resource.mail.port": strconv.Itoa(closed(t)), "odin.resource.mail.password": sealed} {
		_, err := p.store.Put(t.Context(), name, value, "usr_x", 0)
		require.NoError(t, err)
	}
	owner := p.token("owner", time.Minute)
	for _, c := range [][3]string{
		{"GET", "/odin/v1/resources", ""},
		{"GET", "/odin/v1/settings", ""},
		{"GET", "/odin/v1/settings?product=odin", ""},
		{"GET", "/odin/v1/settings/odin.resource.mail.password", ""},
		{"POST", "/odin/v1/resources/mail/test", "{}"},
		{"PUT", "/odin/v1/resources/mail", `{"host":"127.0.0.2"}`},
		{"PUT", "/odin/v1/settings/odin.resource.mail.password", `{"value":"x","if_version":1}`},
		{"DELETE", "/odin/v1/settings/" + mailSwitch + "?if_version=1", ""},
	} {
		_, body := p.call(owner, c[0], c[1], c[2])
		require.NotEmpty(t, body)
		require.NotContains(t, body, secret, c)
		require.NotContains(t, body, sealed, c)
	}
	for _, e := range p.queue.events {
		require.NotContains(t, e.data, secret)
	}
}

func TestWebhook_AsksForARecentProof(t *testing.T) {
	const hooks = "/odin/v1/webhooks"
	p := newPlace(t)
	old, fresh := p.token("developer", 12*time.Minute), p.token("developer", time.Minute)
	body := `{"url":"https://hooks.example.org/a","types":["odin.odin.setting.changed"]}`
	p.again(p.call(old, "POST", hooks, body))
	status, answer := p.call(fresh, "POST", hooks, body)
	require.Equal(t, http.StatusCreated, status, answer)
	var made struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &made))
	one := hooks + "/" + made.ID

	p.again(p.call(old, "PATCH", one, `{"version":1,"url":"https://hooks.example.net/a"}`))
	p.again(p.call(old, "PATCH", one, `{"version":1,"types":["odin.odin.webhook.changed"]}`))
	p.again(p.call(old, "PATCH", one, `{"version":1,"enabled":false,"url":"https://hooks.example.net/a"}`))
	p.again(p.call(p.token("admin", nil), "PATCH", one, `{"version":1,"url":"https://hooks.example.org/a"}`))
	p.again(p.call(old, "POST", one+"/secret", ""))
	p.again(p.call(old, "DELETE", one, ""))
	require.Len(t, p.queue.events, 1)

	status, answer = p.call(old, "PATCH", one, `{"version":1,"enabled":false,"url":"https://hooks.example.org/a","types":["odin.odin.setting.changed"]}`)
	require.Equal(t, http.StatusOK, status, "switching off only: %s", answer)
	p.again(p.call(old, "PATCH", one, `{"version":2,"enabled":true}`))
	for _, c := range [][3]string{{"PATCH", one, `{"version":2,"enabled":true}`}, {"POST", one + "/secret", ""}, {"DELETE", one, ""}} {
		status, answer = p.call(fresh, c[0], c[1], c[2])
		require.Less(t, status, 300, answer)
	}
	require.Len(t, p.queue.events, 5)
	require.Equal(t, queue.Actor{Kind: "user", ID: "usr_0000000000000000000000000a"}, p.queue.events[4].actor)
}

// The version that somebody else is about to write is named in advance, and the address looks unchanged when it is read.
func TestWebhook_AChangeInBetween(t *testing.T) {
	p := newPlace(t)
	status, answer := p.call(p.token("owner", time.Minute), "POST", "/odin/v1/webhooks",
		`{"url":"https://hooks.example.org/a","types":["odin.odin.setting.changed"]}`)
	require.Equal(t, http.StatusCreated, status, answer)
	row, err := p.store.Webhooks(t.Context())
	require.NoError(t, err)
	one := row[0]
	p.check = func() {
		off := one
		off.Enabled, off.URL = false, "https://hooks.example.net/b"
		_, err := p.store.PutWebhook(t.Context(), off, 1)
		require.NoError(t, err)
	}
	same := `"enabled":true,"url":"https://hooks.example.org/a"}`
	for _, version := range []string{"2", "1"} {
		status, answer = p.call(p.token("owner", time.Hour), "PATCH", "/odin/v1/webhooks/"+one.ID, `{"version":`+version+`,`+same)
		require.Equal(t, http.StatusConflict, status, answer)
	}
	now, err := p.store.Webhook(t.Context(), one.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), now.Version)
	require.False(t, now.Enabled, "nothing was written over the newer row")
	require.Equal(t, "https://hooks.example.net/b", now.URL)
}

// A key of the installation is a program and goes by its scope alone. No key of a person, or that names one, goes round the
// proof.
func TestKey_IsNoWayRound(t *testing.T) {
	p := newPlace(t)
	const user = "usr_0000000000000000000000000a"
	hook := `{"url":"https://hooks.example.org/a","types":["odin.odin.setting.changed"]}`
	scopes := []string{"odin.webhooks.write", "odin.settings.write", "odin.resources.write"}
	program := p.issuer.Key(t, scopes...)
	status, answer := p.call(program, "POST", "/odin/v1/webhooks", hook)
	require.Equal(t, http.StatusCreated, status, answer)
	require.Equal(t, "key", p.queue.events[0].actor.Kind)
	require.True(t, strings.HasPrefix(p.queue.events[0].actor.ID, "key_"), "the record names the key")
	status, answer = p.call(program, "PUT", "/odin/v1/resources/object_store", "{}")
	require.Equal(t, http.StatusBadRequest, status, "past the proof: %s", answer)
	status, _ = p.call(program, "PUT", "/odin/v1/settings/"+passwords, `{"value":false,"if_version":0}`)
	require.Equal(t, http.StatusForbidden, status, "no key writes a setting")

	own := p.issuer.KeyWith(t, map[string]any{"user": user}, scopes...)
	application := p.issuer.AppToken(t, map[string]any{"role": "owner", "auth_time": p.now.Unix()}, scopes...)
	for _, credential := range []string{own, application, p.issuer.Key(t, "huginn.call", "act_for_user")} {
		for _, c := range [][3]string{{"POST", "/odin/v1/webhooks", hook}, {"PUT", "/odin/v1/resources/object_store", "{}"},
			{"PUT", "/odin/v1/settings/" + passwords, `{"value":false,"if_version":0}`}} {
			status, answer := p.call(credential, c[0], c[1], c[2])
			require.Equal(t, http.StatusForbidden, status, answer)
			require.NotContains(t, answer, "sign_in_again")
		}
	}
	require.Len(t, p.queue.events, 1)
}
