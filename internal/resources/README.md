# internal/resources

Tests the outside systems of an installation. The installer and the console use it before they save a setting.

| File | What it does |
|---|---|
| `resources.go` | `Tester`, the causes of a failure, the time limit and the guarded dialer |
| `boot.go` | Tests of rqlite, the cache and the queue; `Redact` for addresses |
| `objectstore.go` | Put, get, conditional put and delete of one object |
| `tracestore.go` | In the ClickHouse databases `odin`, `huginn`, `saga` and `vor`, of the products that are on: makes an absent one, creates a table, writes, reads and drops it |
| `mail.go` | Sends one message |
| `keyservice.go` | Seals and opens a random value |

## Use

```go
t := &resources.Tester{Boot: boot}
cause := t.TraceStore(ctx, resources.TraceStore{Endpoint: "db.example.com:9440", Secure: true}, false)
```

An empty cause means the test passed. Else it is `no_address`, `refused`, `wrong_credentials`, `timeout` or `not_allowed`.

## Depends on

`internal/mail`, `pkg/blob`, `pkg/ch`, `pkg/netguard` and more of `pkg/`. `internal/app` and `internal/config` use it.

## Rules

- A test takes at most ten seconds, and it removes what it made.
- A caller who goes away does not stop a test, so that nothing is left behind.
- An address a person typed is reached only through `pkg/netguard`. The boot systems are not judged.
- The answer is a cause, never the system's own words.

## Test

```sh
go test ./internal/resources
go test -tags=integration ./internal/resources
```

The second needs the development stack.

## Not finished

The test mail has a fixed English text. The template for it does not exist yet (task O.9).
