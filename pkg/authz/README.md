# pkg/authz

Registers the routes of a service and decides who may call each one. There is no other check of access.

| File | What it does |
|---|---|
| `authz.go` | `Rule`, `RegisterRole`, `RoleHolds`, `Require` |
| `products.go` | `RegisterProducts` registers the roles of the table in `pkg/product`; `HeldIn` lists what a caller holds in a product |
| `router.go` | `Router`: every route with one rule, behind the same middleware; a route opened with `httpx.OtherOrigins()` also gets its preflight |

## Use

```go
authz.RegisterRole("admin", "demo.thing.read")
rt := authz.NewRouter(authz.Deps{
	Limits:       httpx.Limits{Product: "demo", Cache: c, Clock: clock.System{}, Proxies: 1},
	BaseURL:      base,
	InstallState: install.NewReader(c, clock.System{}).Phase,
	Verifier:     credential.NewVerifier(credential.Config{BaseURL: base, Tenant: tenant}, c, clock.System{}),
})
rt.Handle("GET /demo/v1/things", list, authz.Rule{Permission: "demo.thing.read"})
```

Serve `rt.Public()` on the public port and `rt.Internal()` on the internal one.

## A handler and another application

A handler that reads `Kind == user` without a rule that keeps applications out must also look at `App`. A test makes an application's token with `testkit.Issuer.AppToken`.

## A grant to one member

A role gives every member the same permissions. `RegisterGrant(role, permissions...)` names permissions that one member of the role may hold and another not:

```go
authz.RegisterRole("auditor", "vor.ledger.read")
authz.RegisterGrant("auditor", "vor.content.read")
```

`Holds` is then true for an auditor whose token names `vor.content.read` in `rights`, and false for every other auditor. A right that is not registered as a grant of the caller's role gives nothing, so a token cannot widen a role. Heimdall decides who has a grant and until when, and writes only the grants that hold into the token. A key, a run and another application hold nothing by a right.

## A manager

The role `manager` holds nothing by itself. `Caller.Rights` comes from the token, and `Right` says what may be in it: `heimdall.users.read` as a whole, or `odin.settings.write:heimdall.invite.days` for one thing.

- A whole right opens the routes with that permission.
- A right for one thing opens only a route whose rule names the permission in `Narrow`. Its handler asks `HoldsFor(caller, permission, thing)` before every other check, so that a refusal says nothing about the thing.
- `RoleHolds(caller.Role, …)` is false for a manager. Use `Holds(caller, …)` where a manager may be let in.

## Depends on

`pkg/credential`, `pkg/httpx`, `pkg/errs`. Odin, Heimdall, Huginn, Saga and Muninn use it.

## Rules

- A route without a rule stops the program.
- A user of the platform's own applications passes when the role holds the permission, or `AllowUser` is set. Another application passes only on an `AllowUser` route whose `UserScope` its scopes hold, or, when the owner marked it as the installation's own (`Caller.OwnApp`), on an `AllowUser` route with `OwnApp`, whatever its scopes are. `OwnApp` never stands for a permission, and without `AllowUser` it stops the program. A route that needs a scope of such an application does not set `OwnApp`. No key passes a `UserScope` of `openid`. A key passes when its scopes hold it, or, on an `AllowUser` route, `UserScope`. `Caller.ActingRole` opens no route.
- The credential of a run (`credential.Run`) passes only on a route whose rule has `Run`, and only when its scopes hold the permission, or on an `AllowUser` route the `UserScope`. A scope for one thing opens only a route with `RunForOne`, whose handler asks `HoldsFor`. The role of the user never helps a run.
- A key passes when its scopes hold the permission. A scope for one thing, such as `odin.settings.read:vor`, opens only a route with `KeyForOne`, whose handler asks `HoldsFor`.
- `Or` names a second permission that opens the route as well, for a narrow right beside a wide one. A scope of `Or` for one thing opens nothing. A handler that gives less to one of the two asks `Rule{Permission: ...}.Decide` for the other.
- An `Internal` route answers `not_found` to every other caller.
- The order is: recover, request id, log, installed, credential, rate limit, origin, rule, idempotency. The rule stands before idempotency, so that a kept answer is not given to a caller who may no longer call.

## Test

```sh
go test ./pkg/authz
```
