# pkg/detect

Finds personal data in a text, so that it can be masked before it is stored, or a call refused.

| File | What it does |
|---|---|
| `detect.go` | `Find`, `Search`, `Mask`, `MaskCounted` |
| `config.go` | `New`: a detector from its name and settings |
| `view.go` | Reads the text as a person would: JSON escapes, other digits, invisible characters |
| `email.go`, `phone.go`, `ip.go`, `numbers.go`, `words.go` | The built-in detectors |
| `regex.go` | The owner's patterns, with a bound on the work |

## Use

```go
email, err := detect.New(detect.Email, nil)
if err != nil {
	return err
}
masked := detect.Mask("write to ann@example.com today", []detect.Detector{email})
// "write to [email] today"
```

The names are `email`, `phone`, `card`, `iban`, `ip_address`, `words`, `regex`, `max_chars`. The last three take settings, for example `{"words": ["secret"]}`, `{"patterns": ["A-[0-9]+"]}`, `{"max": 4000}`.

## Depends on

Only the standard library. Saga, Huginn and Odin's `internal/config` use it.

## Rules

- Spans are byte offsets in the text as given.
- The package logs nothing, and no error holds a value it was given.
- `phone` also finds other long numbers, such as a Unix time or an order number.
- A pattern that uses up its budget marks the rest of the text as found.

## Test

```sh
go test ./pkg/detect
```
