# pkg/install

Reads the cache entry `odin:install`: whether the installation is set up, which release it has, which tenant it is and which products are on.

| File | What it does |
|---|---|
| `install.go` | `Reader`, `State`, `Phase`, `On`, `CheckSetupCode`, `HashSetupCode`, `Products`, `Default`, `ParseProducts` |

## Use

```go
state, err := install.NewReader(c, clock.System{}).State(ctx)
ready := state.State == install.Installed
saga := state.On("saga")
```

The states are `fresh`, `setup` and `installed`. No entry means `fresh`.

## Depends on

`pkg/cache`, `pkg/clock`, `pkg/product`. Odin, Heimdall, Huginn, Saga, Muninn and `pkg/version` use it. Odin writes the entry, in `internal/publish`.

## Rules

- An entry without a list of products, as an older Odin writes it, means that all are on.
- `ParseProducts` reads `ODIN_PRODUCTS`, which only Odin's program has. Heimdall and Odin are always on.
- `Products` and `Default` are made from the table in [`pkg/product`](../product/README.md).
- Without `ODIN_PRODUCTS`, `Default` is on: every product that has a release. Vör and Sleipnir have none yet and are on only when the list names them.
- Only the state `installed` is remembered, for 5 seconds. The other states must be seen at once.
- The setup code is published as a hash, and only until it is used. `CheckSetupCode` does not limit tries; the route that calls it does.
- The reader takes the present form of the entry and the one before it.

## Test

```sh
go test ./pkg/install
```
