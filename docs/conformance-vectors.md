# Conformance vectors: checking another implementation against Go

Status: design proposal with a first batch of vectors (ALN-120, 2026-12-21). The Go runtime in this repository is the reference implementation of ALAN. A second implementation, starting with a Python port in its own repository, is planned. This page says what such an implementation must reproduce, how the vectors that check it are written, what the first batch covers and what later batches add. It does not start the port.

## Why vectors first

Two implementations of a replay and recovery protocol can drift apart quietly. Each passes its own tests, and the first sign of a difference is a store one of them writes and the other rejects, or worse, accepts with a different meaning. "Go is the reference" is only checkable if Go's behavior is written down in a form another language can run. Prose is not precise enough: limits are counted in the bytes Go's JSON encoder writes, program identity is the SHA-256 of exact bytes, and the admission log hashes stored rows byte for byte.

So the reference behavior is exported as data: inputs and the outputs Go produces from them, at each layer where an implementation can differ. The Go test `TestConformanceVectors` recomputes every vector and fails when the committed files differ, so the vectors cannot fall behind the code. A change to Go's observable behavior shows up as a diff to `conformance/v1` in the same pull request, which is the signal that every other implementation has to follow.

## Layers

An implementation conforms layer by layer. Each layer depends on the ones before it.

| Layer | What must match | Suite | In the first batch |
| --- | --- | --- | --- |
| L0 Encoding | Decoding values and programs from JSON bytes, the canonical bytes written back, program IDs | `values`, `programs` | Yes |
| L1 Reduction | One step of the reducer: successor projection and intents, byte for byte, or the error class | `reduce` | Yes, scalar programs (`alan/1d/v1`, `alan/1e/v1`) |
| L2 Verification | `Replay`'s verdict on a store: accept with the same report, or reject with the same class | `stores` | Yes, format 126, three fixtures and their edits |
| L3 Execution | Running a program in a store: the same committed history, the same calls dispatched, the same behavior across restarts; a store written by one implementation accepted by the other's `Replay` | `scenarios` (planned) | No |

L0 to L2 are read-only. An implementation that passes them can verify and inspect Go stores without being able to run anything. That is the recommended first milestone for a port: a verifier is small, it exercises the whole data model, and it cannot dispatch an effect by mistake. L3 is where the effect-honesty rules apply (never re-send an ordinary call whose outcome is unknown, never invent a receipt, never dispatch during replay), and it needs a scenario format of its own.

## File format

The vectors live in [`conformance/v1`](../conformance/README.md): one JSON file per suite, a manifest, and the store fixtures as gzipped SQLite files.

Every suite file has the same envelope:

```json
{"format": "alan-conformance/v1", "suite": "reduce", "vectors": [ ... ]}
```

Each vector has an `id` that is unique within the suite and stable across regenerations, a `note` that says in words what it pins, its inputs, and an `expect` object. The manifest lists each suite's file, vector count and SHA-256, so a consumer that copies the directory can tell whether it has all of it.

### Exact bytes are strings

Wherever Go's behavior depends on exact bytes, the vector carries them as a JSON string holding the bytes: `program`, `projection`, `observation`, `canonical`, `successor`, `intents`. A consumer compares its own encoding with that string byte for byte, never by parsing both and comparing objects. An input that is not valid UTF-8 is carried as hex in `input_hex` instead of `input`.

### Error classes

Errors are compared by class, never by message. The classes are the runtime's sentinel errors:

| Class | Go sentinel | Meaning |
| --- | --- | --- |
| `closed` | `ErrClosed` | The run is not open |
| `corrupt` | `ErrCorrupt` | Retained data contradicts itself or its log |
| `ineligible` | `ErrIneligible` | The observation does not match the waiting receive |
| `limit` | `ErrLimit` | A resource or byte bound is exceeded |
| `version` | `ErrVersion` | An unsupported format or semantics |
| `invalid` | none | Rejected, with no class |

`errors` lists every class the Go error matches, sorted, so a wrapped error such as an oversized observation is `["ineligible", "limit"]`. `invalid` means Go rejects the input without classifying it. A conforming implementation must reject it too, and may give any class or none. For every other class it must report the same set.

### Suites

**`values`**: `input` (or `input_hex`) is the JSON for one `schema.Value`. `expect.decoded` says whether Go accepts it. When it does, `expect.valid` is `Value.Valid()` and `expect.canonical` is the encoding Go writes back.

**`programs`**: `input` is retained program bytes. `expect.program_id` is the lowercase hex SHA-256 of the input bytes, accepted or not. When `expect.accepted` is true, `expect.semantics` is the program's semantics string and `expect.canonical` is the program as Go re-encodes it. A program's ID is the hash of the bytes it was retained with, which need not be canonical (`program/raw/minimal`).

**`reduce`**: the suite file has a `programs` table from program ID to program bytes. Each vector names `program_id`, and gives `projection`, `observation` (a string, or null), `run` (`subject`, `generation`), `sequence` and `limits`. `expect.ok` says whether the step succeeds. When it does, `expect.successor` and `expect.intents` are the projection and intent array exactly as a history row retains them. Vectors named `reduce/store/...` are the steps `Replay` recomputes for each store fixture, read from the fixture.

**`stores`**: `fixture` names a gzipped SQLite file. `mutation` is null, or one SQL statement to apply to a fresh copy of the fixture before verifying it. Apply it with foreign-key enforcement off, which is SQLite's default and what the generator does, then close the database. `expect.accepted` is `Replay`'s verdict. An accepted store also gives `history_count`, `intent_count`, the `admission_log` report and each run's `subject`, `generation`, `program_id`, `epoch`, `sequence`, `revision` and canonical `projection`. A rejected one gives `errors`. The unedited fixture's vector also records `format` (the number on disk) and `sqlite_sha256` of the unpacked file.

## What the first batch pins

| Suite | Vectors | Covers |
| --- | --- | --- |
| `values` | 27 | int64 extremes and overflow, numbers with a fraction or exponent, field matching, nulls, duplicate and unknown keys, string escaping, invalid UTF-8, lone surrogates, a list, trailing data |
| `programs` | 12 | a raw program using every scalar opcode, the compiled getting-started welcomer, non-canonical but accepted bytes, and seven rejections |
| `reduce` | 42 | two full traces of the raw program, 19 single steps (17 rejections, one per error path), and the 12 steps `Replay` recomputes in the store fixtures |
| `stores` | 28 | three format-126 stores of the [getting-started welcomer](getting-started.md) (call delivered, outcome unknown, outcome known without a result) and 25 edited copies |

The fixtures are made with the formats a production binary picks today: an admission log with list segments, format 126. The welcomer holds no list values, so the segment tables are present but empty.

### Go behaviors a port is likely to get wrong

These came out of writing the first batch. Each is pinned by at least one vector, and each differs from what Python's standard `json` module does by default:

- **Field names match case-insensitively**, and when two spellings of one field appear the later wins (`value/keys/lowercase`, `value/keys/case-twins`). Python's `json` keeps both keys.
- **`null` leaves a field at its zero value** rather than failing (`value/null/field`).
- **A lone surrogate escape decodes to U+FFFD** (`value/string/lone-surrogate`). Python decodes it to an unpaired surrogate that cannot be encoded as UTF-8.
- **An integer field rejects `1.0` and `1e2`** (`value/int/fraction`, `value/int/exponent`). Python reads both as floats.
- **Canonical encoding escapes `<`, `>`, `&`, U+2028 and U+2029** and writes other non-ASCII characters as raw UTF-8 (`value/string/html`, `value/string/line-separators`). Struct fields keep declaration order and map keys are sorted. `json.dumps` matches neither default.
- **Values reject an exactly repeated key, programs do not**: a program with a repeated key is accepted and the later value wins (`program/reject/duplicate-instruction-key`). The program ID is the hash of the bytes, so two parsers that resolved the repeat differently would give the same ID different meanings. A port must take the later value.
- **Trailing data after a program is `corrupt`**, not merely invalid (`program/reject/trailing`); a value with trailing data is rejected too (`value/json/trailing`).

## Keeping Go the reference

1. `TestConformanceVectors` runs in every CI job that runs `go test ./...`. A pull request that changes any vector must say so, as for the public API golden file ([CONTRIBUTING](../CONTRIBUTING.md#pull-requests)).
2. A port pins the alan commit or tag whose `conformance/v1` it checks against, and runs every vector in its own CI.
3. When the port and Go disagree, Go's output is the expected one unless the disagreement shows a Go defect. A Go defect is fixed in Go, the vectors are regenerated in the same pull request, and the port follows. The port never adapts a vector on its own.
4. The vectors encode Go's behavior, defects included. Passing them shows agreement on the inputs they cover, not equivalence. They are not a specification of what is correct, and the research claims in alan-research are not established by them.
5. The format string `alan-conformance/v1` changes only when the envelope or a suite's field meaning changes. Adding vectors or suites keeps v1.

## Later batches

In the order a port needs them. Each is one bounded piece of work with its own ticket.

1. **Lists and list segments.** A fixture whose history holds list values, so the `list_segments`, `list_items` and `list_refs` tables are populated, plus edits to them (for example the retained counterexample in which a missing chain node silently truncates a list). Reducer vectors for the collection opcodes `foreach`, `next`, `loop` and `append` under `alan/1g/v1`.
2. **Admission-log records.** L0 vectors for the record and chain digests, taken from [`tools/check_admission_log.py`](../tools/check_admission_log.py), which already recomputes them in Python and agrees with `Replay` on 101 stores ([research port](research-ports/admission-log.md)).
3. **Composition and scope.** Fixtures in formats 127 (composition v2) and 132 (asset-scoped), with an invoked template and its published outcome.
4. **Receipt conflicts and promotion.** A fixture promoted from 126 to 129.
5. **Scenarios (L3).** A `scenarios` suite: a provision, inputs, scripted adapter answers (result, known disposition or unknown) and a restart schedule, with the expected committed history, the number of times each call was dispatched, and the final replay report. Stores differ in namespace and in the digests that cover it, so the comparison masks the namespace and every 64-hex digest, as the ToolLoop storage study did. Both directions count: the port's store must pass Go's `Replay`, and Go's store must pass the port's.

Not planned: formats 3 to 60 and 110 to 119 beyond what reading old stores needs. A new implementation should create only the current default formats. Whether it must also read the older ones is a decision for when the port starts.

## Deferred findings from this work

Recorded here and not fixed, because the task does not change runtime behavior:

- **A deleted intent row is rejected without a class.** Deleting a committed intent from a fixture makes `Replay` return `sql: no rows in result set` rather than an `ErrCorrupt` error (`store/*/intent-delete`). The store is still rejected, so nothing is accepted that should not be; only the classification is missing. Reconsider when `Replay`'s error reporting is next changed.
- **Two pages still say list segments are opt-in.** The format registry's list-segment section ("Created only on request") and the README's format paragraph predate v0.5's default. Correct them with the next release notes.

## Regenerating

```sh
go test ./internal/executor -run TestConformanceVectors -args -update-conformance          # vectors
go test ./internal/executor -run TestConformanceVectors -args -update-conformance-stores   # fixtures, then vectors
```

The generator is [`internal/executor/conformance_vectors_test.go`](../internal/executor/conformance_vectors_test.go). It drives the exported reducer and `runtime` APIs, plus one test-only hook that decodes program bytes the way the store does. It changes no runtime code. Remake the store fixtures only on purpose: every remade store has a new namespace, so every fixture byte and every store vector changes.
