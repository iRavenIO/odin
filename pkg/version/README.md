# pkg/version

Knows which release the program is, which one is installed, and whether the two may run side by side. An upgrade goes one minor release at a time.

| File | What it does |
|---|---|
| `version.go` | `Release`, `Parse`, `Step`, `CheckStart`, `Forms`, `Report`, `ReadForms` |
| `finish.go` | The finishing work of an upgrade: `OnFinish`, done by one copy of a product at a time |
| `files.go` | How many migration files each product has in each minor release. A release without its line cannot be upgraded from |
| `majors.go` | The last minor release of every major that has ended |
| `formstest/` | The test of a product's `forms.txt` and of its readers of two forms |

## Use

```go
from, err := version.Parse("0.1.0")
if err != nil {
	return err
}
to, err := version.Parse("0.2.3")
step := version.Step(from, to) // 1
```

The build sets the release: `-ldflags "-X github.com/iRavenIO/odin/pkg/version.Release=0.1.0"`.

## Depends on

`pkg/cache`, `pkg/install`, `pkg/logx`. Odin, Heimdall, Huginn, Saga, Muninn and `pkg/settings` use it.

## Rules

- A service starts when the installed release has the same minor or the one before, or an upgrade to this minor is running. Else it ends with status 78.
- While the installed release is the older one, `WriteOld` says to write the old forms.
- `forms.txt` of a product holds one line per stored thing: its name and the number of its form.

## Test

```sh
go test ./pkg/version
```

## Not finished

No major release has ended, so the list in `majors.go` is empty.
