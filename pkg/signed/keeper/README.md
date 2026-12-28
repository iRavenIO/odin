# pkg/signed/keeper

The server's side of [`pkg/signed`](../README.md): it makes and keeps the key that a product signs its documents with, signs them, and publishes the public key and the statement about it.

| File | What it does |
|---|---|
| `keeper.go` | `Open`, `Keeper`, `Sign`: for the one service that signs |
| `reader.go` | `OpenReader`, `Reader`: the state, the statements and the two public routes, for every service of the product |
| `keys.go` | Makes, seals and opens the key |
| `sql.go` | `Tables`: the SQL of the tables for a prefix |

## Use

The product puts the text of `keeper.Tables("thing_")` into a migration of its own. The service that signs:

```go
k, err := keeper.Open(ctx, keeper.Config{
	ReaderConfig: keeper.ReaderConfig{DB: db, Prefix: "thing_", Names: []string{"main"}},
	Sealer: sealer, Clock: clock.System{}, SealKey: "odin-thing-signing",
	Issuer: base + "/thing", Tenant: tenant, IDPrefix: "tsk"})
```

It reads the state and what the body is made from in one statement, and signs with the numbers it read:

```go
state, err := k.ReadState("main")
if err != nil {
	return err
}
err = db.QueryOne(ctx, rq.Weak, rq.Stmt{
	SQL:  "SELECT s.epoch, s.seq, d.bytes FROM (" + state.SQL + ") s LEFT JOIN thing_document d ON d.name = ?",
	Args: append(state.Args, "main")}, &epoch, &seq, &body)
// ...
document, err := k.Sign(ctx, "thing-current+jws", keeper.Document{Subject: user, Name: "main",
	IssuedAt: now.Unix(), Expires: now.Add(life).Unix(), Body: body}, epoch, seq)
```

The product mounts two routes under its own path, open to anyone:

| Route | Handler | Answers |
|---|---|---|
| `GET /.well-known/jwks.json` | `Keys` | The public keys with the state `live` and `kept` |
| `GET /.well-known/epochs` | `Epochs` | Every epoch statement, in order |

## Tables

| Table | Holds |
|---|---|
| `<prefix>signing_key` | The keys: `id`, `epoch`, `kid`, `public_jwk`, `sealed_private`, `state` (`live`, `kept`, `ended`), and when each was made and ended. One is live |
| `<prefix>epoch` | The statements, with the reason, the time, who asked for it and the key of the request |
| `<prefix>state` | For each name of the product the epoch and the `seq` |

Times in the tables are milliseconds since 1970.

## Depends on

`pkg/signed`, `pkg/rq`, `pkg/clock`, `pkg/errs`, `pkg/httpx`, `pkg/ids` and `pkg/logx`. `*sealer.Sealer` of `pkg/sealer` is the `Sealer`.

## Rules

- The key is ES256 and its `kid` is its thumbprint. A new key is always a new epoch. No timer changes the key.
- `Open` makes the first key if there is none. Of several copies that start together one writes, by the epoch that is unique, and the others use its key.
- The private key is sealed for its own row and is open in memory only. It is in no table in clear, no log line and no error.
- A key that does not open is no error of `Open`. `Sign` then fails with `ErrKeyClosed`, everything else works, and one log event `signed.key_not_opened` says why. A later `Sign` tries again, at most every 10 seconds.
- `Sign` never reads the epoch and the `seq` itself. After a change in between, an old body would get the new `seq` and pass as the current one.
- `Sign` refuses an epoch that is not the live key's (`ErrEpoch`) and a name that the product did not give (`ErrName`).
- A `Reader` has no way to the private key.

## Test

```sh
go test ./pkg/signed/keeper
go test -tags=integration ./pkg/signed/keeper
```

The second needs the development stack. It makes tables with a prefix of its own and seals with the test key `odin-signed-test`.
