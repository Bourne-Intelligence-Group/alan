# Protocol conformance

ALAN is moving from "the Go runtime is the reference" to **one protocol with interoperable implementations**: this Go runtime now, and a Python implementation later. This page records the decisions that govern that move, what lives where, and what the `characterization/` directory in this repository is and is not.

## Decisions (Jake, 2026-12-21, ALN-120)

1. **Interoperability.** The initial protocol requires operation-level semantic conformance and language-neutral encoding conformance. The physical SQLite layout is not normative. Sharing store files between implementations is a separate, separately versioned profile for later, and it distinguishes verifying another implementation's store (read-only) from resuming execution from it.
2. **Canonical encoding.** The protocol defines a strict, language-neutral canonical encoding instead of adopting Go's serialization wholesale. RFC 8785 is evaluated against ALAN's numeric and value domains before it is chosen. The specification addresses duplicate keys, field-name matching, nullability, malformed Unicode, numeric representation, canonical ordering, hashing and size limits. The governing invariant: **one program identity never admits different interpretations across conforming implementations.** Historical formats keep their meaning, and any incompatible encoding change gets an explicit format version. No encoding change is implemented yet.
3. **Repository.** The specification, schemas, conformance vectors, review records and protocol decision history live in the separate public repository `alan-protocol`. Protocol versions are independent of runtime releases. This runtime, a Python implementation and the monograph each reference an explicitly pinned protocol version, and none of them can redefine the protocol.
4. **Initial scope.** Single runs, programs and their step semantics, input admission, effects, unknown outcomes, release of an unknown outcome, peer settlement and replay. Composition, general messaging, lifecycle operations, program upgrades and other advanced features are outside the initial conformance milestone. Dependencies on ongoing research, such as Phase 5A, are recorded without widening that scope.
5. **Independent review.** Expected outcomes are derived from the specification, never computed from an implementation. Routine vectors may be reviewed by separate agent sessions if the derivation is blind: the reviewer gets the specification, scenario, initial conditions, operations and scripted effects, never the author's expected outcomes or reasoning, and the two derivations are compared only when both are complete. Consequential or ambiguous cases get review by a different model where practical. Human approval is required for normative specification decisions, unresolved disagreements and changes to protocol guarantees. Each approved vector is pinned to the exact specification revision it was reviewed against.
6. **This repository's characterization** is merged as a non-normative record (below).

These decisions authorized the specification (D1), the vector schema and review procedure (D2), an initial batch of vectors (D3) and the `alan-python` boundary (D5), all in `alan-protocol`. Protocol 0.1.0 and its 52 vectors were approved on 2026-12-21. The harness that runs them against this runtime (D4, ALN-129) was authorized afterwards and is described [below](#the-conformance-harness). Porting to Python starts in January. Changing runtime semantics or introducing a new encoding format needs its own decision.

## The conformance harness

`TestProtocolConformance` in `internal/executor` runs the approved alan-protocol vectors against this runtime and gives each one a verdict:

- **pass**: every step met its expectation;
- **fail**: a step did not. The verdict names the first step that differed and what differed;
- **unsupported**: the harness could not perform a step on this runtime at all, for example a crash point the operation never reached.

The vectors are copied verbatim into [`conformance/alan-protocol/v0.1.1`](../conformance/README.md), pinned to protocol 0.1.1 at alan-protocol commit `14fd24b`. `PIN.json` records each file's SHA-256, and the test refuses to run if a vendored file was edited. The verdicts are committed in [`conformance/results/go-0.1.1.json`](../conformance/results/go-0.1.1.json). The test recomputes them and fails when any verdict or detail changes, so a runtime change that fixes or breaks conformance shows up as a diff:

```sh
go test ./internal/executor -run '^TestProtocolConformance$'                                   # check
go test ./internal/executor -run '^TestProtocolConformance$' -args -update-protocol-results   # regenerate
```

A fail is a known gap, never a reason to edit a vector. Vectors change only in alan-protocol, and a new protocol version is vendored next to this one.

### The canonical encoding

`internal/protocol` reads and writes the protocol's canonical encoding `enc-1`: typed values, program documents, the limits on one object, and program, intent, observation and external-key identities. It refuses any document that is not in canonical form. It passes the six `encoding/*` vectors (83 cases) that protocol 0.1.1 added, in `TestEncodingVectors`. [Protocol stores](#protocol-stores) use it. Every other store keeps Go's encoding and identities.

### Protocol stores

`Provision.Protocol` set to `runtime.ProtocolVersion` (`"0.1"`) creates a store that follows alan-protocol 0.1. The 52 vectors run in these stores. They are for programs that must mean the same thing in every implementation; programs from `author` need the other stores, which are unchanged.

| Format | Created with |
| --- | --- |
| 158 | `Protocol` |
| 159 | `Protocol` and `UnknownRelease` |
| 160 | `Protocol` and `PeerSettlement` |
| 161 | `Protocol` and both |

```go
program, err := runtime.ProtocolProgram(document) // canonical bytes of a program document
// ...
store, err := runtime.Create(ctx, path, runtime.Provision{
	Protocol: runtime.ProtocolVersion,
	Programs: []runtime.Artifact{program},
	// Subjects, Runs and Permissions as in any store
}, runtime.DefaultLimits())
```

`runtime/protocol_store_test.go` is a complete example. What differs from an ordinary store:

- **Programs** are protocol program documents, retained as their canonical bytes. `ProtocolProgram` refuses a document that is not canonical, not well formed or over a limit.
- **Identities** are the protocol's: `program:enc-1:sha256:<hex>`, `["alice",1,3,0]` for a call, and the `enc-1` observation and external-key forms.
- **Limits** are the protocol's (ENC-22): 1 MiB of program, 1 MiB of run data, 256 KiB of payload, 65,536 bytes of string, 256 bytes of identifier, counted in canonical bytes, each inclusive. The `Limits` a caller passes to `Create`, `Open`, `Inspect` or `Replay` do not apply, so two deployments never disagree about whether a store is valid.
- **Over a limit**, `Create`, `AdmitInput`, `FenceStatement` and `AdoptStatement` return an error matching `fs.ErrInvalid` and change nothing. A step whose successor data or request payload is over a limit is a step fault: `Run` returns an error and the run stays where it was. An adapter answer over a limit is recorded as `schema_invalid`. `Open` and `Replay` report a retained object over a limit as `ErrCorrupt`.
- **An input needs an operation.** A protocol receive matches any operation, and the store records it.
- **Not available:** composition, reconciliation, template admission, assets, `WithoutAdmissionLog` and `WithoutListSegments`. `Create` returns `ErrVersion` for each.

Three limits of this runtime to know about:

- An adapter's request wire is at most 1 MiB. An adapter that writes Go's JSON, as `effects.Func` does, writes `<`, `>`, `&` and control characters in six bytes, so a payload near 256 KiB that is mostly those characters can be refused by that adapter.
- An effect whose output schema declares a field named `valid` or `disposition` is refused, because a result record already has those two fields.
- The tables are this runtime's own. The protocol does not define a store layout, so another implementation cannot open the file.

### How the harness maps the protocol onto Go

The harness is test code only. It changes no runtime code, format or API.

- **Programs.** Each vector's program is given to `ProtocolProgram` as canonical bytes. The runtime translates it instruction for instruction when it loads it, so program counters and history sequence numbers coincide: `request` becomes an adapter `emit` (target = capability, obligation = effect name), `receive` a local-input receive, and `await` the receive of that request's adapter result. Only the canonical bytes are retained.
- **Stores** are [protocol stores](#protocol-stores), with release or peer settlement when the profile asks for those features. `TestProtocolVectorsInEveryFormat` also runs each vector with the features it does not ask for. Each store's namespace is derived from its name, because a vector can route to a store it creates later. Grants become adapter permissions; each declared input obligation gets an input permission.
- **The world** is one scripted adapter per capability. It records every dispatch it receives, the external effect trace, and answers as the vector scripts. Calls are matched by Go's intent identity `["subject",1,sequence,ordinal]`.
- **Observable state** is read with `Inspect`: runs, calls, observations, admissions and fences. A call with a dispatch record and no result is `unknown`, because Go waits for its adapters inside `Run`, so the harness never sees one in flight.
- **Crashes** run in a child process that kills itself with SIGKILL at the crash point. Points before or after a commit use temporary SQLite triggers on the child's connection. Send points are in the world adapter. All stores share the child process, so a crash also ends the owner of every other open store. The harness reopens such a store before its next operation, which raises its epoch by one, and says so in the vector's notes.
- **Corruption** edits Go's tables directly on a store with no owner. A corruption the tables cannot hold, such as a second dispatch record for one call, satisfies the vector (CORRUPT-3).
- **Invariants.** INV-3 to INV-9, INV-12 and INV-13 are evaluated over the observable state and the trace. INV-2, INV-10, INV-11, INV-14 and INV-15 cannot be checked from what Go exposes. They are noted, not failed, and the step's other expectations still apply.

Where Go has no counterpart for something a vector asks for, the vector's notes say so, and it is judged by its outcome.

### Results at protocol 0.1.1

All 52 vectors that drive a store pass, in [protocol stores](#protocol-stores). At 0.1.0 and at the first run of 0.1.1, 43 passed; the other nine were the size limits. These gaps are fixed since the first run:

- [#115](https://github.com/Bourne-Intelligence-Group/alan/issues/115) (ALN-139): protocol stores count each object in canonical bytes against the protocol's limits, and the nine `limits/*` vectors pass. Every other store keeps counting Go's encoding against the caller's `Limits`.
- [#114](https://github.com/Bourne-Intelligence-Group/alan/issues/114) (ALN-138): an adapter that answers `released_unknown`, `unresolved_duplicate`, `peer_not_applied` or `grant_denied` is recorded as `protocol_invalid`, and `effects/reserved-disposition` passes. An adapter may still answer `schema_invalid`, which reports output it checked itself. An empty disposition means "no result" in Go's adapter interface, so that call stays unknown.
- [#116](https://github.com/Bourne-Intelligence-Group/alan/issues/116) (ALN-140): an input under an obligation the program does not declare is refused as `schema_invalid` in formats 136–157, and `admit/refusal-reasons` passes. In protocol stores a receive matches any operation, and an object over a limit no longer matches `ErrLimit`, which is left for quotas. Two differences remain, and no vector fails on them: a step fault has no public error of its own, and a spent step budget is an error.
- [#110](https://github.com/Bourne-Intelligence-Group/alan/issues/110) (ALN-140): `Replay` and `Open` report a missing row that the store refers to, such as a deleted intent, as `ErrCorrupt`, and `replay/corrupt-deleted-intent` passes.

[#112](https://github.com/Bourne-Intelligence-Group/alan/issues/112), pending inputs consumed in observation-ID order, is fixed in the default production formats (136–145, ALN-136), and `admit/admission-order` passes. Release and peer settlement stores consume in admission order too, in formats 146–157; those in 47–54 keep ID order. The formats named in this list are where each fix first applied; protocol stores have all of them.

[#113](https://github.com/Bourne-Intelligence-Group/alan/issues/113), peer settlement, is fixed in new stores (ALN-137), and every `peer/*` vector passes. An admission records the sender's attempt, `Store.FenceStatement` returns a complete statement, and a store in formats 150–157 has routes, adopts only a statement that applies to the call, keeps contradicting evidence and counts contested calls. Release and peer settlement are independent options. Stores in 51–54, which v0.3 and v0.4 created, keep their earlier rules. Two things are narrower than the protocol: settlement between two stores runs in one direction, which the runtime enforces and the vectors do not cover, and an adoption also needs the run to be waiting at the call's Await.

## The Go characterization

[`characterization/go`](../characterization/README.md) holds files computed from this runtime: how it decodes values and programs, single reducer steps, and its `Replay` verdict on three stores and on edited copies of them. **They are not conformance vectors and not evidence of protocol conformance.** Every file carries `"normative": false` and a notice to that effect, and results are recorded under `go_observed`, never `expect`.

They serve two purposes. They show where Go makes a choice the specification has to make explicitly (the list below). And once normative vectors exist, a difference between Go's behavior and a vector can be found and triaged. A difference is decided against the specification, never by copying Go.

`TestGoCharacterization` in `internal/executor` recomputes every file and fails when one differs, so a change in Go's behavior shows up as a diff:

```sh
go test ./internal/executor -run TestGoCharacterization -args -update-characterization          # files
go test ./internal/executor -run TestGoCharacterization -args -update-characterization-stores   # store files, then files
```

The generator is [`internal/executor/go_characterization_test.go`](../internal/executor/go_characterization_test.go). It drives the exported reducer and `runtime` APIs and one test-only hook that decodes program bytes the way the store does. It changes no runtime code. Remaking the store files changes every byte, because each store has a random namespace.

## Choices Go makes implicitly

Each of these is Go's current behavior, pinned by a characterization file. The specification decides each one. Where it decides differently, Go changes only under a new format version and a separate decision.

- Field names in values and programs match case-insensitively, and the later of two spellings wins (`value/keys/lowercase`, `value/keys/case-twins`).
- `null` leaves a field at its zero value (`value/null/field`).
- A lone surrogate escape decodes to U+FFFD (`value/string/lone-surrogate`).
- An integer field rejects `1.0` and `1e2` (`value/int/fraction`, `value/int/exponent`).
- The encoding escapes `<`, `>`, `&`, U+2028 and U+2029, writes other non-ASCII characters as raw UTF-8, keeps struct fields in declaration order and sorts map keys. Size limits are counted in those bytes (`value/string/html`).
- Values reject an exactly repeated key, while programs accept one and take the later value (`program/reject/duplicate-instruction-key`). The program ID is the SHA-256 of the bytes, so two parsers that resolved the repeat differently would give one ID two meanings. This is the case decision 2's invariant rules out. Stores in formats 136–157 refuse such a program, and one with a field name in the wrong case or invalid Unicode (ALN-139). Other formats still accept it.

## Findings

Found while building the characterization and tracked separately. They are not fixed by the specification work:

- A deleted intent row made `Replay` fail without classifying the error as corruption ([#110](https://github.com/Bourne-Intelligence-Group/alan/issues/110)). Fixed by ALN-140.
- The format registry and the README described list segments as opt-in ([#111](https://github.com/Bourne-Intelligence-Group/alan/issues/111)). Both now describe the default.
