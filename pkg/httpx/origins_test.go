package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/testkit"
	"github.com/stretchr/testify/require"
)

const listed = "https://app.example.com"

func crossed(o *httpx.Origins, method string, header map[string][]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/x", nil)
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	var h http.Handler = o.CrossOrigin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	if method == http.MethodOptions {
		h = o.Preflight(func() []string { return []string{"POST"} })
	}
	h.ServeHTTP(w, r)
	return w
}

func TestOrigins_OnlyTheListedExactly(t *testing.T) {
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	o := &httpx.Origins{Cache: c, Clock: clk}
	require.NoError(t, c.Set(context.Background(), httpx.OriginsKey(), `{"origins":["`+listed+`","null","*"]}`, 0))

	got := crossed(o, "POST", map[string][]string{"Origin": {listed}})
	require.Equal(t, listed, got.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "odin-request-id, retry-after, odin-call-id, odin-cache, odin-served-model, odin-served-provider, "+
		"odin-need, odin-retry, odin-tried, odin-tried-others, odin-left-out, odin-count-estimated, "+
		"odin-run-ceiling-in-force, odin-run-ceiling-left, odin-run-calls-left", got.Header().Get("Access-Control-Expose-Headers"))
	require.Equal(t, "Origin", got.Header().Get("Vary"), "a fault can be read and is not mixed up")
	require.Empty(t, got.Header().Get("Access-Control-Allow-Credentials"))

	for name, sent := range map[string][]string{
		"none": nil, "trailing dot": {listed + "."}, "case": {"https://App.example.com"}, "port": {listed + ":444"},
		"longer name": {listed + ".evil.test"}, "shorter": {"https://example.com"}, "scheme": {"http://app.example.com"},
		"null": {"null"}, "star": {"*"}, "two": {listed, "https://evil.test"}, "twice": {listed, listed},
		"joined": {listed + ", https://evil.test"},
	} {
		header := map[string][]string{"Access-Control-Request-Method": {"POST"}}
		if sent != nil {
			header["Origin"] = sent
		}
		for _, method := range []string{"POST", "OPTIONS"} {
			got := crossed(o, method, header)
			require.Empty(t, got.Header().Get("Access-Control-Allow-Origin"), "%s %s", method, name)
			require.Empty(t, got.Header().Get("Access-Control-Allow-Methods"), "%s %s", method, name)
			want := "Origin"
			if method == "OPTIONS" {
				want = preflightVary
			}
			require.Equal(t, want, got.Header().Get("Vary"), "%s %s", method, name)
		}
	}
}

func TestOrigins_Preflight(t *testing.T) {
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	o := &httpx.Origins{Cache: c, Clock: clk}
	require.NoError(t, c.Set(context.Background(), httpx.OriginsKey(), `{"origins":["`+listed+`"]}`, 0))
	ask := func(method string) *httptest.ResponseRecorder {
		return crossed(o, "OPTIONS", map[string][]string{"Origin": {listed}, "Access-Control-Request-Method": {method}})
	}
	got := ask("POST")
	require.Equal(t, 204, got.Code)
	require.Equal(t, listed, got.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "POST", got.Header().Get("Access-Control-Allow-Methods"))
	require.Empty(t, got.Header().Get("Access-Control-Allow-Headers"), "none was asked for")
	require.Equal(t, preflightVary, got.Header().Get("Vary"))
	require.Empty(t, got.Header().Get("Access-Control-Allow-Credentials"))
	// A browser lets GET, HEAD and POST pass a preflight that does not name them, so no header is set at all.
	require.Empty(t, ask("GET").Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, ask("DELETE").Header().Get("Access-Control-Allow-Origin"))
}

func TestOrigins_NoRecordAllowsNone(t *testing.T) {
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	o := &httpx.Origins{Cache: c, Clock: clk}
	ctx := context.Background()
	require.False(t, o.Allowed(ctx, listed), "missing")
	clk.Add(5 * time.Second)
	require.NoError(t, c.Set(ctx, httpx.OriginsKey(), `{"origins":["`+listed+`"]`, 0))
	require.False(t, o.Allowed(ctx, listed), "cannot be read")
	require.NoError(t, c.Set(ctx, httpx.OriginsKey(), `{"origins":["`+listed+`"]}`, 0))
	require.True(t, o.Allowed(ctx, listed))
	// A removed origin is refused within 5 seconds.
	require.NoError(t, c.Del(ctx, httpx.OriginsKey()))
	clk.Add(5 * time.Second)
	require.False(t, o.Allowed(ctx, listed))
}

const preflightVary = "Origin, Access-Control-Request-Headers, Access-Control-Request-Method"

func TestOrigins_PreflightHeaders(t *testing.T) {
	clk := testkit.Clock(time.Now())
	c := testkit.Cache(clk)
	o := &httpx.Origins{Cache: c, Clock: clk}
	require.NoError(t, c.Set(context.Background(), httpx.OriginsKey(), `{"origins":["`+listed+`"]}`, 0))
	ask := func(asked ...string) *httptest.ResponseRecorder {
		return crossed(o, "OPTIONS", map[string][]string{"Origin": {listed}, "Access-Control-Request-Method": {"POST"},
			"Access-Control-Request-Headers": asked})
	}
	allowed := func(asked ...string) string { return ask(asked...).Header().Get("Access-Control-Allow-Headers") }

	for _, name := range []string{"authorization", "content-type", "idempotency-key", "odin-user", "odin-policy",
		"odin-model", "odin-provider", "odin-no-fallback", "odin-cache", "odin-trace", "odin-trace-id",
		"odin-parent-id", "odin-session-id", "odin-prompt", "x-client-request-id", "user-agent", "odin-tag-team", "x-stainless-os",
		"anthropic-version", "openai-organization", "odin-need", "traceparent"} {
		require.Equal(t, name, allowed(name))
	}
	// A key of a provider, what an entry says of the caller's network, and names that only look like allowed ones.
	for _, name := range []string{"x-api-key", "api-key", "x-goog-api-key", "cookie", "forwarded", "x-forwarded-for",
		"x-forwarded-host", "x-forwarded-proto", "x-real-ip", "odin-request-id", "odin-unknown", "xanthropic-version",
		"x-openai-key", "x-user-agent", "*",
		// A page sets no bound of a run, and sends none of what it may only read.
		"odin-run-ceiling", "odin-run-calls", "odin-retry", "odin-tried", "odin-tried-others", "odin-left-out", "odin-count-estimated",
		"odin-run-ceiling-in-force", "odin-run-ceiling-left", "odin-run-calls-left", "tracestate", "xtraceparent"} {
		got := ask("authorization," + name)
		require.Equal(t, "authorization", got.Header().Get("Access-Control-Allow-Headers"), name)
		require.Equal(t, listed, got.Header().Get("Access-Control-Allow-Origin"), name)
	}
	require.Equal(t, "authorization, odin-user", allowed("authorization, odin-user"))

	names := func(n int) string { return strings.TrimSuffix(strings.Repeat("openai-a,", n), ",") }
	long := func(n int) string { return "openai-" + strings.Repeat("a", n-len("openai-")) }
	require.NotEmpty(t, allowed(names(64)))
	require.NotEmpty(t, allowed(long(2048)))
	for what, asked := range map[string][]string{
		"65 names": {names(65)}, "65 over two lines": {names(64), "openai-b"}, "over 2 KB": {long(2049)},
		"upper case": {"Authorization"}, "space inside": {"openai-a b"}, "empty name": {"authorization,,odin-user"},
		"trailing comma": {"authorization,"}, "colon": {"openai-a:b"}, "control": {"openai-a\r\nx"},
		"not ascii": {"openai-\u00e9"}, "quote": {`openai-"`},
	} {
		got := ask(asked...)
		for _, header := range []string{"Allow-Origin", "Allow-Methods", "Allow-Headers"} {
			require.Empty(t, got.Header().Get("Access-Control-"+header), "%s %s", what, header)
		}
		require.Equal(t, preflightVary, got.Header().Get("Vary"), what)
		require.Equal(t, 204, got.Code, what)
	}
}
