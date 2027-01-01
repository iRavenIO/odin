# pkg/signing

Finds, opens and keeps the secret of a signing key, for the one service that may read it.

A signing key is a secret that a caller signs a request with and never sends: an S3 tool, a program that signs the body of an event, a link that carries a signature. The side that checks must compute the same signature, so it must read the secret. Heimdall makes such a key, seals its secret for one named service and publishes the record. This package is that service's side. It checks no signature: the protocol is the service's.

Heimdall's document `docs/signing-keys.md` has the whole picture: when a signing key is the right thing, how a service adds a use, and what happens at a revoke. It comes with the issue "Signing keys: a secret that one named service can read" of Heimdall.

| File | What it does |
|---|---|
| `reader.go` | `Open`, `Reader`, `Key`, `Used`: the record, the secret and the memory of a minute |
| `key.go` | `Key`: the owner, the use, the end, the secret; `Identity`; nothing writes the secret |
| `record.go` | `Record`, `Entry`, `UsedEntry`, `SealKey`, `AAD`: what Heimdall writes and this package reads |

## Use

```go
keys, err := signing.Open(cache, sealer, "muninn") // the sealer has the role of the service

key, err := keys.Key(ctx, publicID)
if errors.Is(err, signing.ErrNoKey) {
	return refused // the same answer as for a wrong signature
}
if err != nil {
	return unavailable // the cache or the key service did not answer
}
defer key.Wipe()
if key.Use != "s3" || !rightSignature(request, key.Secret()) {
	return refused
}
keys.Used(ctx, publicID)
caller, err := key.Identity(ctx) // a credential.Caller: decide rights as for any caller
```

## The record

Heimdall publishes one entry for each key, without a lifetime, at `heimdall:signing:<service>:<public id>` (`Entry`):

```json
{ "v": 1, "id": "sgk_...", "owner": "usr_...", "owner_kind": "user", "use": "s3",
  "expires_at": 1830000000000, "sealed": "..." }
```

- `owner_kind` is `user`, `bot` or `client`. A bot has a user of its own, so its owner is that user's id.
- `expires_at` is in milliseconds. Every signing key has an end.
- `sealed` is the secret, sealed with the key `odin-<service>-signers` of the key service (`SealKey`) for the place `AAD(id, owner, use)`. A sealed secret that was moved to another key, owner or use does not open.
- The public id is `ODSK` and 12 to 60 capital letters and digits. The secret is `odss_` and 22 to 86 letters, digits, hyphens and underscores. `pkg/credential` knows both forms and refuses them as a bearer value.
- Heimdall removes the entry when the key ends or is revoked, and when its owner is suspended or removed.
- `Used` writes the day, as `2027-01-01`, to `heimdall:signing_used:<id>` (`UsedEntry`) for 25 hours. Heimdall copies it.

## Depends on

`pkg/cache`, `pkg/credential`, `pkg/ids`, `pkg/clock`, `pkg/logx`, and `pkg/sealer` for its errors. A service that takes signing keys uses it; Heimdall uses `Record` and the names.

## Rules

- **One error for a key that is not there.** Unknown, ended and revoked are `ErrNoKey`, and so is a record that cannot be read or whose secret does not open for its place. A caller cannot tell which ids exist: answer `ErrNoKey` as a wrong signature is answered. Any other error means that nothing is known of the key.
- **A revoked key is refused within 60 seconds.** An opened secret stays in memory for at most 60 seconds, for at most 10,000 keys. It is wiped when it leaves. At the bound the one that is there longest leaves.
- **The secret is written nowhere.** `Key` formats without it, with every verb, and logs as its id and its use. It is not written as JSON. `Secret()` gives bytes that are the caller's own: call `Wipe` when the signature is checked.
- **Rights are those of the owner at this moment.** `Identity` reads the owner's published record at each call and gives a `credential.Caller` of the kind `user`, with the role, the groups and the attributes. It does not fill the tenant and the request. A manager gets no rights of a thing: those stand in a token only. An owner whose record is gone is `ErrNoKey`.
- **A client has no identity yet.** Heimdall publishes nothing that says what a client may do, so `Identity` gives `ErrNoIdentity` for one, and the service refuses.
- **A signing key is no credential.** No route takes it as a bearer value: `pkg/credential` answers `wrong_kind_of_key`.
- **Who seals does not open.** In [`pkg/product`](../product/README.md) a role says `OpensSigners`. The key service then lets Heimdall seal with `odin-<product>-signers` and not open, and that role open and not seal. A role that may not open makes `Key` give the error of the key service, not `ErrNoKey`.
- `Used` notes a key that `Key` gave in the last minute, at most once an hour for a key. It never fails a request.

## Test

```sh
go test ./pkg/signing
go test -tags=integration ./internal/config -run PolicyOfSigners # the two roles, at the key service of the development stack
```
