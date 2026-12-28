package httpx

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

const requestHeader = "odin-request-id"

type requestKey struct{}

// RequestID returns the id of the request, or an empty string before WithRequestID ran.
func RequestID(r *http.Request) string {
	id, _ := r.Context().Value(requestKey{}).(string)
	return id
}

// WithRequestID reads the request's id, or makes one, and puts it on the answer.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(requestHeader)
		if !ids.Valid(id, "rqs") {
			id = ids.New("rqs")
		}
		w.Header().Set(requestHeader, id)
		ctx := logx.WithRequestID(context.WithValue(r.Context(), requestKey{}, id), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// recorder counts what is written and remembers the status.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *recorder) WriteHeader(s int) {
	if w.status == 0 && s >= 200 {
		w.status = s
	}
	w.ResponseWriter.WriteHeader(s)
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection, for streams.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Begun tells whether the answer has begun.
func (w *recorder) Begun() bool { return w.status != 0 }

// Recover turns a panic into internal_error.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			logx.Event(r.Context(), "handler.panicked", logx.ErrorKind("panic"))
			if rec.Begun() {
				panic(http.ErrAbortHandler) // the answer is cut off, not ended as if it were whole
			}
			// The id was put on the answer by WithRequestID, which runs after this.
			errs.Write(rec, errs.New("internal_error"), rec.Header().Get(requestHeader))
		}()
		next.ServeHTTP(rec, r)
	})
}

// CallerInfo says who is calling, for the log, the rate limits and the idempotency answers.
type CallerInfo struct {
	Kind    string // anonymous, user, key or internal
	Subject string // the user's id, the key's id, or both; empty for an anonymous caller
	Key     string // the key's id, if the caller is a key
	App     string // the client's id, if another application calls with the user's token
}

type callerSlot struct{ kind string }
type callerSlotKey struct{}

// SetCallerKind tells the request's log line who called. The credential check, which runs after Log, calls it.
func SetCallerKind(ctx context.Context, kind string) {
	if s, ok := ctx.Value(callerSlotKey{}).(*callerSlot); ok {
		s.kind = kind
	}
}

// Log writes one line per request. route is the pattern, never the path.
func Log(route string, c clock.Clock) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := c.Now()
			rec := &recorder{ResponseWriter: w}
			slot := &callerSlot{kind: "anonymous"}
			r = r.WithContext(context.WithValue(r.Context(), callerSlotKey{}, slot))
			whole := false
			defer func() {
				status := rec.status
				if status == 0 {
					status = http.StatusOK
					if !whole {
						status = http.StatusInternalServerError
					}
				}
				logx.Request(r.Context(), logx.Route(route), logx.Caller(slot.kind), logx.Status(status),
					logx.Duration(c.Now().Sub(start)), logx.BytesIn(max(r.ContentLength, 0)), logx.BytesOut(rec.bytes))
			}()
			next.ServeHTTP(rec, r)
			whole = true
		})
	}
}

// Installed answers not_installed until the installation is set up. state reads the published entry odin:install.
func Installed(state func(ctx context.Context) (string, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s, err := state(r.Context())
			if err == nil && s != "installed" {
				err = errs.New("not_installed")
			}
			if err != nil {
				WriteError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CheckOrigin is for a route that a browser calls with a cookie: the request must come from the base address. A program
// that is no browser, such as an app with its own screens, sends no Origin. It passes if it sends no cookie either: then
// there is no sign-in of a browser that another page could use.
func CheckOrigin(base string) func(http.Handler) http.Handler {
	want := origin(base)
	if want == "" {
		panic("httpx: the base address is not an address")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := r.Header.Values("Origin")
			reads := r.Method == http.MethodGet || r.Method == http.MethodHead
			ok := len(got) == 1 && origin(got[0]) == want
			if len(got) == 0 && (reads || !fromBrowser(r)) { // a browser sends no Origin when it opens a page
				ok = true
			}
			if !ok {
				WriteError(w, r, errs.New("forbidden"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// fromBrowser says whether a request may come from a browser: it has a cookie, or a header that only browsers write and
// that no page can take away.
func fromBrowser(r *http.Request) bool {
	return len(r.Header.Values("Cookie")) > 0 || len(r.Header.Values("Sec-Fetch-Site")) > 0
}

func origin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Host)
	host = strings.TrimSuffix(host, map[string]string{"http": ":80", "https": ":443"}[u.Scheme])
	return u.Scheme + "://" + host
}

// ClientAddress returns the caller's network address. proxies is how many proxies stand before the service;
// each adds one address at the end of X-Forwarded-For, and what stands before those was written by the caller.
func ClientAddress(r *http.Request, proxies int) string {
	direct := r.RemoteAddr
	if h, _, err := net.SplitHostPort(direct); err == nil {
		direct = h
	}
	if proxies <= 0 {
		return direct
	}
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	if len(parts) < proxies {
		return direct
	}
	ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-proxies]))
	if ip == nil {
		return direct
	}
	return ip.String()
}

// Limits is what the rate limits and the idempotency answers need.
type Limits struct {
	Product string
	Cache   cache.Client
	Clock   clock.Clock
	Proxies int
	Caller  func(ctx context.Context) CallerInfo
	// Keys keeps each Idempotency-Key in the service's database too; nil leaves it to the cache alone.
	Keys KeyStore
}

func (l Limits) subject(r *http.Request) (CallerInfo, string) {
	c := l.Caller(r.Context())
	if c.Subject == "" {
		return c, "addr_" + ClientAddress(r, l.Proxies)
	}
	return c, c.Subject
}

// counted returns what a rate limit counts. A key is one caller whoever it acts for: the user it names is the
// caller's own choice. An IPv6 network is one caller too, because one machine has all the addresses of its /64.
func (l Limits) counted(r *http.Request) (CallerInfo, string) {
	c, who := l.subject(r)
	if c.Key != "" {
		return c, c.Key
	}
	if c.Subject == "" {
		if ip, err := netip.ParseAddr(ClientAddress(r, l.Proxies)); err == nil && ip.Is6() && !ip.Is4In6() {
			if net, err := ip.WithZone("").Prefix(64); err == nil {
				who = "addr_" + net.Addr().String()
			}
		}
	}
	return c, who
}

// Default limits for one minute.
const (
	RatePerCaller  = 600
	RatePerAddress = 60
)

// RateLimit counts requests in windows of one minute. perMinute 0 means the defaults.
func (l Limits) RateLimit(scope string, perMinute int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, who := l.counted(r)
			if c.Kind == "internal" {
				next.ServeHTTP(w, r)
				return
			}
			limit := perMinute
			if limit <= 0 {
				limit = RatePerCaller
				if c.Subject == "" {
					limit = RatePerAddress
				}
			}
			now := l.Clock.Now().Unix()
			n, err := l.Cache.Incr(r.Context(), cache.Key(l.Product, "rate", scope, who, strconv.FormatInt(now/60, 10)), 2*time.Minute)
			if err == nil && n > int64(limit) {
				err = errs.New("rate_limited", map[string]any{"retry_after": int(60 - now%60)})
			}
			if err != nil {
				WriteError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
