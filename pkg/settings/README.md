# pkg/settings

Gives a service its settings: the declared defaults until Odin's entry is read, then the entry, which is followed.

| File | What it does |
|---|---|
| `settings.go` | `Declare`, `Needs`, `Bool`, `Int`, `Text`, `List`, `Map`, `OnChange` |
| `follow.go` | `Start`, `Ready`, reading the entry |
| `secret.go` | `OpenWith`, `Secret` |
| `resources.go` | The settings of the outside systems and of the network |

## Use

```go
set := settings.Declare("demo", []settings.Def{
	{Name: "demo.keep_days", Type: "number", Default: 30, WriteRole: "admin"},
})
if err := set.Start(ctx, c, q); err != nil {
	return err
}
days := set.Int("demo.keep_days")
```

A product with secrets calls `OpenWith(sealer)` before `Start`. One that needs a store calls `Needs("trace_store")`.

## Depends on

`pkg/cache`, `pkg/queue`, `pkg/clock`, `pkg/logx`, `pkg/version`. Odin, Heimdall, Huginn, Saga, Muninn and `pkg/migrate` use it.

## Rules

- A name begins with the product. A name declared twice or a default of the wrong type stops the program.
- The entry is read at start, after a change message and every 60 seconds. A fault keeps the values held.
- A service is not ready before `Ready` says so.
- A plain secret is kept for at most 60 seconds.
- `odin.net.allow_private` is false until it has been read.
- An `OnChange` function must not block.

## Test

```sh
go test ./pkg/settings
go test -tags=integration ./pkg/settings
```

The second needs the development stack.
