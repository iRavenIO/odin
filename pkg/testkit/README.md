# pkg/testkit

For tests only: a clock set by hand, fakes of the cache and the queue, an issuer that stands for Heimdall, a fake model provider and the development stack.

| File | What it does |
|---|---|
| `fakes.go` | `Clock`, `Cache`, `Queue` |
| `credentials.go` | `NewIssuer` (with `User`, the record of a user that a key may name), `AssertNoSecrets`, `CallTwice` |
| `provider.go` | `FakeProvider` with routes shaped as OpenAI's and Anthropic's |
| `stack.go` | `Stack`: connections to the development stack |
| `relay.go` | `Relay`: makes a part of the stack away for one client |

## Use

```go
clk := testkit.Clock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
c := testkit.Cache(clk)
issuer := testkit.NewIssuer(t, c, clk)
token := issuer.Token(t, map[string]any{"role": "admin"})
verifier := issuer.Verifier()
```

## Depends on

Most other packages here. The tests of Odin, Heimdall, Huginn, Saga and Muninn use it. No program may import it.

## Rules

- `testkit.Stack` looks for `dev/stack.env` in the folders above the test, and for `odin/dev/stack.env`, so a service finds the stack of an `odin` that was cloned beside it. Without it the test is skipped. A skipped test is not a pass.
- `Name` of the stack is `ODIN_NAME` in `stack.env`, or `dev` without one.
- `ODIN_STACK_PARTS`, such as `rqlite,cache`, names the parts that run. A test that needs another is skipped.
- The fake cache runs no script but `cache.IfSame`.
- `Stop` and `Start` of a part run `docker compose`. Such a test runs alone. `Prepare` runs a part that prepares the stack again, and stops nothing.

## Test

```sh
go test ./pkg/testkit
go test -tags=integration ./pkg/testkit
```

The second needs the development stack.
