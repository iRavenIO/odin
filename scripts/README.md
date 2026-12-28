# scripts

Checks that are run on GitHub and at a release.

| File | What it does |
|---|---|
| `check-release.sh` | Refuses a tag whose number does not say what the release does to stored forms |
| `check_release_test.go` | Tests the script on repositories it makes |
| `no-skips.sh` | Runs `go test -v` and fails when a test was skipped. The job on the development stack uses it |
| `may-skip.txt` | The tests that may be skipped there, each with its reason |
| `no_skips_test.go` | Tests that script on logs |
| [`checkfiles`](checkfiles/main.go) | Refuses a release whose line in `pkg/version/files.go` does not fit the migrations of the products |
| `up_test.go` | Tests how [`dev/up.sh`](../dev/README.md) pulls its images, with a `docker` of its own |

## Use

```sh
scripts/check-release.sh 0.2.1
```

If the tag does not exist yet, the present commit is checked. The release workflow runs it for a tag before it builds the image. The status is 0 when it passes, 1 when it refuses and 2 for a tag that does not have the form `1.2.3`. A leading `v` is refused. Heimdall, Huginn, Saga and Muninn hold the same script.

```sh
go run ./scripts/checkfiles 0.6.2
go run ./scripts/checkfiles 0.6.2 heimdall=main
```

It counts the files of each product in its repository: at the ref that is given, else at the tag of the release, else at the newest tag of the same minor release, else at `main`. It says which one it read. The status is 0 when every number fits. The built program ends with 1 when a number is wrong and with 2 when one could not be found out; `go run` makes 1 of both. The release workflow runs it for a tag before it builds the image.

```sh
scripts/no-skips.sh make itest
```

The status is that of the command when it fails, and 1 when a test was skipped that `may-skip.txt` does not name, or when the log names no test.

## Depends on

`bash`, `git`, the folder `migrations/` and the file `forms.txt`. `checkfiles` needs `git` and the network, and no secret.

## Rules

- A migration that was in a release never changes and is never removed. A new one is added.
- `migrations/released.txt` holds the checksum of every released migration. Before a tag, `scripts/check-release.sh --record` adds the new ones; it refuses when an old one has changed. Commit the file.
- A test that is skipped although the stack runs shows nothing. It gets on `may-skip.txt` only when it cannot run there on purpose, by its full name and with a reason.
- A patch release adds no migration and changes no line of `forms.txt`. Such a change needs a higher minor number.

## Test

```sh
go test ./scripts/...
```
