# pkg/instance

The name of an installation (`ODIN_NAME`), and what the stores that several installations share call its part.

| File | What it does |
|---|---|
| `instance.go` | `Parse`, and `Name` with `CachePrefix`, `Database`, `TransitMount`, `SignInPath` |

## Use

```go
name, err := instance.Parse(os.Getenv("ODIN_NAME"))
if err != nil {
	return err // it names the setting
}
c, err := cache.Open(address, name)
table := name.Database("huginn") + ".usage" // "north_huginn.usage"
```

## Depends on

The standard library and `pkg/product`, whose names are refused. `pkg/cache`, `pkg/sealer`, `pkg/migrate` and the program of every product use it.

## Rules

- A name has 1 to 16 lower-case letters and digits and begins with a letter. It never changes after the installation.
- A name that has a use already is refused: the products `odin`, `heimdall`, `huginn`, `saga`, `muninn`, `vor`, `forseti`, `brokkr`, `bifrost`, `sleipnir`, `gleipnir`, `dagr` and `mimir`, and what a store has for itself, `default`, `root`, `admin`, `sys`, `system`, `all`, `any`, `none`, `rustfsadmin`, `minioadmin`, and by their form `information_schema`, `INFORMATION_SCHEMA`, `$SYS` and `$G`. The reasons are in `instance.go`.
- No other code forms the name of a part.
- `dev` is a development stack. It keeps the names without an installation: no prefix in the cache, the databases `odin`, `huginn`, `saga` and `vor`, the mount `transit`. It must not share a store with an installation, so `sealer.Open` refuses it.
- NATS has an account with the installation's name. The credentials in `ODIN_QUEUE_URL` choose it; no code does.

## Test

```sh
go test ./pkg/instance
```
