# pkg/blob

Reads and writes the object store (S3 protocol). Every object lies under `<tenant>/<product>/`.

| File | What it does |
|---|---|
| `blob.go` | `Open`, `Put`, `PutTold`, `PutIfAbsent`, `PutIfAbsentTold`, `Get`, `GetRange`, `Stat`, `Delete`, `List`, `Folder`, `Presign`, `PresignPut`, `Versions`, `Refusal` |
| `lock.go` | `LockState`, `PutRetention`, `GetRetention`, `PutLegalHold`, `GetLegalHold`, `ListVersions`, `GetVersion`, `DeleteVersion` |

## Use

```go
store, err := blob.Open(blob.Config{Endpoint: "http://127.0.0.1:9000", Bucket: "bucket",
	AccessKey: key, SecretKey: secret, Tenant: tenant, Product: "saga"})
if err != nil {
	return err
}
err = store.Put(ctx, "media/one", strings.NewReader("hello"), 5)
```

`Open` sends nothing. The bucket must exist.

`PresignPut` makes an address for one upload and signs headers with it: `Content-Type`, `Content-Length`, `Content-Md5` and `X-Amz-Checksum-Sha256`, no others. The uploader must send the same values. With the length and the checksum the store takes only the bytes the address was made for.

### Keep a version until a date

A bucket that was made with the lock (S3 Object Lock) refuses to delete a version while a retention or a legal hold keeps it.

```go
state, err := store.LockState(ctx) // state.Locks: the bucket has the lock
...
err = store.PutRetention(ctx, "evidence/one", version, blob.Compliance, until)
```

- The package changes no bucket. Whoever makes the bucket gives it the lock.
- `Compliance` cannot be ended by anybody before its time, also not by the operator. `Governance` can be ended by a user of the store with a right of its own. This package never does it.
- An end earlier than the one that is set is `ErrEarlier`. An end is taken up to the next whole second.
- In a bucket without the lock these calls are `ErrNoLock`. Each one asks for the state first, which is two requests more, and `PutRetention` also reads the retention that is set.
- A store can refuse to change the mode of a retention that has not ended, also from `Governance` to `Compliance`. That is `store_unavailable`, and `Refusal` gives the code.
- A legal hold has no end. It stays until `PutLegalHold` with `false`.
- The lock keeps versions. `Put` and `Delete` of the same key still work, and leave the kept version under them.
- `ListVersions` gives versions and delete markers. `DeleteVersion` of a delete marker brings the object back.

## Depends on

`pkg/errs`, `pkg/ids` and the MinIO client. Huginn, Saga, Muninn, Odin's test of the object store and `pkg/testkit` use it.

## Rules

- A key has at most 900 bytes and no empty part, `.` or `..`. So no key leaves the product's path.
- A missing object is `not_found`. `Delete` of a missing object succeeds.
- A fault is `store_unavailable`. The store's own words are dropped; `Refusal` gives its code and status.
- `PutIfAbsent` needs a known size. Some stores do not honour the condition.
- `List` returns at most 1,000 objects. When the context ends before the list is whole, it is an error and not a shorter list.
- `Folder` gives what lies right below a folder, without an end at 1,000. It holds one page in memory.
- An ETag is the word of the store for one state of an object. Do not take it for the MD5 of the bytes.
- `List`, `Folder` and `ListVersions` take only a list for one. Any other answer that says success, such as the page of a proxy, is `store_unavailable`.
- In a bucket with versions, `Delete` leaves the old version there. `Versions` tells whether the bucket keeps them: true when versioning is enabled or suspended, false when it was never set or the store does not know the call (status 501). Any other error is returned.

## Test

```sh
go test ./pkg/blob
go test -tags=integration ./pkg/blob
```

The second needs the development stack. It makes buckets of its own and removes them. One stays, with a version in it that is kept for a day: nothing can delete it before.

## Not finished

The test against a real store is in `pkg/testkit` (`files_integration_test.go`).
