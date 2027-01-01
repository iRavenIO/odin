# internal/outbox

Sends the events of Odin's own changes. Each one was written into the table `odin_event_out` in the transaction of its change (`internal/store/event.go`), so a queue that is away and a copy that stops lose none.

| File | What it does |
|---|---|
| `outbox.go` | `After` lets the events of a change go and sends a few; `Flush` sends all that wait; `Keeper.Keep` does that every ten seconds and counts what is left |

## Use

```go
m, err := s.Event("odin.odin.webhook.changed", actor, data)
found, err := s.DeleteWebhook(ctx, id, m)
err = outbox.After(ctx, s, q, nil) // an error is no fault of the change: the event waits
```

## Depends on

`internal/store` and `pkg/queue`. `internal/config` and `internal/events` call `After` when they have written. The service `events` runs `Keeper.Keep`, for both.

## Rules

- The oldest event goes first, and one that the queue does not take stops the rest. So the order of the changes stays, also with several copies at work.
- The event of a setting waits until its entry is in the cache (`Store.Release`), because a service that gets the event reads the entry at once. When the copy stops in between, the event goes after 30 seconds. Later events wait behind it.
- An event is removed when the queue has it. One that is sent again has the same id and time: the queue drops it within two minutes, and the record of events holds it once at any time.
- A request sends the events of its own change and ten more at most, the oldest first. What else waits, after a long outage, is left to the pass of the service `events`.
- `After` holds up a request for five seconds at most, with the step that lets its events go. `Flush` holds up its caller as long.
- The gauge `odin_events_waiting` of the service `events` is how many events were in the table after the last pass, held ones too. It is zero when none waits.
- After the restore of an old backup, the events that waited then are sent again. The record of events holds each once. A webhook may get one twice, with the same id.
- An event that is too large for the queue is dropped with a line in the log, since it would hold up all others for ever.

## Test

```sh
go test ./internal/outbox ./internal/store
```
