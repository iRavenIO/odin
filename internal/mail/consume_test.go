package mail_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func TestMail_HeadersAndParts(t *testing.T) {
	r := newRig(t)
	id := ids.New("mlr")
	require.Zero(t, r.handle(r.message(ask{id: id})))
	m := r.one()
	require.Equal(t, `"Odin" <odin@example.test>`, m.header.Get("From"))
	require.Equal(t, "<ann@example.test>", m.header.Get("To"))
	require.Equal(t, "<"+id+"@id.example.test>", m.header.Get("Message-ID"))
	require.Equal(t, "auto-generated", m.header.Get("Auto-Submitted"))
	require.Equal(t, "Tue, 22 Dec 2026 10:00:00 +0000", m.header.Get("Date"))
	require.Equal(t, "T 918273", m.text)
	require.Equal(t, "<p>H 918273</p>", m.html)
	require.Equal(t, []map[string]string{{"request": id, "template": "draupnir/signin_code"}}, r.events("odin.odin.mail.sent"))
}

func TestTemplate_MissingVariable_FallsBack_RaisesAlert(t *testing.T) {
	r := newRig(t)
	r.fronts.serve["signin_code"] = map[string]string{"subject": "S", "text": "no variable", "html": "none"}
	require.Zero(t, r.handle(r.message(ask{})))
	m := r.one()
	require.Equal(t, "Your sign-in code", m.subject)
	require.Contains(t, m.text, "918273")
	require.Empty(t, m.html)
	require.Equal(t, 1, r.alerts())
	raised := r.queue.Sent("odin.odin.alert.raised")[0]
	require.JSONEq(t, `{"key":"odin.mail.template_broken","severity":"warning","data":{"template":"draupnir/signin_code"}}`,
		string(raised.Data))

	// In one of the two parts is enough.
	r = newRig(t)
	r.fronts.serve["signin_code"] = map[string]string{"subject": "S", "text": "no variable", "html": "{{code}}"}
	require.Zero(t, r.handle(r.message(ask{})))
	require.Equal(t, "918273", r.one().html)
	require.Zero(t, r.alerts())
}

func TestTemplate_Unreachable_FallsBack(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		select {
		case <-block:
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(block) })

	for name, change := range map[string]func(*rig){
		"nothing listens": func(r *rig) { r.svc.Front["draupnir"] = gone.URL },
		"no address":      func(r *rig) { r.svc.Front["draupnir"] = "" },
		"slow":            func(r *rig) { r.svc.Front["draupnir"] = slow.URL },
		"not found":       func(r *rig) { r.fronts.status = http.StatusNotFound },
		"redirect":        func(r *rig) { r.fronts.status = http.StatusFound },
		"not JSON":        func(r *rig) { r.fronts.body = "<html>{{code}}" },
		"no subject":      func(r *rig) { r.fronts.body = `{"text":"{{code}}"}` },
		"too large": func(r *rig) {
			r.fronts.body = `{"subject":"s","text":"{{code}}` + strings.Repeat("x", 300<<10) + `"}`
		},
		"grows too large": func(r *rig) {
			r.fronts.body = `{"subject":"s","text":"` + strings.Repeat("{{code}}", 25000) + `"}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			change(r)
			data := map[string]string{"code": "918273", "client_name": "App"}
			if name == "grows too large" {
				data["code"] = strings.Repeat("9", 2000)
			}
			require.Zero(t, r.handle(r.message(ask{template: "draupnir/signin_code", data: data})))
			m := r.one()
			require.Equal(t, "Your sign-in code", m.subject)
			require.Contains(t, m.text, data["code"][:6])
			require.Equal(t, 1, r.alerts())
			if name == "redirect" {
				require.Len(t, r.fronts.requests(), 1, "the redirect was followed")
			}
		})
	}
}

func TestTemplate_NetguardIsUsed(t *testing.T) {
	r := newRig(t)
	r.svc.HTTP = nil // what the program uses refuses this machine
	require.Zero(t, r.handle(r.message(ask{})))
	require.Empty(t, r.fronts.requests())
	require.Equal(t, "Your sign-in code", r.one().subject)
}

func TestMailServer_NetguardIsUsed(t *testing.T) {
	for _, encryption := range []string{"none", "starttls"} {
		r := newRig(t)
		r.svc.Dial = nil
		r.conf["odin.resource.mail.encryption"] = encryption
		r.conf["odin.net.allow_private"] = true
		require.Equal(t, time.Minute, r.handle(r.message(ask{})))
		require.Empty(t, r.smtp.heard())
	}
}

func TestTemplate_AskedAgainWithItsTag(t *testing.T) {
	r := newRig(t)
	for range 2 {
		require.Zero(t, r.handle(r.message(ask{})))
	}
	require.Equal(t, []string{"/_mail/signin_code en ", `/_mail/signin_code en "en"`}, r.fronts.requests())
	got := r.smtp.received()
	require.Len(t, got, 2)
	require.Equal(t, "T 918273", parse(t, got[1]).text, "the kept template")
	require.Zero(t, r.alerts())
}

func TestRequestTwice_SentOnce(t *testing.T) {
	r := newRig(t)
	m := r.message(ask{})
	require.Zero(t, r.handle(m))
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
	require.Len(t, r.events("odin.odin.mail.sent"), 1)
}

// stops is a cache that fails for good when a write of the wanted value begins, as a process that stops does.
type stops struct {
	*testkit.FakeCache
	at      func(value string) bool
	stopped bool
}

var errStopped = errors.New("stopped")

func (s *stops) Set(ctx context.Context, key, value string, life time.Duration) error {
	if s.stopped = s.stopped || s.at(value); s.stopped {
		return errStopped
	}
	return s.FakeCache.Set(ctx, key, value, life)
}

func (s *stops) Del(ctx context.Context, key string) error {
	if s.stopped {
		return errStopped
	}
	return s.FakeCache.Del(ctx, key)
}

func TestRequestTwice_StoppedAfterSending(t *testing.T) {
	r := newRig(t)
	r.svc.Cache = &stops{FakeCache: r.cache, at: func(v string) bool { return v == "out:sent" }}
	m := r.message(ask{})
	require.Positive(t, r.handle(m), "not acknowledged")
	require.Len(t, r.smtp.received(), 1)

	r.svc.Cache = r.cache
	r.clock.Add(time.Hour - time.Minute)
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
}

func TestRequestTwice_EventNotPublished(t *testing.T) {
	r := newRig(t)
	r.queue.SetDown(true)
	m := r.message(ask{})
	require.Positive(t, r.handle(m))
	r.queue.SetDown(false)
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
	require.Len(t, r.events("odin.odin.mail.sent"), 1)
}

// A copy that stopped before the server had the message loses nothing: the claim ends by itself.
func TestRequestTwice_StoppedBeforeSending(t *testing.T) {
	r := newRig(t)
	r.svc.Cache = &stops{FakeCache: r.cache, at: func(v string) bool { return v == "committed" }}
	m := r.message(ask{})
	require.Positive(t, r.handle(m))
	require.Empty(t, r.smtp.received(), "the server was not told that the message ends")

	r.svc.Cache = r.cache
	require.Positive(t, r.handle(m), "the claim of the stopped copy holds")
	require.Empty(t, r.smtp.received())
	r.clock.Add(2 * time.Minute)
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
}

func TestExpired_Dropped(t *testing.T) {
	r := newRig(t)
	m := r.message(ask{expires: time.Minute})
	r.clock.Add(time.Minute)
	require.Zero(t, r.handle(m))
	require.Empty(t, r.smtp.received())
	require.Equal(t, float64(1), r.dropped("expired"))
	require.Empty(t, r.queue.Sent(""))
}

func TestRate_PerAddress(t *testing.T) {
	r := newRig(t)
	r.conf["odin.mail.per_address_per_hour"] = 2
	for range 3 {
		require.Zero(t, r.handle(r.message(ask{address: "ann@example.test", expires: 2 * time.Hour})))
	}
	require.Zero(t, r.handle(r.message(ask{address: "ANN@example.test"})))
	require.Len(t, r.smtp.received(), 2)
	require.Equal(t, float64(2), r.dropped("rate"))
	failed := r.events("odin.odin.mail.failed")
	require.Len(t, failed, 2)
	require.Equal(t, "rate", failed[0]["reason"])
	require.Zero(t, r.handle(r.message(ask{address: "bob@example.test"})), "another address")
	require.Len(t, r.smtp.received(), 3)
	r.clock.Add(time.Hour + time.Second)
	require.Zero(t, r.handle(r.message(ask{address: "ann@example.test"})))
	require.Len(t, r.smtp.received(), 4)
}

func TestRate_RetriesCountOnce(t *testing.T) {
	r := newRig(t)
	r.conf["odin.mail.per_address_per_hour"] = 1
	r.smtp.set(&r.smtp.rcpt, "451 later")
	m := r.message(ask{})
	require.Equal(t, time.Minute, r.handle(m))
	r.smtp.set(&r.smtp.rcpt, "")
	r.clock.Add(time.Minute)
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
}

func TestTemporaryFailure_Retried(t *testing.T) {
	for name, fail := range map[string]func(*rig){
		"recipient":            func(r *rig) { r.smtp.set(&r.smtp.rcpt, "451 later") },
		"after the message":    func(r *rig) { r.smtp.set(&r.smtp.end, "452 full") },
		"greeting":             func(r *rig) { r.smtp.set(&r.smtp.greeting, "421 busy") },
		"nothing listens":      func(r *rig) { r.conf["odin.resource.mail.port"] = 1 },
		"hangs":                func(r *rig) { r.smtp.hangs(); r.svc.Limit = 200 * time.Millisecond },
		"no STARTTLS to offer": func(r *rig) { r.conf["odin.resource.mail.encryption"] = "starttls" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			fail(r)
			m := r.message(ask{})
			require.Equal(t, time.Minute, r.handle(m))
			require.Empty(t, r.queue.Sent("odin.odin.mail.failed"))
			require.NotContains(t, r.smtp.heard(), "MAIL FROM:<odin@example.test>\nRCPT TO:<ann@example.test>\nDATA\nQUIT")
			if name == "no STARTTLS to offer" {
				require.NotContains(t, r.smtp.heard(), "MAIL", "nothing goes over an open line")
			}
			// Too early: left alone.
			require.Equal(t, time.Minute, r.handle(m))
			for _, next := range []time.Duration{5 * time.Minute, 15 * time.Minute} {
				r.clock.Add(16 * time.Minute) // past the wait, within the hour of the request
				require.Equal(t, next, r.handle(m))
			}
			r.clock.Add(15 * time.Minute)
			require.Zero(t, r.handle(m), "three more tries and no more")
			require.Equal(t, "unreachable", r.events("odin.odin.mail.failed")[0]["reason"])
			require.Empty(t, r.smtp.received())
		})
	}
}

func TestTemporaryFailure_SentWhenTheServerIsBack(t *testing.T) {
	r := newRig(t)
	r.smtp.set(&r.smtp.end, "451 later")
	m := r.message(ask{})
	require.Equal(t, time.Minute, r.handle(m))
	r.smtp.set(&r.smtp.end, "")
	r.clock.Add(time.Minute)
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
}

func TestTemporaryFailure_NotPastExpiry(t *testing.T) {
	r := newRig(t)
	r.smtp.set(&r.smtp.rcpt, "451 later")
	require.Zero(t, r.handle(r.message(ask{expires: 30 * time.Second})))
	require.Equal(t, "unreachable", r.events("odin.odin.mail.failed")[0]["reason"])
}

func TestPermanentFailure_NotRetried(t *testing.T) {
	for name, fail := range map[string]func(*rig){
		"recipient":         func(r *rig) { r.smtp.set(&r.smtp.rcpt, "550 ann@example.test is unknown") },
		"after the message": func(r *rig) { r.smtp.set(&r.smtp.end, "554 spam") },
		"greeting":          func(r *rig) { r.smtp.set(&r.smtp.greeting, "554 go away") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			fail(r)
			m := r.message(ask{})
			require.Zero(t, r.handle(m))
			require.Zero(t, r.handle(m))
			failed := r.events("odin.odin.mail.failed")
			require.Len(t, failed, 1)
			require.Equal(t, "refused", failed[0]["reason"])
		})
	}
}

func TestStoreDown_LeftForLater(t *testing.T) {
	r := newRig(t)
	m := r.message(ask{})
	r.cache.SetDown(true)
	require.Positive(t, r.handle(m))
	r.cache.SetDown(false)
	r.sealer.down = true
	require.Positive(t, r.handle(m))
	r.sealer.down = false
	require.Zero(t, r.handle(m))
	require.Len(t, r.smtp.received(), 1)
}

func TestNotSetUp_Dropped(t *testing.T) {
	r := newRig(t)
	delete(r.conf, "odin.resource.mail.host")
	require.Zero(t, r.handle(r.message(ask{})))
	require.Equal(t, float64(1), r.dropped("not_set_up"))
	require.Empty(t, r.queue.Sent(""))
}

func TestUser_NoRecord(t *testing.T) {
	r := newRig(t)
	require.Zero(t, r.handle(r.message(ask{user: ids.New("usr")})))
	require.Equal(t, "no_address", r.events("odin.odin.mail.failed")[0]["reason"])
	require.Empty(t, r.smtp.received())
}

func TestLanguage_Order(t *testing.T) {
	for name, c := range map[string]struct{ record, request, def, want string }{
		"record":            {"nl", "de", "en", "nl"},
		"request":           {"", "de", "en", "de"},
		"default":           {"", "", "nl", "nl"},
		"hostile is passed": {"../x?a=b", "de&x=1", "de", "de"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.conf["odin.portal.default_language"] = c.def
			require.Zero(t, r.handle(r.message(ask{user: r.user("ann@example.test", c.record), lang: c.request})))
			require.Equal(t, []string{"/_mail/signin_code " + c.want + " "}, r.fronts.requests())
			require.Equal(t, "S "+c.want+" 918273", r.one().subject)
		})
	}
	// The built-in text follows the language too.
	r := newRig(t)
	r.fronts.status = http.StatusNotFound
	require.Zero(t, r.handle(r.message(ask{lang: "de-AT"})))
	require.Equal(t, "Ihr Anmeldecode", r.one().subject)
}

func TestEscaping_HtmlAndSubject(t *testing.T) {
	r := newRig(t)
	r.fronts.serve["signin_code"] = map[string]string{"subject": "{{client_name}}\r\nBcc: {{code}}",
		"text": "{{client_name}}|{{code}}|{{unknown}}|{{brand_name}}", "html": `<a title="{{client_name}}">{{code}}</a>`}
	hostile := "<b>\"x'&\r\nBcc: eve@example.test\r\n\r\n.\r\n{{code}}\u2028end"
	require.Zero(t, r.handle(r.message(ask{template: "draupnir/signin_code",
		data: map[string]string{"code": "1", "client_name": hostile, "brand_name": "Not Acme"}})))
	m := r.one()
	require.Empty(t, m.header.Get("Bcc"))
	require.Equal(t, `<b>"x'&Bcc: eve@example.test.{{code}}endBcc: 1`, m.subject)
	require.Equal(t, strings.ReplaceAll(hostile, "\r\n", "\n")+"|1||Acme",
		strings.ReplaceAll(m.text, "\r\n", "\n"), "as it is, once")
	require.Contains(t, m.html, `title="&lt;b&gt;&#34;x&#39;&amp;`)
	require.NotContains(t, m.html, "<b>")
	require.NotContains(t, r.smtp.heard(), "\nBcc:")
}

func TestBrand_LogoForDark(t *testing.T) {
	const light, dark = "https://a.example/light.png", "https://a.example/dark.png"
	for name, c := range map[string]struct{ dark, want string }{
		"its own":               {dark, light + "|" + dark},
		"without it, the first": {"", light + "|" + light},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.conf["odin.brand.logo_url"], r.conf["odin.brand.logo_dark_url"] = light, c.dark
			r.fronts.serve["signin_code"] = map[string]string{"subject": "{{code}}",
				"text": "{{code}} {{brand_logo_url}}|{{brand_logo_dark_url}}", "html": "{{code}}"}
			require.Zero(t, r.handle(r.message(ask{template: "draupnir/signin_code", data: map[string]string{"code": "1",
				"client_name": "x", "brand_logo_dark_url": "https://evil.example/"}})))
			require.Equal(t, "1 "+c.want, strings.TrimSpace(r.one().text))
		})
	}
}

// The two colours are Odin's to say: what a sender put there is taken out, also where Odin has none to give.
func TestMail_BrandAccentAndTime(t *testing.T) {
	for name, c := range map[string]struct{ colour, want string }{
		"a colour":  {"#7a7a7a", "#747474|#ffffff"},
		"none":      {"", "|"},
		"not a hex": {"blue", "|"},
		"default":   {"#FF8A5C", "|"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.conf["odin.brand.color"] = c.colour
			r.fronts.serve["signin_code"] = map[string]string{"subject": "{{code}}",
				"text": "{{code}} {{brand_accent}}|{{brand_on_accent}} {{started_at}}", "html": "{{code}}"}
			require.Zero(t, r.handle(r.message(ask{template: "draupnir/signin_code", data: map[string]string{"code": "1",
				"client_name": "x", "started_at": "2026-12-24 14:05 UTC", "brand_accent": "#000000",
				"brand_on_accent": "#000000"}})))
			require.Equal(t, "1 "+c.want+" 24 December 2026, 14:05 UTC", strings.TrimSpace(r.one().text))
		})
	}
}

func TestHostileRequests_Dropped(t *testing.T) {
	r := newRig(t)
	code := map[string]string{"code": "1"}
	for name, a := range map[string]ask{
		"id":               {id: "mlr_x\r\nBcc: a", template: "draupnir/signin_code", data: code},
		"template":         {template: "draupnir/../../admin", data: code},
		"user":             {user: "usr_x:*", template: "draupnir/signin_code", data: code},
		"required missing": {template: "draupnir/signin_code", data: map[string]string{}},
		"link":             {template: "draupnir/verify_email", data: map[string]string{"link": "javascript:alert(1)"}},
		"link with lines":  {template: "draupnir/verify_email", data: map[string]string{"link": "https://a.test/\r\nx"}},
		"long value":       {template: "draupnir/signin_code", data: map[string]string{"code": strings.Repeat("1", 3000)}},
	} {
		require.Zero(t, r.handle(r.message(a)), name)
	}
	for name, raw := range map[string]string{
		"not an object": `[1]`, "value not text": `{"data":{"code":1}}`, "empty": `{}`,
	} {
		require.Zero(t, r.svc.Handle(ctx, queue.Message{Data: json.RawMessage(raw)}), name)
	}
	require.Equal(t, float64(10), r.dropped("invalid"))
	require.Empty(t, r.smtp.heard())
	require.Empty(t, r.fronts.requests())
}

func TestHostileAddress_Refused(t *testing.T) {
	r := newRig(t)
	require.Zero(t, r.handle(r.message(ask{address: "a@example.test>\r\nRCPT TO:<eve@example.test"})))
	require.Empty(t, r.smtp.heard())
	require.Equal(t, "refused", r.events("odin.odin.mail.failed")[0]["reason"])
}

func TestNoAddressInLogsEventsMetrics(t *testing.T) {
	var logs bytes.Buffer
	logx.Setup(&logs, "mail", true)
	t.Cleanup(func() { logx.Setup(os.Stdout, "", false) })
	r := newRig(t)
	r.conf["odin.mail.per_address_per_hour"] = 2
	const address, code, link, name = "secret.person@example.test", "tell-nobody-4711",
		"https://id.example.test/v?t=very-secret-token", "Very Private Name"
	data := map[string]string{"code": code, "client_name": name}
	mails := func(a ask) queue.Message {
		a.template, a.data, a.address = "draupnir/signin_code", data, address
		return r.message(a)
	}
	require.Zero(t, r.handle(mails(ask{})))
	r.smtp.set(&r.smtp.rcpt, "451 "+address+" "+code)
	require.Positive(t, r.handle(mails(ask{})))
	require.Zero(t, r.handle(mails(ask{}))) // over the rate
	r.clock.Add(2 * time.Hour)
	r.smtp.set(&r.smtp.rcpt, "550 "+address+" "+code)
	require.Zero(t, r.handle(mails(ask{})))
	r.smtp.set(&r.smtp.rcpt, "")
	r.fronts.body = address + code
	require.Zero(t, r.handle(r.message(ask{template: "draupnir/verify_email", address: address,
		data: map[string]string{"link": link}})))
	r.sealer.down = true
	require.Positive(t, r.handle(mails(ask{})))
	require.Zero(t, r.handle(r.message(ask{template: "draupnir/verify_email", address: address,
		data: map[string]string{"link": "bad " + link}})))

	var out bytes.Buffer
	out.Write(logs.Bytes())
	published, err := json.Marshal(r.queue.Sent(""))
	require.NoError(t, err)
	out.Write(published)
	metrics := &httpx.Metrics{}
	metrics.Split("odin_mail_dropped_total", "reason", func() map[string]float64 { _, _, _, d, _ := r.svc.Counts(); return d })
	metrics.Split("odin_mail_failed_total", "reason", func() map[string]float64 { _, _, _, _, f := r.svc.Counts(); return f })
	w := httptest.NewRecorder()
	metrics.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	out.Write(w.Body.Bytes())
	require.Contains(t, w.Body.String(), `odin_mail_failed_total{reason="refused"} 1`)
	require.Contains(t, logs.String(), "mail.")
	require.NotEmpty(t, r.queue.Sent("odin.odin.mail.failed"))
	testkit.AssertNoSecrets(t, out.Bytes(), address, "secret.person", code, "very-secret-token", name)
	// Nor in the cache: not in a key, not in a value.
	_, found, err := r.cache.Get(ctx, cache.Key("odin", "mail_rate", address))
	require.NoError(t, err)
	require.False(t, found)
}

func TestSend_TestMail(t *testing.T) {
	r := newRig(t)
	require.Zero(t, r.handle(r.message(ask{template: mail.Test, data: map[string]string{}})))
	require.Equal(t, "S en", strings.TrimSpace(r.one().subject))
}

// Without a portal the built-in text is the mail and no fault. A front end of the product's own is still asked.
func TestTemplate_FrontEndIsOff(t *testing.T) {
	off := func(front string) bool { return front == "draupnir" }
	r := newRig(t)
	r.svc.Off, r.svc.Front["draupnir"] = off, ""
	require.Zero(t, r.handle(r.message(ask{})))
	require.Equal(t, "Your sign-in code", r.one().subject)
	require.Zero(t, r.alerts())

	r = newRig(t)
	r.svc.Off = off
	require.Zero(t, r.handle(r.message(ask{})))
	require.Equal(t, "T 918273", r.one().text)
}
