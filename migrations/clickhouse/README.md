# migrations/clickhouse

Odin's tables in the trace store, in the database `odin`.

## Files

- `0001_event.sql`: `odin.event`, the record of events.

## Use

`odin migrate` applies the files if a trace store is set. The events service applies them again when the trace store's settings change, so a store that is chosen later gets them. Running them twice is safe:

```sh
go test -tags=integration -run TestMigration_RunsTwice ./internal/events
```

## Depends on

`pkg/migrate` applies the files. `internal/events` writes and reads the table.

## Rules

- There is no transaction around a file, so every statement is safe to send twice.
- A released file never changes.
- Statements are separated by a line `-- +next`.
- The TTL of 400 days is only the start. The events service sets it to `odin.events.keep_days`.

## Test

The command above.

## Not finished

Nothing is known to be missing for what is built.
