package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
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

const (
	idemLife    = 24 * time.Hour
	idemMaxBody = 64 << 10
)

type idemEntry struct {
	State    string      `json:"state"`
	BodyHash string      `json:"body_hash"`
	Status   int         `json:"status,omitempty"`
	Header   http.Header `json:"header,omitempty"`
	Body     []byte      `json:"body,omitempty"`
}

// Idempotency answers a repeated request that carries the same Idempotency-Key with the first answer. With a
// Counter, that one reads the body of such a request; only the first that is not nil counts.
func (l Limits) Idempotency(maxBody int64, count ...Counter) func(http.Handler) http.Handler {
	if maxBody <= 0 {
		maxBody = MaxBody
	}
	read := Counter(readBody)
	if len(count) > 0 && count[0] != nil {
		read = count[0]
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("Idempotency-Key")) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			if err := l.idempotent(w, r, next, maxBody, read); err != nil {
				WriteError(w, r, err)
			}
		})
	}
}

// readBody is the Counter of a route that counts nothing.
func readBody(_ http.ResponseWriter, r *http.Request, most int64) ([]byte, *http.Request, func(), error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	if err != nil {
		return nil, nil, nil, errs.New("invalid_request")
	}
	return body, r, func() {}, nil
}

func (l Limits) idempotent(w http.ResponseWriter, r *http.Request, next http.Handler, maxBody int64, read Counter) error {
	key := r.Header.Get("Idempotency-Key")
	if len(key) < 1 || len(key) > 128 || strings.ContainsFunc(key, func(c rune) bool { return c < '!' || c > '~' }) {
		return Invalid("Idempotency-Key")
	}
	body, r, end, err := read(w, r, maxBody)
	if err != nil {
		return err
	}
	defer end()
	if int64(len(body)) > maxBody {
		return errs.New("invalid_request", map[string]any{"max_bytes": maxBody})
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	c, who := l.subject(r)
	// An application and the user's own pages do not share answers.
	if c.App != "" {
		who += "+" + c.App
	}
	place := cache.Key(l.Product, "idem", who, hash([]byte(key)))
	// The route is part of what must be the same: one key used on two routes is a conflict, not an answer.
	sum := hash([]byte(r.Method+" "+r.URL.RequestURI()+"\n"), body)
	running, err := json.Marshal(idemEntry{State: "running", BodyHash: sum})
	if err != nil {
		return err
	}
	first, err := l.Cache.SetNX(r.Context(), place, string(running), idemLife)
	if err != nil {
		return err
	}
	if !first {
		return l.replay(w, r, place, sum)
	}

	// The caller may be gone by now; the entry must be settled all the same.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Hour)
	defer cancel()
	rec := &keeper{recorder: recorder{ResponseWriter: w}}
	settled := false
	defer func() {
		if !settled { // the handler panicked
			_ = l.Cache.Del(ctx, place)
		}
	}()
	next.ServeHTTP(rec, r)
	settled = true
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	if status >= 500 || status == http.StatusTooManyRequests || status == StatusCallerLeft {
		_ = l.Cache.Del(ctx, place)
		return nil
	}
	e := idemEntry{State: "done", BodyHash: sum, Status: status, Header: http.Header{}, Body: rec.kept.Bytes()}
	for name, v := range w.Header() {
		if name != http.CanonicalHeaderKey(requestHeader) && name != "Set-Cookie" && name != "Date" {
			e.Header[name] = v
		}
	}
	if rec.tooLarge {
		e.Body = nil
		e.Header = http.Header{}
		if v := w.Header().Get("Location"); v != "" {
			e.Header.Set("Location", v)
		}
	}
	done, err := json.Marshal(e)
	if err == nil {
		err = l.Cache.Set(ctx, place, string(done), idemLife)
	}
	if err != nil {
		logx.Event(ctx, "idempotency.not_kept", logx.ErrorKind("cache"))
	}
	return nil
}

func (l Limits) replay(w http.ResponseWriter, r *http.Request, place, sum string) error {
	inProgress := errs.New("idempotency_conflict", map[string]any{"reason": "in_progress"})
	raw, ok, err := l.Cache.Get(r.Context(), place)
	if err != nil {
		return err
	}
	if !ok { // the first request failed between our two looks
		return inProgress
	}
	var e idemEntry
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		return err
	}
	if e.BodyHash != sum {
		return errs.New("idempotency_conflict")
	}
	if e.State != "done" {
		return inProgress
	}
	for name, v := range e.Header {
		w.Header()[name] = v
	}
	w.WriteHeader(e.Status)
	_, _ = w.Write(e.Body)
	return nil
}

func hash(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// keeper keeps a copy of the answer while it is sent.
type keeper struct {
	recorder
	kept     bytes.Buffer
	tooLarge bool
}

func (k *keeper) Write(b []byte) (int, error) {
	if !k.tooLarge {
		if k.kept.Len()+len(b) > idemMaxBody {
			k.tooLarge = true
			k.kept.Reset()
		} else {
			k.kept.Write(b)
		}
	}
	return k.recorder.Write(b)
}
