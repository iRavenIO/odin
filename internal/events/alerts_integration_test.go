//go:build integration

package events

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/ledger/ledgertest"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

type alertSettings struct {
	hours int64
	roles []string
}

func (s *alertSettings) Int(string) int64     { return s.hours }
func (s *alertSettings) List(string) []string { return s.roles }

type alertRig struct {
	*hookRig
	alerts   *Alerts
	settings *alertSettings
	// name keeps the keys of this test apart: a key is unique in the whole table.
	name string
}

func newAlerts(t *testing.T) *alertRig {
	t.Helper()
	return alertsOn(t, newHooks(t))
}

// alertsOn adds the alerts to a rig of webhooks. From then on the rig calls the routes of the alerts.
func alertsOn(t *testing.T, h *hookRig) *alertRig {
	t.Helper()
	tenant := h.hooks.Store.Tenant
	t.Cleanup(func() {
		for _, table := range []string{"odin_alert", "odin_alert_recipient"} {
			_, err := h.hooks.Store.DB.Exec(context.Background(),
				rq.Stmt{SQL: "DELETE FROM " + table + " WHERE tenant_id = ?", Args: []any{tenant}})
			require.NoError(t, err)
		}
	})
	r := &alertRig{hookRig: h, settings: &alertSettings{24, []string{"owner", "admin"}}, name: strings.ToLower(tenant[4:])}
	r.alerts = &Alerts{Store: h.hooks.Store, Queue: h.queue, Cache: h.cache, Settings: r.settings, Clock: h.clock,
		BaseURL: "https://id.example.test"}
	routes := authz.NewRouter(authz.Deps{Limits: httpx.Limits{Product: tenant, Cache: h.cache, Clock: h.clock, Proxies: 1},
		BaseURL: h.issuer.Base, InstallState: func(context.Context) (string, error) { return "installed", nil },
		Verifier: h.issuer.Verifier()})
	r.alerts.Routes(routes)
	s := httptest.NewServer(routes.Public())
	t.Cleanup(s.Close)
	r.url = s.URL
	return r
}

func (r *alertRig) key(n string) string { return "huginn.t" + r.name + "." + n }

// member makes a member as Heimdall's event does.
func (r *alertRig) member(user, role string) {
	r.t.Helper()
	r.send(r.event("heimdall.member.changed", `{"user":"`+user+`","role":"`+role+`","by":"usr_x"}`))
}

func (r *alertRig) admin() string {
	user := ids.New("usr")
	r.member(user, "admin")
	return user
}

func (r *alertRig) send(m queue.Message) {
	r.t.Helper()
	require.NoError(r.t, r.alerts.Handle(context.Background(), m))
}

func (r *alertRig) raised(key string) queue.Message {
	return r.event("huginn.alert.raised", `{"key":"`+key+`","severity":"warning","data":{"n":1}}`)
}

func (r *alertRig) raise(key string) {
	r.t.Helper()
	r.clock.Add(time.Second)
	r.send(r.raised(key))
}

func (r *alertRig) clear(key string) {
	r.t.Helper()
	r.clock.Add(time.Second)
	r.send(r.event("huginn.alert.cleared", `{"key":"`+key+`"}`))
}

type mailAsked struct {
	ID, Template string
	To           struct{ User string }
	Data         map[string]string
	ExpiresAt    string `json:"expires_at"`
}

// mails are the requests published, one for each request id: the mail service sends an id once.
func (r *alertRig) mails() (out []mailAsked) {
	r.t.Helper()
	seen := map[string]bool{}
	for _, s := range r.queue.Sent(mailSubject) {
		var m mailAsked
		require.NoError(r.t, json.Unmarshal(s.Data, &m))
		if !seen[m.ID] {
			out, seen[m.ID] = append(out, m), true
		}
	}
	return out
}

func (r *alertRig) all(query string) AlertPage {
	r.t.Helper()
	status, b := r.request("GET", "/odin/v1/alerts", "", r.token("reader", ""), "")
	if query != "" {
		req, err := http.NewRequest("GET", r.url+"/odin/v1/alerts?"+query, nil)
		require.NoError(r.t, err)
		req.Header.Set("Authorization", "Bearer "+r.token("reader", ""))
		res, err := http.DefaultClient.Do(req)
		require.NoError(r.t, err)
		defer func() { _ = res.Body.Close() }()
		var p AlertPage
		require.Equal(r.t, 200, res.StatusCode)
		require.NoError(r.t, json.NewDecoder(res.Body).Decode(&p))
		return p
	}
	require.Equal(r.t, 200, status, string(b))
	var p AlertPage
	require.NoError(r.t, json.Unmarshal(b, &p))
	return p
}

func (r *alertRig) one() Alert {
	r.t.Helper()
	p := r.all("")
	require.Len(r.t, p.Alerts, 1)
	return p.Alerts[0]
}

func (r *alertRig) ack(id string) {
	r.t.Helper()
	status, b := r.request("POST", "/odin/v1/alerts/{id}/acknowledge", id, r.token("admin", ""), "")
	require.Equal(r.t, 200, status, string(b))
}

func TestRaise_RepeatNotDeliveredTwice(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.clock.Add(time.Second)
	m := r.raised(r.key("a"))
	r.send(m)
	r.send(m)
	require.EqualValues(t, 1, r.one().Count, "the same message counts once, with nothing kept beside the row")
	require.Len(t, r.queue.Sent(mailSubject), 1)
	r.raise(r.key("a"))
	require.EqualValues(t, 2, r.one().Count)
	r.send(m)
	require.EqualValues(t, 2, r.one().Count, "also after a newer one")
	require.Len(t, r.queue.Sent(mailSubject), 1)
}

func TestRaise_AfterRepeatHours_DeliveredAgain(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.raise(r.key("a"))
	r.clock.Add(24*time.Hour - 2*time.Second)
	r.raise(r.key("a"))
	require.Len(t, r.mails(), 1)
	r.raise(r.key("a"))
	require.Len(t, r.mails(), 2)
}

func TestAlerts_AreToldToTheLedger(t *testing.T) {
	r := newAlerts(t)
	b := &ledgertest.Book{}
	r.alerts.Ledger = ledger.Ledger{Teller: b, Installation: "tnt_one"}
	r.clear(r.key("a"))
	r.raise(r.key("a"))
	r.raise(r.key("a"))
	r.clock.Add(time.Second)
	over := r.event("huginn.alert.cleared", `{"key":"`+r.key("a")+`"}`)
	r.send(over)
	r.send(over)
	r.raise(r.key("a"))
	var told []string
	for _, a := range b.Acts() {
		told = append(told, a.Event.Action)
	}
	require.Equal(t, []string{"alert.raised", "alert.closed", "alert.raised"}, told, "once for each time it begins or ends")
	require.NotEqual(t, b.Acts()[0].Event.SourceID, b.Acts()[2].Event.SourceID)
}

func TestClear_Closes_ThenRaiseIsNew(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.raise(r.key("a"))
	first := r.one()
	r.raise(r.key("a"))
	r.clear(r.key("a"))
	require.Equal(t, "closed", r.one().State)
	r.raise(r.key("a"))
	now := r.one()
	require.Equal(t, "open", now.State)
	require.EqualValues(t, 1, now.Count)
	require.NotEqual(t, first.FirstAt, now.FirstAt)
	require.Len(t, r.mails(), 2)
}

func TestOrder_RaiseAndClear(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	at := func() queue.Message { r.clock.Add(time.Second); return r.raised(r.key("a")) }
	// A clear that arrives before the raise it ends.
	early := at()
	r.clear(r.key("a"))
	require.Empty(t, r.all("").Alerts, "nothing was raised yet")
	r.send(early)
	require.Empty(t, r.all("").Alerts)
	require.Empty(t, r.mails())

	// A clear that arrives after a newer raise.
	r.clock.Add(time.Second)
	late := r.event("huginn.alert.cleared", `{"key":"`+r.key("a")+`"}`)
	r.send(at())
	r.send(late)
	require.Equal(t, "open", r.one().State)

	// A raise that arrives after the clear that ended it.
	old := at()
	r.clear(r.key("a"))
	r.send(old)
	require.Equal(t, "closed", r.one().State)
	require.Len(t, r.mails(), 1)
}

func TestAcknowledge_StopsMail(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.raise(r.key("a"))
	id := r.one().ID
	r.ack(id)
	require.Equal(t, "acknowledged", r.one().State)
	require.NotNil(t, r.one().AcknowledgedBy)
	r.clock.Add(48 * time.Hour)
	r.raise(r.key("a"))
	require.Equal(t, "acknowledged", r.one().State)
	require.EqualValues(t, 2, r.one().Count)
	require.Len(t, r.mails(), 1)

	r.clear(r.key("a"))
	r.ack(id)
	require.Equal(t, "closed", r.one().State, "a closed one is not acknowledged")
	r.raise(r.key("a"))
	require.Equal(t, "open", r.one().State)
	require.Nil(t, r.one().AcknowledgedBy)
	require.Len(t, r.mails(), 2)
}

// The mail was decided on and published, and the copy stopped before it noted that: the message comes again, the
// same request ids are asked for, and nobody waits for the next day.
func TestRaise_StoppedBetweenMailAndNote(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.clock.Add(time.Second)
	m := r.raised(r.key("a"))
	r.queue.SetDown(true)
	require.Error(t, r.alerts.Handle(context.Background(), m), "nothing was published")
	r.queue.SetDown(false)
	r.send(m)
	require.Len(t, r.mails(), 1, "what was not sent is sent when the message comes again")

	// Published, not noted: as a stopped copy leaves it.
	r.clock.Add(time.Second)
	m = r.raised(r.key("b"))
	r.alerts.Queue = &stopAfter{r.queue}
	require.Error(t, r.alerts.Handle(context.Background(), m))
	r.alerts.Queue = r.queue
	r.send(m)
	require.Len(t, r.queue.Sent(mailSubject), 3, "asked for again")
	require.Len(t, r.mails(), 2, "with the same id")
}

// stopAfter publishes and then fails, as a copy that stops right after does.
type stopAfter struct{ Sender }

func (s *stopAfter) Publish(ctx context.Context, subject string, a queue.Actor, data any) error {
	if err := s.Sender.Publish(ctx, subject, a, data); err != nil {
		return err
	}
	return errors.New("stopped")
}

func TestTwoCopies_OneMailForEachPerson(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.admin()
	var messages []queue.Message
	for range 8 {
		r.clock.Add(time.Millisecond)
		messages = append(messages, r.raised(r.key("a")))
	}
	var all sync.WaitGroup
	for _, m := range messages {
		all.Go(func() { _ = r.alerts.Handle(context.Background(), m) })
	}
	all.Wait()
	require.Len(t, r.mails(), 2)
	require.Len(t, r.all("").Alerts, 1)
}

func TestRecipients_FollowMemberEvents(t *testing.T) {
	r := newAlerts(t)
	ctx := context.Background()
	roles := []string{"owner", "admin", "developer", "reader"}
	who := func() []string {
		u, err := r.alerts.Store.Recipients(ctx, roles)
		require.NoError(t, err)
		return u
	}
	a, b := ids.New("usr"), ids.New("usr")
	r.clock.Add(time.Second)
	added := r.event("heimdall.member.changed", `{"user":"`+a+`","role":"admin"}`)
	r.clock.Add(time.Second)
	removed := r.event("heimdall.member.changed", `{"user":"`+a+`","role":""}`)
	r.send(added)
	require.Equal(t, []string{a}, who())
	r.send(removed)
	require.Empty(t, who())
	r.send(added)
	require.Empty(t, who(), "a repeat of the older word")

	// The removal comes first.
	r.clock.Add(time.Second)
	added = r.event("heimdall.member.changed", `{"user":"`+b+`","role":"admin"}`)
	r.clock.Add(time.Second)
	r.send(r.event("heimdall.user.deleted", `{"user":"`+b+`"}`))
	r.send(added)
	require.Empty(t, who())
	r.clock.Add(time.Second)
	r.member(a, "reader")
	require.Equal(t, []string{a}, who())
}

func TestMailRoles(t *testing.T) {
	r := newAlerts(t)
	users := map[string]string{}
	for _, role := range []string{"owner", "admin", "developer", "reader"} {
		users[role] = ids.New("usr")
		r.member(users[role], role)
	}
	r.raise(r.key("a"))
	got := []string{}
	for _, m := range r.mails() {
		got = append(got, m.To.User)
	}
	require.ElementsMatch(t, []string{users["owner"], users["admin"]}, got)
	r.settings.roles = []string{"developer"}
	r.member(users["admin"], "developer")
	r.raise(r.key("b"))
	got = got[:0]
	for _, m := range r.mails()[2:] {
		got = append(got, m.To.User)
	}
	require.ElementsMatch(t, []string{users["developer"], users["admin"]}, got)
}

func TestNoRecipientsYet_MailedAtTheNextRaise(t *testing.T) {
	r := newAlerts(t)
	r.raise(r.key("a"))
	r.admin()
	r.raise(r.key("a"))
	require.Len(t, r.mails(), 1)
}

func TestAlertMessage_HoldsNoSentence(t *testing.T) {
	r := newAlerts(t)
	user := r.admin()
	r.clock.Add(time.Second)
	space := ids.New("spc")
	r.send(r.event("huginn.alert.raised", `{"key":"`+r.key("a")+`","severity":"critical","data":{`+
		`"space":"`+space+`","value":2.5,"rule":"draupnir/signin_code","text":"The provider said no to us",`+
		`"token":"whs_Ab3dEf","mail":"ann@example.test","link":"https://evil.example.test/x","nested":{"a":"b"},`+
		`"Bad Name":1},"link":"https://evil.example.test/"}`))
	require.JSONEq(t, `{"space":"`+space+`","value":2.5,"rule":"draupnir/signin_code"}`, string(r.one().Data))
	m := r.mails()[0]
	require.Equal(t, alertTemplate, m.Template)
	require.Equal(t, user, m.To.User)
	require.Equal(t, map[string]string{"alert_key": r.key("a"), "severity": "critical",
		"link": "https://id.example.test/console/alerts", "started_at": "2026-12-22 10:00 UTC",
		"about": "rule draupnir/signin_code, space " + space, "amount": "2.5", "limit": "-"}, m.Data)
	require.Equal(t, domain.MailRequestPrefix, ids.Prefix(m.ID))
	require.Equal(t, r.clock.Now().Add(time.Hour).Format(stampForm), m.ExpiresAt)
}

func TestKeys_OnlyUnderTheProductsName(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.raise(r.key("a"))
	for name, data := range map[string]string{
		"another's key": `{"key":"odin.t` + r.name + `.x","severity":"info"}`,
		"no product":    `{"key":"huginn","severity":"info"}`,
		"long":          `{"key":"huginn.` + strings.Repeat("a", 200) + `","severity":"info"}`,
		"a sentence":    `{"key":"huginn.t` + r.name + ` is down","severity":"info"}`,
		"severity":      `{"key":"` + r.key("b") + `","severity":"panic"}`,
		"not an object": `[1]`,
	} {
		r.clock.Add(time.Second)
		r.send(r.event("huginn.alert.raised", data))
		require.Len(t, r.all("").Alerts, 1, name)
	}
	r.clock.Add(time.Second)
	r.send(r.event("saga.alert.cleared", `{"key":"`+r.key("a")+`"}`))
	require.Equal(t, "open", r.one().State, "not another's to clear")
}

func TestClockAhead_DoesNotHoldAKeyClosed(t *testing.T) {
	r := newAlerts(t)
	r.clock.Add(time.Second)
	m := r.event("huginn.alert.cleared", `{"key":"`+r.key("a")+`"}`)
	m.At = "2090-01-01T00:00:00.000Z"
	r.send(m)
	r.clock.Add(2 * time.Minute)
	r.raise(r.key("a"))
	require.Equal(t, "open", r.one().State)
}

func TestMailsOwnAlert_NoLoop(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	r.settings.hours = 1
	for range 5 {
		r.clock.Add(2 * time.Hour)
		r.send(r.event("odin.alert.raised", `{"key":"odin.mail.t`+r.name+`","severity":"warning","data":{}}`))
	}
	require.Len(t, r.mails(), 1)
}

func TestMails_BoundedForOnePerson(t *testing.T) {
	r := newAlerts(t)
	a, b := r.admin(), r.admin()
	for n := range mostMails + 5 {
		r.raise(r.key(strconv.Itoa(n)))
	}
	count := map[string]int{}
	for _, m := range r.mails() {
		count[m.To.User]++
	}
	require.Equal(t, map[string]int{a: mostMails, b: mostMails}, count)
	r.clock.Add(time.Hour)
	r.raise(r.key("later"))
	require.Len(t, r.mails(), 2*mostMails+2)
}

func TestList_OrderAndPages(t *testing.T) {
	r := newAlerts(t)
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		r.raise(r.key(n))
	}
	r.clear(r.key("e"))
	keys := func(p AlertPage) (out []string) {
		for _, a := range p.Alerts {
			out = append(out, strings.TrimPrefix(a.Key, r.key("")))
		}
		return out
	}
	require.Equal(t, []string{"d", "c", "b", "a", "e"}, keys(r.all("")))
	first := r.all("limit=2")
	require.Equal(t, []string{"d", "c"}, keys(first))
	// A raise again moves nothing: the order is by when each began.
	r.raise(r.key("a"))
	second := r.all("limit=2&cursor=" + *first.NextCursor)
	require.Equal(t, []string{"b", "a"}, keys(second))
	third := r.all("limit=2&cursor=" + *second.NextCursor)
	require.Equal(t, []string{"e"}, keys(third))
	require.Nil(t, third.NextCursor)
	require.Equal(t, []string{"e"}, keys(r.all("state=closed")))
	for _, q := range []string{"state=gone", "limit=0", "cursor=%21"} {
		status, _ := r.request("GET", "/odin/v1/alerts", "", r.token("reader", ""), "")
		require.Equal(t, 200, status)
		req, err := http.NewRequest("GET", r.url+"/odin/v1/alerts?"+q, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+r.token("reader", ""))
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		require.Equal(t, 400, res.StatusCode, q)
	}
}

func TestAlerts_Permissions(t *testing.T) {
	r := newAlerts(t)
	r.raise(r.key("a"))
	id := r.one().ID
	for _, token := range []string{r.token("reader", ""), r.token("developer", ""), r.issuer.Key(t, "odin.events.read")} {
		status, _ := r.request("POST", "/odin/v1/alerts/{id}/acknowledge", id, token, "")
		require.Equal(t, 403, status)
	}
	status, _ := r.request("GET", "/odin/v1/alerts", "", r.issuer.Key(t, "odin.events.read"), "")
	require.Equal(t, 403, status)
	status, _ = r.request("GET", "/odin/v1/alerts", "", r.token("", ""), "")
	require.Equal(t, 403, status)
	require.Equal(t, "open", r.one().State)
	status, _ = r.request("POST", "/odin/v1/alerts/{id}/acknowledge", ids.New("alr"), r.token("owner", ""), "")
	require.Equal(t, 404, status)
}

// Over the real queue, with the subjects the program listens to.
func TestAlerts_OverTheQueue(t *testing.T) {
	r := newAlerts(t)
	rig := newRig(t, "")
	r.alerts.Queue = r.queue
	running, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	// EVENTS takes the products' own names only. The key is the test's own, and so is what it takes away after.
	subjects := []string{"odin.muninn.alert.raised"}
	product := "muninn"
	name := "odin-events-alerts-test-" + rig.name
	go func() {
		defer close(done)
		_ = r.alerts.Run(running, rig.queue, name, subjects, nil)
	}()
	t.Cleanup(func() {
		stop()
		<-done
		_ = rig.stream.DeleteConsumer(context.Background(), name)
		last, err := rig.stream.GetLastMsgForSubject(context.Background(), subjects[0])
		require.NoError(t, err)
		if strings.Contains(string(last.Data), r.name) {
			require.NoError(t, rig.stream.DeleteMsg(context.Background(), last.Sequence))
		}
	})
	require.NoError(t, rig.queue.Publish(context.Background(), subjects[0], queue.Actor{},
		map[string]any{"key": product + ".t" + r.name, "severity": "info"}))
	require.Eventually(t, func() bool {
		for _, a := range r.all("limit=200").Alerts {
			if a.Key == product+".t"+r.name {
				return true
			}
		}
		return false
	}, time.Minute, 100*time.Millisecond)
}

// The mail says when the alert began, not when it was raised again, and what it is about.
func TestMail_CarriesWhatToActOn(t *testing.T) {
	r := newAlerts(t)
	r.admin()
	key := r.key("a")
	raise := func() {
		r.send(r.event("huginn.alert.raised", `{"key":"`+key+`","severity":"warning","data":{`+
			`"subject_kind":"user","subject_id":"usr_01j00000000000000000000000","window":"day","percent":80}}`))
	}
	began := r.clock.Now().UTC().Format("2006-01-02 15:04") + " UTC"
	raise()
	r.clock.Add(25 * time.Hour)
	raise()
	mails := r.mails()
	require.Len(t, mails, 2)
	for _, m := range mails {
		require.Equal(t, began, m.Data["started_at"])
		require.Equal(t, "subject kind user, window day", m.Data["about"])
		require.Equal(t, "80%", m.Data["amount"])
		require.Equal(t, "-", m.Data["limit"])
	}
}
