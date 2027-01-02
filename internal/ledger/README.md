# internal/ledger

Tells [Vör](https://github.com/iRavenIO/vor), the ledger of an installation, of what Odin did. In an installation without Vör it tells nobody and keeps nothing in its place.

| Event | When | What it says | Who sends it |
|---|---|---|---|
| `setting.changed` | before a setting is written, and after | the setting, its new version (`0`: back to its default), the SHA-256 of the old and of the new value, who changed it | `config` |
| `release.installed` | after an upgrade | the version, the products that are on, and the digest of the image if the job has `ODIN_IMAGE_DIGEST` | `events` |
| `alert.raised`, `alert.closed` | after an alert began or ended, once for each time | the alert, its product, key and severity | `events` |

## Rules

- No event holds the value of a setting. Of a secret there is no digest either, because a short secret can be found by it.
- Both records of a changed setting have the same `source_id`. The first has the outcome `running`, the second `ok` or `error`. A first one without a second means that nobody knows the end.
- When the first record cannot be written, the setting stays as it is: `503 act_not_recorded`. `cause` in `details` is `too_many_waiting`, `not_written` or `installation_unknown`.
- An alert or a release that cannot be recorded is logged, and nothing else changes.
- The values that `odin setup` writes into a new installation are not recorded.

## What a deployment gives

Each copy of `config` and of `events` is a sender of its own:

1. A folder of its own that outlives it, writable by the user 65532: `ODIN_VOR_DIR`, or `/var/lib/odin/vor`. Its keys lie there, and the records that wait.
2. A key with the scope `vor.send` in a file: `ODIN_VOR_TOKEN_FILE`, or `/var/run/odin/vor.token`.
3. `ODIN_VOR_URL` when Vör is not reached at `ODIN_BASE_URL`.
4. Somebody who approves the sender `odin` in Vör. Until then the records wait, at most as many as `odin.ledger.waiting` says.

## Test

`go test ./internal/ledger` builds each record as the sender does. `ledgertest` has a ledger for the tests of other packages.
