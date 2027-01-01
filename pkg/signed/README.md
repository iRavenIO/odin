# pkg/signed

Documents that a product signs for a client, and that a client or another service checks without a call to the product. A checked document proves who signed it, for whom and until when, and that it is the current one. It does not hide its content.

| File | What it does |
|---|---|
| `seal.go` | `Payload`, `Seal` |
| `open.go` | `Open`, `Expect`, `ForPerson`, `NoPerson`, `Cluster` |
| `record.go` | `Record`, `SealRecord`, `OpenRecord`, `ExpectRecord`, `Beside`: a statement of what was |
| `device.go` | `Device`, `Rule`, `NoRule`, `Held` |
| `mark.go` | `Marks`, `FileMarks`, `ForgetMark`: what a device remembers |
| `lock_*.go` | The lock of a folder of marks on each system |
| `statement.go` | `MakeStatement`: which key an epoch has, and why it began |
| `chain.go` | `ReadEpochs`, and the walk from one epoch to the newest |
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

A program on a device:

```go
marks, err := signed.NewFileMarks(folder)
if err != nil {
	return err
}
x := signed.Expect{Type: "thing-current+jws", Issuer: base + "/thing", Tenant: tenant, Person: signed.ForPerson(user),
	Name: "main", Now: time.Now(), Keys: keys.Key, OnDevice: &signed.Device{Marks: marks,
		Epochs: signed.ReadEpochs(nil), Rule: signed.NoRule, ClockJumped: tellTheUser}}
p, err := signed.Open(ctx, document, x) // a new document
h, err := signed.Held(ctx, x)           // without a network: the last one, and since when it is expired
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

6. On a device, in place of step 5, the mark and the epochs, as the next two sections say.

The head is a JSON object that the product publishes in the cache: `{"v":1,"epoch":3,"seq":41,"kid":"..."}` and the product's own members.

## The record

A record is a second, smaller form: a statement of what was, such as who published a thing, who checked it and the digest of its files. It is for no person and has no expiry and no counter. It is a JWS of the same form, with a `typ` that the product names, and the payload:

```json
{ "v": 1, "iss": "https://odin.example.com/thing", "tid": "tnt_...", "body": {} }
```

A payload with any other member is refused, so a document is never read as a record. `SealRecord` signs one, and `OpenRecord` checks it against an `ExpectRecord`: the `typ`, the issuer, the tenant, the way to the keys, and exactly one of two ways. Without one of them it gives an error that is no refusal.

1. The record has the expected `typ` (`signed_wrong_type`), the algorithm ES256 (`signed_wrong_algorithm`) and a `kid` that the expected issuer publishes (`signed_key_unknown`, or `signed_keys_unavailable`). A key that stands inside the record is never used.
2. The signature is valid (`signed_wrong_signature`). The payload has the known version (`signed_wrong_version`) and exactly its parts (`signed_malformed`). The issuer and the tenant are the expected ones (`signed_wrong_issuer`, `signed_wrong_tenant`).
3. **The `kid` is the live key** (`signed_stale`). On a cluster (`OnCluster`) it is the `kid` of the head that the caller read; a head that is absent or cannot be read is `signed_head_missing`. On a device (`OnDevice`, a `Beside`) it is the key of the epoch in the mark of a document of the same issuer that the device took with `Open`. The mark is checked as for that document. With no such document it is `signed_nothing_held`, and after an epoch that began without the key of the mark `signed_epoch_ended`. A device needs no network for a record.

**A record ends with its epoch, whatever the reason of the new one, a planned change too.** The key before can still be in the key set then; its records are stale all the same. So a product signs its records at each request from its own rows and keeps no signed record, and a client fetches them again. Work that waits with old records must be given new ones: a queued task that carries a record from before the new epoch is refused when it runs.

## The mark of a device

For each issuer, name and person the device keeps the epoch, its public key, the document it took last with its `seq` and `iat`, and the highest `iat` it took in the epoch.

| Refused | Code |
|---|---|
| An older epoch than the marked one, or than the newest one when the epochs are read | `signed_older_epoch` |
| A held document of an epoch that ended with a stolen or lost key or a backup | `signed_epoch_ended` |
| A lower `seq`; the same `seq` with an older `iat` | `signed_older_seq`, `signed_older_time` |
| A key that is not the one of the document's epoch, although it is still published | `signed_wrong_epoch_key` |
| A higher epoch than the issuer publishes | `signed_epoch_unpublished` |
| What the product's rule refuses. The mark then stays as it was | `signed_refused_by_rule` |
| Everything, while the mark cannot be read or written, or does not fit its document | `signed_mark_unavailable` |

- **The clock.** When the device's clock is behind the highest `iat` it took, that `iat` is the present moment for the expiry, and `ClockJumped` is told. A new document may be 60 seconds ahead of the clock, or as late as that `iat`, so false documents cannot carry it forward step by step. Nothing of the device's own clock is kept, so a clock that once stood in the future leaves nothing behind.
- **After the expiry.** `Held` gives the last document of the expected person, checked again, and since when it is expired. Whether it still counts is the product's choice. Only `signed_nothing_held` means that there is none.
- **The rule** sees the body of the held document and of the new one. The held one is missing when there is none, and after an epoch that began with another reason than `changed`.
- **What the device learned stays.** When the walk meets an epoch that began with another reason than `changed`, the mark keeps that epoch, also when the new document is refused. The documents of the epochs before it are refused from then on, and `Held` says `signed_epoch_ended`. The document, `seq` and `iat` of the mark stay as they were.
- `FileMarks` keeps a mark as a file and may be shared by several programs. Every call holds the lock of the folder, and the system gives it back when a program dies. It is a file too, so marks on a disk that cannot be written cannot be read either: `Held` is then `signed_mark_unavailable`. Never remove the file `lock` while a program runs. Best give the marks a folder of their own: `ForgetMark` removes files named `new-...`, which a program that died left there. One that the system does not let go stays, and can hold a document of a person. A folder in the place of a mark is moved to `aside-...`, and is left there if it holds something. The file system needs locks. They are there for Linux, macOS, iOS, Android, the BSDs and Windows, and were tried on Linux and macOS only. On another system `NewFileMarks` is an error. An app with a store of its own implements `Marks`. Its `Save` must compare the revision and write in one step, and the revision must go on after `Forget`, so that a call from before cannot bring a mark back.

## The epochs

An issuer publishes `{"statements":[...]}` at `<issuer>/.well-known/epochs`: a statement for every epoch since the first, in order. A statement is a JWS in the general JSON form (RFC 7515 section 7.2.1) with the `typ` `odin-epoch+jws` and the payload:

```json
{ "v": 1, "iss": "https://odin.example.com/thing", "tid": "tnt_...", "epoch": 2, "reason": "changed",
  "at": 1798400000, "kid": "...", "jwk": { }, "previous": "..." }
```

`jwk` is the public key of the epoch, `kid` its thumbprint, `previous` the `kid` of the key before, or null in the first.

| `reason` | Signed by | The document that a device holds from the epoch before |
|---|---|---|
| `first` | the key itself | |
| `changed` | the new key and the old one | holds until its `exp` |
| `stolen`, `lost`, `restored` | the new key alone | is worth nothing once the device takes the new epoch |

A document of a higher epoch makes the device read the list and walk from its mark to the newest epoch. Every statement must be of the expected issuer and tenant (`signed_chain_foreign`), be an epoch statement (`signed_chain_wrong_type`) and be signed by its own key (`signed_chain_wrong_signature`). Then each step:

- The numbers rise by one (`signed_chain_gap`), and `previous` names the key of the step before (`signed_chain_wrong_previous`).
- `changed` is also signed by the key that the device trusted at the step before (`signed_chain_old_key_missing`). The mark holds that key, so the published set need not.
- For another reason the device trusts the https address of the issuer, as it does for the key set.
- `restored` may leave a gap in front of it. It then follows the statement in front of it in the list, because the backup can be older than what the device has seen.

A device without a mark takes the newest epoch on the word of the address. A list that cannot be read is `signed_chain_unavailable`, one of another form `signed_chain_malformed`.

## What this does not solve

- Whoever holds the signing key and reaches a device can give it a document with a huge `seq`. The device then refuses every true document of that epoch, and says so, until a new epoch begins.
- Whoever holds the key and also stands between the device and the issuer can publish epochs of their own. The repair is on the device: `ForgetMark` removes the marks of one issuer and returns a note, which the app must record.
- Whoever can write the store of the marks can remove a mark, or put a key and a document of their own there, which `Held` then gives. An app that needs more brings a store that is protected.

## Depends on

The standard library only, so that a program on a device can use it. A test holds this.

## Rules

- The issuer, the tenant, the person, the name and the type come from the place's own settings and from the caller's credential, never from the document.
- An error can hold a second code inside, such as `signed_wrong_tenant` inside `signed_mark_unavailable`. The outer one, which `errors.As` finds, is the refusal.
- Nothing that is left out passes: `Open` returns an error for an empty expectation, for a way that is missing, and for a person that is neither named nor declined with `NoPerson`. With `NoPerson` a document that names a person is refused.
- Keys are read at `<issuer>/.well-known/jwks.json`, over https, or over http from this machine only. A redirect is not followed. The set of each issuer is kept apart, and a key counts only under its own thumbprint.
- A set is read again after an hour and for an unknown `kid`, at most every 10 seconds. So a new key can be unknown for that long. The next read begins after 50 minutes, beside the calls. While the issuer is away the keys that were read stay in use. For an hour after a read that failed, no call for one of them waits for the next read.
- A key inside a document has no effect. A document with a critical header member (`crit`) is refused.
- `Seal` keeps the body byte for byte, so it takes only one JSON value without space around it.
- `ETag` gives the value with its quotes. `NotModified` is true only for the same key, epoch, `seq` and strings, in the first half of the life.

## Test

```sh
go test ./pkg/signed
go test ./pkg/signed -run 'TestOpen_EachStep|TestDevice_Stories$' -update # writes testdata anew, with new keys
go test ./pkg/signed -run 'TestOpenRecord_EachStep' -update             # the same for testdata/records
```

`testdata/records/cases.json` has the same for records on a cluster: the key sets, and for each file the `typ`, the issuer, the tenant, the head and the refusal, or the body when it opens.

A library in another language reads `testdata/cases.json`: the key sets, and for each file what is expected, the time, the head and the refusal, or the body when it opens. `person` is null where a document for nobody is expected. `testdata/device.json` has stories of a device: what the issuer publishes at each step, what the device does, and what comes of it.
