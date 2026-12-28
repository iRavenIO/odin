# pkg/blob

Reads and writes the object store (S3 protocol). Every object lies under `<tenant>/<product>/`.

| File | What it does |
|---|---|
| `blob.go` | `Open`, `Put`, `PutIfAbsent`, `Get`, `GetRange`, `Delete`, `List`, `Presign`, `PresignPut`, `Versions`, `Refusal` |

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

## Depends on

`pkg/errs`, `pkg/ids` and the MinIO client. Huginn, Saga, Muninn, Odin's test of the object store and `pkg/testkit` use it.

## Rules

- A key has at most 900 bytes and no empty part, `.` or `..`. So no key leaves the product's path.
- A missing object is `not_found`. `Delete` of a missing object succeeds.
- A fault is `store_unavailable`. The store's own words are dropped; `Refusal` gives its code and status.
- `PutIfAbsent` needs a known size. Some stores do not honour the condition.
- `List` returns at most 1,000 objects.
- In a bucket with versions, `Delete` leaves the old version there. `Versions` tells whether the bucket keeps them: true when versioning is enabled or suspended, false when it was never set or the store does not know the call (status 501). Any other error is returned.

## Test

```sh
go test ./pkg/blob
go test -tags=integration ./pkg/blob
```

The second needs the development stack. It makes a bucket of its own and removes it.

## Not finished

The test against a real store is in `pkg/testkit` (`files_integration_test.go`).
