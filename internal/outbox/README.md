# internal/outbox

Sends the events of Odin's own changes. Each one was written into the table `odin_event_out` in the transaction of its change (`internal/store/event.go`), so a queue that is away and a copy that stops lose none.

| File | What it does |
|---|---|
| `outbox.go` | `Flush` sends what waits; `Keep` does it every ten seconds |

## Use

```go
m, err := s.Event("odin.odin.webhook.changed", actor, data)
found, err := s.DeleteWebhook(ctx, id, m)
err = outbox.Flush(ctx, s, q) // an error is no fault of the change: the event waits
```

## Depends on

`internal/store` and `pkg/queue`. `internal/config` and `internal/events` flush after a write. The service `events` runs `Keep`, for both.

## Rules

- The oldest event goes first, and one that the queue does not take stops the rest. So the order of the changes stays, also with several copies at work.
- The event of a setting waits until its entry is in the cache (`Store.Release`), because a service that gets the event reads the entry at once. When the copy stops in between, the event goes after 30 seconds. Later events wait behind it.
- An event is removed when the queue has it. One that is sent again has the same id and time: the queue drops it within two minutes, and the record of events holds it once at any time.
- `Flush` holds up its caller for five seconds at most.
- An event that is too large for the queue is dropped with a line in the log, since it would hold up all others for ever.

## Test

```sh
go test ./internal/store
```
