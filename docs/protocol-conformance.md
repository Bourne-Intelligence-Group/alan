# Protocol conformance

ALAN is moving from "the Go runtime is the reference" to **one protocol with interoperable implementations**: this Go runtime now, and a Python implementation later. This page records the decisions that govern that move, what lives where, and what the `characterization/` directory in this repository is and is not.

## Decisions (Jake, 2026-12-21, ALN-120)

1. **Interoperability.** The initial protocol requires operation-level semantic conformance and language-neutral encoding conformance. The physical SQLite layout is not normative. Sharing store files between implementations is a separate, separately versioned profile for later, and it distinguishes verifying another implementation's store (read-only) from resuming execution from it.
2. **Canonical encoding.** The protocol defines a strict, language-neutral canonical encoding instead of adopting Go's serialization wholesale. RFC 8785 is evaluated against ALAN's numeric and value domains before it is chosen. The specification addresses duplicate keys, field-name matching, nullability, malformed Unicode, numeric representation, canonical ordering, hashing and size limits. The governing invariant: **one program identity never admits different interpretations across conforming implementations.** Historical formats keep their meaning, and any incompatible encoding change gets an explicit format version. No encoding change is implemented yet.
3. **Repository.** The specification, schemas, conformance vectors, review records and protocol decision history live in the separate public repository `alan-protocol`. Protocol versions are independent of runtime releases. This runtime, a Python implementation and the monograph each reference an explicitly pinned protocol version, and none of them can redefine the protocol.
4. **Initial scope.** Single runs, programs and their step semantics, input admission, effects, unknown outcomes, release of an unknown outcome, peer settlement and replay. Composition, general messaging, lifecycle operations, program upgrades and other advanced features are outside the initial conformance milestone. Dependencies on ongoing research, such as Phase 5A, are recorded without widening that scope.
5. **Independent review.** Expected outcomes are derived from the specification, never computed from an implementation. Routine vectors may be reviewed by separate agent sessions if the derivation is blind: the reviewer gets the specification, scenario, initial conditions, operations and scripted effects, never the author's expected outcomes or reasoning, and the two derivations are compared only when both are complete. Consequential or ambiguous cases get review by a different model where practical. Human approval is required for normative specification decisions, unresolved disagreements and changes to protocol guarantees. Each approved vector is pinned to the exact specification revision it was reviewed against.
6. **This repository's characterization** is merged as a non-normative record (below).

Authorized now: the specification (D1), the vector schema and review procedure (D2), an initial batch of about 25 vectors (D3) and the `alan-python` boundary (D5), all in `alan-protocol`. A harness that runs the vectors against this runtime (D4) is planned and not yet authorized. Not authorized until the specification and the initial batch are reviewed and approved: creating `alan-python`, porting, changing runtime semantics, or introducing a new encoding format. The initial batch is a milestone, not evidence of complete conformance.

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
- Values reject an exactly repeated key, while programs accept one and take the later value (`program/reject/duplicate-instruction-key`). The program ID is the SHA-256 of the bytes, so two parsers that resolved the repeat differently would give one ID two meanings. This is the case decision 2's invariant rules out.

## Findings

Found while building the characterization and tracked separately. They are not fixed by the specification work:

- A deleted intent row makes `Replay` fail without classifying the error as corruption ([#110](https://github.com/Bourne-Intelligence-Group/alan/issues/110)).
- The format registry and the README still describe list segments as opt-in ([#111](https://github.com/Bourne-Intelligence-Group/alan/issues/111)).
