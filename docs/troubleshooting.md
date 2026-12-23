# Requirements and troubleshooting

## Requirements

- **Go 1.27.5 or later.** `go.mod` requires it. An older `go` command works if
  it may download the newer toolchain (`GOTOOLCHAIN=auto`, the default); with
  `GOTOOLCHAIN=local` it stops instead (see below).
- **CGO and a C compiler.** ALAN stores state in SQLite through
  [`github.com/mattn/go-sqlite3`](https://github.com/mattn/go-sqlite3), which
  is a cgo package. On Linux, install gcc or clang (for example Debian or
  Ubuntu's `build-essential`). On macOS, install the Xcode command line tools
  (`xcode-select --install`). Check with `go env CGO_ENABLED`, which must print
  `1`.
- **A local Unix filesystem** with working file locks, SQLite WAL and durable
  synchronization. Network filesystems are outside ALAN's fault model
  ([Guarantees and limits](../README.md#guarantees-and-limits)).

## Platforms

This states what is tested today; it is not a support promise beyond that.

| Platform | Status |
| --- | --- |
| Linux, amd64 | Every pull request runs the full CI suite (build, vet, ordinary and integration tests, race detector on the packages with concurrent code, packaged consumer and tutorial checks) on GitHub's Ubuntu runners. The race detector runs over every package weekly and before a release. |
| macOS | Used for development and release work, and some tests have Darwin-specific cases. Not run in CI. |
| Windows | Not supported. ALAN needs a Unix filesystem with working locks. |

## Common errors

**`undefined: sqlite3.ErrConstraint`** (with similar lines about
`sqlite3.ErrBusy` or `SQLiteConn.Backup`) when building. CGO is off, so the
SQLite driver was compiled without its C part. Go turns CGO off by itself when
it finds no C compiler. Install a compiler as above, then build again; if
`go env CGO_ENABLED` still prints `0`, run `go env -w CGO_ENABLED=1` or set
`CGO_ENABLED=1` in the environment.

**`cgo: C compiler "…" not found`.** CGO is on but the compiler named by `CC`
(or the default `gcc`/`clang`) is missing. Install one or point `CC` at it.

**`go: go.mod requires go >= 1.27.5 (running go 1.24.7; GOTOOLCHAIN=local)`.**
The installed Go is older and may not download a newer toolchain. Install Go
1.27.5 or later, or allow the download with `GOTOOLCHAIN=auto`.

**`missing go.sum entry for module providing package github.com/mattn/go-sqlite3`.**
`go get github.com/Bourne-Intelligence-Group/alan@VERSION` records ALAN but not
the checksums of its own dependencies. Run `go mod tidy` after writing the code
that imports ALAN, as [Getting started](getting-started.md#5-run-it) does.

**`steps/0:request:book_reqbook_seat: payload fields differ from schema: missing "seat" … (step written at booking/main.go:42)`**
and other errors from `author.Compile`. An error starts with the step's position
in the program, which does not change when you move code, and ends with the line
that built the step. That line is found while compiling and is not part of the
program, so it does not change the program's identity. It is left out where Go
has no source information, and for a problem with a declaration instead of a
step.

**`adapter capability unavailable: no adapter "email" for effect "send_confirmation"`.**
The open runs can still request an effect for which this process registered no
adapter. Register one under exactly that capability name and run again. Nothing
is lost, and with this text nothing was sent after the check
([missing adapters](host.md#missing-adapters)). `adapter "email" has no function
for effect …` means that the map given to `effects.Func` lacks that name.
