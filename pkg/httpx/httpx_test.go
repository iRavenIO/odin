package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/testkit"
)

var start = time.Date(2026, 12, 11, 10, 0, 15, 0, time.UTC)

func code(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var b struct {
		Error struct{ Code string }
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b), w.Body.String())
	return b.Error.Code
}

func call(h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHandle_UnknownErrorIsHidden(t *testing.T) {
	w := call(httpx.Handle(func(http.ResponseWriter, *http.Request) error { return errors.New("secret text") }), "GET", "/", "")
	require.Equal(t, 500, w.Code)
	require.Equal(t, "internal_error", code(t, w))
	require.NotContains(t, w.Body.String(), "secret text")
}

// A page that is left cancels its requests. That is no fault of the service, and nobody reads the answer.
func TestHandle_CallerLeft(t *testing.T) {
	ask := func(ctx context.Context, err error) int {
		w := httptest.NewRecorder()
		httpx.Handle(func(http.ResponseWriter, *http.Request) error { return err }).
			ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
		return w.Code
	}
	left, leave := context.WithCancel(context.Background())
	leave()
	late, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	stopped := fmt.Errorf("read: %w", context.Canceled)
	require.Equal(t, httpx.StatusCallerLeft, ask(left, stopped))
	require.Equal(t, 500, ask(left, errors.New("another fault")))
	require.Equal(t, 500, ask(context.Background(), stopped), "the caller is still there")
	require.Equal(t, 500, ask(late, context.DeadlineExceeded), "too slow is a fault")
}

func TestDecode_Refusals(t *testing.T) {
	type in struct {
		A int `json:"a"`
	}
	for body, field := range map[string]any{`{"b":1}`: "b", `{"a":"x"}`: "a", `{"a":1}{}`: nil, ``: nil, "{\"a\":1,\"\xff\":1}": nil, `{"a":1` + strings.Repeat(" ", 100) + `}`: nil} {
		var v in
		err := httpx.Decode(httptest.NewRequest("POST", "/", strings.NewReader(body)), &v, 50)
		require.True(t, errs.Is(err, "invalid_request"), body)
		var e *errs.Error
		require.ErrorAs(t, err, &e)
		require.Equal(t, field, e.Details["field"], body)
	}
	var v in
	require.NoError(t, httpx.Decode(httptest.NewRequest("POST", "/", strings.NewReader(`{"a":1}`)), &v, 0))
	require.Equal(t, 1, v.A)
}

func TestPage_Limits(t *testing.T) {
	p, err := httpx.ReadPage(httptest.NewRequest("GET", "/", nil))
	require.NoError(t, err)
	require.Equal(t, 50, p.Limit)
	for _, bad := range []string{"0", "201", "x", "-1"} {
		_, err := httpx.ReadPage(httptest.NewRequest("GET", "/?limit="+bad, nil))
		require.True(t, errs.Is(err, "invalid_request"), bad)
	}
}

func TestCursor_RoundTrip_Opaque(t *testing.T) {
	type key struct {
		At int64
		ID string
	}
	c := httpx.EncodeCursor(key{5, "usr_1"})
	require.NotContains(t, c, "usr_1")
	var got key
	require.NoError(t, httpx.DecodeCursor(c, &got))
	require.Equal(t, key{5, "usr_1"}, got)
	for _, bad := range []string{"%", "eA", c + "x"} {
		require.True(t, errs.Is(httpx.DecodeCursor(bad, &got), "invalid_request"), bad)
	}
}

func TestRequestId_EchoedAndMade(t *testing.T) {
	var inside string
	h := httpx.WithRequestID(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { inside = httpx.RequestID(r) }))
	id := "rqs_01jexample0000000000000000"
	id = id[:4] + strings.NewReplacer("l", "1", "o", "0").Replace(id[4:])
	require.Equal(t, id, call(h, "GET", "/", "", "odin-request-id", id).Header().Get("odin-request-id"))
	require.Equal(t, id, inside)
	made := call(h, "GET", "/", "", "odin-request-id", "evil\nline").Header().Get("odin-request-id")
	require.Len(t, made, 30)
	require.Equal(t, made, inside)
}

func TestRecover_PanicIsInternalError(t *testing.T) {
	h := httpx.Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret text") }), httpx.Recover, httpx.WithRequestID)
	w := call(h, "GET", "/", "")
	require.Equal(t, 500, w.Code)
	require.Contains(t, w.Body.String(), w.Header().Get("odin-request-id"))
	require.NotContains(t, w.Body.String(), "secret text")
}

func TestLog_OneLineWithoutPathOrBody(t *testing.T) {
	var b bytes.Buffer
	logx.Setup(&b, "", false)
	defer logx.Setup(os.Stdout, "", false)
	h := httpx.Log("GET /u/{id}", testkit.Clock(start))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	call(h, "GET", "/u/a@example.com?q=hunter2", "body-text", "Authorization", "Bearer token-text")
	require.Equal(t, 1, strings.Count(b.String(), "\n"))
	require.Contains(t, b.String(), `"status":204`)
	testkit.AssertNoSecrets(t, b.Bytes(), "a@example.com", "hunter2", "body-text", "token-text")
}

func TestOrigin_CheckedOnCookieRoutes(t *testing.T) {
	h := httpx.CheckOrigin("https://odin.example.com/")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	require.Equal(t, 200, call(h, "POST", "/", "", "Origin", "https://odin.example.com").Code)
	require.Equal(t, 200, call(h, "POST", "/", "", "Origin", "https://odin.example.com:443").Code)
	require.Equal(t, 200, call(h, "GET", "/", "").Code)
	for _, bad := range []string{"null", "http://odin.example.com", "https://odin.example.com.evil.com", "https://evil.com", ""} {
		require.Equal(t, 403, call(h, "POST", "/", "", "Origin", bad).Code, bad)
	}
	require.Equal(t, 403, call(h, "GET", "/", "", "Origin", "null").Code)
	require.Equal(t, 403, call(h, "POST", "/", "", "Origin", "https://odin.example.com", "Origin", "https://evil.com").Code)
}

func TestOrigin_AProgramWithoutOne(t *testing.T) {
	h := httpx.CheckOrigin("https://odin.example.com")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		require.Equal(t, 200, call(h, method, "/", "").Code, method)
		// Anything of a browser needs the right origin, also an empty cookie and a page of this address.
		for _, of := range [][]string{{"Cookie", "a=b"}, {"Cookie", ""}, {"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"},
			{"Sec-Fetch-Site", "same-origin"}, {"Sec-Fetch-Site", "none"}, {"Sec-Fetch-Site", ""}} {
			require.Equal(t, 403, call(h, method, "/", "", of...).Code, "%s %v", method, of)
		}
		// Without a cookie a wrong origin is still wrong.
		for _, bad := range []string{"null", "", "https://evil.com"} {
			require.Equal(t, 403, call(h, method, "/", "", "Origin", bad).Code, "%s %q", method, bad)
		}
	}
}

func TestClientAddress_CountsProxiesFromTheEnd(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:99"
	r.Header.Add("X-Forwarded-For", "6.6.6.6, 1.2.3.4")
	r.Header.Add("X-Forwarded-For", "10.0.0.9")
	for proxies, want := range map[int]string{0: "10.0.0.1", 1: "10.0.0.9", 2: "1.2.3.4", 4: "10.0.0.1"} {
		require.Equal(t, want, httpx.ClientAddress(r, proxies))
	}
}

type fixture struct {
	httpx.Limits
	cache *testkit.FakeCache
	clock *testkit.FakeClock
	who   httpx.CallerInfo
}

func limits() *fixture {
	f := &fixture{clock: testkit.Clock(start), who: httpx.CallerInfo{Kind: "user", Subject: "usr_1"}}
	f.cache = testkit.Cache(f.clock)
	f.Limits = httpx.Limits{Product: "odin", Cache: f.cache, Clock: f.clock, Caller: func(context.Context) httpx.CallerInfo { return f.who }}
	return f
}

func TestRate_RefusesAboveLimit(t *testing.T) {
	f := limits()
	h := f.RateLimit("test", 2)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	require.Equal(t, 200, call(h, "GET", "/", "").Code)
	require.Equal(t, 200, call(h, "GET", "/", "").Code)
	w := call(h, "GET", "/", "")
	require.Equal(t, "rate_limited", code(t, w))
	require.Equal(t, "45", w.Header().Get("Retry-After"))
	f.who.Subject = "usr_2"
	require.Equal(t, 200, call(h, "GET", "/", "").Code)
	f.who.Subject = "usr_1"
	f.clock.Add(45 * time.Second)
	require.Equal(t, 200, call(h, "GET", "/", "").Code)
}

func TestRate_AnonymousIsCountedByAddress(t *testing.T) {
	f := limits()
	f.who = httpx.CallerInfo{Kind: "anonymous"}
	h := f.RateLimit("test", 0)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for range httpx.RatePerAddress {
		require.Equal(t, 200, call(h, "GET", "/", "").Code)
	}
	require.Equal(t, 429, call(h, "GET", "/", "").Code)
}

func TestIdempotency_SameKeySameAnswer(t *testing.T) {
	f := limits()
	var n atomic.Int32
	h := f.Idempotency(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Location", "/x")
		w.Header().Set("Set-Cookie", "a=secret")
		w.WriteHeader(201)
		_, _ = w.Write(append(b, byte('0'+n.Add(1))))
	}))
	one := call(h, "POST", "/a", "body", "Idempotency-Key", "k")
	two := call(h, "POST", "/a", "body", "Idempotency-Key", "k")
	require.EqualValues(t, 1, n.Load())
	require.Equal(t, 201, two.Code)
	require.Equal(t, one.Body.String(), two.Body.String())
	require.Equal(t, "/x", two.Header().Get("Location"))
	require.Empty(t, two.Header().Get("Set-Cookie"))
	f.who.Subject = "usr_2"
	call(h, "POST", "/a", "body", "Idempotency-Key", "k")
	require.EqualValues(t, 2, n.Load())
	f.clock.Add(24 * time.Hour)
	call(h, "POST", "/a", "body", "Idempotency-Key", "k")
	require.EqualValues(t, 3, n.Load())
}

func TestIdempotency_SameKeyOtherBody_409(t *testing.T) {
	h := limits().Idempotency(0)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	require.Equal(t, 200, call(h, "POST", "/a", "one", "Idempotency-Key", "k").Code)
	require.Equal(t, "idempotency_conflict", code(t, call(h, "POST", "/a", "two", "Idempotency-Key", "k")))
	require.Equal(t, "idempotency_conflict", code(t, call(h, "POST", "/b", "one", "Idempotency-Key", "k")))
}

func TestIdempotency_WhileRunning_409(t *testing.T) {
	var h http.Handler
	var inner *httptest.ResponseRecorder
	h = limits().Idempotency(0)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if inner == nil {
			inner = call(h, "POST", "/a", "", "Idempotency-Key", "k")
		}
	}))
	call(h, "POST", "/a", "", "Idempotency-Key", "k")
	require.Equal(t, 409, inner.Code)
	require.Contains(t, inner.Body.String(), "in_progress")
}

func TestIdempotency_FailureIsNotKept(t *testing.T) {
	for _, status := range []int{429, httpx.StatusCallerLeft, 500, 503, 0} {
		n := 0
		h := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n++
			if status == 0 {
				panic("x")
			}
			w.WriteHeader(status)
		}), httpx.Recover, limits().Idempotency(0))
		call(h, "POST", "/", "", "Idempotency-Key", "k")
		call(h, "POST", "/", "", "Idempotency-Key", "k")
		require.Equal(t, 2, n, status)
	}
}

// A service that stops frees nothing. Without a sign of life the key is free after a minute.
func TestIdempotency_ARequestThatBrokeOff(t *testing.T) {
	f, n := limits(), 0
	h := f.Idempotency(0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			f.cache.SetDown(true)
		}
		w.WriteHeader(201)
	}))
	call(h, "POST", "/", "", "Idempotency-Key", "k")
	f.cache.SetDown(false)
	require.Contains(t, call(h, "POST", "/", "", "Idempotency-Key", "k").Body.String(), "in_progress")
	f.clock.Add(time.Minute)
	require.Equal(t, 201, call(h, "POST", "/", "", "Idempotency-Key", "k").Code)
	require.Equal(t, 201, call(h, "POST", "/", "", "Idempotency-Key", "k").Code)
	require.Equal(t, 2, n)
}

func TestIdempotency_ALongRequestKeepsItsKey(t *testing.T) {
	ticks := make(chan time.Time)
	defer httpx.Ticks(ticks)()
	f := limits()
	keys := &renewed{}
	f.Keys = keys
	var h http.Handler
	n := 0
	h = f.Idempotency(0)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		n++
		for range 5 {
			f.clock.Add(45 * time.Second)
			ticks <- time.Time{}
			ticks <- time.Time{} // taken only after the first one was done
		}
		require.Contains(t, call(h, "POST", "/", "", "Idempotency-Key", "k").Body.String(), "in_progress")
	}))
	call(h, "POST", "/", "", "Idempotency-Key", "k")
	require.Equal(t, 1, n)
	require.GreaterOrEqual(t, keys.renewed, 9, "the last one may still be on its way")
	require.Equal(t, 1, keys.kept)
}

// A run that stood still renews nothing of the one that took its key.
func TestIdempotency_ARenewalReachesOnlyItsOwnEntry(t *testing.T) {
	ticks := make(chan time.Time)
	defer httpx.Ticks(ticks)()
	f, n := limits(), 0
	var h http.Handler
	h = f.Idempotency(0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			f.clock.Add(time.Minute)
			require.Equal(t, 202, call(h, "POST", "/", "", "Idempotency-Key", "k").Code)
			ticks <- time.Time{}
			ticks <- time.Time{}
			f.clock.Add(time.Hour)
			return
		}
		w.WriteHeader(202)
	}))
	require.Equal(t, 200, call(h, "POST", "/", "", "Idempotency-Key", "k").Code)
	require.Equal(t, 202, call(h, "POST", "/", "", "Idempotency-Key", "k").Code)
	require.Equal(t, 2, n)
}

// The database fails, or waits until its time is over. The answer is not put into the cache, where nobody could forget it.
// KeyStore decides whether the request may run again.
func TestIdempotency_AnAnswerThatTheDatabaseDoesNotTake(t *testing.T) {
	f, n := limits(), 0
	keys := &renewed{hangs: true}
	f.Keys = keys
	h := f.Idempotency(0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { n++; w.WriteHeader(201) }))
	call(h, "POST", "/", "", "Idempotency-Key", "k")
	require.Positive(t, keys.time)
	require.LessOrEqual(t, keys.time, 5*time.Second)
	names, err := f.cache.Keys(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, names, 1)
	entry, _, err := f.cache.Get(t.Context(), names[0])
	require.NoError(t, err)
	require.NotContains(t, entry, `"status"`)
	require.Contains(t, entry, `"stored":true`)
	require.Equal(t, 1, n)
	require.Equal(t, 201, call(h, "POST", "/", "", "Idempotency-Key", "k").Code)
	require.Equal(t, 2, n, "KeyStore gave the key again")
}

// renewed is a KeyStore that counts.
type renewed struct {
	renewed, kept int
	// hangs has Keep use up its time, which it writes down.
	hangs bool
	time  time.Duration
}

func (k *renewed) Take(context.Context, httpx.RequestKey, time.Duration, time.Duration) (httpx.Claim, *httpx.Answer, error) {
	return k, nil, nil
}
func (k *renewed) Context(ctx context.Context) context.Context { return ctx }
func (k *renewed) Renew(context.Context, time.Duration) error  { k.renewed++; return nil }
func (k *renewed) Keep(ctx context.Context, _ httpx.Answer, _ time.Duration) (bool, error) {
	k.kept++
	if k.hangs {
		end, _ := ctx.Deadline()
		k.time = time.Until(end)
		<-ctx.Done()
		return false, ctx.Err()
	}
	return true, nil
}
func (k *renewed) Free(context.Context) error { return nil }
func (k *renewed) Made() string               { return "" }

func TestIdempotency_AnAnswerThatIsShownOnce(t *testing.T) {
	f, status := limits(), 201
	h := f.IdempotencyOf(httpx.Options(httpx.ShownOnce()))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("s3cret"))
	}))
	require.Equal(t, "s3cret", call(h, "POST", "/", "", "Idempotency-Key", "k").Body.String())
	again := call(h, "POST", "/", "", "Idempotency-Key", "k")
	require.Equal(t, 409, again.Code)
	require.Contains(t, again.Body.String(), "answer_shown_once")
	keys, err := f.cache.Keys(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, keys, 1)
	kept, _, err := f.cache.Get(t.Context(), keys[0])
	require.NoError(t, err)
	require.NotContains(t, kept, "s3cret")
	require.NotContains(t, kept, "czNjcmV0", "nor in base64")
	require.Contains(t, kept, `"status":409`, "the release before sends the status as it stands")
	status = 400
	call(h, "POST", "/", "", "Idempotency-Key", "k2")
	require.Equal(t, 400, call(h, "POST", "/", "", "Idempotency-Key", "k2").Code, "a refusal holds no secret")
}

func TestIdempotency_LargeAnswerKeepsStatusAndLocation(t *testing.T) {
	h := limits().Idempotency(0)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/x")
		w.WriteHeader(201)
		_, _ = w.Write(make([]byte, 40<<10))
		_, _ = w.Write(make([]byte, 40<<10))
	}))
	require.Equal(t, 80<<10, call(h, "POST", "/", "", "Idempotency-Key", "k").Body.Len())
	w := call(h, "POST", "/", "", "Idempotency-Key", "k")
	require.Equal(t, 201, w.Code)
	require.Equal(t, "/x", w.Header().Get("Location"))
	require.Zero(t, w.Body.Len())
}

func TestIdempotency_BadKeyAndCacheDown(t *testing.T) {
	f := limits()
	h := f.Idempotency(0)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the handler ran") }))
	for _, bad := range []string{"", "a b", "é", strings.Repeat("x", 129)} {
		require.Equal(t, 400, call(h, "POST", "/", "", "Idempotency-Key", bad).Code, bad)
	}
	f.cache.SetDown(true)
	require.Equal(t, "cache_unavailable", code(t, call(h, "POST", "/", "", "Idempotency-Key", "k")))
}

func TestRate_AKeyIsOneCallerForEveryUser(t *testing.T) {
	f := limits()
	h := f.RateLimit("test", 2)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for n, want := range []int{200, 200, 429} {
		f.who = httpx.CallerInfo{Kind: "key", Key: "key_1", Subject: "key_1+usr_" + strconv.Itoa(n)}
		require.Equal(t, want, call(h, "GET", "/", "").Code)
	}
}

func TestRate_AnIPv6NetworkIsOneCaller(t *testing.T) {
	f := limits()
	f.who = httpx.CallerInfo{Kind: "anonymous"}
	h := f.RateLimit("test", 1)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, c := range []struct {
		from string
		want int
	}{
		{"[2001:db8:0:1::1]:9", 200}, {"[2001:db8:0:1:ffff::2]:9", 429}, {"[2001:db8:0:2::1]:9", 200},
		{"192.0.2.1:9", 200}, {"192.0.2.2:9", 200}, {"192.0.2.1:8", 429},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.from
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		require.Equal(t, c.want, rec.Code, c.from)
	}
}

// A store may drop the reason: the caller who left then looks like a store that is away. Any other fault stays one.
func TestWriteError_CallerLeftAndTheReasonIsLost(t *testing.T) {
	left, leave := context.WithCancel(context.Background())
	leave()
	late, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	away := errs.New("store_unavailable", map[string]any{"store": "small"})
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want int
	}{
		{left, away, httpx.StatusCallerLeft},
		{left, fmt.Errorf("read: %w", away), httpx.StatusCallerLeft},
		{context.Background(), away, http.StatusServiceUnavailable},
		{late, away, http.StatusServiceUnavailable},
		{left, errs.New("internal_error"), http.StatusInternalServerError},
		{left, errs.New("invalid_request"), http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		httpx.WriteError(w, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(c.ctx), c.err)
		require.Equal(t, c.want, w.Code, c.err)
	}
}

// A service joins the reason to the error it answers with. A caller who has left is still no fault of it.
func TestWriteError_CallerLeftWithAnErrorOfTheService(t *testing.T) {
	reason := errors.Join(errs.New("store_unavailable", map[string]any{"store": "small"}), context.Canceled)
	for _, c := range []struct {
		left bool
		want int
	}{{true, httpx.StatusCallerLeft}, {false, http.StatusServiceUnavailable}} {
		ctx, cancel := context.WithCancel(context.Background())
		if c.left {
			cancel()
		}
		w := httptest.NewRecorder()
		httpx.WriteError(w, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx), reason)
		cancel()
		if w.Code != c.want {
			t.Errorf("left %t: %d, not %d", c.left, w.Code, c.want)
		}
		if c.left && w.Body.Len() != 0 {
			t.Errorf("the answer to a caller who left has a body")
		}
	}
}

// unread is a body that nothing may read before it is allowed.
type unread struct {
	t       *testing.T
	allowed bool
	r       io.Reader
}

func (u *unread) Read(p []byte) (int, error) {
	if !u.allowed {
		u.t.Error("the body was read before the service counted it")
	}
	return u.r.Read(p)
}

// counting is a Counter that says how often it was asked and ended.
type counting struct {
	t            *testing.T
	calls, ends  int
	most         int64
	refuse       error
	body         *unread
	handlerCalls int
	endsBefore   int // the ends there had been when the last count began
}

func (c *counting) count(_ http.ResponseWriter, r *http.Request, most int64) ([]byte, *http.Request, func(), error) {
	c.calls, c.most, c.endsBefore = c.calls+1, most, c.ends
	if c.refuse != nil {
		return nil, nil, nil, c.refuse
	}
	c.body.allowed = true
	b, err := io.ReadAll(r.Body)
	require.NoError(c.t, err)
	type key struct{}
	return b, r.WithContext(context.WithValue(r.Context(), key{}, true)), func() { c.ends++ }, nil
}

// send calls h with a body that fails the test when it is read before the count.
func (c *counting) send(h http.Handler, body string, headers ...string) *httptest.ResponseRecorder {
	c.body = &unread{t: c.t, r: strings.NewReader(body)}
	r := httptest.NewRequest("POST", "/a", c.body)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIdempotency_CountBody(t *testing.T) {
	c := &counting{t: t}
	var panics bool
	h := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.handlerCalls++
		require.Equal(t, c.endsBefore, c.ends, "the count ends after the handler")
		if panics {
			panic("boom")
		}
		_, _ = io.Copy(w, r.Body)
	}), httpx.Recover, limits().Idempotency(16, c.count))
	ended := func(calls int) {
		t.Helper()
		require.Equal(t, calls, c.calls)
		require.Equal(t, calls, c.ends, "ended exactly once for each count")
	}

	one := c.send(h, "body", "Idempotency-Key", "k")
	require.Equal(t, "body", one.Body.String())
	require.EqualValues(t, 16, c.most)
	ended(1)
	require.Equal(t, "body", c.send(h, "body", "Idempotency-Key", "k").Body.String(), "replay")
	ended(2)
	require.Equal(t, "idempotency_conflict", code(t, c.send(h, "other", "Idempotency-Key", "k")))
	ended(3)
	require.Equal(t, "invalid_request", code(t, c.send(h, strings.Repeat("x", 17), "Idempotency-Key", "long")))
	ended(4)
	require.Equal(t, 1, c.handlerCalls)

	panics = true
	require.Equal(t, 500, c.send(h, "body", "Idempotency-Key", "p").Code)
	ended(5)
	panics = false
	require.Equal(t, "body", c.send(h, "body", "Idempotency-Key", "p").Body.String(), "a panic keeps no answer")
	ended(6)

	// A wrong key is refused before the body is counted; a refusal of the count reads nothing and keeps nothing.
	require.Equal(t, "invalid_request", code(t, c.send(h, "body", "Idempotency-Key", "a b")))
	ended(6)
	c.refuse = errs.New("rate_limited", map[string]any{"retry_after": 1})
	require.Equal(t, "rate_limited", code(t, c.send(h, "body", "Idempotency-Key", "full")))
	require.Equal(t, 7, c.calls)
	require.Equal(t, 6, c.ends)
	require.Equal(t, 3, c.handlerCalls)
	c.refuse = nil
	require.Equal(t, "body", c.send(h, "body", "Idempotency-Key", "full").Body.String())
}

func TestIdempotency_CountBody_NoKey(t *testing.T) {
	c := &counting{t: t}
	h := limits().Idempotency(16, c.count)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	require.Equal(t, 200, call(h, "POST", "/a", "body").Code)
	require.Zero(t, c.calls, "without the header the service reads its body itself")
}
