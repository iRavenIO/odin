//go:build integration

package mail_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/testkit"
)

// live is the service on the development stack: the real queue, cache, key service and mail box, with a stream and
// a consumer of the test's own, so that it takes nobody's requests. Events stay in memory.
type live struct {
	*rig
	env    *testkit.Env
	cache  cache.Client
	seal   *sealer.Sealer
	js     jetstream.JetStream
	source mail.Source
	reads  *queue.Conn
}

// newLive runs the service; change is made before it starts, and may give the queue it reads through.
func newLive(t *testing.T, change ...func(*live)) *live {
	t.Helper()
	e := testkit.Stack(t)
	seal, err := sealer.OpenWithTokenFile(e.Var("ODIN_KEYSERVICE_URL"), e.KeyServiceTokenFile(), e.Name())
	require.NoError(t, err)
	l := &live{rig: newRig(t), env: e, cache: e.Cache(), seal: seal}
	host, port, err := net.SplitHostPort(e.Var("DEV_MAIL_SMTP"))
	require.NoError(t, err)
	n, err := strconv.Atoi(port)
	require.NoError(t, err)
	l.conf["odin.resource.mail.host"], l.conf["odin.resource.mail.port"] = host, n

	nc, err := nats.Connect(e.Var("ODIN_QUEUE_URL"))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	l.js, err = jetstream.New(nc)
	require.NoError(t, err)
	own := strings.ToLower(ids.New("tst"))
	l.source = mail.Source{Stream: "T_" + own, Consumer: "odin-mail-" + own, Subject: "odintest." + own + ".send"}
	_, err = l.js.CreateStream(ctx, jetstream.StreamConfig{Name: l.source.Stream, Subjects: []string{l.source.Subject},
		Retention: jetstream.WorkQueuePolicy, Storage: jetstream.MemoryStorage, MaxAge: time.Hour, MaxBytes: 1 << 20})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, l.js.DeleteStream(ctx, l.source.Stream)) })

	l.svc.Cache, l.svc.Sealer, l.svc.Clock = l.cache, seal, clock.System{}
	l.svc.Queue = l.queue
	l.reads = e.Queue()
	for _, f := range change {
		f(l)
	}
	q := l.reads
	running, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = l.svc.Run(running, q, l.source, nil)
	}()
	t.Cleanup(func() { stop(); <-done })
	return l
}

// address is made for one test, and what the service keeps of it is removed after.
func (l *live) address() string {
	address := strings.ToLower(ids.New("tst")) + "@example.test"
	sum := sha256.Sum256([]byte(address))
	l.t.Cleanup(func() { _ = l.cache.Del(ctx, cache.Key("odin", "mail_rate", hex.EncodeToString(sum[:]))) })
	return address
}

// publish asks for a mail as a product does, to an address or to a user.
func (l *live) publish(id, template, user, address string, data map[string]string) {
	l.t.Helper()
	to := map[string]string{"user": user}
	if user == "" {
		sealed, err := l.seal.Seal(ctx, "odin-mail-address", []byte(address), "odin/mail/address")
		require.NoError(l.t, err)
		to = map[string]string{"address_sealed": sealed}
	}
	m, err := queue.Envelope(l.env.Tenant, "odin.cmd.mail.send", queue.Actor{}, map[string]any{"id": id,
		"template": template, "to": to, "data": data,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, time.Now())
	require.NoError(l.t, err)
	b, err := json.Marshal(m)
	require.NoError(l.t, err)
	_, err = l.js.Publish(ctx, l.source.Subject, b)
	require.NoError(l.t, err)
	l.t.Cleanup(func() {
		for _, what := range []string{"mail_seen", "mail_counted", "mail_try"} {
			_ = l.cache.Del(ctx, cache.Key("odin", what, id))
		}
	})
}

// drained waits until the service has finished with everything that was published.
func (l *live) drained() {
	l.t.Helper()
	require.Eventually(l.t, func() bool {
		c, err := l.js.Consumer(ctx, l.source.Stream, l.source.Consumer)
		if err != nil {
			return false
		}
		info, err := c.Info(ctx)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream > 0
	}, time.Minute, 100*time.Millisecond)
}

func (l *live) api(method, path, body string) []byte {
	l.t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, l.env.Var("DEV_MAIL_API")+path, strings.NewReader(body))
	require.NoError(l.t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(l.t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(l.t, http.StatusOK, res.StatusCode)
	b, err := io.ReadAll(res.Body)
	require.NoError(l.t, err)
	return b
}

type boxed struct{ Subject, Text, HTML string }

// box is what the mail box holds for an address; it is removed after it is read.
func (l *live) box(address string) (out []boxed) {
	l.t.Helper()
	var found struct {
		Messages []struct{ ID string } `json:"messages"`
	}
	require.NoError(l.t, json.Unmarshal(l.api("GET", "/api/v1/search?query="+url.QueryEscape("to:"+address), ""), &found))
	for _, m := range found.Messages {
		var b boxed
		require.NoError(l.t, json.Unmarshal(l.api("GET", "/api/v1/message/"+m.ID, ""), &b))
		out = append(out, b)
		l.api("DELETE", "/api/v1/messages", `{"IDs":["`+m.ID+`"]}`)
	}
	return out
}

// arrives sends one mail of a template and expects its values in the mail box, in the template's words.
func arrives(t *testing.T, template string, data map[string]string) {
	t.Helper()
	l := newLive(t)
	address := l.address()
	l.publish(ids.New("mlr"), template, "", address, data)
	l.drained()
	got := l.box(address)
	require.Len(t, got, 1)
	require.True(t, strings.HasPrefix(got[0].Subject, "S en"), got[0].Subject)
	for _, v := range data {
		require.Contains(t, got[0].Text, v)
		require.Contains(t, got[0].HTML, v)
	}
	require.Zero(t, l.alerts(), "the built-in text was not used")
	require.Len(t, l.events("odin.odin.mail.sent"), 1)
}

const link = "https://id.example.test/a/4f2c"

func TestMail_draupnir_signin_code(t *testing.T) {
	arrives(t, "draupnir/signin_code", map[string]string{"code": "918273"})
}

func TestMail_draupnir_verify_email(t *testing.T) {
	arrives(t, "draupnir/verify_email", map[string]string{"link": link})
}

func TestMail_draupnir_reset_password(t *testing.T) {
	arrives(t, "draupnir/reset_password", map[string]string{"link": link})
}

func TestMail_draupnir_account_changed(t *testing.T) {
	arrives(t, "draupnir/account_changed", map[string]string{"what": "password"})
}

func TestMail_draupnir_invite_user(t *testing.T) {
	arrives(t, "draupnir/invite_user", map[string]string{"link": link})
}

func TestMail_draupnir_access_request(t *testing.T) {
	arrives(t, "draupnir/access_request", map[string]string{"link": link})
}

func TestMail_yggdrasil_invite_member(t *testing.T) {
	arrives(t, "yggdrasil/invite_member", map[string]string{"link": link, "role": "developer"})
}

func TestMail_yggdrasil_alert(t *testing.T) {
	arrives(t, "yggdrasil/alert", map[string]string{"alert_key": "huginn.ceiling.tenant", "link": link})
}

func TestMail_yggdrasil_test(t *testing.T) { arrives(t, mail.Test, map[string]string{}) }

func TestMail_ToAUser_BuiltInText(t *testing.T) {
	l := newLive(t)
	l.fronts.mu.Lock()
	l.fronts.status = http.StatusNotFound
	l.fronts.mu.Unlock()
	user, address := ids.New("usr"), l.address()
	sealed, err := l.seal.Seal(ctx, "odin-mail-address", []byte(address), "heimdall/mail/"+user+"/address")
	require.NoError(t, err)
	record, err := json.Marshal(map[string]string{"address_sealed": sealed, "locale": "nl"})
	require.NoError(t, err)
	require.NoError(t, l.cache.Set(ctx, cache.Key("heimdall", "mail", user), string(record), time.Hour))
	t.Cleanup(func() { _ = l.cache.Del(ctx, cache.Key("heimdall", "mail", user)) })
	l.publish(ids.New("mlr"), "draupnir/signin_code", user, "", map[string]string{"code": "918273", "client_name": "App"})
	l.drained()
	got := l.box(address)
	require.Len(t, got, 1)
	require.Equal(t, "Uw inlogcode", got[0].Subject)
	require.Contains(t, got[0].Text, "918273")
}

func TestRequestTwice_SentOnce_OverTheQueue(t *testing.T) {
	l := newLive(t)
	id, address := ids.New("mlr"), l.address()
	for range 2 {
		l.publish(id, "draupnir/signin_code", "", address, map[string]string{"code": "918273"})
	}
	l.drained()
	require.Len(t, l.box(address), 1)
}
