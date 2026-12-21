# Go characterization vectors

**Not normative.** These files record what this Go runtime does today, computed from it. They do not define the protocol, and an implementation is not correct because it reproduces them. Normative conformance vectors will be derived from a language-neutral specification and reviewed independently; the proposal is in [docs/conformance-vectors.md](../docs/conformance-vectors.md). These files show where that specification has to make choices, and later let Go's behavior be compared with it.

| File | What it checks |
| --- | --- |
| [`v1/manifest.json`](v1/manifest.json) | Suites, vector counts and the SHA-256 of each suite file |
| [`v1/values.json`](v1/values.json) | Decoding one value from JSON bytes and its canonical encoding |
| [`v1/programs.json`](v1/programs.json) | Accepting or rejecting retained program bytes, and the program ID |
| [`v1/reduce.json`](v1/reduce.json) | One reducer step: program, projection, observation in; successor and intents, or an error class, out |
| [`v1/stores.json`](v1/stores.json) | `Replay`'s verdict on SQLite store fixtures and on edited copies of them |
| `v1/stores/*.sqlite.gz` | The store fixtures (format 126) |

`TestConformanceVectors` in `internal/executor` recomputes every file and fails when one differs. To regenerate after an intended change:

```sh
go test ./internal/executor -run TestConformanceVectors -args -update-conformance
```

The store fixtures are kept as made. Remaking them (`-update-conformance-stores`) changes every byte, because each store has a random namespace.
