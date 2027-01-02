package events

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
)

// AlertConsumer reads what alerts are raised from and who is told of them.
const AlertConsumer = "odin-events-alerts"

// AlertSubjects are what it listens to. One consumer takes them all, so that a member's change and a later
// alert are read in their order.
var AlertSubjects = []string{"odin.*.alert.raised", "odin.*.alert.cleared", "odin.heimdall.member.changed",
	"odin.heimdall.user.deleted"}

const (
	readAlerts  = "odin.alerts.read"
	writeAlerts = "odin.alerts.write"

	mailSubject   = "odin.cmd.mail.send"
	alertTemplate = "yggdrasil/alert"
	mailLife      = time.Hour
	// mostMails is how many alert mails one person is sent in an hour. It is under the mail service's limit for an
	// address, so that alerts never use up what a sign-in code needs.
	mostMails = 10
	// The mail service raises alerts under this name. They are mailed once, or a mail about mail that fails would
	// raise the alert that asks for the next one.
	mailAlerts = "odin.mail."
	// ahead is how far a publisher's clock may run before this one.
	ahead = time.Minute
)

// AlertSettings are what the alerts read of Odin's settings. *settings.Set is one.
type AlertSettings interface {
	Int(name string) int64
	List(name string) []string
}

// Sender publishes. *queue.Conn is one.
type Sender interface {
	Publish(ctx context.Context, subject string, actor queue.Actor, data any) error
}

// Alerts is the alerts of the events service.
type Alerts struct {
	Store    *store.Store
	Queue    Sender
	Cache    cache.Client
	Settings AlertSettings
	Clock    clock.Clock
	// Ledger is told of each alert that begins or ends.
	Ledger ledger.Ledger
	// BaseURL is the installation's own address, the only one a mail links to.
	BaseURL string
}

// Run takes messages until ctx ends. consumer and subjects are AlertConsumer and AlertSubjects, except in a test.
func (s *Alerts) Run(ctx context.Context, q *queue.Conn, consumer string, subjects []string, ready func() bool) error {
	return q.ConsumeBatch(ctx, Stream, consumer, subjects, queue.BatchOptions{Max: 100, Wait: 200 * time.Millisecond,
		Ready: ready}, func(ctx context.Context, batch []*queue.Delivery) error {
		for _, d := range batch {
			if err := s.Handle(ctx, d.Message); err != nil {
				return err
			}
		}
		return nil
	})
}

// when is the time of a message, never far ahead of now.
func (s *Alerts) when(m queue.Message) (int64, bool) {
	at, err := time.Parse(time.RFC3339Nano, m.At)
	if err != nil || !storable(at) {
		return 0, false
	}
	if most := s.Clock.Now().Add(ahead); at.After(most) {
		at = most
	}
	return at.UnixMilli(), true
}

// Handle applies one message. A message that cannot be used is passed over; an error is a store or the queue,
// and the message comes again.
func (s *Alerts) Handle(ctx context.Context, m queue.Message) error {
	at, ok := s.when(m)
	if !ok {
		return nil
	}
	if m.Type == memberType || m.Type == deletedType {
		return s.member(ctx, m, at)
	}
	product, what, ok := strings.Cut(m.Type, ".alert.")
	var in struct {
		Key      string          `json:"key"`
		Severity string          `json:"severity"`
		Data     json.RawMessage `json:"data"`
	}
	if !ok || json.Unmarshal(m.Data, &in) != nil || !domain.AlertKey(product, in.Key) {
		logx.Event(ctx, "alert.refused", logx.ID(m.ID))
		return nil
	}
	switch {
	case what == "cleared":
		// Told first: once the alert is closed, a message that comes again no longer shows that it was this one.
		open, err := s.Store.OpenAlert(ctx, in.Key)
		if err != nil {
			return err
		}
		if open != nil && open.LastAt <= at {
			s.Ledger.Closed(ctx, *open)
		}
		return s.Store.ClearAlert(ctx, ids.New(domain.AlertPrefix), in.Key, product, at)
	case what != "raised" || !domain.Severity(in.Severity):
		logx.Event(ctx, "alert.refused", logx.ID(m.ID))
		return nil
	}
	a, err := s.Store.RaiseAlert(ctx, store.Alert{ID: ids.New(domain.AlertPrefix), Key: in.Key, Product: product,
		Severity: in.Severity, LastAt: at, Data: s.named(ctx, domain.AlertData(in.Data))})
	if err != nil {
		return err
	}
	if a.Count == 1 && a.FirstAt == at && a.State != "closed" {
		s.Ledger.Raised(ctx, a)
	}
	return s.deliver(ctx, a)
}

// named adds the name of the group or key that the data is about, as Heimdall publishes it (heimdall:names). The
// name is in no message: it is read here, for the alert's row and its mail. Without it the id is told.
func (s *Alerts) named(ctx context.Context, data string) string {
	id := domain.NamedSubject(data)
	if id == "" {
		return data
	}
	v, found, err := s.Cache.Get(ctx, cache.Key("heimdall", "names"))
	var rec struct {
		V     int               `json:"v"`
		Names map[string]string `json:"names"`
	}
	if err != nil || !found || json.Unmarshal([]byte(v), &rec) != nil || rec.V != 1 {
		return data
	}
	return domain.WithName(data, rec.Names[id])
}

func (s *Alerts) member(ctx context.Context, m queue.Message, at int64) error {
	var d struct {
		User string `json:"user"`
		Role string `json:"role"`
	}
	if json.Unmarshal(m.Data, &d) != nil || ids.Prefix(d.User) != "usr" || len(d.Role) > 32 {
		return nil
	}
	if m.Type == deletedType {
		d.Role = ""
	}
	return s.Store.SetRecipient(ctx, d.User, d.Role, at)
}

// due tells whether an alert's mails are to be asked for.
func (s *Alerts) due(a store.Alert) bool {
	if a.State != "open" {
		return false
	}
	if a.LastSentAt == 0 {
		return true
	}
	if strings.HasPrefix(a.Key, mailAlerts) {
		return false
	}
	return s.Clock.Now().Sub(time.UnixMilli(a.LastSentAt)) >= time.Duration(s.Settings.Int("odin.alerts.repeat_hours"))*time.Hour
}

// deliver asks for a mail to each member. The requests are published first and noted after: a copy that stops
// between asks again, with the same request ids, and the mail service sends each once. So do two copies that
// find the same alert due at once.
func (s *Alerts) deliver(ctx context.Context, a store.Alert) error {
	if !s.due(a) {
		return nil
	}
	users, err := s.Store.Recipients(ctx, slices.Compact(slices.Sorted(slices.Values(s.Settings.List("odin.alerts.mail_roles")))))
	if err != nil {
		return err
	}
	// Nobody to tell: the alert stays unsent, and its next raise looks again.
	if len(users) == 0 {
		return nil
	}
	for _, user := range users {
		id := hashID(domain.MailRequestPrefix, strings.Join([]string{s.Store.Tenant, a.ID,
			strconv.FormatInt(a.FirstAt, 10), strconv.FormatInt(a.LastSentAt, 10), user}, ":"))
		may, err := s.allowed(ctx, user, id)
		if err != nil {
			return err
		}
		if !may {
			logx.Event(ctx, "alert.mail_limit", logx.ID(a.ID))
			continue
		}
		if err := s.Queue.Publish(ctx, mailSubject, queue.Actor{}, map[string]any{"id": id, "template": alertTemplate,
			"to": map[string]string{"user": user}, "expires_at": s.Clock.Now().Add(mailLife).UTC().Format(stampForm),
			"data": mailData(a, strings.TrimRight(s.BaseURL, "/")+"/console/alerts")}); err != nil {
			return err
		}
	}
	return s.Store.AlertMailed(ctx, a, s.Clock.Now().UnixMilli())
}

// allowed counts a mail against the person's hour, once however often the same request is asked for.
func (s *Alerts) allowed(ctx context.Context, user, request string) (bool, error) {
	counted := cache.Key("odin", "alert_mail", request)
	was, found, err := s.Cache.Get(ctx, counted)
	if err != nil || found {
		return was == "yes", err
	}
	n, err := s.Cache.Incr(ctx, cache.Key("odin", "alert_mails", user), time.Hour)
	if err != nil {
		return false, err
	}
	answer := "no"
	if n <= mostMails {
		answer = "yes"
	}
	return answer == "yes", s.Cache.Set(ctx, counted, answer, 24*time.Hour)
}

// Alert is an alert as the routes show it.
type Alert struct {
	ID             string          `json:"id"`
	Key            string          `json:"key"`
	Product        string          `json:"product"`
	Severity       string          `json:"severity"`
	State          string          `json:"state"`
	FirstAt        string          `json:"first_at"`
	LastAt         string          `json:"last_at"`
	Count          int64           `json:"count"`
	Data           json.RawMessage `json:"data"`
	AcknowledgedBy *string         `json:"acknowledged_by"`
}

// AlertPage is the answer of the list of alerts.
type AlertPage struct {
	Alerts     []Alert `json:"alerts"`
	NextCursor *string `json:"next_cursor"`
}

func asShown(a store.Alert) Alert {
	out := Alert{ID: a.ID, Key: a.Key, Product: a.Product, Severity: a.Severity, State: a.State, FirstAt: stamp(a.FirstAt),
		LastAt: stamp(a.LastAt), Count: a.Count, Data: json.RawMessage(a.Data)}
	if a.AcknowledgedBy != "" {
		out.AcknowledgedBy = &a.AcknowledgedBy
	}
	return out
}

// Routes adds the routes of the alerts to those of the events service.
func (s *Alerts) Routes(rt *authz.Router) {
	rt.Handle("GET /odin/v1/alerts", s.list, authz.Rule{Permission: readAlerts})
	rt.Handle("POST /odin/v1/alerts/{id}/acknowledge", s.acknowledge, authz.Rule{Permission: writeAlerts})
}

func (s *Alerts) list(w http.ResponseWriter, r *http.Request) error {
	page, err := httpx.ReadPage(r)
	if err != nil {
		return err
	}
	state := r.URL.Query().Get("state")
	if state != "" && state != "open" && state != "acknowledged" && state != "closed" {
		return httpx.Invalid("state")
	}
	var after *store.AlertPosition
	if page.Cursor != "" {
		after = &store.AlertPosition{}
		if err := httpx.DecodeCursor(page.Cursor, after); err != nil {
			return err
		}
	}
	// One more than asked for tells whether there is a next page.
	rows, err := s.Store.Alerts(r.Context(), state, after, page.Limit+1)
	if err != nil {
		return err
	}
	out := AlertPage{Alerts: []Alert{}}
	if len(rows) > page.Limit {
		rows = rows[:page.Limit]
		last := rows[len(rows)-1]
		group := 1
		if last.State == "open" {
			group = 0
		}
		next := httpx.EncodeCursor(store.AlertPosition{Group: group, FirstAt: last.FirstAt, ID: last.ID})
		out.NextCursor = &next
	}
	for _, a := range rows {
		out.Alerts = append(out.Alerts, asShown(a))
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Alerts) acknowledge(w http.ResponseWriter, r *http.Request) error {
	a, err := s.Store.AcknowledgeAlert(r.Context(), r.PathValue("id"), credential.From(r.Context()).User)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, asShown(a))
}
