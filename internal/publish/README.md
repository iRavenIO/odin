# internal/publish

Writes the cache entries that other services read, and keeps them there. Other services do not ask Odin for settings; they read these entries.

| File | What it does |
|---|---|
| `settings.go` | The entry `odin:settings:<product>`: which value wins, sealing secrets, writing |
| `install.go` | The entry `odin:install`, and the bodies of the public routes in `odin:brand` and `odin:portal` |
| `products.go` | The entry `odin:products`: which optional products are on, and the settings that only the deployment sets |
| `upkeep.go` | `Run` writes every entry again each minute, so that an emptied cache heals |

## Use

```go
p := &publish.Publisher{Store: s, Cache: c, Sealer: seal, Locked: locked}
err := p.Publish(ctx, "saga") // after a setting of Saga changed
go p.Run(ctx)
```

## Depends on

`internal/domain`, `internal/store` and `pkg/`. `internal/app` and `internal/config` use it. The readers of its entries are `pkg/settings` and `pkg/install`.

## Rules

- The value that wins is the one the deployment locked, else the written one, else the default.
- A secret is stored sealed under Odin's key and published sealed under the product's key. The plain value is wiped.
- A stored value that no longer fits its definition is ignored, and the default is used.
- A secret that does not open is left out of the entry. It does not hold back the other settings.
- One copy of the program runs the rewrite each minute. It holds the cache lock `odin:lock:publish`. A copy that stops gives the lock up, so after an upgrade the new copy publishes its locked settings within seconds.
- `Form` is the number of the entry's form. It is listed in `forms.txt`.

## Test

There are no tests in this folder. The tests of `internal/config` cover it against the development stack:

```sh
go test -tags=integration ./internal/config
```
