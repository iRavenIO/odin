# pkg/once

Keeps the `Idempotency-Key` of a request in the service's database, and ties it to the thing that the request made. So a loss of the cache makes nothing twice, and a request that broke off can be sent again after a minute.

| File | What it does |
|---|---|
| `once.go` | `Tables`: the SQL of the table for a prefix. `Open`, `Keeper`: the `httpx.KeyStore`. `Made`, `Found`, `TakenOver`: for the handler. `Forget`, `Run`: the upkeep |

## Use

1. Put the text of `once.Tables("thing_")` into a migration of the service.
2. Give the keeper to the routes, and run its upkeep:

```go
keys, err := once.Open(db, "thing_", clock.System{})
// ...
deps := authz.Deps{Limits: httpx.Limits{Product: "thing", Cache: cache, Clock: clock.System{}, Keys: keys}, Verifier: v}
go keys.Run(ctx)
```

3. In each route that makes something, put the key into the transaction that makes it:

```go
if id, ok := once.Found(ctx); ok { // an earlier run of this request made it and then broke off
	return h.show(w, r, id) // finish what may be missing, a mail or an event, and make nothing
}
id := ids.New("thg")
_, err := db.Exec(ctx, append([]rq.Stmt{insert(id)}, once.Made(ctx, id)...)...)
if once.TakenOver(err) {
	return httpx.InProgress() // another run of this request is at work; nothing was written
}
```

A route whose answer holds a secret is registered with `httpx.ShownOnce()` beside `httpx.Idempotent()`. Its good answer is not kept, and a repeat gets `409 idempotency_conflict` with the reason `answer_shown_once` and the id that was given to `Made`. When `Found` is true on such a route, the secret is gone, or was never sent: the handler answers `httpx.AnswerShown(id)`, and the caller deletes that thing and makes a new one with a new key.

## Which routes need step 3

Each route whose table has no unique name of its own, and each one that costs money or sends mail. A route without it survives a loss of the cache too. But when the service stops between the write and the answer, a repeat after a minute makes a second thing.

## Depends on

`pkg/httpx`, `pkg/rq`, `pkg/clock`, `pkg/errs`, `pkg/ids` and `pkg/logx`.

## Rules

- A key lives 24 hours. A run holds it for one minute and says every 20 seconds that it is still at work.
- After a request broke off, the same request may take its key. Another request may take it only if nothing was made.
- Of two runs of one request only one writes: `Made` fails the transaction of the one that lost the key. So a request that failed leaves its row too, until the 24 hours are over: its transaction may still be on its way.
- `Made` may be sent twice, as `pkg/rq` does. The insert beside it must be too.
- The cache is asked first and holds the answer as well. A copy of a release without the keeper knows only the cache, so both work side by side.
- The table holds hashes of the caller, the key and the request, the id of the thing, and the answer. An answer can hold personal data, and backups hold the table: call `Forget` when an account is deleted. `Forget` does not reach the cache, which keeps an answer for up to 24 hours.

## Test

The tests run a handler against SQLite, and the statements against rqlite:

```sh
go test ./pkg/once
go test -tags=integration ./pkg/once
```
