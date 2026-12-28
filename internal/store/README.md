# internal/store

The SQL of Odin's settings and of the installation. Every statement takes its values as parameters and names the tenant.

| File | What it does |
|---|---|
| `setting.go` | Written values: read, put, delete, and several in one transaction |
| `setting_def.go` | `Store`; the declarations of the products, their constraints and needs |
| `constraint.go` | Reads the constraints and needed resources |
| `document.go` | The documents and their versions |
| `event.go` | The events that wait for the queue: kept in the transaction of the change they tell of |
| `webhook.go` | The webhook endpoints: at most 20, changed over the version that was read |
| `alert.go` | The alerts and who is mailed about them |
| `install.go` | The one row `odin_install`: state, setup code, steps |

## Use

```go
s := &store.Store{DB: db, Tenant: tenant, Clock: clock.System{}}
row, err := s.Put(ctx, "odin.brand.name", `"Acme"`, userID, 0) // 0: there was no value
```

`Put` and `Delete` take the version the caller read. Another version gives `version_conflict`.

## Depends on

`internal/domain` and `pkg/`. `internal/app`, `internal/config` and `internal/publish` use it. The tables are made by `migrations/`.

The record of events has its own SQL, in `internal/events`.

## Rules

- A write may be sent twice, because `pkg/rq` repeats it. Every statement is written so that a repeat changes nothing.
- An event is given to the write of its change. It is kept only if the write changed a row, and once when the write is sent twice.
- A value of a secret is stored sealed only.
- A declaration replaces the product's last one. Values are kept, also those of a setting that is gone.

## Test

The tests here run the SQL of the installation and of the events on SQLite:

```sh
go test ./internal/store
```

The tests of `internal/config` cover the rest against the development stack:

```sh
go test -tags=integration ./internal/config
```
