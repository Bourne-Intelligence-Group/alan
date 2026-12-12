# Operator release of an unknown adapter call

The runtime ports the Phase 4E release from ALAN Research
`657722cce151bc7bb742d9d056694d6ce216821d` (research PR #100, implementation
commit `e3376e20`), based on runtime main
`c51f70b6`. The contract is research's
[Phase 4E](https://github.com/Bourne-Intelligence-Group/alan-research/blob/657722cce151bc7bb742d9d056694d6ce216821d/docs/foundational/phase4e/00-contract.md),
and its bounded model is `research/unknowncontinuation`. Sprint ticket ALN-56.

## Runtime behavior

A store created with `Provision.UnknownRelease` lets a later owner release one
adapter call whose outcome is unknown, so the run waiting on it can continue.

- **R1, the gate is not the send.** An allowed adapter gate records its
  owner's epoch in `dispatch_gates`, in the gate's transaction. A release needs
  a current run epoch greater than that epoch (`gate_owner_current`
  otherwise). The authorization's epoch is not used: an authorization can
  survive a crash and be reused by the next owner, which then gates and sends.
  R1 assumes that an owner ends only after its calls do. The runtime stops
  waiting on an `Execute` that ignores cancellation (`ErrAdapterAbandoned`),
  so the owner keeps its store lock while any such call still runs, past
  `Close` if need be, and drops it when the call returns or the process exits.
  Until then `Open` returns `ErrLocked`, so no later owner exists to release
  the call. Before this, a new `Open` could release an abandoned call that
  then sent (failure-recovery audit 2026-12-12, FR-20261212-1). If the
  abandoned call returns a result while its owner is still open, the owner
  records it before dropping the lock (ALN-76), so the operation is no longer
  unknown and cannot be released. The next `Run` settles it. A result that
  arrives after `Close` is not kept. alan-research needs no matching change:
  its executor joins every call before `Close`, so it never abandons one.
- **R2, the basis is rechecked.** `UnknownBasis` and `UnknownBases` read
  `{Run, Operation, PreparedDigest, GateEpoch}`. `ReleaseUnknown` checks every
  field, that no result is retained (`ErrStale` otherwise), that the subject is
  current and the run open, and that the run is waiting at this call's Await
  (`not_awaiting`). A repeated release with the same basis and reason returns
  the stored release.
- **R3, nothing is invented.** The release inserts one adapter observation
  with identity `["observation","adapter-release",operation]`, `valid=false`,
  disposition `released_unknown` and typed defaults for every result field.
- **R4, the fence.** Later in the same run, an adapter intent with the same
  kind, target, obligation and payload bytes as a released call is refused at
  the gate as `unresolved_duplicate`, before any reservation or send. Replay
  recomputes the same decision from retained rows.
- **R5, late results.** A result recorded after the release is retained, marked
  in `late_results` in its own transaction, and never consumed. `Commit` returns
  `ErrIneligible` for it and the runner skips it.
- **R7, independent checks.** `Replay`, `Inspect` and `InspectExecution` run
  `validateReleases`: decision order, the gate epoch and basis, the epoch
  ordering, the reason, the observation's exact bytes, its consumption, and
  that no other adapter observation for a released call was consumed.

`Inspection.Releases` reports each release with whether it was consumed and
whether a late result arrived. `InspectExecution` gives the release observation
`Origin` `release` and keeps the call itself `reserved_unknown` with consequence
`unresolved`.

## Runtime fork

- **Formats.** Research uses 120 and its promotion 121 on its admission-log
  line. This runtime has no admission log, so the release is a new line on the
  ordinary tables of 3: 47, its promotion 48, and the asset-scoped 49 and 50.
  They are rows of `releaseFormats` (`release_formats.go`), looked up through
  `tableFormat` like the drain rows. 51–56 stay reserved. See the
  [format registry](../releases/format-registry.md).
- **Exclusions.** As in research, the release cannot be combined with
  composition or reconciliation (`ErrVersion`). The runtime's indexed selector,
  which only composition stores use, is also disabled for release stores.
- **Denied dispositions.** The runtime's denied disposition also depends on
  request authority, so `deniedDisposition` takes the attempt rather than its
  reason. `unresolved_duplicate` is checked first.
- **Transactions.** The release uses the runtime's `beginOwnedTx` and
  `commitOwnedTx`, which wakes an active runner.
- **Typed inspection.** Research has no `InspectExecution`. The runtime
  explains the release observation by its `unknown_releases` row, after
  `validateReleases` has checked it.

## Regression cases

- `internal/executor/release_test.go`: the research executor witnesses (late
  receipt retained and unconsumed, stale basis after a receipt, gate epoch not
  authorization epoch, crash before commit, not awaiting, seven tamper cases,
  the table gate) plus the format numbers and promotions.
- `internal/executor/release_abandoned_test.go`: an abandoned call keeps the
  owner lock after `Close` (`Open` is `ErrLocked`, `Inspect` still reads), and
  the next owner can release only after the call has returned (FR-20261212-1).
- `author/toolloop_release_test.go`: the research `toolchoice` witnesses M7
  (the model sees `released_unknown` and the loop finishes, with one search),
  M8 (the fence, and a rephrased search is sent) and M4 (the gating owner is
  refused), plus the refusal on a store without the release line.
