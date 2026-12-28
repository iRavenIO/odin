package resources_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/instance"
	"github.com/iRavenIO/odin/pkg/rq"
	"github.com/iRavenIO/odin/pkg/sealer"
)

var (
	ctx     = context.Background()
	tenant  = ids.New("tnt")
	quick   = 2 * time.Second
	faked   = &resources.Tester{Dial: open, Limit: quick}
	program = &resources.Tester{Limit: quick} // connects as the program does
)

func store(endpoint string) resources.ObjectStore {
	return resources.ObjectStore{Endpoint: endpoint, Region: "us-east-1", Bucket: "bucket", AccessKey: "key",
		SecretKey: []byte("secret"), PathStyle: true}
}

func object(t *testing.T, tester *resources.Tester, endpoint string) string {
	t.Helper()
	_, cause := tester.ObjectStore(ctx, tenant, store(endpoint), true)
	return cause
}

func TestResource_object_store_FakeOK(t *testing.T) {
	for conditions, want := range map[string]bool{"kept": true, "ignored": false, "unknown": false} {
		s, url := newS3(t)
		s.conditions = conditions
		conditional, cause := faked.ObjectStore(ctx, tenant, store(url), true)
		require.Empty(t, cause, conditions)
		require.Equal(t, want, conditional, conditions)
		require.Empty(t, s.objects, "the object is still there")
	}
}

func TestResource_object_store_no_address(t *testing.T) {
	a, _ := closed(t)
	require.Equal(t, "no_address", object(t, faked, "http://"+a))
	require.Equal(t, "no_address", object(t, faked, "http://store.invalid:9000"))
	require.Equal(t, "no_address", object(t, faked, ""))
}

func TestResource_object_store_not_allowed(t *testing.T) {
	s, url := newS3(t)
	require.Equal(t, "not_allowed", object(t, program, url))
	require.Empty(t, s.objects)
	require.Zero(t, s.deletes)
}

func TestResource_object_store_wrong_credentials(t *testing.T) {
	for _, code := range []string{"InvalidAccessKeyId", "SignatureDoesNotMatch"} {
		s, url := newS3(t)
		s.fail(http.MethodPut, 403, code)
		require.Equal(t, "wrong_credentials", object(t, faked, url), code)
	}
}

func TestResource_object_store_refused(t *testing.T) {
	for code, status := range map[string]int{"AccessDenied": 403, "NoSuchBucket": 404} {
		s, url := newS3(t)
		s.fail(http.MethodPut, status, code)
		require.Equal(t, "refused", object(t, faked, url), code)
	}
}

func TestResource_object_store_timeout(t *testing.T) {
	a, _ := listen(t, silent)
	start := time.Now()
	require.Equal(t, "timeout", object(t, faked, "http://"+a))
	require.Less(t, time.Since(start), 30*time.Second) // shows only that the call ends
}

// What was written is removed, also when the test fails in the middle.
func TestObjectStore_RemovesWhenItFailsHalfWay(t *testing.T) {
	s, url := newS3(t)
	s.fail(http.MethodGet, 403, "AccessDenied")
	require.Equal(t, "refused", object(t, faked, url))
	require.Equal(t, 1, s.deletes)
	require.Empty(t, s.objects)
}

func mailTo(t *testing.T, f *smtpFake, c mail.Config) string {
	t.Helper()
	tester := &resources.Tester{Dial: open, Limit: quick, Roots: f.roots}
	return tester.Mail(ctx, c, "admin@example.org", true)
}

func server(t *testing.T, f *smtpFake) mail.Config {
	t.Helper()
	_, port := listen(t, f.serve)
	return mail.Config{Host: "127.0.0.1", Port: port, User: "u", Password: []byte("the-password"), Encryption: "starttls",
		FromAddress: "odin@example.org", FromName: "Odin"}
}

func TestResource_mail_FakeOK(t *testing.T) {
	for _, encryption := range []string{"starttls", "tls", "none"} {
		f := newSMTP(t)
		f.implicit = encryption == "tls"
		c := server(t, f)
		c.Encryption = encryption
		if encryption == "none" {
			c.User, c.Password = "", nil
		}
		require.Empty(t, mailTo(t, f, c), encryption)
		require.Len(t, f.messages, 1)
		require.Contains(t, f.messages[0], "To: <admin@example.org>\r\n")
		require.Contains(t, f.messages[0], `From: "Odin" <odin@example.org>`+"\r\n")
		inClear, _ := f.signedIn("the-password")
		require.False(t, inClear, encryption)
		if encryption != "none" {
			_, underTLS := f.signedIn("the-password")
			require.True(t, underTLS, encryption)
		}
	}
}

func TestResource_mail_no_address(t *testing.T) {
	f := newSMTP(t)
	c := server(t, f)
	_, c.Port = closed(t)
	require.Equal(t, "no_address", mailTo(t, f, c))
}

func TestResource_mail_not_allowed(t *testing.T) {
	for _, encryption := range []string{"starttls", "tls"} {
		c := server(t, newSMTP(t))
		c.Encryption = encryption
		require.Equal(t, "not_allowed", program.Mail(ctx, c, "admin@example.org", true))
	}
	// Without TLS a public address is not reached at all.
	c := mail.Config{Host: "8.8.8.8", Port: 9, Encryption: "none", FromAddress: "odin@example.org"}
	require.Equal(t, "not_allowed", program.Mail(ctx, c, "admin@example.org", true))
}

func TestResource_mail_wrong_credentials(t *testing.T) {
	f := newSMTP(t)
	f.auth = "535 5.7.8 words of the server"
	require.Equal(t, "wrong_credentials", mailTo(t, f, server(t, f)))
}

func TestResource_mail_refused(t *testing.T) {
	f := newSMTP(t)
	f.greeting = "554 words of the server"
	require.Equal(t, "refused", mailTo(t, f, server(t, f)))
}

func TestResource_mail_timeout(t *testing.T) {
	f := newSMTP(t)
	c := server(t, f)
	_, c.Port = listen(t, silent)
	require.Equal(t, "timeout", mailTo(t, f, c))
}

// STARTTLS that was chosen is never left out, so nothing but the greeting goes in the clear.
func TestMail_STARTTLSIsRequired(t *testing.T) {
	f := newSMTP(t)
	f.offerTLS = false
	require.Equal(t, "refused", mailTo(t, f, server(t, f)))
	inClear, underTLS := f.signedIn("the-password")
	require.False(t, inClear || underTLS)
	require.Empty(t, f.messages)
	// Without a sign-in there is no second guard: the message itself must not go in the clear.
	c := server(t, f)
	c.User, c.Password = "", nil
	require.Equal(t, "refused", mailTo(t, f, c))
	require.Empty(t, f.messages)
	for _, l := range f.plain {
		require.False(t, strings.HasPrefix(l, "MAIL") || strings.HasPrefix(l, "AUTH"), l)
	}
}

func TestMail_CertificateIsChecked(t *testing.T) {
	for _, encryption := range []string{"starttls", "tls"} {
		f := newSMTP(t)
		f.implicit = encryption == "tls"
		c := server(t, f)
		c.Encryption = encryption
		// The fake's certificate is not one the system trusts.
		require.Equal(t, "refused", faked.Mail(ctx, c, "admin@example.org", true), encryption)
		inClear, underTLS := f.signedIn("the-password")
		require.False(t, inClear || underTLS, encryption)
	}
}

func TestMail_NoPasswordWithoutTLS(t *testing.T) {
	f := newSMTP(t)
	c := server(t, f)
	c.Encryption = "none"
	require.ErrorIs(t, c.Check(), mail.ErrInput)
	require.ErrorIs(t, mail.Send(ctx, open(true, true), c, "admin@example.org", "s", "t"), mail.ErrInput)
	require.Empty(t, f.plain)
}

func TestMail_NoLineBreaksFromAField(t *testing.T) {
	f := newSMTP(t)
	good := server(t, f)
	good.Roots = f.roots
	for name, change := range map[string]func(*mail.Config){
		"host":         func(c *mail.Config) { c.Host += "\r\nDATA" },
		"user":         func(c *mail.Config) { c.User += "\n" },
		"password":     func(c *mail.Config) { c.Password = []byte("a\r\nb") },
		"from_address": func(c *mail.Config) { c.FromAddress = "a@example.org>\r\nRCPT TO:<b@example.org" },
		"from_name":    func(c *mail.Config) { c.FromName = "Odin\r\nBcc: b@example.org" },
	} {
		c := good
		change(&c)
		require.ErrorIs(t, mail.Send(ctx, open(true, false), c, "admin@example.org", "s", "t"), mail.ErrInput, name)
	}
	for name, args := range map[string][2]string{"to": {"admin@example.org>\r\nDATA", "s"}, "subject": {"admin@example.org", "s\r\nBcc: b"}} {
		require.ErrorIs(t, mail.Send(ctx, open(true, false), good, args[0], args[1], "t"), mail.ErrInput, name)
	}
	require.Empty(t, f.plain)
}

func trace(address string) resources.TraceStore {
	return resources.TraceStore{Endpoint: address, User: "u", Password: []byte("p")}
}

func TestResource_trace_store_no_address(t *testing.T) {
	a, _ := closed(t)
	require.Equal(t, "no_address", faked.TraceStore(ctx, trace(a), true))
}

func TestResource_trace_store_not_allowed(t *testing.T) {
	a, _ := listen(t, silent)
	require.Equal(t, "not_allowed", program.TraceStore(ctx, trace(a), true))
	// Without TLS a public address is not reached at all.
	require.Equal(t, "not_allowed", program.TraceStore(ctx, trace("8.8.8.8:9"), true))
}

func TestResource_trace_store_timeout(t *testing.T) {
	a, _ := listen(t, silent)
	start := time.Now()
	require.Equal(t, "timeout", faked.TraceStore(ctx, trace(a), true))
	require.Less(t, time.Since(start), 30*time.Second)
}

// keys is a key service that answers with an error.
type keys struct{ err error }

func (k keys) Seal(context.Context, string, []byte, string) (string, error) { return "", k.err }
func (k keys) Open(context.Context, string, string, string) ([]byte, error) { return nil, k.err }

type trip struct{ f func(context.Context) error }

func (q trip) RoundTrip(ctx context.Context) error { return q.f(ctx) }

func booted(b resources.Boot) *resources.Tester { return &resources.Tester{Boot: b, Limit: quick} }

func TestResource_key_service_no_address(t *testing.T) {
	a, _ := closed(t)
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("a-token"), 0o600))
	name, err := instance.Parse("north")
	require.NoError(t, err)
	s, err := sealer.OpenWithTokenFile("http://"+a, file, name)
	require.NoError(t, err)
	require.Equal(t, "no_address", booted(resources.Boot{Sealer: s}).KeyService(ctx))
}

func TestResource_key_service_refused(t *testing.T) {
	require.Equal(t, "refused", booted(resources.Boot{Sealer: keys{sealer.ErrRefused}}).KeyService(ctx))
}

func TestResource_key_service_timeout(t *testing.T) {
	require.Equal(t, "timeout", booted(resources.Boot{Sealer: keys{context.DeadlineExceeded}}).KeyService(ctx))
}

func database(t *testing.T, url string) *resources.Tester {
	t.Helper()
	db, err := rq.Open(url)
	require.NoError(t, err)
	return booted(resources.Boot{DB: db, DBURL: url, Tenant: tenant})
}

func TestResource_rqlite_no_address(t *testing.T) {
	a, _ := closed(t)
	require.Equal(t, "no_address", database(t, "http://"+a).RQLite(ctx))
}

func TestResource_rqlite_refused(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"results":[{"error":"no such table: odin_setting"}]}`)
	}))
	t.Cleanup(s.Close)
	require.Equal(t, "refused", database(t, s.URL).RQLite(ctx))
}

func TestResource_rqlite_timeout(t *testing.T) {
	a, _ := listen(t, silent)
	require.Equal(t, "timeout", database(t, "http://"+a).RQLite(ctx))
}

// broken is a cache that fails every write.
type broken struct {
	cache.Client
	set func(context.Context) error
}

func (b broken) Set(ctx context.Context, _, _ string, _ time.Duration) error { return b.set(ctx) }
func (b broken) Del(context.Context, string) error                           { return nil }

func TestResource_cache_no_address(t *testing.T) {
	c := broken{set: func(context.Context) error { return errs.New("cache_unavailable") }}
	require.Equal(t, "no_address", booted(resources.Boot{Cache: c}).Cache(ctx))
}

func TestResource_cache_timeout(t *testing.T) {
	c := broken{set: func(ctx context.Context) error { <-ctx.Done(); return errs.New("cache_unavailable") }}
	require.Equal(t, "timeout", booted(resources.Boot{Cache: c}).Cache(ctx))
}

func TestResource_queue_no_address(t *testing.T) {
	q := trip{func(context.Context) error { return errs.New("queue_unavailable") }}
	require.Equal(t, "no_address", booted(resources.Boot{Queue: q}).Queue(ctx))
}

func TestResource_queue_timeout(t *testing.T) {
	q := trip{func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	require.Equal(t, "timeout", booted(resources.Boot{Queue: q}).Queue(ctx))
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"http://user:pw@db1:4001?key=pw,http://db2:4001": "http://db1:4001,http://db2:4001",
		"nats://the-token@queue:4222":                    "nats://queue:4222",
		"redis://:pw@cache:6379/0#pw":                    "redis://cache:6379/0",
		"user:pw@cache:6379":                             "cache:6379",
		"http://user:p%zz@db:4001":                       "(not shown)",
	} {
		require.Equal(t, want, resources.Redact(in), "address "+strconv.Quote(want))
	}
}
