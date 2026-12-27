package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/netguard"
	"github.com/iRavenIO/odin/pkg/queue"
)

// Where the webhooks read and write.
const (
	FanConsumer     = "odin-events-webhooks"
	WorkStream      = "WEBHOOK"
	WorkSubject     = "odin.cmd.odin.webhook"
	DeliverConsumer = "odin-events-deliver"
)

const (
	// Workers is how many deliveries one copy makes at once, perEndpoint how many of them to one endpoint. Every
	// endpoint can hang without the others waiting: 20 times 4 is less than 100.
	workers     = 100
	perEndpoint = 4
	// mostWaiting is how many deliveries of one endpoint may wait; 20 endpoints of them fit the stream.
	mostWaiting  = 5000
	countAgain   = 10 * time.Second
	sendTimeout  = 10 * time.Second
	claimLife    = time.Minute
	itemLife     = 5 * 24 * time.Hour
	listLife     = 7 * 24 * time.Hour
	mostListed   = 100
	disableAfter = 3 * 24 * time.Hour
	disableEvery = 10 * time.Minute

	disabledEvent = "odin.odin.webhook.disabled"
	disabledAlert = "odin.webhook.disabled"
	testType      = "odin.webhook.test"
	memberType    = "heimdall.member.changed"
	deletedType   = "heimdall.user.deleted"
)

// The waits between the eight tries.
var retryWaits = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour,
	12 * time.Hour, 24 * time.Hour}

// Publisher is what the webhooks write to the queue. *queue.Conn is one.
type Publisher interface {
	Publish(ctx context.Context, subject string, actor queue.Actor, data any) error
	PublishAs(ctx context.Context, subject, id string, actor queue.Actor, data any) error
}

// Allow is the one setting the webhooks read. *settings.Set is one.
type Allow interface{ Bool(name string) bool }

// Hooks is the webhooks of the events service.
type Hooks struct {
	Store    *store.Store
	Queue    Publisher
	Cache    cache.Client
	Sealer   Sealer
	Settings Allow
	Clock    clock.Clock

	// Check judges an address when it is saved, and Client calls it. nil is netguard, which is what the program
	// uses: only a test sets them.
	Check  func(ctx context.Context, address string, allowPrivate bool) error
	Client *http.Client
	// Timeout replaces the 10 seconds of one call in a test.
	Timeout time.Duration
	// WorkSubject replaces the subject of the work items in a test.
	WorkSubject string

	mu                        sync.Mutex
	busy                      map[string]int
	waiting                   map[string]*count
	delivered, failed, lapsed float64
}

type count struct {
	n  int
	at time.Time
}

type item struct {
	Delivery string          `json:"delivery"`
	Webhook  string          `json:"webhook"`
	Event    json.RawMessage `json:"event"`
}

// Counts are what the service tells at /metrics: deliveries that succeeded, tries that failed, and deliveries
// that were given up.
func (h *Hooks) Counts() (delivered, failed, dropped float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.delivered, h.failed, h.lapsed
}

func (h *Hooks) add(n *float64) { h.mu.Lock(); defer h.mu.Unlock(); *n++ }

// deliveryID is the same for one event and endpoint however often it is handed out, so that a receiver can refuse
// a repeat.
func deliveryID(event, webhook string) string {
	return hashID(domain.DeliveryPrefix, event+":"+webhook)
}

// hashID is an id that is made from a text, in the form of every id.
func hashID(prefix, of string) string {
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	sum := sha256.Sum256([]byte(of))
	out := make([]byte, 26)
	for i := range out {
		out[i] = alphabet[sum[i]&31]
	}
	out[0] = alphabet[sum[0]&7]
	return prefix + "_" + string(out)
}

func wants(types []string, kind string) bool {
	return slices.ContainsFunc(types, func(p string) bool { return strings.HasPrefix(kind, p) })
}

// Fan reads the events and makes the work items until ctx ends. consumer and subjects are FanConsumer and nil,
// which is every subject, except in a test.
func (h *Hooks) Fan(ctx context.Context, q *queue.Conn, consumer string, subjects []string, ready func() bool) error {
	return q.ConsumeBatch(ctx, Stream, consumer, subjects, queue.BatchOptions{Max: 100, Wait: 200 * time.Millisecond,
		Ready: ready}, func(ctx context.Context, batch []*queue.Delivery) error {
		var messages []queue.Message
		for _, d := range batch {
			messages = append(messages, d.Message)
		}
		return h.FanOut(ctx, messages)
	})
}

// FanOut makes one work item for each message and each endpoint that asked for its type. What the record of
// events leaves out is left out here: commands, and messages that cannot be read.
func (h *Hooks) FanOut(ctx context.Context, batch []queue.Message) error {
	var endpoints []store.Webhook
	loaded := false
	for _, m := range batch {
		if strings.HasPrefix(m.Type, commandType) {
			continue
		}
		if _, ok := rowOf(m); !ok {
			continue
		}
		if m.Type == memberType || m.Type == deletedType {
			if err := h.left(ctx, m); err != nil {
				return err
			}
			loaded = false
		}
		if !loaded {
			var err error
			if endpoints, err = h.Store.Webhooks(ctx); err != nil {
				return err
			}
			loaded = true
		}
		for _, e := range endpoints {
			if !e.Enabled || !wants(e.Types, m.Type) {
				continue
			}
			if err := h.hand(ctx, e.ID, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// left switches off the endpoints of a person who is no member any more: they receive what that person may no
// longer read. Every role reads events, so only the loss of the role counts.
func (h *Hooks) left(ctx context.Context, m queue.Message) error {
	var d struct {
		User string `json:"user"`
		Role string `json:"role"`
	}
	if json.Unmarshal(m.Data, &d) != nil || d.User == "" || (m.Type == memberType && d.Role != "") {
		return nil
	}
	endpoints, err := h.Store.Webhooks(ctx)
	if err != nil {
		return err
	}
	for _, e := range endpoints {
		if e.Enabled && e.CreatedBy == d.User {
			if err := h.switchOff(ctx, e.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func openKey(webhook string) string { return cache.Key("odin", "whd_open", webhook) }

// room tells whether one more delivery of an endpoint may wait. The number is read again every ten seconds, so it
// is near and not exact when two copies count.
func (h *Hooks) room(ctx context.Context, webhook string) (bool, error) {
	h.mu.Lock()
	c := h.waiting[webhook]
	h.mu.Unlock()
	if c == nil || h.Clock.Now().Sub(c.at) >= countAgain {
		members, err := h.Cache.SMembers(ctx, openKey(webhook))
		if err != nil {
			return false, err
		}
		c = &count{len(members), h.Clock.Now()}
		h.mu.Lock()
		if h.waiting == nil {
			h.waiting = map[string]*count{}
		}
		h.waiting[webhook] = c
		h.mu.Unlock()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.n >= mostWaiting {
		return false, nil
	}
	c.n++
	return true, nil
}

func (h *Hooks) hand(ctx context.Context, webhook string, m queue.Message) error {
	ok, err := h.room(ctx, webhook)
	if err != nil {
		return err
	}
	if !ok {
		h.add(&h.lapsed)
		logx.Event(ctx, "webhook.too_many_waiting", logx.ID(webhook))
		return nil
	}
	event, err := json.Marshal(m)
	if err != nil {
		return err
	}
	id := deliveryID(m.ID, webhook)
	if err := h.Cache.SAdd(ctx, openKey(webhook), id); err != nil {
		return err
	}
	if err := h.Cache.Expire(ctx, openKey(webhook), itemLife); err != nil {
		return err
	}
	subject := h.WorkSubject
	if subject == "" {
		subject = WorkSubject
	}
	return h.Queue.PublishAs(ctx, subject, m.ID+":"+webhook, queue.Actor{}, item{id, webhook, event})
}

// forget drops what is counted as waiting for an endpoint that takes nothing any more.
func (h *Hooks) forget(ctx context.Context, webhook string) {
	_ = h.Cache.Del(ctx, openKey(webhook))
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.waiting, webhook)
}

// Deliver makes the calls until ctx ends. from is WorkStream and DeliverConsumer, except in a test.
func (h *Hooks) Deliver(ctx context.Context, q *queue.Conn, stream, consumer string) error {
	subject := h.WorkSubject
	if subject == "" {
		subject = WorkSubject
	}
	return q.ConsumeEach(ctx, stream, consumer, []string{subject}, workers, h.Handle)
}

// take keeps the calls to one endpoint within bounds.
func (h *Hooks) take(webhook string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy == nil {
		h.busy = map[string]int{}
	}
	if h.busy[webhook] >= perEndpoint {
		return false
	}
	h.busy[webhook]++
	return true
}

func (h *Hooks) release(webhook string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy[webhook]--; h.busy[webhook] <= 0 {
		delete(h.busy, webhook)
	}
}

const (
	storeWait = 30 * time.Second
	busyWait  = time.Second
)

// Handle deals with one work item. It answers 0 when the item is finished with, or else how long it is left.
func (h *Hooks) Handle(ctx context.Context, m queue.Message) time.Duration {
	var it item
	var event queue.Message
	if json.Unmarshal(m.Data, &it) != nil || ids.Prefix(it.Delivery) != domain.DeliveryPrefix ||
		ids.Prefix(it.Webhook) != domain.WebhookPrefix || json.Unmarshal(it.Event, &event) != nil ||
		strings.HasPrefix(event.Type, commandType) {
		h.add(&h.lapsed)
		return 0
	}
	state, tried := cache.Key("odin", "whd_state", it.Delivery), cache.Key("odin", "whd_try", it.Delivery)
	was, found, err := h.Cache.Get(ctx, state)
	switch {
	case err != nil:
		return storeWait
	case found && was == done:
		return 0
	case found:
		return busyWait * 10
	}
	tries := 0
	if v, found, err := h.Cache.Get(ctx, tried); err != nil {
		return storeWait
	} else if found {
		n, at, _ := strings.Cut(v, ":")
		tries, _ = strconv.Atoi(n)
		ms, _ := strconv.ParseInt(at, 10, 64)
		if wait := time.UnixMilli(ms).Sub(h.Clock.Now()); wait > 0 {
			return wait
		}
	}
	e, err := h.Store.Webhook(ctx, it.Webhook)
	switch {
	case errs.Is(err, "not_found"):
		return h.finish(ctx, it)
	case err != nil:
		return storeWait
	case !e.Enabled || !wants(e.Types, event.Type):
		return h.finish(ctx, it)
	}
	if !h.take(e.ID) {
		if e.FailingSince != 0 {
			return storeWait
		}
		return busyWait
	}
	defer h.release(e.ID)
	claimed, err := h.Cache.SetNX(ctx, state, "sending", claimLife)
	if err != nil {
		return storeWait
	}
	if !claimed {
		return busyWait * 10
	}
	secret, err := h.Sealer.Open(ctx, secretKey, e.SecretSealed, secretPlace(e.ID))
	if err != nil {
		_ = h.Cache.Del(ctx, state)
		logx.Event(ctx, "webhook.secret_not_opened", logx.ID(e.ID), logx.ErrorKind("key_service"))
		return storeWait
	}
	defer clear(secret)
	status, took := h.send(ctx, e, secret, it.Delivery, it.Event)
	h.note(ctx, e.ID, Attempt{ID: it.Delivery, At: h.Clock.Now().UTC().Format(stampForm), Status: status,
		DurationMS: took.Milliseconds(), Tries: tries + 1})
	if status >= 200 && status < 300 {
		h.add(&h.delivered)
		if e.FailingSince != 0 {
			if err := h.Store.WebhookSucceeded(ctx, e.ID); err != nil {
				logx.Event(ctx, "webhook.not_updated", logx.ID(e.ID), logx.ErrorKind("store"))
			}
		}
		return h.finish(ctx, it)
	}
	h.add(&h.failed)
	if err := h.Store.WebhookFailed(ctx, e.ID); err != nil {
		logx.Event(ctx, "webhook.not_updated", logx.ID(e.ID), logx.ErrorKind("store"))
	}
	if tries >= len(retryWaits) {
		h.add(&h.lapsed)
		return h.finish(ctx, it)
	}
	wait := retryWaits[tries]
	next := strconv.Itoa(tries+1) + ":" + strconv.FormatInt(h.Clock.Now().Add(wait).UnixMilli(), 10)
	if err := h.Cache.Set(ctx, tried, next, itemLife); err != nil {
		return storeWait
	}
	_ = h.Cache.Del(ctx, state)
	return wait
}

const done = "done"

// finish says that a delivery is over, so that a second copy of its item does nothing.
func (h *Hooks) finish(ctx context.Context, it item) time.Duration {
	if err := h.Cache.Set(ctx, cache.Key("odin", "whd_state", it.Delivery), done, itemLife); err != nil {
		return storeWait
	}
	_ = h.Cache.SRem(ctx, openKey(it.Webhook), it.Delivery)
	return 0
}

// Signature is the value of odin-webhook-signature for a body sent at a time.
func Signature(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// told is how long a call took as this caller may hear it: of what is inside, only the status.
func told(ctx context.Context, e store.Webhook, ms int64) int64 {
	if e.MayReachInside && !mayInside(ctx) {
		return 0
	}
	return ms
}

// send posts body once. The status is 0 when there was no answer. Of the answer only the status is read, and no
// error is kept: it would name the address.
func (h *Hooks) send(ctx context.Context, to store.Webhook, secret []byte, delivery string, body []byte) (int, time.Duration) {
	client := h.Client
	if client == nil {
		client = netguard.Client(h.reaches(to.MayReachInside))
	}
	strict := *client
	strict.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	limit := h.Timeout
	if limit == 0 {
		limit = sendTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	began := h.Clock.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to.URL, bytes.NewReader(body))
	if err != nil {
		return 0, 0
	}
	timestamp := strconv.FormatInt(began.Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("odin-webhook-id", delivery)
	req.Header.Set("odin-webhook-timestamp", timestamp)
	req.Header.Set("odin-webhook-signature", Signature(secret, timestamp, body))
	res, err := strict.Do(req)
	if err != nil {
		return 0, h.Clock.Now().Sub(began)
	}
	// The body is not read: it may be endless.
	_ = res.Body.Close()
	return res.StatusCode, h.Clock.Now().Sub(began)
}

// Attempt is one call of the list of deliveries.
type Attempt struct {
	ID         string `json:"id"`
	At         string `json:"at"`
	Status     int    `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Tries      int    `json:"tries"`
}

func listKey(webhook string) string { return cache.Key("odin", "whd", webhook) }

// attempts reads the list, newest first, and the text of each entry beside it.
func (h *Hooks) attempts(ctx context.Context, webhook string) ([]Attempt, map[Attempt]string, error) {
	members, err := h.Cache.SMembers(ctx, listKey(webhook))
	if err != nil {
		return nil, nil, err
	}
	out, raw := []Attempt{}, map[Attempt]string{}
	for _, m := range members {
		var a Attempt
		if json.Unmarshal([]byte(m), &a) == nil {
			out, raw[a] = append(out, a), m
		}
	}
	slices.SortFunc(out, func(a, b Attempt) int {
		if c := strings.Compare(b.At, a.At); c != 0 {
			return c
		}
		return strings.Compare(b.ID+strconv.Itoa(b.Tries), a.ID+strconv.Itoa(a.Tries))
	})
	return out, raw, nil
}

// note keeps the last 100 calls. A set is written by each worker and copy without losing another's entry.
func (h *Hooks) note(ctx context.Context, webhook string, a Attempt) {
	b, err := json.Marshal(a)
	if err == nil {
		err = h.Cache.SAdd(ctx, listKey(webhook), string(b))
	}
	if err == nil {
		err = h.Cache.Expire(ctx, listKey(webhook), listLife)
	}
	if err == nil {
		var all []Attempt
		var raw map[Attempt]string
		if all, raw, err = h.attempts(ctx, webhook); err == nil && len(all) > mostListed {
			var old []string
			for _, o := range all[mostListed:] {
				old = append(old, raw[o])
			}
			err = h.Cache.SRem(ctx, listKey(webhook), old...)
		}
	}
	if err != nil {
		logx.Event(ctx, "webhook.delivery_not_noted", logx.ID(webhook), logx.ErrorKind("cache"))
	}
}

func (h *Hooks) remove(ctx context.Context, webhook string) { _ = h.Cache.Del(ctx, listKey(webhook)) }

func (h *Hooks) deliveries(w http.ResponseWriter, r *http.Request) error {
	e, err := h.Store.Webhook(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	all, _, err := h.attempts(r.Context(), e.ID)
	if err != nil {
		return errs.New("store_unavailable", map[string]any{"store": "cache"})
	}
	for i := range all {
		all[i].DurationMS = told(r.Context(), e, all[i].DurationMS)
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"deliveries": all[:min(len(all), mostListed)]})
}

// test sends one event now, once, and answers what came back. It changes nothing about the endpoint's failure.
func (h *Hooks) test(w http.ResponseWriter, r *http.Request) error {
	e, err := h.Store.Webhook(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if !h.take(e.ID) {
		w.Header().Set("Retry-After", "10")
		return errs.New("rate_limited")
	}
	defer h.release(e.ID)
	secret, err := h.Sealer.Open(r.Context(), secretKey, e.SecretSealed, secretPlace(e.ID))
	if err != nil {
		return errs.New("key_service_unavailable")
	}
	defer clear(secret)
	now := h.Clock.Now().UTC().Format(stampForm)
	body, err := json.Marshal(queue.Message{V: queue.Form, ID: ids.New("evt"), At: now, Tenant: h.Store.Tenant,
		Type: testType, Data: json.RawMessage(`{"webhook":"` + e.ID + `"}`)})
	if err != nil {
		return err
	}
	id := ids.New(domain.DeliveryPrefix)
	status, took := h.send(r.Context(), e, secret, id, body)
	h.note(r.Context(), e.ID, Attempt{ID: id, At: now, Status: status, DurationMS: took.Milliseconds(), Tries: 1})
	return httpx.JSON(w, http.StatusOK, map[string]any{"status": status,
		"duration_ms": told(r.Context(), e, took.Milliseconds())})
}

// switchOff switches an endpoint off, and raises the alert that says so. If that cannot be said, the endpoint
// stays on, so that a later round says it.
func (h *Hooks) switchOff(ctx context.Context, id string) error {
	mine, err := h.Store.SwitchWebhook(ctx, id, false)
	if err != nil || !mine {
		return err
	}
	data := map[string]string{"webhook": id}
	err = h.Queue.Publish(ctx, disabledEvent, queue.Actor{}, data)
	if err == nil {
		err = h.Queue.Publish(ctx, "odin.odin.alert.raised", queue.Actor{},
			map[string]any{"key": disabledAlert, "severity": "warning", "data": maps.Clone(data)})
	}
	if err != nil {
		if _, back := h.Store.SwitchWebhook(ctx, id, true); back != nil {
			logx.Event(ctx, "webhook.not_announced", logx.ID(id), logx.ErrorKind("queue"))
		}
		return err
	}
	h.forget(ctx, id)
	return nil
}

// DisableFailing switches off every endpoint that has failed for 3 days.
func (h *Hooks) DisableFailing(ctx context.Context) error {
	endpoints, err := h.Store.Webhooks(ctx)
	if err != nil {
		return err
	}
	for _, e := range endpoints {
		if e.Enabled && e.FailingSince != 0 && h.Clock.Now().Sub(time.UnixMilli(e.FailingSince)) > disableAfter {
			if err := h.switchOff(ctx, e.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// KeepDisabling runs DisableFailing every ten minutes until ctx ends, in the copy that takes the lock.
func (h *Hooks) KeepDisabling(ctx context.Context) {
	tick := time.NewTicker(disableEvery)
	defer tick.Stop()
	for {
		took, err := h.Cache.SetNX(ctx, cache.Key("odin", "lock", "webhook-disable"), ids.New("lck"), time.Minute)
		if err == nil && took {
			err = h.DisableFailing(ctx)
		}
		if err != nil && ctx.Err() == nil {
			logx.Event(ctx, "webhook.not_disabled", logx.ErrorKind("store"))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
