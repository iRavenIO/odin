# pkg/mailcode

The closed lists of codes that a mail of Odin turns into words.

| File | What it does |
|---|---|
| `mailcode.go` | `DagrOutcomes` and `DagrReasons`, the codes of three of Dagr's mails |

## Use

```go
for _, code := range everyReasonThisProductSends {
	require.Contains(t, mailcode.DagrReasons, code)
}
```

## Depends on

Only the standard library. `internal/mail` reads the lists, and the product that sends the mails tests against them.

## Rules

- A mail command with a code that is not in its list is dropped as `invalid`.
- A new code comes in here and gets its sentence in `internal/mail/builtin.go`, in every language, in the same change.
- A code is never removed while a released product can still send it.

## Test

```sh
go test ./pkg/mailcode
```
