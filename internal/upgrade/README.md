# internal/upgrade

The job that brings an installation to the next release: `odin upgrade check | backup | expand | wait | finish`, and `settle` where `check` names it.

| File | What it does |
|---|---|
| `upgrade.go` | One job at a time, the refusals, the alert, `check` and `expand` |
| `backup.go` | The copy of the database: written, read back, checked, the newest five kept, none older than 90 days |
| `roll.go` | What runs which release, `wait` and `finish` |
| `settle.go` | Records 0.4.0 where an older release is still named but 0.4 is what runs |

## Rules

- Every step can be run again. A step that fails leaves the installation on the release it has.
- `expand` never begins without a backup of this upgrade that was read back, loaded and checked.
- Once `expand` has begun, the backup from before stays the recorded one and is never replaced. `backup` then makes
  one more copy, with `after-expand` in its name.
- `migrate` and the services add nothing of a new minor release before `expand`.
- A later patch of the same minor takes over a begun upgrade: run `check`, `backup`, `expand` and the rest with it.
  While the old release runs, a begun upgrade does no harm, so there is no step that gives it up.
- `wait` and `finish` want every copy new and ready, without a break for 60 seconds.
- Going back: before `finish`, start the old release again; nothing is lost. Once `finish` has asked for the finishing
  work, products write the new form, so only the backup leads back.
  After the backup is loaded, remove the entry `<name>:odin:install` from the cache before the old release starts. It
  still names the new release, and the old one refuses to start beside it.
- A backup holds secrets in the form the database has them. It goes only to the installation's object store, is loaded
  from a temporary file (the job needs free disk for the size of the database) and holds rqlite only: not ClickHouse,
  not the files of the users, not the keys of the key service.

## Old copies and `--old-copies-checked`

Copies of 0.3 and 0.4.0 write only `odin:service:...`. Where the user of the cache may not list keys (a named
installation on a shared server), the job cannot see them. It stops and asks: look that every copy of the old release is
stopped or replaced, then run the step again with `--old-copies-checked`.

## Test

```sh
go test ./internal/upgrade
```

`release_test.go` takes an installation of the release before to this one and back, with both programs and an empty
development stack. The workflow `upgrade.yml` runs it. At a new minor release its two numbers are changed there. It runs
Odin alone: no other product has declared settings, so `wait` and `finish` wait for Odin only.
