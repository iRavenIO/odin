package mail

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/netguard"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/settings"
)

// Where the requests come from.
const (
	Stream   = "MAIL"
	Consumer = "odin-mail-send"
	Subject  = "odin.cmd.mail.send"
)

const (
	addressKey    = "odin-mail-address"
	requestAAD    = "odin/mail/address"
	sendLimit     = 20 * time.Second
	claimFor      = time.Minute // longer than one request takes at most
	rememberFor   = 24 * time.Hour
	busyWait      = 10 * time.Second
	storeWait     = 30 * time.Second
	atOnce        = 8
	mostValues    = 20
	longestValue  = 2048
	brokenAlert   = "odin.mail.template_broken"
	sentSubject   = "odin.odin.mail.sent"
	failedSubject = "odin.odin.mail.failed"
)

// The waits after a temporary failure.
var waits = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// Why a request was dropped without an event, and why one failed.
const (
	notSetUp = "not_set_up"
	expired  = "expired"
	invalid  = "invalid"
	rate     = "rate"

	noAddress   = "no_address"
	refused     = "refused"
	unreachable = "unreachable"
)

// What the cache holds for a request id, under odin:mail_seen. An outcome that is not yet announced is
// "out:sent" or "out:<reason>".
const (
	sending   = "sending"   // claimed; ends by itself, so that a copy that stopped loses nothing
	committed = "committed" // the server was about to be told that the message ends: never sent again
	done      = "done"
	outcome   = "out:"
	sent      = "sent"
)

// Settings is what the service reads of Odin's settings. *settings.Set is one.
type Settings interface {
	Bool(name string) bool
	Int(name string) int64
	Text(name string) string
	Secret(ctx context.Context, name string) ([]byte, error)
}

// Opener opens a sealed address. *sealer.Sealer is one.
type Opener interface {
	Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
}

// Service sends the mails.
type Service struct {
	Cache    cache.Client
	Queue    queue.Publisher
	Sealer   Opener
	Settings Settings
	Clock    clock.Clock
	// BaseURL is the installation's address. Its host ends every Message-ID.
	BaseURL string
	// Front holds the internal address of each front end: draupnir and yggdrasil.
	Front map[string]string
	// Off tells whether a front end is no part of the installation. nil is that none is.
	Off func(front string) bool

	// Dial gives what connects to the mail server, and HTTP what asks for templates. nil is netguard, which is
	// what the program uses: only a test sets them.
	Dial func(allowPrivate, plain bool) Dial
	HTTP *http.Client
	// Limit replaces the 20 seconds of one sending in a test.
	Limit time.Duration

	templates templates
	mu        sync.Mutex
	counts    counts
}

type counts struct {
	sent, retried, fallbacks float64
	dropped, failed          map[string]float64
}

func (s *Service) count(f func(*counts)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts.dropped == nil {
		s.counts.dropped, s.counts.failed = map[string]float64{}, map[string]float64{}
	}
	f(&s.counts)
}

// Counts are what the service tells at /metrics.
func (s *Service) Counts() (sentTotal, retried, fallbacks float64, dropped, failed map[string]float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.counts
	return c.sent, c.retried, c.fallbacks, maps.Clone(c.dropped), maps.Clone(c.failed)
}

// Source is where a test takes its requests from. The zero value is the installation's.
type Source struct{ Stream, Consumer, Subject string }

// Run takes requests until ctx ends. ready says whether the settings have been read: before that, a request would
// be dropped as if mail was not set up.
func (s *Service) Run(ctx context.Context, q *queue.Conn, from Source, ready func() bool) error {
	if from.Stream == "" {
		from = Source{Stream, Consumer, Subject}
	}
	return q.ConsumeBatch(ctx, from.Stream, from.Consumer, []string{from.Subject},
		queue.BatchOptions{Max: atOnce, Wait: 200 * time.Millisecond, Ready: ready},
		func(ctx context.Context, batch []*queue.Delivery) error {
			var all sync.WaitGroup
			for _, d := range batch {
				all.Go(func() {
					// A fault in one request must neither stop the service nor acknowledge the request.
					defer func() {
						if recover() != nil {
							logx.Event(ctx, "mail.fault", logx.ErrorKind("panic"))
							d.Later(storeWait)
						}
					}()
					if wait := s.Handle(ctx, d.Message); wait > 0 {
						d.Later(wait)
					}
				})
			}
			all.Wait()
			return nil
		})
}

type request struct {
	ID       string            `json:"id"`
	Template string            `json:"template"`
	Lang     string            `json:"lang"`
	Data     map[string]string `json:"data"`
	To       struct {
		User          string `json:"user"`
		AddressSealed string `json:"address_sealed"`
	} `json:"to"`
	ExpiresAt string `json:"expires_at"`

	expires time.Time
}

var languageTag = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8}){0,3}$`)

var webLink = regexp.MustCompile(`^https?://[^\s"'<>\x00-\x1f\x7f]+$`)

func read(m queue.Message) (r request, ok bool) {
	if json.Unmarshal(m.Data, &r) != nil || ids.Prefix(r.ID) != "mlr" {
		return r, false
	}
	table, known := builtins[r.Template]
	if !known || (r.To.User == "") == (r.To.AddressSealed == "") || len(r.Data) > mostValues ||
		(r.To.User != "" && ids.Prefix(r.To.User) != "usr") {
		return r, false
	}
	for name, v := range r.Data {
		if len(v) > longestValue || (name == "link" && !webLink.MatchString(v)) {
			return r, false
		}
	}
	for _, name := range table.required {
		if r.Data[name] == "" {
			return r, false
		}
	}
	rule := builtinRules[r.Template]
	for name, list := range rule.codes {
		if !slices.Contains(list, r.Data[name]) {
			return r, false
		}
	}
	for name, form := range rule.forms {
		if !form.MatchString(r.Data[name]) {
			return r, false
		}
	}
	for name, most := range rule.lines {
		if v := r.Data[name]; utf8.RuneCountInString(v) > most || oneLine(v) != v {
			return r, false
		}
	}
	var err error
	r.expires, err = time.Parse(time.RFC3339, r.ExpiresAt)
	return r, err == nil
}

func (s *Service) drop(ctx context.Context, reason string, id string) time.Duration {
	s.count(func(c *counts) { c.dropped[reason]++ })
	logx.Event(ctx, "mail.dropped", logx.ID(id), logx.ErrorKind(logx.Word(reason)))
	return 0
}

// Handle deals with one request. It answers 0 when the request is finished with, or else how long it is left.
func (s *Service) Handle(ctx context.Context, m queue.Message) time.Duration {
	r, ok := read(m)
	if !ok {
		return s.drop(ctx, invalid, r.ID)
	}
	seen := cache.Key("odin", "mail_seen", r.ID)
	was, found, err := s.Cache.Get(ctx, seen)
	if err != nil {
		return storeWait
	}
	switch {
	case !found:
	case was == done || was == committed:
		return 0
	case strings.HasPrefix(was, outcome):
		return s.announce(ctx, r, strings.TrimPrefix(was, outcome))
	default:
		return busyWait
	}
	if !s.Clock.Now().Before(r.expires) {
		return s.drop(ctx, expired, r.ID)
	}
	tries, notBefore, err := s.tried(ctx, r.ID)
	if err != nil {
		return storeWait
	}
	if wait := notBefore.Sub(s.Clock.Now()); wait > 0 {
		return wait
	}
	claimed, err := s.Cache.SetNX(ctx, seen, sending, claimFor)
	if err != nil {
		return storeWait
	}
	if !claimed {
		return busyWait
	}
	return s.send(ctx, r, tries)
}

// release gives the claim back and leaves the request for later.
func (s *Service) release(ctx context.Context, id string, wait time.Duration) time.Duration {
	// If this fails, the claim ends by itself.
	_ = s.Cache.Del(ctx, cache.Key("odin", "mail_seen", id))
	return wait
}

func (s *Service) tried(ctx context.Context, id string) (int, time.Time, error) {
	v, found, err := s.Cache.Get(ctx, cache.Key("odin", "mail_try", id))
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	n, at, _ := strings.Cut(v, ":")
	tries, err := strconv.Atoi(n)
	if err != nil {
		return 0, time.Time{}, nil
	}
	ms, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return tries, time.Time{}, nil
	}
	return tries, time.UnixMilli(ms), nil
}

// settle records how a request ended, and announces it.
func (s *Service) settle(ctx context.Context, r request, how string) time.Duration {
	if how == sent {
		s.count(func(c *counts) { c.sent++ })
	} else {
		s.count(func(c *counts) { c.failed[how]++ })
	}
	if err := s.Cache.Set(ctx, cache.Key("odin", "mail_seen", r.ID), outcome+how, rememberFor); err != nil {
		// A sent mail stays "committed"; anything else is tried again when the claim ends.
		return storeWait
	}
	return s.announce(ctx, r, how)
}

func (s *Service) announce(ctx context.Context, r request, how string) time.Duration {
	subject, data := sentSubject, map[string]string{"request": r.ID, "template": r.Template}
	if how != sent {
		subject, data["reason"] = failedSubject, how
	}
	if err := s.Queue.Publish(ctx, subject, queue.Actor{}, data); err != nil {
		return storeWait
	}
	if err := s.Cache.Set(ctx, cache.Key("odin", "mail_seen", r.ID), done, rememberFor); err != nil {
		return storeWait
	}
	logx.Event(ctx, "mail.finished", logx.ID(r.ID), logx.ErrorKind(logx.Word(how)))
	return 0
}

func (s *Service) config(ctx context.Context) (Config, error) {
	const at = "odin.resource.mail."
	c := Config{Host: s.Settings.Text(at + "host"), Port: int(s.Settings.Int(at + "port")),
		User: s.Settings.Text(at + "user"), Encryption: s.Settings.Text(at + "encryption"),
		FromAddress: s.Settings.Text(at + "from_address"), FromName: s.Settings.Text(at + "from_name")}
	if c.Host == "" || c.FromAddress == "" || c.User == "" {
		return c, nil
	}
	password, err := s.Settings.Secret(ctx, at+"password")
	if errors.Is(err, settings.ErrNotSet) {
		err = nil
	}
	c.Password = password
	return c, err
}

// address opens the address of the request and tells the language. An empty address: there is none to be had.
func (s *Service) address(ctx context.Context, r request) (address, lang string, err error) {
	sealed, aad := r.To.AddressSealed, requestAAD
	if r.To.User != "" {
		v, found, err := s.Cache.Get(ctx, cache.Key("heimdall", "mail", r.To.User))
		if err != nil || !found {
			return "", "", err
		}
		var record struct {
			AddressSealed string `json:"address_sealed"`
			Locale        string `json:"locale"`
		}
		if json.Unmarshal([]byte(v), &record) != nil || record.AddressSealed == "" {
			return "", "", nil
		}
		sealed, aad, lang = record.AddressSealed, "heimdall/mail/"+r.To.User+"/address", record.Locale
	}
	plain, err := s.Sealer.Open(ctx, addressKey, sealed, aad)
	if err != nil {
		return "", "", err
	}
	for _, tag := range []string{lang, r.Lang, s.Settings.Text("odin.portal.default_language")} {
		if languageTag.MatchString(tag) {
			return string(plain), tag, nil
		}
	}
	return string(plain), "en", nil
}

// allowed counts the request against the hourly limit of its address, once however often it is tried.
func (s *Service) allowed(ctx context.Context, id, address string) (bool, error) {
	counted := cache.Key("odin", "mail_counted", id)
	if _, found, err := s.Cache.Get(ctx, counted); err != nil || found {
		return found, err
	}
	// The cache holds no address.
	sum := sha256.Sum256([]byte(strings.ToLower(address)))
	n, err := s.Cache.Incr(ctx, cache.Key("odin", "mail_rate", hex.EncodeToString(sum[:])), time.Hour)
	if err != nil || n > s.Settings.Int("odin.mail.per_address_per_hour") {
		return false, err
	}
	return true, s.Cache.Set(ctx, counted, "1", rememberFor)
}

// compose renders the front end's template, or the built-in text if that cannot be used.
func (s *Service) compose(ctx context.Context, r request, lang string) Message {
	values := maps.Clone(r.Data)
	if values == nil {
		values = map[string]string{}
	}
	values["brand_name"] = s.Settings.Text("odin.brand.name")
	values["brand_logo_url"] = s.Settings.Text("odin.brand.logo_url")
	// A template has no logic, so the choice between the two logos is made here.
	values["brand_logo_dark_url"] = cmp.Or(s.Settings.Text("odin.brand.logo_dark_url"), values["brand_logo_url"])
	values["brand_color"] = s.Settings.Text("odin.brand.color")
	values["base_url"] = s.BaseURL
	// Without the two, the template's own colours stay.
	delete(values, "brand_accent")
	delete(values, "brand_on_accent")
	if ground, word, ok := accent(values["brand_color"]); ok {
		values["brand_accent"], values["brand_on_accent"] = ground, word
	}
	if at, sent := values["started_at"]; sent {
		values["started_at"] = timeInWords(at, lang)
	}

	if r.Template == alertMail {
		// A request from before these were sent still reads as a whole mail.
		for _, name := range []string{"started_at", "about", "amount", "limit"} {
			if values[name] == "" {
				values[name] = "-"
			}
		}
	}

	front, _, _ := strings.Cut(r.Template, "/")
	client := s.HTTP
	if client == nil {
		// The address is a boot setting of the deployment and inside the installation, so private is allowed
		// whatever the setting for addresses that members type says.
		client = netguard.Client(true)
	}
	// A redirect is an answer like any other, and it is not a template.
	strict := *client
	strict.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Where a front end is off and no other one gives its mails, the built-in text is the right one and no fault.
	rule := builtinRules[r.Template]
	if !rule.plain && (s.Front[front] != "" || s.Off == nil || !s.Off(front)) {
		t, err := s.templates.fetch(ctx, &strict, s.Front[front], r.Template, lang)
		if err == nil && t.has(builtins[r.Template].required) {
			if m, ok := t.render(values); ok {
				return m
			}
		}
		s.count(func(c *counts) { c.fallbacks++ })
		if err := s.Queue.Publish(ctx, "odin.odin.alert.raised", queue.Actor{}, map[string]any{"key": brokenAlert,
			"severity": "warning", "data": map[string]string{"template": r.Template}}); err != nil {
			logx.Event(ctx, "mail.alert_not_raised", logx.ErrorKind("queue"))
		}
	}
	b := Builtin(r.Template, lang)
	// The values are bounded, so the built-in text always fits.
	for name := range rule.lines {
		if values[name] != "" {
			values[name] += "\n\n"
		}
	}
	m, _ := template{Subject: b.Subject, Text: b.Text, words: builtinSays(r.Template, lang)}.render(values)
	return m
}

func (s *Service) send(ctx context.Context, r request, tries int) time.Duration {
	c, err := s.config(ctx)
	defer clear(c.Password)
	if err != nil {
		return s.release(ctx, r.ID, storeWait)
	}
	if c.Host == "" || c.FromAddress == "" {
		if err := s.Cache.Set(ctx, cache.Key("odin", "mail_seen", r.ID), done, rememberFor); err != nil {
			return storeWait
		}
		return s.drop(ctx, notSetUp, r.ID)
	}
	to, lang, err := s.address(ctx, r)
	if err != nil {
		logx.Event(ctx, "mail.address_not_opened", logx.ID(r.ID), logx.ErrorKind("key_service"))
		return s.release(ctx, r.ID, storeWait)
	}
	if to == "" {
		return s.settle(ctx, r, noAddress)
	}
	ok, err := s.allowed(ctx, r.ID, to)
	if err != nil {
		return s.release(ctx, r.ID, storeWait)
	}
	if !ok {
		s.count(func(c *counts) { c.dropped[rate]++ })
		return s.settle(ctx, r, rate)
	}
	m := s.compose(ctx, r, lang)
	if !s.Clock.Now().Before(r.expires) {
		s.release(ctx, r.ID, 0)
		return s.drop(ctx, expired, r.ID)
	}
	base, _ := url.Parse(s.BaseURL)
	m.To, m.ID, m.Date, m.Auto = to, r.ID+"@"+base.Hostname(), s.Clock.Now(), true
	var commitFault error
	m.Commit = func(ctx context.Context) error {
		commitFault = s.Cache.Set(ctx, cache.Key("odin", "mail_seen", r.ID), committed, rememberFor)
		return commitFault
	}

	limit := s.Limit
	if limit == 0 {
		limit = sendLimit
	}
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	dial := s.Dial
	if dial == nil {
		dial = guarded
	}
	err = Deliver(bounded, dial(s.Settings.Bool("odin.net.allow_private"), c.Encryption == None), c, m)
	switch {
	case err == nil:
		return s.settle(ctx, r, sent)
	case commitFault != nil:
		return s.release(ctx, r.ID, storeWait)
	case errors.Is(err, ErrInput), errors.Is(err, ErrCredentials),
		errors.Is(err, ErrRefused) && !errors.Is(err, ErrTemporary):
		return s.settle(ctx, r, refused)
	}
	return s.again(ctx, r, tries)
}

func guarded(allowPrivate, plain bool) Dial {
	if plain {
		return netguard.PlainDialer(allowPrivate).DialContext
	}
	return netguard.Dialer(allowPrivate).DialContext
}

// again plans the next try after a temporary failure, while the request is worth it.
func (s *Service) again(ctx context.Context, r request, tries int) time.Duration {
	if tries >= len(waits) || !s.Clock.Now().Add(waits[tries]).Before(r.expires) {
		return s.settle(ctx, r, unreachable)
	}
	wait := waits[tries]
	next := strconv.Itoa(tries+1) + ":" + strconv.FormatInt(s.Clock.Now().Add(wait).UnixMilli(), 10)
	if err := s.Cache.Set(ctx, cache.Key("odin", "mail_try", r.ID), next, rememberFor); err != nil {
		return s.release(ctx, r.ID, storeWait)
	}
	s.count(func(c *counts) { c.retried++ })
	logx.Event(ctx, "mail.retry", logx.ID(r.ID), logx.Attempt(tries+1))
	return s.release(ctx, r.ID, wait)
}
