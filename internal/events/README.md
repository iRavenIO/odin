# internal/events

The service `events`. It keeps the record of every event of the installation, lets members read it, and sends events to the tenant's own servers as webhooks, and keeps and mails alerts.

Products publish events on the queue. This folder writes each one to the table `odin.event` in ClickHouse, and serves `GET /odin/v1/events`.

## Files

- `service.go`: the `Service`, and the connection to the trace store that is set now.
- `record.go`: the consumer `odin-events-record`, which writes batches of messages.
- `read.go`: the reading statement and its limits.
- `routes.go`: the route, and the checks of what a caller asks for.
- `ttl.go`: keeps the table's TTL equal to `odin.events.keep_days`.
- `webhooks.go`: the routes of the webhooks and their secrets.
- `deliver.go`: the consumers `odin-events-webhooks` and `odin-events-deliver`, the tries, the list of calls and the switching off.
- `alerts.go`: the consumer `odin-events-alerts`, the mails of the alerts, who receives them, and their routes.
- `releases.go`: the consumer `odin-events-releases`, which tells Vör of each installed release.
- `*_test.go`: the tests. `relay_integration_test.go` is a relay that stands in for a store that is down or silent.

## Use

```
GET /odin/v1/events?type=heimdall.user.&id=usr_...&from=2026-12-01T00:00:00Z&limit=50
```

It needs `odin.events.read`. All four roles hold it, and a key with that scope. `openapi.yaml` describes it. The answer is shown working by:

```sh
go test -tags=integration ./internal/events
```

## Webhooks

A receiver gets the event's envelope as the body, with `odin-webhook-id`, `odin-webhook-timestamp` and `odin-webhook-signature`. It checks the signature over the bytes it received, refuses an old timestamp, and refuses an id it has already handled: a delivery can arrive twice.

```go
func verify(secret string, h http.Header, body []byte, now time.Time) bool {
	at, err := strconv.ParseInt(h.Get("odin-webhook-timestamp"), 10, 64)
	if err != nil || now.Sub(time.Unix(at, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret)) // the whole secret, "whs_" included
	mac.Write([]byte(h.Get("odin-webhook-timestamp") + "."))
	mac.Write(body)
	want := "v1=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(h.Get("odin-webhook-signature")))
}
```

- The address is judged by `pkg/netguard` when it is saved and again when it is dialled. No redirect is followed. Of an answer only the status is read.
- Commands are never sent. Neither is a message the record leaves out.
- An endpoint of a person who is no member any more is switched off. That person is who made it, or last changed its address or switched it on.
- One copy makes 100 calls at once, 4 of them at most to one endpoint. 5,000 deliveries of one endpoint may wait; more are dropped and counted.
- A delivery is tried 8 times over 45 hours. An endpoint that has failed for 3 days is switched off.

## Alerts

- A product raises and clears only keys under its own name. `data` keeps ids, numbers, switches and one-word names. The name of a group or a key in the alert (`subject_name`) is read from `heimdall:names` and never from a message.
- Only a newer word changes an alert, so messages may repeat and arrive late.
- The mails are asked for first and noted after, with request ids that are the same when asked again.
- One person gets at most 10 alert mails an hour. An alert under `odin.mail.` is mailed once for each time it is opened.
- Who is mailed comes from Heimdall's member events. Members older than what the queue still holds are not known, and a suspended member is still mailed.
- A private address is called only while `odin.net.allow_private` is on and the webhook has `may_reach_inside`: its address was written by somebody with `odin.settings.write`. Without that right a test and the list of deliveries tell of such a webhook only the status.
- A person who makes, changes, switches on or removes a webhook, or gives it a new secret, needs a proof of who they are from the last 10 minutes. Switching one off needs none. A key of the installation with `odin.webhooks.write` needs none, and the event names the key.
- A caller without `odin.webhooks.write` sees only the scheme and host of an endpoint.

## Depends on

`internal/domain` (codes and roles), `internal/store` (the endpoints), `pkg/netguard`, `pkg/cache`, `pkg/queue`, `pkg/ch`, `pkg/migrate`, `pkg/authz`, `pkg/httpx`, the settings of the resource `trace_store`, and the migration `migrations/clickhouse/0001_event.sql`. `internal/app` uses this package.

## Rules

- The event of a changed or switched off webhook, and its alert, are written with the change. This service sends what waits in the database every ten seconds, also for `config` (`internal/outbox`).
- A batch is acknowledged only after its insert. If the insert fails, the whole batch comes again. The queue keeps events for 14 days.
- A repeated message has the same id, time and type. The store merges such rows, and every read uses `FINAL`.
- A message that cannot be read, or that the table cannot hold, is ended and counted (`odin_events_malformed_total`). The others go on.
- Commands (`odin.cmd.>`) are never recorded: they can hold codes and links.
- `data` is kept as the publisher wrote it. A publisher must not put a secret or a person's content into an event.
- `ids` lists the values in `data` that have the form of an id. Names of fields are not counted.
- Every reading statement names the tenant, sends values as parameters, and has limits on time, rows and memory. What the store says is in no answer and no log.
- A row older than `keep_days` is not shown, although the store removes it only when it next merges.
- The range is 24 hours by default and 31 days at most.

## Test

```sh
go test ./internal/events
go test -tags=integration ./internal/events
```

The second needs the development stack. Each test uses a tenant, subjects and a consumer of its own, and removes them. No test stops a server.

## Not finished

- The alert rows are never removed.
- A page takes the default range from the time of the request. Following `next_cursor` without `from` and `to` can skip events at the old end of the range.
