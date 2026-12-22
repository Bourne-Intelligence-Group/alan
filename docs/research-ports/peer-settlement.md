# Settling a send between two stores: sender adoption and input fences

The runtime ports Phase 4I sender adoption (ALN-83) and the first-class input
fence (ALN-84) from ALAN Research
`807aa6721d086cac775a315ffcfd1b86404f87ee` (branch
`claude/project-thread-d0by2a`), based on runtime main `96d3780b`. The
contract is research's
[Phase 4I](https://github.com/Bourne-Intelligence-Group/alan-research/blob/807aa6721d086cac775a315ffcfd1b86404f87ee/docs/foundational/phase4i/00-contract.md),
its implementation record is
[01-runtime.md](https://github.com/Bourne-Intelligence-Group/alan-research/blob/807aa6721d086cac775a315ffcfd1b86404f87ee/docs/foundational/phase4i/01-runtime.md),
and the decisions it follows are
[Phase 4J D1–D3](https://github.com/Bourne-Intelligence-Group/alan-research/blob/807aa6721d086cac775a315ffcfd1b86404f87ee/docs/foundational/phase4j/01-decisions.md).

## Runtime behavior

Store A sends a message to store B through an adapter, and B admits it with
`AdmitInput` under A's external key. When A loses the reply, the outcome is
unknown. The two stores settle it without a resend and without an invented
receipt:

1. **B fences the key.** `Store.FenceInput(ctx, key)` returns what B holds
   under the key: `admitted`, `refused`, or, when the slot is empty, writes a
   fence in the same transaction and returns `fenced`. It never answers
   "absent", because a send still in flight could arrive later. A fence is a
   refused input admission to the reserved subject `alan/input-fence`
   (`runtime.InputFenceTarget`), which `Create` refuses as an application
   subject. A later `AdmitInput` under the key fails with `ErrInputFenced`
   (wraps `ErrConflict`). Any store with input admissions can hold fences, so
   B needs no new format. `Inspection.InputFences` lists them.
2. **A adopts B's answer.** In a store created with `Provision.PeerSettlement`
   by v0.3 or v0.4 (format 51, or 53 with assets), `Store.AdoptPeerAnswer(ctx, basis,
   PeerEvidence{Key, Answer, Payload, Receipt})` binds the awaited call's
   result to the answer. `admitted` binds a validated result with B's
   payload, checked against the effect's output schema. `refused` and
   `fenced` bind `valid=false` with disposition `peer_not_applied`: a known
   not-applied result, so the program's own retry, even a byte-identical one,
   is a new send.

Rules:

- **The release's gate.** The call must be awaited with no result, and a later
  owner must adopt (`gate_owner_current` otherwise), as for `ReleaseUnknown`.
  The check is shared.
- **Key-bound.** `PeerEvidence.Key` must equal the call's external key
  (`ErrAdoptionRefused` with `key_mismatch`).
- **First adopted answer wins (D1).** A different later answer is retained as
  a conflict (at most 16 per call) and returns `ErrAdoptionConflict` (wraps
  `ErrConflict`). The adoption is never rewritten. The same answer again is
  idempotent.
- **A release is not settlement (D1).** A call can be released or adopted,
  not both (`ErrStale`). The R4 fence still applies only after a release.
- **Late results.** A result that arrives after an adoption is retained and
  never consumed.
- **Replay** checks each adoption's binding to its call, key, gate and
  observation, and every conflict and late result. It cannot check that B told
  the truth or that B never rolled back (D2: there is no rollback anchor).
- **No reclamation (D3).** Fences and adoptions are kept for the life of the
  store.

`InspectExecution` gives the adoption observation `Origin` `peer_adoption`.
The call itself stays `reserved_unknown` with consequence `peer_adopted`: A
knows B's answer, not the original reply.

## Runtime fork

- **Formats.** Research uses 124 and its promotion 125 on its admission-log
  release line. This runtime's release line has no admission log, so adoption
  is a new line on the tables of 47: 51, its promotion 52, and the
  asset-scoped 53 and 54, taken from the block reserved for release lines.
  They are rows of `releaseFormats` (`release_formats.go`), looked up and
  never computed. 55–56 stay reserved. See the
  [format registry](../releases/format-registry.md).
- **Exclusions.** `PeerSettlement` implies `UnknownRelease`, so the same
  exclusions apply: no composition, reconciliation or template admission
  (`ErrVersion`).
- **Table gate.** Research checks the adoption tables in `peerSettlementGate`.
  The runtime lists them in `protocolTables`, so `Replay`, `Inspect` and
  `InspectExecution` refuse a store whose tables do not match its number.
- **Transactions.** Adoption uses `beginOwnedTx` and `commitOwnedTx`, which
  wakes an active runner.
- **Typed inspection.** Research has no `InspectExecution`. The runtime
  explains the adoption observation by its `peer_adoptions` row and adds the
  `peer_adopted` consequence.
- **Owner end.** R1 relies on an owner ending only after its calls do. The
  runtime keeps the store lock while an abandoned call still runs
  (FR-20261212-1), so a later owner cannot adopt such a call early, as for a
  release.

- **Statements, routes and attempts (ALN-137, not a port).** Since v0.5,
  `Store.FenceStatement`, `Store.AdoptStatement`, `Provision.PeerRoutes` and
  `Input.Attempt` follow alan-protocol 0.1.0, not research. New peer
  settlement stores use formats 150–157, which do not imply release. The rest
  of this note describes 51–54, which keep research's rules: research's fence
  returns no issuer and records no attempt, and its adoption checks the key and
  the payload only. [How to use statements](../tool-loop.md#settling-a-send-between-two-stores)

## Regression cases

- `internal/executor/peer_settlement_test.go`: the research executor
  witnesses (admitted and not-applied adoption, refusals, R1 and the format
  gate, first answer wins, release and adoption exclusive, stale after a
  result, late result retained, crash before commit, nine tamper cases, the
  fence on formats 3 and 110, the reserved subject) plus the format numbers
  and promotions (51→52, 53→54) and `InspectExecution` origins and
  consequences.
- `runtime/peer_settlement_test.go`: two stores through the public API. A
  lost reply is settled by adopting `admitted` and the run succeeds without a
  resend. A lost request is fenced, adopted as not applied, and the program's
  byte-identical retry is admitted once; the late original is refused with
  `ErrInputFenced`.
- Research's TCP fault-proxy experiment (`research/crosshost`, witnesses
  X10–X12 and the 200-trial campaign) is not ported.
