package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

const (
	idemLife    = 24 * time.Hour
	idemMaxBody = 64 << 10
	// idemClaim is how long a request holds its key without a sign of life, and idemRenew how often it gives one.
	idemClaim = time.Minute
	idemRenew = 20 * time.Second
	// idemStore is the time that each store gets for a renewal and at the end, so that one that hangs takes nothing from
	// the other.
	idemStore = 5 * time.Second
	// idemMark is how long the cache says of a finished request that its answer is with Keys. It is only for a copy of a
	// release that asks nobody but the cache, and long enough for the time in which such a copy runs beside a new one.
	idemMark = time.Hour
)

// ticks gives the times at which a running request renews its claim.
var ticks = func() (<-chan time.Time, func()) {
	t := time.NewTicker(idemRenew)
	return t.C, t.Stop
}

// KeyStore keeps Idempotency-Keys in a database, where a loss of the cache does not reach them. *once.Keeper is one.
type KeyStore interface {
	// Take claims a key for one run of the handler. It gives the answer that is kept, or the claim, or the error
	// idempotency_conflict. Without a Renew the claim ends after claim, and the key is forgotten after life.
	Take(ctx context.Context, k RequestKey, claim, life time.Duration) (Claim, *Answer, error)
}

// RequestKey is a key as a KeyStore gets it. Every part is a SHA-256 in hex.
type RequestKey struct {
	// Place is of the caller and the key, User of the user's id, and empty without a user.
	Place, User string
	// Request is of the method, the address and the body.
	Request string
}

// Claim is a key that is held by one run of the handler.
type Claim interface {
	// Context is what the handler runs with.
	Context(ctx context.Context) context.Context
	Renew(ctx context.Context, claim time.Duration) error
	// Keep ends the claim with an answer, and tells whether the claim was still this run's: if not, nothing is kept.
	// Free ends it without an answer, and the next request may take the key.
	Keep(ctx context.Context, a Answer, life time.Duration) (held bool, err error)
	Free(ctx context.Context) error
	// Made is the id of the thing that the handler made, if it named one.
	Made() string
}

// Answer is a first answer as it is kept.
type Answer struct {
	Status int         `json:"status,omitempty"`
	Header http.Header `json:"header,omitempty"`
	Body   []byte      `json:"body,omitempty"`
	// Withheld says that the answer was shown once and is not kept. Made is the id of what it told of.
	Withheld bool   `json:"withheld,omitempty"`
	Made     string `json:"made,omitempty"`
}

func (a Answer) write(w http.ResponseWriter) error {
	if a.Withheld {
		return AnswerShown(a.Made)
	}
	for name, v := range a.Header {
		w.Header()[name] = v
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
	return nil
}

type idemEntry struct {
	State    string `json:"state"`
	BodyHash string `json:"body_hash"`
	Run      string `json:"run,omitempty"`
	// Stored says that the request is over and Keys knows of its answer, or of what it made. The state stays running: a copy of a release before
	// knows nothing of Stored, and must neither run the request again nor look for an answer here.
	Stored bool `json:"stored,omitempty"`
	Answer
}

// UserHash is the User of a RequestKey.
func UserHash(user string) string { return hash([]byte(user)) }

// InProgress is the answer to a repeat while the first request still runs.
func InProgress() error {
	return errs.New("idempotency_conflict", map[string]any{"reason": "in_progress"})
}

// AnswerShown is the answer to a repeat on a route with ShownOnce: what was made has this id, and its secret is gone.
func AnswerShown(id string) error {
	d := map[string]any{"reason": "answer_shown_once"}
	if id != "" {
		d["id"] = id
	}
	return errs.New("idempotency_conflict", d)
}

// Idempotency answers a repeated request that carries the same Idempotency-Key with the first answer. With a
// Counter, that one reads the body of such a request; only the first that is not nil counts.
func (l Limits) Idempotency(maxBody int64, count ...Counter) func(http.Handler) http.Handler {
	o := RouteOptions{MaxBody: maxBody}
	if len(count) > 0 {
		o.CountBody = count[0]
	}
	return l.IdempotencyOf(o)
}

// IdempotencyOf is Idempotency for a route with these options.
func (l Limits) IdempotencyOf(o RouteOptions) func(http.Handler) http.Handler {
	if o.MaxBody <= 0 {
		o.MaxBody = MaxBody
	}
	if o.CountBody == nil {
		o.CountBody = readBody
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("Idempotency-Key")) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			if err := l.idempotent(w, r, next, o); err != nil {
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

func (l Limits) idempotent(w http.ResponseWriter, r *http.Request, next http.Handler, o RouteOptions) error {
	key := r.Header.Get("Idempotency-Key")
	if len(key) < 1 || len(key) > 128 || strings.ContainsFunc(key, func(c rune) bool { return c < '!' || c > '~' }) {
		return Invalid("Idempotency-Key")
	}
	body, r, end, err := o.CountBody(w, r, o.MaxBody)
	if err != nil {
		return err
	}
	defer end()
	if int64(len(body)) > o.MaxBody {
		return errs.New("invalid_request", map[string]any{"max_bytes": o.MaxBody})
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	c, who := l.subject(r)
	// An application and the user's own pages do not share answers.
	if c.App != "" {
		who += "+" + c.App
	}
	// The route is part of what must be the same: one key used on two routes is a conflict, not an answer.
	sum := hash([]byte(r.Method+" "+r.URL.RequestURI()+"\n"), body)
	// The cache is asked first, also with Keys: a copy of the release before knows only the cache.
	run := &idemRun{Limits: l, place: cache.Key(l.Product, "idem", who, hash([]byte(key))),
		entry: idemEntry{State: "running", BodyHash: sum, Run: ids.New("run")}}
	running, err := json.Marshal(run.entry)
	if err != nil {
		return err
	}
	run.running = string(running)
	first, err := l.Cache.SetNX(r.Context(), run.place, run.running, idemClaim)
	if err != nil {
		return err
	}
	var stored string
	if !first {
		if stored, err = l.replay(w, r, run.place, sum); err != nil || stored == "" {
			return err
		}
	}
	if l.Keys != nil {
		k := RequestKey{Place: hash([]byte(who + "\n" + key)), Request: sum}
		if user := strings.TrimPrefix(strings.TrimPrefix(c.Subject, c.Key), "+"); user != "" {
			k.User = UserHash(user)
		}
		claim, kept, err := l.Keys.Take(r.Context(), k, idemClaim, idemLife)
		if err != nil || kept != nil {
			run.settle(r.Context(), nil)
			if err != nil {
				return err
			}
			return kept.write(w)
		}
		run.claim = claim
		if stored != "" {
			// The answer was forgotten or never kept. The cache has to say again that the key is held, and to begin the hour of
			// the entry anew when this run ends.
			held, err := run.hold(r.Context(), stored)
			if err != nil || !held {
				run.settle(r.Context(), nil)
				return or(err, InProgress())
			}
		}
		r = r.WithContext(claim.Context(r.Context()))
	}

	rec := &keeper{recorder: recorder{ResponseWriter: w}}
	var answer *Answer
	stop := run.renew(r.Context())
	defer func() { // also when the handler panicked
		stop()
		run.settle(r.Context(), answer)
	}()
	next.ServeHTTP(rec, r)
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	if status >= 500 || status == http.StatusTooManyRequests || status == StatusCallerLeft {
		return nil
	}
	answer = &Answer{Status: status, Header: http.Header{}, Body: rec.kept.Bytes()}
	if o.ShownOnce && status < 300 {
		// The status is for a copy of the release before, which knows nothing of Withheld.
		*answer = Answer{Status: http.StatusConflict, Withheld: true}
		if run.claim != nil {
			answer.Made = run.claim.Made()
		}
		return nil
	}
	for name, v := range w.Header() {
		if name != http.CanonicalHeaderKey(requestHeader) && name != "Set-Cookie" && name != "Date" {
			answer.Header[name] = v
		}
	}
	if rec.tooLarge {
		answer.Body = nil
		answer.Header = http.Header{}
		if v := w.Header().Get("Location"); v != "" {
			answer.Header.Set("Location", v)
		}
	}
	return nil
}

// idemRun is one run of a handler that holds a key.
type idemRun struct {
	Limits
	place string
	entry idemEntry
	// running is the entry as it stands in the cache while the key is this run's.
	running string
	claim   Claim
}

func or(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// hold puts the entry of this run into the place of the entry stored, which can be over by now.
func (n *idemRun) hold(ctx context.Context, stored string) (bool, error) {
	if held, err := cache.SetIf(ctx, n.Cache, n.place, stored, n.running, idemClaim); err != nil || held {
		return held, err
	}
	return n.Cache.SetNX(ctx, n.place, n.running, idemClaim)
}

// within gives one call of a store its time.
func within(ctx context.Context, call func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, idemStore)
	defer cancel()
	return call(ctx)
}

// renew keeps the key held until the function it gives is called.
func (n *idemRun) renew(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	tick, stop := ticks()
	var all sync.WaitGroup
	all.Go(func() {
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick:
			}
			err := within(ctx, func(ctx context.Context) error {
				_, err := cache.SetIf(ctx, n.Cache, n.place, n.running, n.running, idemClaim)
				return err
			})
			if n.claim != nil {
				if again := within(ctx, func(ctx context.Context) error { return n.claim.Renew(ctx, idemClaim) }); again != nil {
					err = again
				}
			}
			if err != nil && ctx.Err() == nil {
				logx.Event(ctx, "idempotency.not_renewed", logx.ErrorKind("store"))
			}
		}
	})
	return func() { cancel(); all.Wait() }
}

// settle keeps the answer, or frees the key without one. The caller may be gone by now; it is done all the same.
func (n *idemRun) settle(ctx context.Context, a *Answer) {
	ctx = context.WithoutCancel(ctx)
	held := true
	var err error
	switch {
	case n.claim == nil:
	case a == nil:
		err = within(ctx, n.claim.Free)
	default:
		err = within(ctx, func(ctx context.Context) (err error) {
			held, err = n.claim.Keep(ctx, *a, idemLife)
			return err
		})
		if err != nil {
			held = false
		} else if !held {
			a = nil // another run has the key, and its answer is the one that counts
		}
	}
	if again := within(ctx, func(ctx context.Context) error { return n.settleCache(ctx, a, held) }); again != nil {
		err = again
	}
	if err != nil {
		logx.Event(ctx, "idempotency.not_kept", logx.ErrorKind("store"))
	}
}

// settleCache touches the entry of no other run. Where there is none, it writes the answer only if the key is held:
// otherwise another run may have ended with an answer that the cache lost. With Keys the answer itself is only there, so
// that Keys can forget it.
func (n *idemRun) settleCache(ctx context.Context, a *Answer, held bool) error {
	made := n.claim != nil && n.claim.Made() != ""
	if a == nil && !made {
		_, err := cache.DelIf(ctx, n.Cache, n.place, n.running)
		return err
	}
	// A thing without an answer: the run broke off, or the answer was forgotten. A copy that knows only the cache must not
	// make the thing again.
	held = held && a != nil
	life := idemLife
	if n.claim != nil {
		n.entry.Stored, life = true, idemMark
	} else {
		n.entry.State, n.entry.Answer = "done", *a
	}
	done, err := json.Marshal(n.entry)
	if err != nil {
		return err
	}
	kept, err := cache.SetIf(ctx, n.Cache, n.place, n.running, string(done), life)
	if err != nil || kept || !held {
		return err
	}
	_, err = n.Cache.SetNX(ctx, n.place, string(done), life)
	return err
}

// replay answers a repeat by the entry in the cache. When that says that Keys has the answer, it writes nothing and gives
// the entry.
func (l Limits) replay(w http.ResponseWriter, r *http.Request, place, sum string) (stored string, err error) {
	raw, ok, err := l.Cache.Get(r.Context(), place)
	if err != nil {
		return "", err
	}
	if !ok { // the first request failed between our two looks
		return "", InProgress()
	}
	var e idemEntry
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		return "", err
	}
	if e.Stored && l.Keys != nil {
		return raw, nil
	}
	if e.BodyHash != sum {
		return "", errs.New("idempotency_conflict")
	}
	if e.State != "done" {
		return "", InProgress()
	}
	return "", e.write(w)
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
