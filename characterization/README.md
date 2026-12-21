# Go characterization (not normative)

> **Not conformance vectors. Not evidence of protocol conformance.** Every file here was computed from this Go runtime and records what it did. Nothing was derived from a specification or reviewed. Each file says so in its `normative` and `notice` fields, and results are under `go_observed`, never `expect`.

ALAN's protocol, its normative conformance vectors and their review records live in the separate `alan-protocol` repository ([decisions and plan](../docs/protocol-conformance.md)). This directory serves two purposes. It shows where the specification had to make a choice that Go makes implicitly, such as its JSON decoding rules. And it lets a difference between Go's behavior and a normative vector be found and triaged.

| File | What it records |
| --- | --- |
| [`go/manifest.json`](go/manifest.json) | Suites, counts and the SHA-256 of each file |
| [`go/values.json`](go/values.json) | How Go decodes one value from JSON bytes, and the bytes it writes back |
| [`go/programs.json`](go/programs.json) | Which retained program bytes Go accepts, and the program ID |
| [`go/reduce.json`](go/reduce.json) | One reducer step as Go computes it |
| [`go/stores.json`](go/stores.json) | Go's `Replay` verdict on three SQLite stores and on edited copies of them |
| `go/stores/*.sqlite.gz` | The store files (Go format 126; the SQLite layout is not part of the protocol) |

`TestGoCharacterization` in `internal/executor` recomputes every file and fails when one differs, so a change in Go's behavior shows up as a diff. Regenerate after an intended change:

```sh
go test ./internal/executor -run TestGoCharacterization -args -update-characterization
```

The store files are kept as made. Remaking them (`-update-characterization-stores`) changes every byte, because each store has a random namespace.
