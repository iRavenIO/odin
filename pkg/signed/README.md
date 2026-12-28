# pkg/signed

Documents that a product signs for a client, and that a client or another service checks without a call to the product. A checked document proves who signed it, for whom and until when, and that it is the current one. It does not hide its content.

| File | What it does |
|---|---|
| `seal.go` | `Payload`, `Seal` |
| `open.go` | `Open`, `Expect`, `ForPerson`, `NoPerson`, `Cluster` |
| `head.go` | `ReadHead`: the epoch, the `seq` and the live key that a product publishes |
| `keys.go` | `KeySets`: the published keys of issuers; `JWK`, `Thumbprint` |
| `etag.go` | `ETag`, `NotModified`, for the route that serves a document |
| `refusal.go` | The refusals, each with a stable code |
| `jws.go` | The signature |
| `testdata/` | Documents as files, with what comes of each, for libraries in other languages |

## Use

The product:

```go
document, err := signed.Seal("thing-current+jws", signed.Payload{Issuer: base + "/thing", Tenant: tenant, Subject: user,
	Name: "main", Epoch: epoch, Seq: seq, IssuedAt: now.Unix(), Expires: now.Add(life).Unix(), Body: body}, key, kid)
```

A service on a cluster:

```go
keys := signed.NewKeySets(nil, time.Now) // one for the whole program
p, err := signed.Open(ctx, document, signed.Expect{Type: "thing-current+jws", Issuer: base + "/thing", Tenant: tenant,
	Person: signed.ForPerson(user), Name: "main", Now: time.Now(), Keys: keys.Key,
	OnCluster: &signed.Cluster{Head: record}}) // the record of the cache; empty when it is absent or could not be read
if errors.Is(err, signed.Stale) || errors.Is(err, signed.KeyUnknown) {
	// the client fetches again: the document is not the current one, or its key is no longer published
}
```

## The document

A JWS in the flattened JSON form (RFC 7515 section 7.2.2). The protected header has `alg` `ES256`, `kid` and the `typ` that the product names. The `kid` is the JWK thumbprint of the key (RFC 7638, SHA-256, base64url). The payload:

```json
{ "v": 1, "iss": "https://odin.example.com/thing", "tid": "tnt_...", "sub": "usr_...",
  "name": "main", "epoch": 3, "seq": 41, "iat": 1798400000, "exp": 1798659200, "body": {} }
```

`epoch` is the life of one signing key, from 1. `seq` counts the changes of what the document is made from, inside an epoch, from 0. No number is above 2^53 - 1, so every language reads it exactly. `sub` is absent when the document is for nobody in particular. `body` is the product's own.

## The check

Each step has its own refusal, and the first that fails ends the check.

1. The document has the expected `typ` (`signed_wrong_type`), the algorithm ES256 (`signed_wrong_algorithm`) and a `kid` that the expected issuer publishes (`signed_key_unknown`, or `signed_keys_unavailable` when its set could not be read). A form that is no envelope is `signed_malformed`.
2. The signature is valid (`signed_wrong_signature`). The payload has the known version (`signed_wrong_version`) and every part (`signed_malformed`). The issuer and the tenant are the expected ones (`signed_wrong_issuer`, `signed_wrong_tenant`).
3. The person is the expected one (`signed_wrong_person`).
4. The name is the one asked (`signed_wrong_name`). `iat` is at most 60 seconds ahead (`signed_from_the_future`). `exp` is in the future (`signed_expired`).
5. On a cluster, the epoch, the `seq` and the `kid` are those of the head (`signed_stale`). A head that is absent or cannot be read is `signed_head_missing`.

The head is a JSON object that the product publishes in the cache: `{"v":1,"epoch":3,"seq":41,"kid":"..."}` and the product's own members.

## Depends on

The standard library only, so that a program on a device can use it. A test holds this.

## Rules

- The issuer, the tenant, the person, the name and the type come from the place's own settings and from the caller's credential, never from the document.
- Nothing that is left out passes: `Open` returns an error for an empty expectation, for a way that is missing, and for a person that is neither named nor declined with `NoPerson`. With `NoPerson` a document that names a person is refused.
- Keys are read at `<issuer>/.well-known/jwks.json`, over https, or over http from this machine only. A redirect is not followed. The set of each issuer is kept apart, and a key counts only under its own thumbprint.
- A set is read again after an hour and for an unknown `kid`, at most every 10 seconds. So a new key can be unknown for that long. The next read begins after 50 minutes, beside the calls. While the issuer is away the keys that were read stay in use. For an hour after a read that failed, no call for one of them waits for the next read.
- A key inside a document has no effect. A document with a critical header member (`crit`) is refused.
- `Seal` keeps the body byte for byte, so it takes only one JSON value without space around it.
- `ETag` gives the value with its quotes. `NotModified` is true only for the same key, epoch, `seq` and strings, in the first half of the life.

## Test

```sh
go test ./pkg/signed
go test ./pkg/signed -run TestOpen_EachStep -update # writes testdata anew, with new keys
```

A library in another language reads `testdata/cases.json`: the key sets, and for each file what is expected, the time, the head and the refusal, or the body when it opens. `person` is null where a document for nobody is expected.
