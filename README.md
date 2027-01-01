# Odin

Settings, events and mail for an Odin installation, and the library every Odin service shares.

This repository is the core of Odin, a self-hosted platform for one tenant that gives an application sign-in, a model gateway, traces, and each user's own encrypted data. It is for the people who run an installation and for the people who write its services. What Odin does and how to run it is on [odin.iraven.io](https://odin.iraven.io).

## What you need

- Go 1.27.
- `staticcheck`, for `make check`.
- To run the program: rqlite, Valkey, NATS with JetStream and a key service with the transit engine (OpenBao or Vault). For the record of events also ClickHouse. The development stack in [`dev/`](dev/README.md) has all of them.

## Install and run

```sh
make build
./bin/odin version
```

To run it against the development stack, start the stack with `dev/up.sh` (it uses Docker Compose). Then:

```sh
set -a; . dev/stack.env; set +a
bin/odin migrate
bin/odin config
```

`config` prints the setup code of a fresh installation. The pages that use it come from the repositories `yggdrasil` and `draupnir`. The charts that install Odin in a cluster are in the repository `asgard`. The repositories of Odin become public one after the other; [the page about the code](https://odin.iraven.io/code/) lists those that are. To set an installation up without a console, use [`odin setup`](cmd/odin/README.md).

The `Dockerfile` makes the container for amd64 and arm64; its first lines show the command. The image has no shell, runs as user 65532 and writes no file.

## Test

```sh
make check
make test
make itest
```

`make check` formats, vets and runs `staticcheck`. `make test` needs nothing else. `make itest` needs the development stack. `make ftest` stops parts of the stack, so run it alone. On GitHub the unit tests also run with the race detector (`.github/workflows/race.yml`). For one test: `go test -race -run NAME ./pkg/PACKAGE`.

## Directories

| Path | What it is |
|---|---|
| [`cmd/`](cmd/README.md) | The program `odin` |
| [`dev/`](dev/README.md) | The development stack: the systems Odin needs, for one machine |
| [`internal/`](internal/README.md) | The program's own code |
| [`pkg/`](pkg/README.md) | Packages that every Odin service uses |
| [`migrations/`](migrations/README.md) | The files that make Odin's tables |
| [`contracts/`](contracts/README.md) | The forms that products agree on, with examples that every product tests against |
| [`scripts/`](scripts/README.md) | The check of a release's number |

Files: `settings.go` holds Odin's own settings and carries the migrations; `openapi.yaml` describes every route of the program; `forms.txt` lists the forms of what is stored; `Makefile` holds the commands; `Dockerfile` makes the container.

## Depends on

The Go libraries in `go.mod`. Heimdall, Huginn, Saga and Muninn use `pkg/`.

## Rules

- A route that is registered is described in `openapi.yaml`, and the other way round. `make openapi` checks it.
- A migration that was released never changes. `scripts/check-release.sh` refuses such a release.
- A published version of a contract never changes. `make check` fails when a file of one differs from its digest in `contracts/digests.txt`.

## Good to know

- The `events` service records and lists events and delivers webhooks and alerts. A webhook reaches a private address only if somebody with `odin.settings.write` wrote that address and `odin.net.allow_private` is on. Only the owner writes where mail is sent from.

## Read next

[`pkg/README.md`](pkg/README.md) to use the library. [The documentation](https://odin.iraven.io/docs/) for what Odin is and how to run it.

## Licence

Apache License 2.0. See [LICENSE](LICENSE).
