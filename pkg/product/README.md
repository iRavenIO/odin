# pkg/product

The one table of the products of Odin. A new product comes in by one entry.

| File | What it does |
|---|---|
| `product.go` | `Product`, `Stream`, `Role`, the table, `All`, `Names` |
| `access.go` | `Access`: what each role of a member holds in a product |

## Use

```go
traced := product.Names(func(p product.Product) bool { return p.Traces })
```

## Add a product

1. Write its entry in `product.go`, at its place in the order.
2. Run `go test ./pkg/product -update`. It writes `dev/init/keyservice.txt`, the keys and roles of the development stack.
3. Put `ODIN_<NAME>_DB_URL` into `dev/stack.env`. A product with several roles also needs a token file for each: a test says which.
4. Put the name into `openapi.yaml`. A test says where.
5. A stream makes the sum of the streams larger: see what [`pkg/queue`](../queue/README.md) says before an installation takes the version.

`Access` of an entry is nil while the product still registers its roles in its own program. Odin then answers "unknown" for it. To
move a product, write its lists here and call `authz.RegisterProducts("<name>")` in its program in place of its own list. `Roles` has the
permissions of each role, `Grants` those that one member of a role may hold and another not, and `Users` the scopes of the routes
that every signed-in person may call.

## Made from the table

| What | Where |
|---|---|
| The names that `ODIN_PRODUCTS` takes, and what is on without it | `pkg/install` |
| The subjects of `EVENTS` and the streams of commands, with their bounds | `pkg/queue` |
| The names that an installation may not have | `pkg/instance` |
| The databases in the trace store | `pkg/migrate`, `internal/resources` |
| The services that an upgrade waits for, and the migrations that it judges | `internal/upgrade`, `internal/store` |
| The settings that switch a product on, and the public answer that shows them | `settings.go`, `internal/publish` |
| What each role holds, and `GET /odin/v1/me/products` | `pkg/authz`, `internal/config` |
| The keys and roles of the development stack, with the key `odin-<product>-signers` of a product that takes signing keys | `dev/init/keyservice.txt` |

## Depends on

Only the standard library. `pkg/install`, `pkg/instance`, `pkg/migrate`, `pkg/queue` and Odin use it.

## Rules

- Nothing of a product is written in a list elsewhere.
- Two products never share a name, a switch, a stream, a subject or a role. A test stops it.
- `Names` gives the order of the table.

## Test

```sh
go test ./pkg/product
```
