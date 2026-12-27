package httpx

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/clock"
)

// The upper bounds, in seconds, of the histogram of durations.
var bounds = [...]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

var metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

type series struct {
	statuses map[int]uint64
	within   [len(bounds)]uint64
	count    uint64
	seconds  float64
}

// Metrics is what a service tells about itself at /metrics on its internal port:
// requests by route and status, durations by route, and the gauges a product registers. A route is the pattern
// it was registered with, never the path, which a caller chooses. The zero value is ready to use.
type Metrics struct {
	// Clock times the requests; nil is the system's.
	Clock clock.Clock

	mu     sync.Mutex
	routes map[string]*series
	gauges map[string]func() float64
	split  map[string]split
}

type split struct {
	label string
	read  func() map[string]float64
}

// Split registers a counter that is divided by one label. The name, the label and the label's values are fixed
// words of the program, never something a caller or a message chose.
func (m *Metrics) Split(name, label string, read func() map[string]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, twice := m.split[name]; twice || !metricName.MatchString(name) || !metricName.MatchString(label) ||
		strings.HasPrefix(name, "http_request") {
		panic("httpx: a counter needs a name of its own: " + name)
	}
	if m.split == nil {
		m.split = map[string]split{}
	}
	m.split[name] = split{label, read}
}

// Gauge registers a number that is read each time the metrics are. The name is a fixed word of the program:
// a bad one, or one registered twice, is a fault of the program and panics.
func (m *Metrics) Gauge(name string, read func() float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, twice := m.gauges[name]; twice || !metricName.MatchString(name) || strings.HasPrefix(name, "http_request") {
		panic("httpx: a gauge needs a name of its own: " + name)
	}
	if m.gauges == nil {
		m.gauges = map[string]func() float64{}
	}
	m.gauges[name] = read
}

func (m *Metrics) now() time.Time {
	if m.Clock != nil {
		return m.Clock.Now()
	}
	return clock.System{}.Now()
}

type counted struct {
	http.ResponseWriter
	status int
}

func (w *counted) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *counted) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the writer below, for streams.
func (w *counted) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Count counts every request that next serves. next is a ServeMux, or passes its request on to one unchanged,
// because the mux writes the matched pattern into the request.
func (m *Metrics) Count(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		began := m.now()
		rec := &counted{ResponseWriter: w}
		whole := false
		defer func() {
			status := rec.status
			if status == 0 {
				status = http.StatusOK
				if !whole {
					status = http.StatusInternalServerError
				}
			}
			route := r.Pattern
			if route == "" {
				route = "none"
			}
			m.add(route, status, m.now().Sub(began).Seconds())
		}()
		next.ServeHTTP(rec, r)
		whole = true
	})
}

func (m *Metrics) add(route string, status int, seconds float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routes == nil {
		m.routes = map[string]*series{}
	}
	s := m.routes[route]
	if s == nil {
		s = &series{statuses: map[int]uint64{}}
		m.routes[route] = s
	}
	s.statuses[status]++
	s.count++
	s.seconds += seconds
	for i, b := range bounds {
		if seconds <= b {
			s.within[i]++
		}
	}
}

// The three characters the text format escapes in the value of a label.
var labelEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// ServeHTTP writes the Prometheus text format.
func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	var out strings.Builder
	m.mu.Lock()
	routes := slices.Sorted(maps.Keys(m.routes))
	out.WriteString("# TYPE http_requests_total counter\n")
	for _, route := range routes {
		s := m.routes[route]
		for _, status := range slices.Sorted(maps.Keys(s.statuses)) {
			fmt.Fprintf(&out, "http_requests_total{route=\"%s\",status=\"%d\"} %d\n", labelEscape.Replace(route), status, s.statuses[status])
		}
	}
	out.WriteString("# TYPE http_request_duration_seconds histogram\n")
	for _, route := range routes {
		s, label := m.routes[route], labelEscape.Replace(route)
		for i, b := range bounds {
			fmt.Fprintf(&out, "http_request_duration_seconds_bucket{route=\"%s\",le=\"%s\"} %d\n", label,
				strconv.FormatFloat(b, 'g', -1, 64), s.within[i])
		}
		fmt.Fprintf(&out, "http_request_duration_seconds_bucket{route=\"%s\",le=\"+Inf\"} %d\n", label, s.count)
		fmt.Fprintf(&out, "http_request_duration_seconds_sum{route=\"%s\"} %g\n", label, s.seconds)
		fmt.Fprintf(&out, "http_request_duration_seconds_count{route=\"%s\"} %d\n", label, s.count)
	}
	gauges, splits := maps.Clone(m.gauges), maps.Clone(m.split)
	m.mu.Unlock()
	// A gauge is read outside the lock: its function may take one of its own.
	for _, name := range slices.Sorted(maps.Keys(gauges)) {
		fmt.Fprintf(&out, "# TYPE %s gauge\n%s %g\n", name, name, gauges[name]())
	}
	for _, name := range slices.Sorted(maps.Keys(splits)) {
		fmt.Fprintf(&out, "# TYPE %s counter\n", name)
		values := splits[name].read()
		for _, v := range slices.Sorted(maps.Keys(values)) {
			fmt.Fprintf(&out, "%s{%s=\"%s\"} %g\n", name, splits[name].label, v, values[v])
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = io.WriteString(w, out.String())
}
