# pkg/logx

The structured log, in JSON. It offers a fixed set of attributes, so that a user's value is not logged by accident.

| File | What it does |
|---|---|
| `logx.go` | `Setup`, `Event`, `Request`, and one function for each attribute |

## Use

```go
logx.Setup(os.Stdout, "demo", false)
logx.Event(ctx, "thing.made", logx.ID(id), logx.Count(1))
```

## Depends on

`pkg/ids`. All services and many packages here use it.

## Rules

- A message and an error kind are words the code wrote, never the text of an error.
- There is no attribute for free text. `ID` writes only what has the form of an id.
- Of a line that a library writes through `slog`, only the time and the level are kept.
- A route is logged by its pattern, never by its path.

## Test

```sh
go test ./pkg/logx
```
