# cmd/odin

The program Odin. One binary runs every part of it. The first argument says which part.

| File | What it does |
|---|---|
| `main.go` | Reads the arguments, sets up the log and calls `internal/app` |
| `image_test.go` | Holds the `Dockerfile` to its rules: no shell, not root, pinned tools |

## Arguments

| Command | What it does |
|---|---|
| `odin config` | The service of settings, resources and the installer |
| `odin config --new-setup-code` | Prints a new setup code for an installation that has no owner yet |
| `odin events` | The record of events |
| `odin mail` | The mail service: sends the mails that products ask for |
| `odin migrate` | Brings the tables to the form of this program |
| `odin setup <file>` | Does a first installation from a file, without the console. See below |
| `odin upgrade <step>` | Brings an installation to the next release: `check`, `backup`, `expand`, `wait`, `finish`. See [`internal/upgrade`](../../internal/upgrade/README.md) |
| `odin version` | Prints the release |

## Use

```sh
make build
./bin/odin version
```

This prints `0.0.0` unless the build set a release:

```sh
go build -ldflags "-X github.com/iRavenIO/odin/pkg/version.Release=0.1.0" -o bin/odin ./cmd/odin
```

A service reads its boot settings from the environment: `ODIN_NAME` (the name of the installation; `dev` on the development stack), `ODIN_BASE_URL`, `ODIN_TENANT_ID`, `ODIN_ODIN_DB_URL`, `ODIN_CACHE_URL`, `ODIN_QUEUE_URL`, `ODIN_KEYSERVICE_URL`, and either `ODIN_KEYSERVICE_TOKEN_FILE` (development) or `ODIN_KEYSERVICE_ROLE`. Optional: `ODIN_PRODUCTS` (the products that are on, separated by commas; without it all that have a release are, which leaves out `vor`), `ODIN_LOCKED_SETTINGS_FILE`, `ODIN_HTTP_ADDR` (`:8080`), `ODIN_INTERNAL_ADDR` (`:8081`), `ODIN_LOG_LEVEL=debug`. The file `dev/stack.env` has the values of the development stack.

### Set up from a file

Run `odin migrate`, start every service, and then run `odin setup setup.json` with the environment of the config service. It does the steps of the installer: it makes the owner through Heimdall, tests and saves the resources, writes the settings and finishes.

```json
{
  "owner": {"email": "owner@example.org", "display_name": "The Owner", "password": {"file": "/run/secrets/owner"}},
  "key_service_warning_read": true,
  "resources": {
    "object_store": {"endpoint": "https://s3.example.org", "region": "eu", "bucket": "north", "access_key": "north",
      "secret_key": {"file": "/run/secrets/object-store"}},
    "trace_store": {"endpoint": "clickhouse.example.org:9440", "user": "north", "password": {"file": "/run/secrets/trace-store"}},
    "mail": {"host": "smtp.example.org", "from_address": "ai@example.org"}
  },
  "settings": {"odin.brand.name": "North", "saga.capture": "facts"}
}
```

- A secret is always `{"file": "<name>"}`. A relative name starts at the folder of `setup.json`. One line end at the end of the file is dropped. A secret written in `setup.json` itself is refused.
- `key_service_warning_read` stands for the tick of the owner: without the data of the key service, or without the secret that unseals it, nothing that was sealed can be opened again.
- `odin.brand.name` is required, and `saga.capture` too when Saga is on. `mail` is optional; its test sends one mail to the owner. What the deployment locks stays out of the file.
- The whole file is judged before the owner is made. The settings of a product that has not started yet are judged when it has; the command waits up to five minutes for each.
- If a run fails, mend the cause and run it again: until the installation is finished, the file wins over what is stored. On an installed system the command writes nothing.
- The command makes a setup code of its own, so the code that `odin config` printed no longer works.
- The base address must be `https`, unless it is this machine: the owner's password goes there.

## Depends on

`internal/app`, `pkg/logx` and `pkg/version`.

## Rules

- The time zone data is built into the binary, because the image may hold none.
- The exit status comes from `app.ExitStatus`. A release that may not start beside the installed one ends with 78.

## Test

The tests that start the program are in `internal/config` and need the development stack:

```sh
go test -tags=integration -run TestProgram ./internal/config
```
