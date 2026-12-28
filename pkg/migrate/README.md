# pkg/migrate

Brings a product's tables in rqlite and ClickHouse to the form its program was built with.

| File | What it does |
|---|---|
| `migrate.go` | `RQLite`, `ClickHouse`, `Behind` |
| `split.go` | Cuts an SQLite file into statements |
| `tracestore.go` | `TraceStore`: follows a trace store that the owner chooses later |
| `unlock.lua` | Gives up the lock of `TraceStore` |

## Use

```go
files := fstest.MapFS{"migrations/0001_init.sql": {Data: []byte("CREATE TABLE demo_thing (id TEXT PRIMARY KEY) STRICT;")}}
applied, err := migrate.RQLite(ctx, db, "demo", files)
```

A service that uses the trace store is not ready while `(*TraceStore).Behind` is true. It is false for a store that does not answer.

A service gives an `embed.FS`. ClickHouse files are in `migrations/clickhouse/`, with `-- +next` on a line between two statements. They write `{odin}`, `{huginn}`, `{saga}` and `{vor}` for the databases, and the runner puts the installation's names there:

```sql
CREATE TABLE IF NOT EXISTS {huginn}.usage (id String) ENGINE = MergeTree ORDER BY id;
```

## Depends on

`pkg/rq`, `pkg/ch`, `pkg/cache`, `pkg/settings` and more. Odin, Heimdall, Huginn, Saga, Muninn and `pkg/testkit` use it.

## Rules

- A file is named `NNNN_<name>.sql`, and the numbers have no gap.
- An applied file never changes. A changed one gives `ErrChanged`. A ClickHouse file is compared with the names put in, so for `dev` a file with `huginn.usage` and one with `{huginn}.usage` are the same.
- A database that is there is not made again, so its user needs no right to make one.
- In rqlite a file and its record are one transaction. Several runners may start at once.
- ClickHouse has no transaction around a file, so each statement must be safe when sent twice.

## Test

```sh
go test ./pkg/migrate
go test -tags=integration ./pkg/migrate
```

The second needs the development stack.
