# internal

The code of the program Odin. Go lets no other module import it. What the other services share is in [`pkg/`](../pkg/README.md).

| Directory | What it does |
|---|---|
| [`app/`](app/README.md) | Reads the boot settings, connects the stores, starts one service |
| [`config/`](config/README.md) | The service `config`: routes of settings, resources and the installer |
| [`domain/`](domain/README.md) | Types and rules that touch no store and no HTTP |
| [`events/`](events/README.md) | The service `events`: records and lists what happened |
| [`ledger/`](ledger/README.md) | Tells Vör of what Odin did |
| [`mail/`](mail/README.md) | The service `mail`: takes requests from the queue, renders templates, sends over SMTP |
| [`outbox/`](outbox/README.md) | Sends the events that were written with their changes |
| [`publish/`](publish/README.md) | Writes the cache entries that other services read |
| [`resources/`](resources/README.md) | Tests the outside systems |
| [`store/`](store/README.md) | The SQL of settings and of the installation |
| [`upgrade/`](upgrade/README.md) | The job that brings an installation to the next release |

## Use

`cmd/odin` calls `app.Run(ctx, "config")`, `app.Run(ctx, "events")`, `app.Migrate(ctx)` and so on. You work here through `make`:

```sh
make build
make check
```

## Depends on

`pkg/` and the Go libraries in `go.mod`. `cmd/odin` and `settings.go` in the module root import it.

## Rules

`domain` imports no other directory of `internal`. A service reaches its tables through a store, not from a handler.

## Test

```sh
go test ./internal/...
make itest
```

`make itest` needs the development stack (`dev/up.sh`).
