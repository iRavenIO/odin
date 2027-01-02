# event-envelope, version 2

The envelope of every message on Odin's queue: events that tell what happened, and commands that one product reads. Owner: Odin, `pkg/queue` (`Envelope`, `Message`).

| Field | Meaning |
|---|---|
| `v` | Always `1`, as in version 1 of this contract. A reader drops a message with another number |
| `id` | The id of the message. The queue keeps one message of an id for two minutes, so a sender that runs again does not send it twice. The queue gives `evt_` and 26 characters; a sender may give an id of its own |
| `at` | When the sender made the message: UTC, with milliseconds, as `2026-12-22T10:00:00.000Z` |
| `tenant` | The id of the installation's tenant. A reader drops a message of another tenant |
| `type` | The subject without the leading `odin.`: `<product>.<thing>.<what happened>` for an event, `cmd.<product>.<verb>` for a command. At least three parts, none empty, no `*`, no `>` and no space |
| `actor` | Who caused the message: `kind` (such as `user`, `key`, `service`) and `id`. Left out when nobody did, as with a timer |
| `about` | Left out, or what the event is about in general words: see below |
| `cause` | Left out, or the run that caused the event: `run` is its id. `depth` is one more than that of the event which started the run, and `1` for a run that no event started. A program that starts runs can see a loop by it |
| `data` | What the message tells. Its form belongs to the `type` |

There is no other field.

`about`, for a program that does not know the `type`. Each text is an id or a word of at most 200 characters, without a space. None holds content, an address or a secret.

| Field | Meaning |
|---|---|
| `source` | The system that it comes from |
| `place` | Where in the source: a mailbox, a project, a folder. May be left out |
| `kind` | `opened`, `changed`, `accepted`, `closed`, `mentioned`, `answered`, `finished` or `due` |
| `subject` | The one thing. May be left out |
| `thread` | What belongs together with the subject. May be left out |
| `revision` | The state of the subject. May be left out |
| `stranger` | `true` when text of somebody outside the installation stands behind it, or when that is not known |

## Since version 1

`about` and `cause` are new. A message without them is a message of version 1, byte for byte. A reader of version 1 reads one with them as before when it passes over fields that it does not know.
