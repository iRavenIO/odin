package mail_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/settings"
	"github.com/iRavenIO/odin/pkg/testkit"
)

var ctx = context.Background()

// smtp is a mail server that answers as it is told.
type smtp struct {
	mu                  sync.Mutex
	greeting, rcpt, end string // the answers; empty is success
	hang                bool
	lines, messages     []string
	port                int
}

func newSMTP(t *testing.T) *smtp {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	f := &smtp{port: l.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *smtp) answer(set *string, good string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if *set != "" {
		return *set
	}
	return good
}

func (f *smtp) set(at *string, v string) { f.mu.Lock(); defer f.mu.Unlock(); *at = v }

func (f *smtp) hangs() { f.mu.Lock(); defer f.mu.Unlock(); f.hang = true }

func (f *smtp) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.messages...)
}

func (f *smtp) heard() string { f.mu.Lock(); defer f.mu.Unlock(); return strings.Join(f.lines, "\n") }

func (f *smtp) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	in := bufio.NewReader(c)
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	if hang {
		_, _ = in.ReadString('\n') // until the other side gives up
		return
	}
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	say(f.answer(&f.greeting, "220 fake"))
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		f.mu.Lock()
		f.lines = append(f.lines, strings.TrimRight(line, "\r\n"))
		f.mu.Unlock()
		verb, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			// As Google's relay does with a sender that does not say who it is.
			if name == "localhost" {
				say("421 try again later")
				return
			}
			say("250 ok")
		case "RCPT":
			say(f.answer(&f.rcpt, "250 ok"))
		case "DATA":
			say("354 go")
			var m strings.Builder
			for {
				l, err := in.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				m.WriteString(strings.TrimPrefix(l, "."))
			}
			reply := f.answer(&f.end, "250 ok")
			if strings.HasPrefix(reply, "2") {
				f.mu.Lock()
				f.messages = append(f.messages, m.String())
				f.mu.Unlock()
			}
			say(reply)
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// parsed is a received message with its parts decoded.
type parsed struct {
	header              netmail.Header
	subject, text, html string
}

func parse(t *testing.T, raw string) parsed {
	t.Helper()
	m, err := netmail.ReadMessage(strings.NewReader(raw))
	require.NoError(t, err)
	p := parsed{header: m.Header}
	p.subject, err = new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	require.NoError(t, err)
	kind, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	require.NoError(t, err)
	put := func(kind string, body io.Reader) {
		b, err := io.ReadAll(body)
		require.NoError(t, err)
		if strings.HasPrefix(kind, "text/html") {
			p.html = string(b)
		} else {
			p.text = string(b)
		}
	}
	if kind != "multipart/alternative" {
		require.Equal(t, "quoted-printable", m.Header.Get("Content-Transfer-Encoding"))
		put(kind, quotedprintable.NewReader(m.Body))
		return p
	}
	r := multipart.NewReader(m.Body, params["boundary"])
	var order []string
	for {
		part, err := r.NextPart() // decodes quoted-printable itself
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		order = append(order, part.Header.Get("Content-Type"))
		put(part.Header.Get("Content-Type"), part)
	}
	require.Equal(t, []string{"text/plain; charset=utf-8", "text/html; charset=utf-8"}, order)
	return p
}

// fronts serves templates, as the front ends will.
type fronts struct {
	mu     sync.Mutex
	status int
	body   string // replaces the template when set
	serve  map[string]map[string]string
	raw    map[string]string // whole answers, by "<mail>" or "<mail> <language>"
	etags  bool              // whether a whole answer has a tag
	asked  []string
	url    string
}

func newFronts(t *testing.T) *fronts {
	t.Helper()
	f := &fronts{serve: map[string]map[string]string{}, raw: map[string]string{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	f.url = s.URL
	return f
}

func (f *fronts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lang := r.URL.Query().Get("lang")
	f.asked = append(f.asked, r.URL.Path+" "+lang+" "+r.Header.Get("If-None-Match"))
	if f.status == http.StatusFound {
		if r.URL.Path != "/elsewhere" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
	} else if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	if f.body != "" {
		_, _ = io.WriteString(w, f.body)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/_mail/")
	_, whole := f.raw[name+" "+lang]
	if _, any := f.raw[name]; (!whole && !any) || f.etags {
		w.Header().Set("ETag", `"`+lang+`"`)
		if r.Header.Get("If-None-Match") == `"`+lang+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	for _, key := range []string{name + " " + lang, name} {
		if answer, ok := f.raw[key]; ok {
			_, _ = io.WriteString(w, answer)
			return
		}
	}
	t, ok := f.serve[name]
	if !ok {
		t = map[string]string{"subject": "S " + lang + " {{code}}", "text": "T {{code}}{{link}}{{what}}{{role}}{{alert_key}}",
			"html": "<p>H {{code}}{{link}}{{what}}{{role}}{{alert_key}}</p>"}
	}
	_ = json.NewEncoder(w).Encode(t)
}

func (f *fronts) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

// config is the settings as the service reads them.
type config map[string]any

func (c config) Bool(n string) bool   { v, _ := c[n].(bool); return v }
func (c config) Int(n string) int64   { v, _ := c[n].(int); return int64(v) }
func (c config) Text(n string) string { v, _ := c[n].(string); return v }
func (c config) Secret(_ context.Context, n string) ([]byte, error) {
	if v, ok := c[n].(string); ok {
		return []byte(v), nil
	}
	return nil, settings.ErrNotSet
}

// opener opens "sealed:<aad>:<address>" only for the same place.
type opener struct{ down bool }

func (o *opener) Open(_ context.Context, key, sealed, aad string) ([]byte, error) {
	rest, ok := strings.CutPrefix(sealed, "sealed:"+aad+":")
	if o.down || !ok || key != "odin-mail-address" {
		return nil, errors.New("opener: cannot open")
	}
	return []byte(rest), nil
}

type rig struct {
	t      *testing.T
	clock  *testkit.FakeClock
	cache  *testkit.FakeCache
	queue  *testkit.FakeQueue
	smtp   *smtp
	fronts *fronts
	conf   config
	sealer *opener
	svc    *mail.Service
}

func newRig(t *testing.T) *rig {
	t.Helper()
	clk := testkit.Clock(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	r := &rig{t: t, clock: clk, cache: testkit.Cache(clk), queue: testkit.Queue(ids.New("tnt"), clk), smtp: newSMTP(t),
		fronts: newFronts(t), sealer: &opener{}}
	r.conf = config{"odin.resource.mail.host": "127.0.0.1", "odin.resource.mail.port": r.smtp.port,
		"odin.resource.mail.encryption": "none", "odin.resource.mail.from_address": "odin@example.test",
		"odin.resource.mail.from_name": "Odin", "odin.mail.per_address_per_hour": 20,
		"odin.portal.default_language": "en", "odin.brand.name": "Acme", "odin.brand.color": "#123456"}
	r.svc = &mail.Service{Cache: r.cache, Queue: r.queue, Sealer: r.sealer, Settings: r.conf, Clock: clk,
		BaseURL: "https://id.example.test:8443", HTTP: &http.Client{},
		Front: map[string]string{"draupnir": r.fronts.url, "yggdrasil": r.fronts.url},
		Dial:  func(bool, bool) mail.Dial { return (&net.Dialer{}).DialContext }}
	return r
}

// ask is a request for a mail to an address that is not a user's.
type ask struct {
	id, template, user, address, lang string
	data                              map[string]string
	expires                           time.Duration
}

func (r *rig) message(a ask) queue.Message {
	if a.id == "" {
		a.id = ids.New("mlr")
	}
	if a.template == "" {
		a.template, a.data = "draupnir/signin_code", map[string]string{"code": "918273", "client_name": "App"}
	}
	if a.expires == 0 {
		a.expires = time.Hour
	}
	to := map[string]string{"user": a.user}
	if a.user == "" {
		if a.address == "" {
			a.address = "ann@example.test"
		}
		to = map[string]string{"address_sealed": "sealed:odin/mail/address:" + a.address}
	}
	body, err := json.Marshal(map[string]any{"id": a.id, "template": a.template, "to": to, "lang": a.lang, "data": a.data,
		"expires_at": r.clock.Now().Add(a.expires).Format(time.RFC3339)})
	require.NoError(r.t, err)
	return queue.Message{V: 1, ID: ids.New("evt"), Data: body}
}

func (r *rig) handle(m queue.Message) time.Duration { return r.svc.Handle(ctx, m) }

// user publishes a user's mail record, as Heimdall does.
func (r *rig) user(address, locale string) string {
	id := ids.New("usr")
	b, err := json.Marshal(map[string]string{"address_sealed": "sealed:heimdall/mail/" + id + "/address:" + address,
		"locale": locale})
	require.NoError(r.t, err)
	require.NoError(r.t, r.cache.Set(ctx, cache.Key("heimdall", "mail", id), string(b), 0))
	return id
}

// one is the only message the server has.
func (r *rig) one() parsed {
	r.t.Helper()
	got := r.smtp.received()
	require.Len(r.t, got, 1)
	return parse(r.t, got[0])
}

func (r *rig) events(subject string) (out []map[string]string) {
	for _, s := range r.queue.Sent(subject) {
		var d map[string]string
		require.NoError(r.t, json.Unmarshal(s.Data, &d))
		out = append(out, d)
	}
	return out
}

func (r *rig) alerts() int { return len(r.queue.Sent("odin.odin.alert.raised")) }

func (r *rig) dropped(reason string) float64 {
	_, _, _, dropped, _ := r.svc.Counts()
	return dropped[reason]
}
