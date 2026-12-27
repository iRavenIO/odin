# pkg/clock

The time behind an interface, so that a test can set it.

| File | What it does |
|---|---|
| `clock.go` | `Clock` with `Now()`, and `System`, the machine's clock in UTC |

## Use

```go
type job struct{ clock clock.Clock }

real := job{clock: clock.System{}}
test := job{clock: testkit.Clock(time.Unix(0, 0))}
```

## Depends on

Only the standard library. Every service and several packages here use it.

## Rules

Code whose result depends on the time takes a `Clock`. A test then moves the time and does not sleep.

## Test

There is nothing to test in this folder.
