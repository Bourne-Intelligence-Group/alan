# Protocol conformance: proposal

Status: **proposal, awaiting decisions** (ALN-120, revised 2026-12-21 after Jake's brief). Nothing here is normative yet. This page proposes how ALAN's protocol is specified independently of any language, how conformance vectors get expected outcomes that do not come from the Go code, and where a future `alan-python` sits. It ends with the deliverables proposed for the next step and the questions that need an answer before scope grows.

## Goal and constraint

The goal is two interoperable implementations of one protocol, Go and Python, not two implementations that slowly acquire different readings of it.

The constraint from the brief: expected outcomes must be independently reviewed. They are derived from a written specification, not computed by the Go runtime and declared correct. Go is checked against the vectors like any other implementation. When Go and a vector disagree, the disagreement is triaged and decided. Neither side wins by default.

## What changes from the first draft

The first draft of this PR computed every expected result from Go and treated Go as the oracle. That is ruled out. The files under `conformance/v1` stay as a **Go characterization**: a record of what the Go runtime does today, byte for byte, which `TestConformanceVectors` keeps current. They are not normative and decide nothing. They stay useful in two ways. They show where a specification has to make a choice (the [list of encoding behaviors](#go-behaviors-the-specification-must-decide) below came out of them). And once the normative suite exists, a difference between Go's characterization and a normative vector is a finding to triage.

## Proposed structure

### 1. The specification

A language-neutral protocol specification, separate from both implementations and from the monograph. The monograph proposes and argues. The specification states, for one version of the protocol, what an implementation must do. Each rule has a stable clause ID (for example `EFF-4`) that vectors and reviews cite.

Proposed chapters for the first version:

| Chapter | Contents |
| --- | --- |
| State model | Subjects, runs, generations, epochs, projections, observations, intents, attempts, results, settlements; their identities and what is immutable once committed |
| Values and programs | The value domain, the program instruction set and its step semantics, as an abstract machine with no reference to Go |
| Operations | The externally visible operations: create store, admit input, run (step and commit), dispatch an effect, record a result, record an unknown outcome, release an unknown outcome, adopt a peer's settlement, replay, inspect |
| Persistence and crash boundaries | Which state each operation commits atomically, the numbered crash points between commits, and what the store must look like after a crash at each one |
| Effects and unknown outcomes | Intent commitment, authorization, dispatch, receipt, settlement; when an outcome is known or unknown; the rule that an ordinary effect with an unknown outcome is never re-sent and no receipt is invented |
| Replay | What replay recomputes, what it must reject, and that it dispatches nothing |
| Invariants | Numbered invariants that hold after every committed operation and after every crash point, each with its scope |
| Encoding profile | The bytes that are hashed, compared or bounded: canonical encoding, program identity, size limits. Kept separate so that the logical protocol can be agreed before the byte level ([question 2](#open-questions)) |
| Store profile (optional) | The SQLite layout, if both implementations must read each other's stores ([question 1](#open-questions)) |

Explicitly out of the first version: composition and invoked templates, messaging between runs, lifecycle operations (retry, cancel, retire), request authority, template admission, list segments as a physical form. Each needs its own chapter later.

### 2. Vector format

A vector is a scenario, not a function call:

```json
{
  "id": "eff/unknown/crash-after-dispatch",
  "clauses": ["EFF-4", "CRASH-3", "INV-7"],
  "initial": { "program": "...", "inputs": [] },
  "operations": [
    {"op": "admit_input", "input": {"...": "..."}},
    {"op": "run", "until": "dispatch"},
    {"op": "crash", "at": "CRASH-3"},
    {"op": "reopen"},
    {"op": "run"}
  ],
  "effects": {"send_welcome": [{"outcome": "lost"}]},
  "expect": {
    "dispatch_count": {"send_welcome": 1},
    "final_state": {"run": "waiting", "pending_unknown": ["send_welcome"]},
    "invariants": ["INV-7", "INV-9"],
    "replay": "accepted"
  },
  "provenance": {
    "derived_from": "spec v0.1 clauses EFF-4, CRASH-3",
    "author": "...",
    "review": {"reviewer": "...", "status": "approved", "notes": "..."}
  }
}
```

- **Initial store state** is given as operations from an empty store, never as a stored file, so the vector does not depend on any implementation's layout. Fixtures in a store profile can be added only if question 1 makes the layout normative.
- **Operation sequences** use the operations chapter's vocabulary. `crash` names a crash point from the specification; a harness implements it by stopping the process, or by closing without committing, at that point.
- **Effects** are scripted: each call returns a result, a known failure, or is lost (the outcome is unknown to the implementation).
- **Expected final state** is the observable state the specification defines (run status, waiting receive, pending unknowns, retained results, dispatch counts, replay verdict), not raw rows.
- **Negative cases** are vectors whose operation is refused or whose store is rejected, with the specification's error class.
- **Invariants** listed in `expect.invariants` are checked by the harness after every operation, not only at the end.
- **Provenance** records which clauses the expected outcome follows from, who derived it, and the review.

### 3. Independent review of expected outcomes

1. **Derivation.** A vector's author works from the specification only and records the clauses each expected outcome follows from. Implementation code is not consulted for the expected outcome.
2. **Review.** A separate reviewer, given the specification and the vector but not the author's reasoning or any implementation output, derives the outcome again. Agreement makes the vector `approved`. Disagreement is resolved by citing clauses; a disagreement the specification cannot settle is a specification defect and goes to the human authority.
3. **Execution.** Only approved vectors are run against Go (and later Python). A failure is triaged as an implementation defect, a specification defect, or a vector defect, and the decision is recorded in the vector's history. A vector is never edited to match an implementation's output without such a decision.
4. **Recording.** Review status lives in the vector file, so a consumer can run only approved vectors.

Who the reviewer is, and what Jake signs off on, is [question 5](#open-questions).

### 4. Repository boundaries

| Repository | Holds |
| --- | --- |
| `alan-protocol` (proposed, or a directory in `alan`, [question 3](#open-questions)) | The specification, the vector files, the vector schema, the review records. No implementation code |
| `alan` (Go) | The Go runtime, and a harness that runs approved vectors against it in CI at a pinned protocol version |
| `alan-python` (proposed, public) | The Python runtime, and its own harness running the same approved vectors at the same pinned version |
| `alan-research` | The monograph and experiments. It cites the specification; the specification does not depend on it |

**`alan-python`, proposed scope.** A Python 3 package implementing the specification's first version: the value domain, the reducer, the SQLite store, the operations, replay and inspection, with a minimal adapter interface for effects. Its first milestone is a read-only verifier, which can check a store and cannot dispatch an effect. A Python authoring layer, model adapters and the Go `author` compiler's features come later. It never defines semantics of its own: a behavior the specification does not cover is a specification gap, not a Python decision. Porting starts only when the specification's first version and an approved vector batch exist.

## Go behaviors the specification must decide

These came out of the Go characterization. Each is what Go does today. The specification has to choose, for each, whether it is protocol or Go accident. Choosing differently from Go means a Go change, and possibly a new format number.

- Field names in values and programs match case-insensitively, and the later of two spellings wins.
- `null` leaves a field at its zero value.
- A lone surrogate escape decodes to U+FFFD.
- An integer field rejects `1.0` and `1e2`.
- The canonical encoding escapes `<`, `>`, `&`, U+2028 and U+2029, writes other non-ASCII characters as raw UTF-8, keeps struct fields in declaration order and sorts map keys. Size limits are counted in those bytes.
- Values reject an exactly repeated key, programs accept it and take the later value. The program ID is the SHA-256 of the bytes, so two parsers that resolved the repeat differently would give one ID two meanings.

## Proposed deliverables for the next step

Bounded, each with its own ticket, acceptance criteria and review budget under the convergence rules:

| # | Deliverable | Acceptance | Rough size |
| --- | --- | --- | --- |
| D1 | Specification v0.1 for the first-version scope above, with clause IDs and numbered crash points and invariants | Every operation and crash point in scope has a clause; one independent review round; Jake approves | 1–2 days of agent time |
| D2 | Vector schema and the derivation-and-review procedure, written down | Schema validates the example vectors; procedure approved by Jake | half a day |
| D3 | First normative batch, about 25 vectors: one effect call crossed with every crash point, lost outcome, release, peer settlement, replay of a tampered store, and refused operations | Every vector approved by an independent reviewer | 1 day |
| D4 | Go harness running approved vectors in CI | Runs D3; each failure triaged and recorded | 1 day, plus whatever Go defects D3 finds, which are separate tickets |
| D5 | `alan-python` boundary document (this page's section 4, expanded once questions 1–3 are answered) | Jake approves | an hour |

Not proposed now: creating `alan-python`, any porting, chapters beyond the first-version scope.

## Open questions

1. **Interoperability level.** Must each implementation read and run the other's stores (the SQLite layout becomes normative), or only behave the same at the operation level (each keeps its own layout)? The first is stronger and much larger.
2. **Canonical encoding.** Adopt Go's current JSON behavior as the protocol's encoding, or define a cleaner canonical form (for example, close to RFC 8785) and move Go to it under a new format? This decides whether the list above becomes protocol.
3. **Where the specification lives.** A new neutral `alan-protocol` repository, or `alan/protocol` until the Python port starts?
4. **First-version scope.** Is the proposed scope right (ordinary runs, effects, unknown outcomes, release, peer settlement, replay), with composition, messaging and lifecycle later?
5. **Who reviews.** Is a separate Claude session working only from the specification an acceptable independent reviewer for routine vectors, with Jake deciding disputes and approving the specification, or does every vector need a human reviewer?
6. **This PR.** Merge it now as the proposal plus the non-normative Go characterization, or close it and start D1 fresh?

## Regenerating the Go characterization

```sh
go test ./internal/executor -run TestConformanceVectors -args -update-conformance          # vectors
go test ./internal/executor -run TestConformanceVectors -args -update-conformance-stores   # fixtures, then vectors
```

The generator is [`internal/executor/conformance_vectors_test.go`](../internal/executor/conformance_vectors_test.go). It drives the exported reducer and `runtime` APIs and one test-only hook that decodes program bytes the way the store does. It changes no runtime code. Remaking the store fixtures changes every byte, because each store has a random namespace.

## Findings from the characterization

Recorded here and not fixed:

- **A deleted intent row is rejected without a class.** Deleting a committed intent makes `Replay` return `sql: no rows in result set` rather than an `ErrCorrupt` error (`store/*/intent-delete`). The store is still rejected; only the classification is missing.
- **Two pages still say list segments are opt-in.** The format registry's list-segment section and the README's format paragraph predate v0.5's default.
