# internal/domain

The types and rules of Odin that touch no store and no HTTP: what a setting is, what a value of it must be, and the roles.

| File | What it does |
|---|---|
| `setting.go` | `Def`, `Constraint`, `Declaration`, `Validate`, `CheckConstraints` and the limits |
| `ids.go` | The prefixes of Odin's ids. Registers Odin's error codes and the permissions of each role |
| `webhook.go` | The limits of the webhooks and what a type prefix may be |
| `alert.go` | The form of an alert's key, severity and data |
| `setting_test.go` | The rules of each type of setting |

## Use

```go
low := 1.0
def := domain.Def{Name: "odin.alerts.repeat_hours", Type: "number", Min: &low}
err := domain.Validate(def, json.RawMessage("0")) // setting_invalid, rule "min"
```

The types of a setting are `bool`, `number`, `text`, `list`, `map` and `secret`. A text can also have to be a `url`, `hex_color`, `timezone`, `bcp47`, `name` or `manager_right` (what `authz.Right` accepts).

## Depends on

`pkg/authz` and `pkg/errs`. `internal/config`, `internal/events`, `internal/publish`, `internal/store` and the root package import it.

## Rules

- A number is a whole number.
- A refusal names the setting and the rule, never the value, because the value may be a secret.
- Error codes and roles are registered when the package is loaded. A test that imports it gets them.
- The only constraint is `at_least_one_true`. A name without a value counts as false.

## Test

```sh
go test ./internal/domain
```
