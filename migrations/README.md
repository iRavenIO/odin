# migrations

The files that make Odin's tables. The program carries them (`settings.go`) and applies them.

## Files

- `0001_init.sql`: the tables in rqlite.
- `0002_webhook_inside.sql`: whether a webhook may reach a private address.
- `0003_document.sql`: the documents of the installation.
- `clickhouse/`: the tables in the trace store. It has its own README.

## Use

`odin migrate` applies what is missing. It is run by:

```sh
go test -tags=integration -run TestProgram_Events ./internal/config
```

## Depends on

`pkg/migrate` applies the files. `internal/store` reads and writes the rqlite tables.

## Rules

- Files are numbered without a gap: `NNNN_name.sql`.
- A released file never changes. Add a new one.

## Test

```sh
go test -tags=integration ./pkg/migrate ./internal/events
```
