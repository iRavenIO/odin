# cmd

The programs of this module. There is one, `odin`.

| Directory | What it is |
|---|---|
| [`odin/`](odin/README.md) | The program Odin: its services, its migration and its version |

## Use

```sh
make build
./bin/odin version
```

## Depends on

`internal/app`, which does the work. Nothing imports this directory.

## Rules

A program here only reads its arguments, sets up the log and calls a package. The work lives in `internal/`, where a test can reach it.

## Test

There are no tests in this directory. The tests that build and start the program are in `internal/config`.
