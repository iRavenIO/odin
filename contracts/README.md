# contracts

The forms that products agree on, each with examples that everybody tests against. Products do not call each other. They agree on forms, such as the envelope of an event. A form that stands here stands in one place, so two products cannot drift apart unseen.

| File | What it does |
|---|---|
| `<name>/v<number>/README.md` | One page: what the form is for and what each field means |
| `<name>/v<number>/schema.json` | The form as a JSON Schema (draft 2020-12) |
| `<name>/v<number>/pass/*.json` | Examples that fit the form |
| `<name>/v<number>/fail/*.json` | Examples that do not, each with its reason in `<same name>.reason` |
| `digests.txt` | The SHA-256 of every file of every published version |
| `contracts.go` | Reads the files from the module: `Names`, `Versions`, `Schema`, `Pass`, `Fail`, `Verify` |

The contracts:

| Name | Newest version | Owner | What it is |
|---|---|---|---|
| [`event-envelope`](event-envelope/v2/README.md) | 2 | Odin (`pkg/queue`) | The envelope of every message on the queue |

## Use

A repository tests against the version that its pinned module of Odin holds:

```go
for _, e := range contracts.Pass("event-envelope", 2) {
	var m queue.Message
	require.NoError(t, json.Unmarshal(e.JSON, &m), e.Name)
}
for _, e := range contracts.Fail("event-envelope", 2) {
	require.Error(t, check(e.JSON), "%s: %s", e.Name, e.Reason)
}
```

Another language reads the same files from a checkout of the pinned commit.

## Depends on

Only the standard library. The test of this folder uses a JSON Schema library; a repository that imports the package does not get it.

## Rules

- **A published version never changes.** `digests.txt` holds the digest of each of its files, and `make check` fails when one letter differs, when a file is missing and when a file is there that the list does not name.
- An addition is a new version in a new folder. The old version stays for at least a year after the new one is published.
- The product that owns the form writes it. The owner is named in the table above and in the form's page.
- A new version is recorded once, with `go test ./contracts -record`. That adds the lines of files the list does not have yet. It never changes a line that is there.
- An example holds no secret, no address and no name of an installation.
- The descriptions of routes stay in `openapi.yaml`, with the routes.

## Test

```sh
go test ./contracts
```
