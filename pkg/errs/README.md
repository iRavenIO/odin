# pkg/errs

The error codes an installation can answer. One code has one status and one meaning.

| File | What it does |
|---|---|
| `errs.go` | The shared codes, `Register`, `New`, `Is`, `Write` |

## Use

```go
errs.Register("demo_name_taken", 409, "Another thing has this name.") // once, at start
return errs.New("demo_name_taken", map[string]any{"name": name})
```

The answer is `{"error": {"code", "message", "request_id", "details"}}`.

## Depends on

Only the standard library. Every service and most packages here use it.

## Rules

- A code registered twice, or `New` with an unknown code, stops the program. Both are faults of the program.
- The message is a fixed sentence. What differs goes into `details`, and `details` holds no secret.
- The codes that every service shares are in `errs.go`. A product registers its own.

## Test

```sh
go test ./pkg/errs
```
