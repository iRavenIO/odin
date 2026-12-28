# pkg/httpx

The conventions every route follows: the form of an answer, of an error and of a list, and the middleware before a handler.

| File | What it does |
|---|---|
| `httpx.go` | `HandlerFunc`, `Decode`, `JSON`, `Invalid`, pages and cursors, `Chain` |
| `middleware.go` | Recover, request id, log, installed, origin, rate limits |
| `idempotency.go` | A repeated request with the same `Idempotency-Key` |
| `options.go` | What a route may ask for: `Idempotent`, `ShownOnce`, `Cookie`, `Rate`, `OpenDuringInstall`, `Body`, `CountBody`, `OtherOrigins` |
| `origins.go` | scripts of other origins: the published list, the preflight and the headers |
| `metrics.go` | `Metrics`: the answer of `/metrics` in the Prometheus text form. `Split` adds a counter with one label of fixed words |

## Use

```go
func create(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name string `json:"name"`
	}
	if err := httpx.Decode(r, &in, 4096); err != nil {
		return err
	}
	if in.Name == "" {
		return httpx.Invalid("name")
	}
	return httpx.JSON(w, http.StatusCreated, in)
}
```

Routes are registered with `pkg/authz`, which puts the middleware in order.

A route is closed to scripts of other origins. To open one, register it with `httpx.OtherOrigins()`; the router adds the preflight. A route with a cookie, of the installer or of the panel is never opened. The headers a script may send and read are one list in `origins.go`; no route has its own.

## Depends on

`pkg/cache`, `pkg/clock`, `pkg/errs`, `pkg/ids`, `pkg/logx`. Every service uses it.

## Rules

- A handler returns its error and never writes it. An unknown error becomes `internal_error`.
- `Decode` refuses unknown fields.
- A list takes `cursor` and `limit` (50, at most 200).
- The limits for one minute are 600 per caller and 60 per address.
- A request with `Idempotency-Key` gets the first answer again for 24 hours. The cache keeps it. With `Limits.Keys` the database keeps it instead, and the cache says only that there is one: see [`pkg/once`](../once/README.md).
- A request that broke off holds its key for one more minute. After that a repeat runs again.
- Logs and metrics name the route pattern, never the path.

## Test

```sh
go test ./pkg/httpx
```
