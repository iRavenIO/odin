# dev

The outside systems an Odin service needs while it is being developed, as one Docker Compose file. It is for a developer's machine only. It is not a model for an installation.

| Path | What it is |
|---|---|
| `compose.yaml` | The systems and their ports, all bound to 127.0.0.1 |
| `up.sh` | Starts the stack, prepares it and runs `check.sh` |
| `check.sh` | Tests every system from this machine, one line per test |
| `down.sh` | Stops the stack. With `-v` the data is deleted too |
| `stack.env` | The addresses a service or a test uses, with their development values |
| `keyservice.token` | The development token of the key service |
| `forseti-effective.token`, `forseti-documents.token` | The development tokens of Forseti's two services, each with the rights of its policy |
| `brokkr-sign.token`, `brokkr-library.token` | The same for Brokkr's two services |
| `sleipnir-api.token`, `sleipnir-work.token` | The same for Sleipnir's two services |
| `dagr-api.token`, `dagr-tick.token` | The same for Dagr's two services |
| `mimir-door.token`, `mimir-api.token` | The same for Mímir's two services |
| [`init/`](init/README.md) | What is prepared after the start |

## Use

```sh
dev/up.sh
dev/check.sh
dev/down.sh
```

It needs Docker with Compose and `curl`.

`up.sh` first pulls the images that are missing. An image that is there is not pulled again, also not one with the tag `latest`. A pull that fails is tried again, five times in all with a growing wait, and each failure is shown in the words of Docker.

## What runs

| System | Port on 127.0.0.1 | Holds |
|---|---|---|
| rqlite, three nodes | 4001, 4011, 4021 | The small data, in memory |
| OpenBao | 8200 | The keys that seal secrets |
| Valkey, one node in cluster mode | 6379 | Sessions, counters, published entries |
| NATS with JetStream | 4222, monitoring 8222 | Messages between services |
| RustFS | 9000 | Objects, bucket `odin-dev` |
| ClickHouse | 8123 (HTTP), 19000 (native) | Traces, usage, events |
| Mailpit | 1025 (SMTP), 8025 (pages) | Every mail a service sends |

## Depends on this

The integration tests of Odin, Heimdall, Huginn, Saga, Muninn, Forseti and Brokkr. They find the stack through [`pkg/testkit`](../pkg/testkit/README.md).

## Rules

- Every password and key here is a fixed development value. Never use this folder to deploy.
- One stack is shared. A test that stops a part, and each proof, runs alone.

## Test

`dev/check.sh` ends with status 1 if any check failed.
