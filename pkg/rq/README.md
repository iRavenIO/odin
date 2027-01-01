# pkg/rq

The client of rqlite, over its HTTP interface. rqlite holds the small data.

| File | What it does |
|---|---|
| `rq.go` | `Open`, `Exec`, `Query`, `QueryOne`, `Ping`, `Rows`, `IsConstraint` |

## Use

```go
db, err := rq.Open("http://127.0.0.1:4001")
if err != nil {
	return err
}
var name string
err = db.QueryOne(ctx, rq.Weak, rq.Stmt{SQL: "SELECT name FROM demo_thing WHERE tenant_id = ?", Args: []any{tenant}}, &name)
```

`Open` takes several nodes, separated by commas, and sends nothing.

## Depends on

`pkg/errs`. Every service, `pkg/migrate` and `pkg/testkit` use it.

## Rules

- `Exec` runs its statements as one transaction.
- A write may be sent more than once, so every statement is written so that a repeat changes nothing.
- `Weak` is for a read that decides a write, `None` for lists, `Strong` for migrations.
- No row is `not_found`. A cluster that does not answer is `store_unavailable`.
- A node that has no leader, or cannot reach it to hand a request on, says so in the place of a statement's error. Such an error tells of the cluster: the request is sent again, and ends as `store_unavailable`. Only an error of the statement itself is an `SQLError`, and its text is never told to a caller.

## Test

```sh
go test ./pkg/rq
go test -tags=integration ./pkg/rq
```

The second needs the development stack. `make ftest` runs the tests with the tag `failure`: they stop parts of the stack, so run them alone.
