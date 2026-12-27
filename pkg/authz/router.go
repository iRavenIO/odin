package authz

import (
	"context"
	"net/http"
	"strings"

	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/httpx"
)

// Deps is what the middleware of every route needs.
type Deps struct {
	httpx.Limits
	BaseURL string
	// InstallState reads the state of the published entry odin:install.
	InstallState func(ctx context.Context) (string, error)
	Verifier     *credential.Verifier
}

// Route is a registered route, as the test of the route description sees it.
type Route struct {
	Pattern string
	Rule    Rule
	httpx.RouteOptions
}

// Router registers routes, each with its one rule, behind the same middleware in the same order.
type Router struct {
	deps     Deps
	public   *http.ServeMux
	internal *http.ServeMux
	routes   []Route
	origins  *httpx.Origins
	// The methods opened to other origins, by path.
	opened map[string]*[]string
}

// NewRouter makes an empty Router.
func NewRouter(d Deps) *Router {
	d.Caller = credential.Info
	rt := &Router{deps: d, public: http.NewServeMux(), internal: http.NewServeMux(),
		origins: &httpx.Origins{Cache: d.Cache, Clock: d.Clock}, opened: map[string]*[]string{}}
	for _, m := range []*http.ServeMux{rt.public, rt.internal} {
		m.Handle("/", httpx.Chain(httpx.Handle(httpx.NotFound), httpx.Recover, httpx.WithRequestID, httpx.Log("none", d.Clock)))
	}
	return rt
}

// Handle registers a route. pattern is a method and a path: "GET /heimdall/v1/users/{id}".
func (rt *Router) Handle(pattern string, h httpx.HandlerFunc, rule Rule, opts ...httpx.Option) {
	if method, path, ok := strings.Cut(pattern, " "); !ok || method == "" || !strings.HasPrefix(path, "/") {
		panic("authz: a pattern is a method and a path: " + pattern)
	}
	o := httpx.Options(opts...)
	m := []func(http.Handler) http.Handler{httpx.Recover, httpx.WithRequestID, httpx.Log(pattern, rt.deps.Clock)}
	if !o.OpenDuringInstall {
		m = append(m, httpx.Installed(rt.deps.InstallState))
	}
	m = append(m, rt.deps.Verifier.Middleware, rt.deps.RateLimit(o.RateScope, o.RatePerMinute))
	if o.Cookie {
		m = append(m, httpx.CheckOrigin(rt.deps.BaseURL))
	}
	// An answer kept for a caller is given again only if that caller may still call the route.
	m = append(m, Require(rule))
	if o.Idempotent {
		m = append(m, rt.deps.Idempotency(o.MaxBody, o.CountBody))
	}
	mux := rt.public
	if rule.Internal {
		mux = rt.internal
	}
	if o.OtherOrigins {
		if o.Cookie || rule.Internal {
			panic("authz: a route with a cookie or an internal one is not opened to other origins: " + pattern)
		}
		m = append([]func(http.Handler) http.Handler{rt.origins.CrossOrigin}, m...)
		rt.preflight(pattern)
	}
	mux.Handle(pattern, httpx.Chain(httpx.Handle(h), m...))
	rt.routes = append(rt.routes, Route{pattern, rule, o})
}

// preflight answers OPTIONS of a path that has a route opened to other origins.
func (rt *Router) preflight(pattern string) {
	method, path, _ := strings.Cut(pattern, " ")
	methods := rt.opened[path]
	if methods == nil {
		methods = new([]string)
		rt.opened[path] = methods
		rt.public.Handle("OPTIONS "+path, httpx.Chain(rt.origins.Preflight(func() []string { return *methods }),
			httpx.Recover, httpx.WithRequestID, httpx.Log("OPTIONS "+path, rt.deps.Clock)))
	}
	*methods = append(*methods, method)
}

// Public serves every route that is not internal.
func (rt *Router) Public() http.Handler { return rt.public }

// Internal serves the routes marked internal, for the port the entry never exposes.
func (rt *Router) Internal() http.Handler { return rt.internal }

// Routes lists what was registered.
func (rt *Router) Routes() []Route { return rt.routes }
