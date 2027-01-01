# pkg

The packages every Odin service shares. One way to do a thing lives here: one client for each store, one form of an error, one check of access.

## Calls and answers

| Package | What it does |
|---|---|
| [`authz`](authz/README.md) | Registers routes and decides who may call them |
| [`credential`](credential/README.md) | Finds out who is calling |
| [`httpx`](httpx/README.md) | The form of answers and lists, and the middleware |
| [`once`](once/README.md) | Keeps an `Idempotency-Key` with what its request made |
| [`errs`](errs/README.md) | The error codes |
| [`signed`](signed/README.md) | Signs documents for clients, and checks them |
| [`signed/keeper`](signed/keeper/README.md) | Keeps the key that a product signs them with |

## Stores and outside systems

| Package | What it does |
|---|---|
| [`rq`](rq/README.md) | rqlite, the small data |
| [`cache`](cache/README.md) | Valkey |
| [`queue`](queue/README.md) | NATS JetStream |
| [`ch`](ch/README.md) | ClickHouse, the trace store |
| [`blob`](blob/README.md) | The object store |
| [`sealer`](sealer/README.md) | The key service |
| [`netguard`](netguard/README.md) | Guards calls to addresses a person typed |
| [`migrate`](migrate/README.md) | Applies the migration files |

## The installation

| Package | What it does |
|---|---|
| [`settings`](settings/README.md) | A product's settings |
| [`instance`](instance/README.md) | The name of an installation, and of its part in each shared store |
| [`install`](install/README.md) | Whether the installation is set up, and which products are on |
| [`version`](version/README.md) | Releases and stored forms |

## Small parts

| Package | What it does |
|---|---|
| [`ids`](ids/README.md) | Ids of records |
| [`clock`](clock/README.md) | The time |
| [`mailcode`](mailcode/README.md) | The codes that a mail turns into words |
| [`signing`](signing/README.md) | Finds, opens and keeps the secret of a signing key for the one service that may read it. Heimdall's `docs/signing-keys.md` has the whole picture |
| [`logx`](logx/README.md) | The log |
| [`detect`](detect/README.md) | Finds personal data in a text |
| [`testkit`](testkit/README.md) | For tests only |

## Use

Import `github.com/iRavenIO/odin/pkg/<name>`. Another repository pins a commit of this module in its `go.mod`.

## Depends on

The libraries in `go.mod`. The program Odin, Heimdall, Huginn, Saga and Muninn use these packages.

## Rules

A change here can break other repositories. They pin a commit, so they take it when they raise the pin.

## Test

```sh
go test ./pkg/...
go test -tags=integration ./pkg/...
```

The second needs the development stack (`dev/up.sh`).
