# pkg/ch

The connection to the trace store, ClickHouse, over its native protocol.

| File | What it does |
|---|---|
| `ch.go` | `Config`, `Open`, `Exec`, `Query`, `Strings`, `Insert`, `InsertInto`, `Ping`, `Close` |

## Use

```go
conn, err := ch.Open(ch.Config{Address: "127.0.0.1:19000", Database: "saga", User: user, Password: password})
if err != nil {
	return err
}
defer func() { _ = conn.Close() }()
err = conn.Insert(ctx, "saga.thing", [][]any{{"id", time.Now()}})
```

`Open` connects at the first use.

## Depends on

`pkg/errs` and `clickhouse-go`. Saga, Huginn, `internal/events`, `internal/resources`, `pkg/migrate` and `pkg/testkit` use it.

## Rules

- A server that does not answer is `store_unavailable`. A statement the server refuses keeps the server's error, so that the caller can tell them apart.
- `Insert` sends one batch. Each row holds a value for every column, in the table's order.
- `InsertInto` sends one batch into named columns; a column that is not named gets its default. Use it for a table that more than one version of a service may write: with `Insert`, a writer of the older version fails as soon as a migration adds a column.
- `Open` applies no rule about which address may be reached. A resource may stand at an internal address (`odin.net.allow_private`, on by default), and the development store is on the machine itself. The test of a resource checks the address with `pkg/netguard` when it is saved. A later connection does not check it again: a name that resolves to something else afterwards is reached.
- With `Dial` set, TLS is put on the connection here, because the library does not do it.

## Test

```sh
go test ./pkg/ch
```

The tests against a real ClickHouse are in the packages that use this one and need the development stack.
