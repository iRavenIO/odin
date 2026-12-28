package httpx

import (
	"net/http"

	"github.com/iRavenIO/odin/pkg/errs"
)

// RouteOptions is what a route may ask for beside its rule.
type RouteOptions struct {
	Idempotent        bool
	ShownOnce         bool
	OpenDuringInstall bool
	Cookie            bool
	OtherOrigins      bool
	RateScope         string
	RatePerMinute     int
	MaxBody           int64
	CountBody         Counter
}

// Option changes one of the RouteOptions.
type Option func(*RouteOptions)

// Options gathers a route's options.
func Options(opts ...Option) RouteOptions {
	o := RouteOptions{RateScope: "all", MaxBody: MaxBody}
	for _, f := range opts {
		f(&o)
	}
	return o
}

// Idempotent makes the route honour the header Idempotency-Key.
func Idempotent() Option { return func(o *RouteOptions) { o.Idempotent = true } }

// ShownOnce is for an idempotent route whose answer holds a secret: a good answer is not kept. A repeat is told so, with
// the id of what was made if the handler named it to once.Made.
func ShownOnce() Option { return func(o *RouteOptions) { o.ShownOnce = true } }

// OpenDuringInstall leaves the route open while the installation is not set up.
func OpenDuringInstall() Option { return func(o *RouteOptions) { o.OpenDuringInstall = true } }

// Cookie is for a route that a browser calls with a cookie: its Origin is checked.
func Cookie() Option { return func(o *RouteOptions) { o.Cookie = true } }

// OtherOrigins opens the route to scripts of the origins that the clients of the installation list. Without it
// a route is closed to them. Never for a route that lives by a cookie, or of the installer or the panel.
func OtherOrigins() Option { return func(o *RouteOptions) { o.OtherOrigins = true } }

// Rate gives the route a limit of its own, counted under scope.
func Rate(scope string, perMinute int) Option {
	return func(o *RouteOptions) { o.RateScope, o.RatePerMinute = scope, perMinute }
}

// Body sets the largest body an idempotent route takes.
func Body(max int64) Option { return func(o *RouteOptions) { o.MaxBody = max } }

// Counter reads the body of a request, at most most bytes, for a service that counts the memory of bodies. It
// gives the bytes, the request to go on with and what to call when that request is done, which is not nil. After an
// error it holds nothing and nothing more is called.
type Counter func(w http.ResponseWriter, r *http.Request, most int64) ([]byte, *http.Request, func(), error)

// CountBody has f read the body of an idempotent route when a request carries an Idempotency-Key: nothing reads
// it before f does. What f gives to call at the end is called exactly once, also after a replay or a panic. A
// request without the header does not come to f.
func CountBody(f Counter) Option { return func(o *RouteOptions) { o.CountBody = f } }

// NotFound answers not_found.
func NotFound(http.ResponseWriter, *http.Request) error { return errs.New("not_found") }
