# internal/config

The service `config`: Odin's settings, the resources (outside systems), and the installer.

## Files

- `routes.go`: the routes and the permission of each.
- `settings.go`: the `Service`, and the declarations that products send.
- `handlers.go`: reading and writing settings over HTTP, and the event of a write.
- `proof.go`: which settings ask for a recent proof of who the person is; `internal/proof` asks for it.
- `resources.go`: the resources: reading, testing and saving them.
- `documents.go`: the documents that the deployment names: bytes for everybody who is signed in.
- `install.go`: the steps of the installer, the setup code and the first owner.
- `setup.go`: the command `odin setup`: the steps of the installer from a file, with secrets by the name of a file.
- `public.go`: the public routes `brand`, `portal` and `products`.
- `changes.go`: the changes of a setting that a product missed.
- `mine.go`: which products the caller can use, and what they hold in each. It helps to show, and decides nothing.
- `locked.go`: settings that the deployment sets and nobody can change.
- `*_test.go`: the tests. `openapi_test.go` holds `openapi.yaml` to the routes of `config` and of `events`. The `program_*` tests start the built program.

## Use

```sh
go test -run OpenAPI ./internal/config
```

## Depends on

`internal/domain`, `internal/store`, `internal/publish`, `internal/proof`, `internal/resources` and `pkg/`. `internal/app` uses this package.

## Rules

- Only the owner learns why the test of a resource failed. Anybody else gets the cause `failed`, also in `last_test`, after `resources.Tester.Bound`.
- A write of a setting or a resource needs a proof of the person from the last 10 minutes, unless it changes only looks or words. A new setting of Odin needs an entry in `proof.go`; one that is not there asks.
- A secret is never answered and never put into an event.
- An event is written into the database with its change and then sent. While the queue is away it waits there, and the write succeeds. The event of the installation's state is sent directly: whoever brought the state about does it again.
- `odin.odin.setting.changed` has the old and the new value of a setting of the type `number` or `bool`. Of a text, a list and a map it says `left_out: true`, and of a secret nothing: the record of events keeps the message, and a text can hold an address. When a key made the change, the actor is the key and `user` is whose key it was.
- `GET /odin/v1/settings/{name}/changes` (`changes.go`) answers the changes of a setting that a product missed, oldest first, for 90 days. A product keeps the `number` of the last one and asks with `after`. The version alone is not enough, since it begins again when a setting goes back to its default; `after_version` is for a product that has no number yet. `complete` is false when changes may be missing before the first of the answer. A key needs the scope `odin.settings.read:<product>`, which opens this route for the settings of that product and nothing else.
- Every route but those of the documents, of the changes of a setting and of what a person can use is open while the installation is not finished, because the installer needs them.
- A version of a document only rises, also when the document is emptied, and `document_unknown` keeps its name and meaning: an app takes "there are no rules" from a `204` or from this code.
- The content of a document is in no event, no log and no error.
- `GET /odin/v1/products` says which optional products are on. A record that is missing or damaged is `503`, never `false`, and the request does not write it again: the upkeep does within a minute. **For clients:** only a `false` that was read means "off". An answer that cannot be read means "unknown", and a client that enforces policy must then close. It asks this route and not the entry with the settings: where that entry does not hold the name yet, `pkg/settings` gives the default.
- `odin.forseti.enabled`, `odin.brokkr.enabled`, `odin.bifrost.enabled`, `odin.dagr.enabled` and `odin.mimir.enabled` are set by the deployment alone, in its file of locked settings. A write is `setting_locked`, for the owner too, and `odin setup` refuses a file that names it, also while the deployment leaves it at `false`: turning the policy service off for every client must not be one call with an admin's session.
- `odin.brand.logo_dark_url` is shown on dark grounds; without it the first logo, `odin.brand.logo_url`, is used. Both have the same rules. The installer's step `brand` does not ask for it.
- A default is written with the definitions, which are replaced at every start. A value has a row only when somebody set it. So a new default, such as `#FF8A5C` for `odin.brand.color`, reaches whoever never set a value, needs no migration, and changes no value that was set.
- Tests that make Odin's tables are all in this folder, so that they run one after the other. The program test of `events` is here for that reason.

## Test

```sh
go test ./internal/config
go test -tags=integration ./internal/config
```

The second needs the development stack (`dev/up.sh`).

## Not finished

An address whose domain has one part only, such as `someone@localhost`, is not found by the detector of `pkg/detect`, so such a value stays in the event.
