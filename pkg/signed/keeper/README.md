# pkg/signed/keeper

The server's side of [`pkg/signed`](../README.md): it makes and keeps the key that a product signs its documents with, signs them, and publishes the public key and the statement about it. It also begins a new epoch, which is the life of one key, and keeps the heads, the small records by which services on a cluster learn what is current.

| File | What it does |
|---|---|
| `keeper.go` | `Open`, `Keeper`, `Sign`: for the one service that signs |
| `record.go` | `SignRecord`: a record, signed with the live key |
| `epoch.go` | `Start`: a new key after a change, a theft, a loss or a restore. `Pass` of the keeper |
| `reader.go` | `OpenReader`, `Reader`: the two public routes, for every service of the product |
| `state.go` | `ReadState`, `Bump`, `Behind` |
| `head.go`, `swap.lua` | `WriteHead`, `WriteMembers`, `Pass`, and the members that a product adds to its heads |
| `keys.go` | Makes, seals and opens the key |
| `sql.go` | `Tables`: the SQL of the tables for a prefix |

## Use

The product puts the text of `keeper.Tables("thing_")` into a migration of its own. The service that signs:

```go
k, err := keeper.Open(ctx, keeper.Config{
	ReaderConfig: keeper.ReaderConfig{DB: db, Prefix: "thing_", Cache: cache,
		Names: map[string]string{"main": "thing:live:main"}, Members: keeper.NoMembers(), OnBehind: alert},
	Sealer: sealer, Clock: clock.System{}, SealKey: "odin-thing-signing",
	Issuer: base + "/thing", Tenant: tenant, IDPrefix: "tsk",
	Keep: life, OnEpoch: publish})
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

A change of the product raises `seq` in the same request to the database, and then writes the head, before it answers:

```go
bump, err := k.Bump("main")
if err != nil {
	return err
}
if _, err := db.Exec(ctx, change, bump); err != nil {
	return err
}
return k.WriteHead(ctx, "main")
```

Every copy calls `Pass` every 60 seconds. It brings back the heads of a cache that was emptied, and ends an old key when its time is over.

The product mounts two routes under its own path, open to anyone:

| Route | Handler | Answers |
|---|---|---|
| `GET /.well-known/jwks.json` | `Keys` | The public keys with the state `live` and `kept` |
| `GET /.well-known/epochs` | `Epochs` | Every epoch statement, in order |

## A new epoch

`k.Start(ctx, reason, epochAbove, actor, request, hook)` is the one act by which the owner starts anew:

| Reason | When | Signed by | The old key |
|---|---|---|---|
| `changed` | A planned change | The old key and the new one | Stays published for `Keep`, then ends |
| `stolen` | Somebody else may know the key | The new key alone | Ends at once |
| `lost` | The sealed key cannot be opened | The new key alone | Ends at once |
| `restored` | The database came back from a backup | The new key alone | Ends at once |

- After an error, call `Start` again with the same `request`. It finishes what is missing and makes no second epoch. `OnEpoch` can then be told of one epoch twice.
- `changed` without the old key is `ErrOldKey`. Try again first: the key service may only be away, and the keeper asks it again after 10 seconds. Use `lost` only when the key stays closed although the key service answers, because `lost` empties the sealed form of the old key for good.
- An ended key loses its sealed form, so a later thief of the database finds nothing to open. Older backups still hold it.
- `restored` needs a hook or `NoHook()`. The hook's statements run in the transaction of the epoch. A product makes sure with them that numbers of its own never repeat.
- The number is one above every epoch that the database and the heads know of, and above `epochAbove`. The numbers can have a gap, and only before `restored`. So while a head is above the database, the other reasons are `ErrBehind`.
- A head that is more than 1,000,000 above the database is probably false. `Start` then gives `ErrNoNumber` and names the head. Delete a false one. For a true one, give its epoch as `epochAbove`. From 4,294,967,296 on no number is taken, so that a false one cannot use them up.
- The other copies use the new key without a restart.

### After a restore

**After every restore of the database, start an epoch with the reason `restored`.** Set `epochAbove` to the highest epoch that a device names in its refusal, or to 0 if none does. A product's page about a restore must say this.

The keeper sees by itself that the database is older than the heads in the cache. Each copy also remembers the highest state that it has read, so it sees the same when the cache was emptied or put back too. The same holds for a database that lost everything: without a state, or without the keeper's tables, it is behind as soon as a head or a copy's memory shows that there was one. A new first key does not end that, because its epoch 1 is not the epoch 1 that was published.

**After a loss of the whole database**, start the signing service again on the empty tables. It makes a first key and is `Behind()`. Then call `Start` with `restored`. Before the first key, `Start` gives `ErrNoEpoch`.

Two cases stay unseen:

- The cache was emptied or put back, and every copy was started again. Then nothing that the keeper reads shows it, and `Open` publishes the older state. A signed list can then lack an entry that was added after the backup. Devices that have passed that state refuse the documents and say so. A product that keeps a record of its state in another place compares the two before it calls `Open`.
- The database lost a few changes, and as many new ones were made before a copy looked. The numbers then agree again, and a document from before the restore counts as current.

A copy that remembers a higher epoch than the one that a new copy began stays `Behind()`. Call `Start` with `restored` in that copy, or give its epoch as `epochAbove`.

A copy that found no state remembers the head that it saw then, until the database has passed it. `Start` with `restored` in that copy ends this, with a request that no other copy has begun. If such a head was false and you deleted it, start the readers that stay `Behind()` again.

## The head

One key of the cache for each name, without a lifetime: a JSON object with `v`, `epoch`, `seq`, the `kid` of the live key, and the members of the product. `signed.ReadHead` reads it.

- **Members are given or declined by name**, with `WithMembers` or `NoMembers()`, the same in every service of the product. A head is not written when the function leaves a member out or gives one that was not named. A value may be `nil`. If two services declare different members, the heads change back and forth with each `Pass`, and no call gives an error.
- A change of a member's value goes into one request with `Bump`. Without it, a slower copy can write the value from before, until the next `Pass`.
- **Never a lower state.** Epoch and `seq` are compared as a pair, the epoch first, and what was compared is what is replaced, in one step of the cache. If the head is above the database, or has the same epoch with another `kid`, nothing is written, `Behind()` is true, `OnBehind` is told, and `Sign` fails with `ErrBehind`. The product refuses its writes and raises an alert until an epoch began with `restored`.
- Whoever can write only the cache can put an old head back. On a cluster, documents of that state then count as current until the next `Pass`, at most 60 seconds.
- A head that is not there or cannot be read makes `Sign` fail with `ErrHead`. The next `WriteHead` or `Pass` writes it.
- **The members while the store is behind.** `WriteMembers(name)` writes the head again with the `epoch`, the `seq` and the `kid` that the head in the cache has, and the members as the product's function gives them now. `Pass` calls it for every name that is behind. So a list that a product keeps in its head, and that somebody emptied in the cache, is back within 60 seconds and not only with the next epoch. It never raises or lowers a number, and it ends nothing: the store stays behind, and nothing is signed. What was read is what is replaced, in one step of the cache. For a name that is not behind it gives `ErrNotBehind` and writes nothing, and without a head that can be read `ErrHead`.
- **Members that belong to the numbers.** A member that says what holds at the `epoch` and the `seq`, a document for example, is given with `WithStateMembers`. While the store is behind it stays as it was published, and `WriteMembers` gives `ErrBehind`. Else a database that came back from a backup would put its older document, or none, under the newer number.

## Records

`SignRecord(ctx, typ, name, body)` signs a [record](../README.md#the-record) with the live key. `name` is the name whose head the readers compare it with; every head of a product names the same key.

- It asks the database each time and writes the head before it signs. A record has no epoch and no `seq` that the product read, so nothing else tells a true head from one that a restore left behind.
- It fails with `ErrBehind` while the store is behind, as `Sign` does, and with `ErrEpoch` when an epoch began in the same moment; the next call then signs with the new key.
- A record ends with its epoch. Sign it at each request from the product's own rows, and keep no signed record.

## Tables

| Table | Holds |
|---|---|
| `<prefix>signing_key` | The keys: `id`, `epoch`, `kid`, `public_jwk`, `sealed_private`, `state` (`live`, `kept`, `ended`), and when each was made and ended. One is live |
| `<prefix>epoch` | The statements, with the reason, the time, who asked for it and the key of the request |
| `<prefix>state` | For each name of the product the epoch and the `seq` |

Times in the tables are milliseconds since 1970.

## Depends on

`pkg/signed`, `pkg/rq`, `pkg/cache`, `pkg/clock`, `pkg/errs`, `pkg/httpx`, `pkg/ids` and `pkg/logx`. `*sealer.Sealer` of `pkg/sealer` is the `Sealer`.

## Rules

- The key is ES256 and its `kid` is its thumbprint. A new key is always a new epoch. No timer changes the key.
- `Open` makes the first key if there is none. Of several copies that start together one writes, by the epoch that is unique, and the others use its key.
- The private key is sealed for its own row and is open in memory only. It is in no table in clear, no log line and no error.
- A key that does not open is no error of `Open`. `Sign` then fails with `ErrKeyClosed`, everything else works, and one log event `signed.key_not_opened` says why. A later `Sign` tries again, at most every 10 seconds.
- `Sign` never reads the epoch and the `seq` itself. After a change in between, an old body would get the new `seq` and pass as the current one.
- `Sign` refuses an epoch that is not the live key's (`ErrEpoch`) and a name that the product did not give (`ErrName`).
- A `Reader` has no way to the private key. It has no `Sign` and no `Start`.

## Test

```sh
go test ./pkg/signed/keeper
go test -tags=integration ./pkg/signed/keeper
```

The second needs the development stack. It makes tables with a prefix of its own and seals with the test key `odin-signed-test`.
