# internal/app

Starts Odin's services. `cmd/odin` calls this package; it connects the stores and hands each service what it needs.

## Files

- `app.go`: reads the boot settings from the environment (`ODIN_*`), refuses a release that does not fit the installation, runs `migrate`, does the installation of `odin setup`, prints a new setup code, and runs one service. It serves the public and the internal port and drains on a stop.

## Use

```sh
go test -tags=integration -run TestProgram_Events ./internal/config
```

This builds the program, runs `odin migrate` and `odin events` against the development stack, and reads an event back.

## Depends on

`internal/config`, `internal/events`, `internal/publish`, `internal/resources`, `internal/store` and `pkg/`. Only `cmd/odin` depends on this package.

## Rules

- A service does not start when the tables are behind the program.
- `migrate` applies the trace store's files when a trace store is set. The events service applies them too, because the store can be chosen later.
- `migrate` makes the streams of the products that `ODIN_PRODUCTS` names. Without that setting it makes every stream but those that wait for the name of their product, which is Sleipnir's.
- `migrate` prints each stream of the queue that keeps its old form because messages wait in it.
- A trace store that is down does not make the events service unready. The events wait in the queue. One that answers and lacks the files does make it unready.
- `/metrics` and `/readyz` are on the internal port only.

## Test

There are no tests in this folder. The tests that start the program are in `internal/config`.

## Not finished

The `mail` service reads `ODIN_DRAUPNIR_INTERNAL_URL` and `ODIN_YGGDRASIL_INTERNAL_URL`, the addresses of the front ends that serve its templates. It can start without them: it then sends the built-in texts.
