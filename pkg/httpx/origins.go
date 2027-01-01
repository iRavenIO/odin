package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/logx"
)

// Scripts of other origins. A route is closed to them unless it is registered
// with OtherOrigins.

// originsMemory is how long the published list is kept: a removed origin is refused within 5 seconds.
const originsMemory = 4 * time.Second

// OriginList is the published record under OriginsKey, written by Heimdall.
type OriginList struct {
	Origins []string `json:"origins"`
}

// OriginsKey is the cache entry with the origins that any client of the installation allows.
func OriginsKey() string { return cache.Key("heimdall", "origins") }

// Origins reads the published list.
type Origins struct {
	Cache cache.Client
	Clock clock.Clock

	mu    sync.Mutex
	list  []string
	until time.Time
}

// Allowed says whether a script of the origin, exactly as a browser sends it, may read answers. A record that
// is missing or cannot be read allows none.
func (o *Origins) Allowed(ctx context.Context, origin string) bool {
	if origin == "" || origin == "null" || origin == "*" {
		return false
	}
	now := o.Clock.Now()
	o.mu.Lock()
	list, fresh := o.list, now.Before(o.until)
	o.mu.Unlock()
	if !fresh {
		var rec OriginList
		value, found, err := o.Cache.Get(ctx, OriginsKey())
		if err == nil && found {
			err = json.Unmarshal([]byte(value), &rec)
		}
		if err != nil {
			logx.Event(ctx, "origins.not_read")
			return false
		}
		list = rec.Origins
		o.mu.Lock()
		o.list, o.until = list, now.Add(originsMemory)
		o.mu.Unlock()
	}
	return slices.Contains(list, origin)
}

// What a script of an allowed origin may send and read. A header by itself gives no right: no cookie is taken,
// and a caller outside a browser can send any. The lists are there so that nothing is opened by accident. No
// header of a provider's key and none that an entry sets about the caller's network belongs in them. Nor does one
// that sets the ceiling of a run: a service bounds a run, not a page.
var (
	sentNames = []string{"authorization", "content-type", "idempotency-key", "odin-user", "odin-policy",
		"odin-model", "odin-provider", "odin-no-fallback", "odin-cache", "odin-trace", "odin-trace-id",
		"odin-parent-id", "odin-session-id", "odin-prompt", "odin-need", "traceparent", "x-client-request-id",
		"user-agent"} // set by a provider's library, and asked for by the browsers that let a script set it
	sentPrefixes = []string{"odin-tag-", "x-stainless-", "anthropic-", "openai-"}
)

// What a preflight may ask for.
const (
	askedNames = 64
	askedBytes = 2048
)

const (
	readHeaders = "odin-request-id, retry-after, odin-call-id, odin-cache, odin-served-model, odin-served-provider, " +
		"odin-need, odin-retry, odin-tried, odin-tried-others, odin-left-out, odin-count-estimated, " +
		"odin-run-ceiling-in-force, odin-run-ceiling-left, odin-run-calls-left"
)

// allow sets the headers of an answer to a request of an allowed origin. There is no
// Access-Control-Allow-Credentials: a browser hands a script no answer to a request with a cookie.
func (o *Origins) allow(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "Origin")
	sent := r.Header.Values("Origin")
	if len(sent) != 1 || !o.Allowed(r.Context(), sent[0]) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", sent[0])
	return true
}

// CrossOrigin is the middleware of a route opened to other origins. It goes before every other one, so that a
// refusal and a fault can be read too.
func (o *Origins) CrossOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.allow(w, r) {
			w.Header().Set("Access-Control-Expose-Headers", readHeaders)
		}
		next.ServeHTTP(w, r)
	})
}

// sent gives, of the headers that a browser asks for, those a script may send. It says false when what was asked
// is not a list of header names in lower case within the limits.
func sent(asked []string) (string, bool) {
	all := strings.Join(asked, ",")
	if all == "" {
		return "", true
	}
	if len(all) > askedBytes || strings.Count(all, ",") >= askedNames {
		return "", false
	}
	var out []string
	for name := range strings.SplitSeq(all, ",") {
		name = strings.Trim(name, " \t")
		if name == "" || strings.ContainsFunc(name, notInName) {
			return "", false
		}
		if slices.Contains(sentNames, name) ||
			slices.ContainsFunc(sentPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
			out = append(out, name)
		}
	}
	return strings.Join(out, ", "), true
}

// notInName says whether a character cannot be in a header name written in lower case (RFC 9110, token).
func notInName(r rune) bool {
	return (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", r)
}

// Preflight answers OPTIONS of a path. methods gives those opened on it. For another method, and for another
// origin, the answer says nothing.
func (o *Origins) Preflight(methods func() []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open := methods()
		headers, ok := sent(r.Header.Values("Access-Control-Request-Headers"))
		if ok && slices.Contains(open, r.Header.Get("Access-Control-Request-Method")) && o.allow(w, r) {
			w.Header().Set("Access-Control-Allow-Methods", strings.Join(open, ", "))
			if headers != "" {
				w.Header().Set("Access-Control-Allow-Headers", headers)
			}
			w.Header().Set("Access-Control-Max-Age", "60")
		}
		w.Header().Set("Vary", "Origin, Access-Control-Request-Headers, Access-Control-Request-Method")
		w.WriteHeader(http.StatusNoContent)
	})
}
