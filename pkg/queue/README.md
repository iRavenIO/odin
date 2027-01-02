# pkg/queue

The messages between products, over NATS JetStream. Delivery is at least once.

| File | What it does |
|---|---|
| `queue.go` | `Open`, `Publish`, `Consume` |
| `about.go` | `PublishTold` and `EnvelopeTold`: a message that also says in general words what it is about (`About`) and which run caused it (`Cause`). An unknown kind and a text that is too long are refused |
| `streams.go` | The streams, their sizes, and `EnsureStreams` |
| `batch.go` | `ConsumeBatch`, `Delivery.Refuse`, `Delivery.Later` and `Waiting`; a `Delivery` carries `Sequence`, its place in the stream, and `Arrived`, when the queue took it: the queue's own time, the same at each delivery |
| `each.go` | `ConsumeEach`: several messages at once, each acknowledged by itself; `PublishAs`: an id of the caller's own; `Send`: a message of `Envelope` that was kept elsewhere first, with its id and time |
| `follow.go` | `Follow`: every copy gets each message |
| `plain.go` | Messages that no stream keeps, on `odin.live.*` |

## Use

```go
q, err := queue.Open("nats://127.0.0.1:4222", tenant)
if err != nil {
	return err
}
defer q.Close()
err = q.Publish(ctx, "odin.saga.trace.deleted", queue.Actor{}, map[string]string{"id": id})
```

A handler of `ConsumeBatch` can end a message or leave one for later, while the others are acknowledged:

```go
for _, d := range batch {
	switch {
	case cannotEverBeHandled(d):
		d.Refuse()
	case notYet(d):
		d.Later(30 * time.Second)
	}
}
return nil
```

## Streams

The streams of commands, and the products whose events `EVENTS` takes, come from the table in [`pkg/product`](../product/README.md).

| Stream | Kept | A message goes | At most, each copy | Small | What it holds |
|---|---|---|---|---|---|
| `EVENTS` | 14 days | after its time | 4 GiB | 1 GiB | ids and numbers, about 1 KB each |
| `MAIL` | 1 hour | when acknowledged | 64 MiB | 16 MiB | a mail's values, about 1 KB each |
| `TRACE` | 24 hours | when acknowledged | 2 GiB | 512 MiB | one span, up to 1 MiB |
| `WEBHOOK` | 5 days | when acknowledged | 256 MiB | 64 MiB | one delivery, about 1 KB |
| `VOR` | 7 days | when acknowledged | 64 MiB | 16 MiB | the number of a block to index, about 250 bytes each |
| `SLEIPNIR` | 1 hour | when acknowledged | 16 MiB | 4 MiB | the id of a run that waits, about 250 bytes |
| `BIFROST` | 7 days | when acknowledged | 256 MiB | 64 MiB | one command for Bifröst, about 1 KB |
| `DAGR` | 24 hours | when acknowledged | 64 MiB | 16 MiB | a pointer to one delivery for Dagr, about 250 bytes |

The reckoning:

- `EVENTS` keeps everything for 14 days. 4 GiB is about 4 million messages of 1 KB, or 290,000 a day. An installation with more fills it, and then new events, usage records among them, are refused until old ones end.
- Forseti's events are in `EVENTS` too: one for each saved policy document, one for each change of the signing key, and alerts. They are small and rare, so the bound stays as it is. Forseti has no stream of commands.
- So are Brokkr's: one for each entry made or changed, one for each version offered, checked, made current, withdrawn or blocked, one for each change of the signing key, and alerts. Brokkr has no stream of commands.
- `TRACE` holds only what Saga has not yet taken. 2 GiB is 2,000 spans of the largest size, or 100,000 of 20 KB.
- `MAIL` takes 64,000 mails in an hour, `WEBHOOK` 250,000 deliveries that wait.
- `BIFROST` has the bounds of `WEBHOOK`: 256 MiB is about 250,000 commands that wait, 64 MiB about 62,000. Bifröst's events are in `EVENTS`.
- `SLEIPNIR` holds the ids of runs that wait for a worker. Workers also look for such runs every 10 seconds, so an hour is enough, and a full stream loses nothing: 16 MiB is about 65,000 of them, 4 MiB about 16,000.
- `DAGR` carries a pointer to the object that holds a delivery and never its bytes: 64 MiB is about 260,000 of them, 16 MiB about 65,000. A delivery that waits longer than a day is lost.
- `VOR` carries pointers and never records: 64 MiB is about 260,000 of them, 16 MiB about 65,000.
- The sum is 6.7 GiB. `RoomNeeded` gives it with the locks: 7,198,474,240 bytes. Where installations share a server, the account of each has at least this `max_file`, for each copy. On a server alone that is one copy: such a server first counts three and says that it has no storage, and `EnsureStreams` then asks for one. A server reserves a stream's bound when the stream is made. A server with less room than the sum refuses to make the stream that no longer fits ("insufficient storage resources"), and `migrate` fails. By default a NATS server takes three quarters of the free disk, so a volume of 10 GiB holds all. In a cluster of three, each server holds a copy of each stream and needs the same.

The boot setting `ODIN_QUEUE_SIZE=small` gives every stream the bound of the column "Small", 1,800,404,992 bytes in all with the locks. It is for a server with little disk: `EVENTS` then holds about 72,000 messages a day. Every product of an installation must have the same setting, because each `migrate` brings the streams to its own, except those that a newer version has set.

`TRACE` is Saga's, `VOR` is Vör's, `SLEIPNIR` is Sleipnir's, `BIFROST` is Bifröst's and `DAGR` is Dagr's. `EnsureStreams` with the names of products leaves out a stream that only another product reads; without a name it makes all but `SLEIPNIR`, `BIFROST` and `DAGR`, which wait for their product to be named. It never removes one. Bifröst is no product of `ODIN_PRODUCTS`: its own `migrate` names it, so only an installation that runs Bifröst has the stream.

Before an installation takes this version:

- Without `ODIN_PRODUCTS`, `odin migrate` makes every stream but `SLEIPNIR`, `BIFROST` and `DAGR`, so `VOR` too. An account whose `max_file` is the sum of the version before, 6,779,043,840 bytes (small: 1,695,547,392), has no room for it: `migrate` stops with "too little storage for the stream VOR" and does not reach the files of the trace store. Raise `max_file` to the new sum first, or name the products in `ODIN_PRODUCTS`.
- A product built with release 0.6.2 or an older one sets the subjects of a stream to those it knows. Its `migrate` takes `odin.vor.>` out of `EVENTS` again, and publishing there then fails. Every product of an installation must have a newer version before Vör publishes.

An installation that names Sleipnir in `ODIN_PRODUCTS` needs 16,777,216 bytes more than one without it (small: 4,194,304). One that runs Bifröst needs 268,435,456 bytes more (small: 67,108,864), and one that names Dagr 67,108,864 (small: 16,777,216). The sum above holds all three.

The same holds for `odin.forseti.>`, `odin.brokkr.>`, `odin.sleipnir.>`, `odin.bifrost.>`, `odin.gleipnir.>`, `odin.dagr.>` and `odin.mimir.>`: every product of an installation must have a version that knows the subject before Forseti, Brokkr, Sleipnir, Bifröst, Gleipnir, Dagr or Mímir publishes. Mímir's subjects are `odin.mimir.code.learnt`, `odin.mimir.code.behind` and `odin.mimir.code.verdict`; they carry ids and commits only. Dagr reads `odin.sleipnir.>` and `odin.gleipnir.>` to learn that a run ended.

From the release after 0.6.2 on, `EnsureStreams` leaves a subject of a stream that it does not know, because a newer product added it. So a subject that no product uses any more has to be removed by hand. One case loses such a subject: a `migrate` that dies while it makes a stream anew. Publishing there then fails until the `migrate` of the newer product runs again.

The limits have a number, their form, which `EnsureStreams` writes into the metadata of the stream as `odin-form`. A stream of a higher form was set by a newer product: an older one then leaves its size, its times and its way of keeping messages, and only adds the subjects that it lacks. Whoever changes one of these settings raises `streamsForm`; a test fails otherwise. An installation that goes back to an older version for good keeps the newer limits until somebody changes them by hand. A product built before the forms existed, release 0.6.2 among them, still sets everything to its own.

`EnsureStreams` also changes a stream that is there. The server cannot turn a stream that keeps its messages into a work queue, so it is made anew, and only if no message in it waits for a reader. A subject with no consumer counts as waiting. Otherwise the stream stays as it is, one log event `queue.stream_kept_old_form` says so, `OldForm` names it, and `odin migrate` prints it. Run `migrate` again later. A bound is not lowered below what a stream holds, because the server would remove the oldest messages.

To bring the development stack to these settings:

```sh
set -a; . dev/stack.env; set +a
go run ./cmd/odin migrate
```

## Depends on

`pkg/errs`, `pkg/ids`, `pkg/logx`, `pkg/clock` and `nats.go`. All services use it.

## Rules

- The envelope is the contract [`event-envelope`](../../contracts/event-envelope/v2/README.md), in the version of `Contract`. `contract_test.go` tests what this package writes and reads against its examples. A change of the envelope is a new version there, and a new `Form`.
- A subject is `odin.<product>.<thing>.<what happened>` or `odin.cmd.<product>.<verb>`.
- A handler must do no harm when a message comes again.
- A message left with `Later` waits 1 second to 5 minutes. It comes again as often as it is left, until the stream's time is over. It is not dropped for that: `ConsumeBatch` sets no highest number of deliveries. `Refuse` wins over `Later`. A batch that fails comes again whole.
- A message left for later counts as not acknowledged. The server gives no new message once `4 * Max + MaxLater` are in that state. `MaxLater` is 10,000 by default, so up to 10,000 left messages never hold up new ones.
- A message left for later is also the oldest that waits, for `Waiting`.
- A stream of commands is a work queue: its consumers must not take the same subject, and each must read from the first message.
- `Consume` does not come back by itself when its stream is made anew. Restart the service, or use `ConsumeBatch`, which does.
- A consumer is named `<product>-<service>-<purpose>`.
- `Consume` tries a message for 24 hours, then drops it and raises `<product>.consumer.stuck`.
- A message of another tenant is not handled.
- Installations that share a server have an account each. The user and password in `ODIN_QUEUE_URL` choose it.
- The streams are `EVENTS`, `MAIL`, `TRACE`, `WEBHOOK` and `VOR`. A migration makes them and keeps them to their settings.

## Test

```sh
go test ./pkg/queue
go test -tags=integration ./pkg/queue
```

The second needs the development stack. The test of two accounts builds and starts a server of its own. The tests of streams make streams with names of their own and remove them. Tests that call `EnsureStreams`, here and in other packages, bring the installation's own streams to these settings.
