# event-envelope, version 1

The envelope of every message on Odin's queue: events that tell what happened, and commands that one product reads. Owner: Odin, `pkg/queue` (`Envelope`, `Message`).

| Field | Meaning |
|---|---|
| `v` | The number of this form. Always `1`. A reader drops a message with another number |
| `id` | The id of the message. The queue keeps one message of an id for two minutes, so a sender that runs again does not send it twice. The queue gives `evt_` and 26 characters; a sender may give an id of its own |
| `at` | When the sender made the message: UTC, with milliseconds, as `2026-12-22T10:00:00.000Z` |
| `tenant` | The id of the installation's tenant. A reader drops a message of another tenant |
| `type` | The subject without the leading `odin.`: `<product>.<thing>.<what happened>` for an event, `cmd.<product>.<verb>` for a command. At least three parts, none empty, no `*`, no `>` and no space |
| `actor` | Who caused the message: `kind` (such as `user`, `key`, `service`) and `id`. Left out when nobody did, as with a timer |
| `data` | What the message tells. Its form belongs to the `type` |

There is no other field.
