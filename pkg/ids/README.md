# pkg/ids

The ids of every record: a prefix, an underscore and a ULID in lower case, such as `usr_01...`.

| File | What it does |
|---|---|
| `ids.go` | `New`, `Valid`, `Prefix`, `Time` |

## Use

```go
id := ids.New("usr")
ok := ids.Valid(id, "usr") // true
```

## Depends on

`github.com/oklog/ulid`. All services and many packages here use it.

## Rules

- A prefix is lower-case letters. Another one stops the program.
- Ids made later sort later, to the millisecond.
- An id is not a secret. It tells when it was made.

## Test

```sh
go test ./pkg/ids
```
