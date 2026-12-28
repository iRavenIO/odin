# pkg/once

Keeps the `Idempotency-Key` of a request in the service's database, and ties it to the thing that the request made. So a loss of the cache makes nothing twice, and a request that broke off can be sent again after a minute.

| File | What it does |
|---|---|
| `once.go` | `Tables`: the SQL of the table for a prefix. `Open`, `Keeper`: the `httpx.KeyStore`. `Made`, `Found`, `TakenOver`: for the handler. `Forget`, `ForgetMade`: for a deletion. `Run`: the upkeep |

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

When an account, a space or another thing is deleted, delete it first and then forget the answers that tell of it:

```go
err := keys.Forget(ctx, user)               // what the user asked for
err = keys.ForgetMade(ctx, user, space, id) // what anybody asked for and that tells of these
```

`ForgetMade` finds an answer by the id that the handler gave to `Made`. So a route whose answer names another person or holds words about a thing calls `Made` with that id, also when it makes nothing new. The key of such an answer stays: a repeat has `Found` with the id, and the handler answers that the thing is gone. Both calls give the error of the database. Call again then; a second call does no harm.

## Which routes need step 3

Each route whose table has no unique name of its own, and each one that costs money or sends mail. A route without it survives a loss of the cache too. But when the service stops between the write and the answer, or the database does not take the answer, a repeat after a minute makes a second thing.

## Depends on

`pkg/httpx`, `pkg/rq`, `pkg/clock`, `pkg/errs`, `pkg/ids` and `pkg/logx`.

## Rules

- A key lives 24 hours. A run holds it for one minute and says every 20 seconds that it is still at work.
- After a request broke off, the same request may take its key. Another request may take it only if nothing was made.
- Of two runs of one request only one writes: `Made` fails the transaction of the one that lost the key. So a request that failed leaves its row too, until the 24 hours are over: its transaction may still be on its way.
- `Made` may be sent twice, as `pkg/rq` does. The insert beside it must be too.
- The cache is asked first. It says that a request runs, or, for an hour, that its answer is in the table. It never holds the answer. If the database does not take the answer, it is kept nowhere, and a repeat after a minute runs the handler again.
- A copy of a release without the keeper knows only the cache. Beside it nothing is made twice within that hour.
- The table holds hashes of the caller, the key and the request, the id of the thing, and the answer. An answer can hold personal data, and backups hold the table: call `Forget` and `ForgetMade` when an account or a thing is deleted.
- What was forgotten is remembered for 24 hours, as a hash, in a row of the same table. A run that ends in that time keeps no answer that tells of it.

## From a release before 0.7

The table is the same, so a service needs no migration. Rows of the release before are forgotten too. Its copies still write each answer into the cache for 24 hours, and neither call reaches those. So for 24 hours after the last old copy has ended, an answer of before can still lie there under `<product>:idem:`. While old and new copies run side by side, an old one answers the repeat of a request that a new one finished with `409` and the reason `in_progress`. The same holds for an hour after a way back to the old release.

## Test

The tests run a handler against SQLite, and the statements against rqlite:

```sh
go test ./pkg/once
go test -tags=integration ./pkg/once
```
