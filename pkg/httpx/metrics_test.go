package httpx_test

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/testkit"
)

func scrape(m *httpx.Metrics) string {
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return w.Body.String()
}

func TestMetrics_Format(t *testing.T) {
	c := testkit.Clock(start)
	m := &httpx.Metrics{Clock: c}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things", func(w http.ResponseWriter, _ *http.Request) {
		c.Add(20 * time.Millisecond)
		w.WriteHeader(http.StatusCreated)
	})
	m.Count(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/things", nil))

	want := "# TYPE http_requests_total counter\n" +
		`http_requests_total{route="GET /things",status="201"} 1` + "\n" +
		"# TYPE http_request_duration_seconds histogram\n"
	for _, le := range []string{"0.005", "0.01"} {
		want += `http_request_duration_seconds_bucket{route="GET /things",le="` + le + `"} 0` + "\n"
	}
	for _, le := range []string{"0.025", "0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "+Inf"} {
		want += `http_request_duration_seconds_bucket{route="GET /things",le="` + le + `"} 1` + "\n"
	}
	want += `http_request_duration_seconds_sum{route="GET /things"} 0.02` + "\n" +
		`http_request_duration_seconds_count{route="GET /things"} 1` + "\n"
	require.Equal(t, want, scrape(m))
}

func TestMetrics_LabelIsEscaped(t *testing.T) {
	m := &httpx.Metrics{}
	mux := http.NewServeMux()
	mux.HandleFunc(`GET /a"b\c`, func(http.ResponseWriter, *http.Request) {})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.URL.Path = `/a"b\c`
	m.Count(mux).ServeHTTP(httptest.NewRecorder(), r)
	require.Contains(t, scrape(m), `route="GET /a\"b\\c",status="200"} 1`)
}

func TestMetrics_PathWithAnIDIsOneRoute(t *testing.T) {
	m := &httpx.Metrics{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(http.ResponseWriter, *http.Request) {})
	for _, path := range []string{"/things/one", "/things/two"} {
		m.Count(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	out := scrape(m)
	require.Contains(t, out, `http_requests_total{route="GET /things/{id}",status="200"} 2`)
	require.NotContains(t, out, "one")
}

func TestMetrics_StreamReachesTheCaller(t *testing.T) {
	m := &httpx.Metrics{}
	read := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		// The answer stays open until the caller has the first line.
		<-read
		_, _ = io.WriteString(w, "second\n")
	})
	server := httptest.NewServer(m.Count(mux))
	defer server.Close()
	res, err := http.Get(server.URL + "/stream")
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	lines := bufio.NewReader(res.Body)
	first, err := lines.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "first\n", first)
	close(read)
	rest, err := io.ReadAll(lines)
	require.NoError(t, err)
	require.Equal(t, "second\n", string(rest))
}

func TestMetrics_Gauge(t *testing.T) {
	m := &httpx.Metrics{}
	value := 3.0
	m.Gauge("things_waiting", func() float64 { return value })
	require.Contains(t, scrape(m), "# TYPE things_waiting gauge\nthings_waiting 3\n")
	value = 4
	require.True(t, strings.HasSuffix(scrape(m), "things_waiting 4\n"))
	require.Panics(t, func() { m.Gauge("things_waiting", func() float64 { return 0 }) })
	require.Panics(t, func() { m.Gauge("not a name", func() float64 { return 0 }) })
}
