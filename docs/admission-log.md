# Admission log: detecting edits to a stored history

`Replay` recomputes every committed decision from the store. On its own that only protects the data a decision reads back. A stored observation that no step consumed, or a payload field that no instruction binds, could be edited out of band and `Replay` would still pass. A run's program binding and initial projection had the same gap.

From v0.3, a new store keeps an **admission log**: a SHA-256 hash chain, written in the same transaction as each write it covers, over

- every observation, consumed or not;
- every run's program binding, initial projection, origin and composition membership;
- every committed history row;
- every composition binding;
- in formats 136–173, every input admission: accepted, refused, and [fences](tool-loop.md);
- in formats 166–169, every [upgrade](agent-upgrades.md) of a run, with both versions and the state it produced;
- in formats 162–165 and 170–173, every [deadline](deadlines.md) and the clock readings retained with observations;
- in formats 170–173, the call a deadline is for, the clock reading when a call was sent under a deadline, and every call that a deadline withdrew;
- the store's own profile: namespace, format, composition and reconciliation profiles, and for an asset-scoped store the digest of its asset scopes;
- every receipt-conflict promotion of the format.

`Replay` and `Open` recompute every record from the rows it covers (so does `Inspect` for a composition store). An edit, deletion or insertion of covered data that leaves the log alone fails with `ErrCorrupt`, and the message names the row or log position.

## What you get by default

Nothing to configure. `runtime.Create` gives these lines their log form:

| Store you create | Without a log | With a log |
| --- | --- | --- |
| Ordinary | 3 | 110 |
| Ordinary with assets or `AssetScopes` | 17 | 116 |
| Composition (`alan/composition/v2`, the default) | 31 | 111 |
| Composition with assets or `AssetScopes` | 35 | 118 |
| Composition with reconciliation | 32 | 112 |

A receipt-conflict promotion keeps the log: 110→113, 111→114, 112→115, 116→117, 118→119.

A store created with `UnknownRelease` or `PeerSettlement` also has a log since v0.5 (formats 146–157). Its log covers the settlement rows too: the epoch that dispatched each call, releases, adopted and conflicting peer statements, late results, and the store's peer routes. `WithoutAdmissionLog` or `WithoutListSegments` creates it in 47–54, which have no log. A [protocol store](protocol-conformance.md#protocol-stores) (158–161) always has the log, with the same coverage.

Since v0.5 the default is the [list-segment](#list-segment-stores) form of the log format that also consumes in [admission order](#admission-order): 136, 142, 137, 144 and 138, in the order of the table.

Every other line has no log form yet and is created as before: `alan/composition/v1` (4, 5), dispatch admissions and continuations (9–12, 39–46), request authority (13–16), asset-scoped reconciliation drain (36) and `TemplateAdmission` (57–60).

`ReplayReport.AdmissionLog` is non-nil exactly when the store has a log:

```go
report, err := runtime.Replay(ctx, path, runtime.DefaultLimits())
if err != nil {
	return err // errors.Is(err, runtime.ErrCorrupt) for a detected edit
}
if report.AdmissionLog != nil {
	fmt.Println("log records:", report.AdmissionLog.Length)
}
```

`ExecutionSnapshot.Features.AdmissionLog` reports the same in `InspectExecution`, and `StorageVersion` is the number on disk (110–119, 126–135 for their list-segment twins, 136–145 for the admission-order form that `Create` makes by default since v0.5, 146–157 for release and peer settlement, 158–161 for protocol stores, 162–165 for stores with [timed waits](deadlines.md), 166–169 for stores with [upgrades](agent-upgrades.md), or 170–173 for stores with a [deadline on a call](deadlines.md#deadlines-on-calls)).

To create a store without the log, set `Provision.WithoutAdmissionLog`. Do that only if the store must stay readable by alan v0.2 or earlier, which reject formats 110–119 with `ErrVersion`.

## Adding a log to an existing store

```go
err := runtime.MigrateAdmissionLog(ctx, path, runtime.DefaultLimits())
```

or `alan migrate-log --db path`, which prints the replay report afterwards.

- It maps 3→110, 6→113, 17→116, 20→117, 31→111, 33→114, 32→112, 34→115, 35→118 and 37→119. Any other format returns `ErrVersion`. A store that already has a log returns `ErrAlreadyMigrated`. Neither changes the store.
- It replays the store first and refuses one that fails. It never seals corrupt state into the log.
- It runs in one transaction under the store's exclusive lock (`ErrLocked` while another process has it open). A crash leaves the old format. It never dispatches anything and never happens on `Open`.
- Back up the database and its WAL first. alan v0.2 cannot open the migrated store.
- Rows that existed before migration are bound as they were at migration time. The log protects them from later edits, not earlier ones. `AdmissionLogReport.MigrationBoundary` is the number of such records; 0 means the store was created with its log.

## What the log does not detect

The log lives in the same SQLite file it protects. It assumes that nothing except the runtime rewrites the log itself. It is detection, not tamper-proofing. In particular it does not detect:

- **a consistent rewrite**: an edit to a row together with its record, every later chain value and the head;
- **a rollback**: the whole store, log included, replaced by an earlier copy of itself;
- **a downgrade**: the log tables and lineage column dropped and the format number set back to 3, 31 and so on.

Each of these has a test that shows `Replay` accepting it (`TestAdmissionLogBoundary…`, `internal/executor/admission_log_test.go`). An external anchor, which would publish the head outside the file, is designed for (the `admission_anchors` table) but not implemented: anchor rows are retained and counted in `AdmissionLogReport.Anchors`, and not verified.

`AdmissionLogReport.UnconsumedClosed` counts observations addressed to a closed run that no step consumed. They are logged and verified, but no decision ever read them.

## Admission order

When several pending observations could satisfy one receive, the store has to pick one. In a store created since v0.5 (formats 136–173) it picks **the one admitted first**. A selective receive takes the earliest one it can accept and leaves earlier, ineligible ones pending.

- **The order is the log's.** An observation's place is the position of its log record, written in the transaction that admits it. Timestamps, network arrival and row order play no part. Concurrent `AdmitInput` calls are ordered by which commits first, and either order is possible; once committed it never changes, across restarts included.
- **It covers every observation a run can receive**: inputs, messages, and adapter and invocation results.
- **`Commit` enforces it.** A caller that selects a later observation while an earlier eligible one is pending gets `ErrIneligible`, and nothing is recorded.
- **`Replay` checks it.** Each recorded selection must have been admitted before the commit that consumed it, and every observation it passed over must have been ineligible. A violation is `ErrCorrupt`, also when the log's chain was recomputed to hide an exchange of two admissions.

Every other format consumes the eligible observation whose ID sorts first, which follows the spelling of the sender's `LogicalID` rather than arrival. That includes stores created before v0.5, stores created with `WithoutListSegments` or `WithoutAdmissionLog`, the release and peer settlement stores in 47–54, and the lines without a log form. Such a store keeps ID order for its whole life, because the rule decides which history it computes. If order matters to an application on one of those lines, admit one input at a time and run the store in between.

Formats 136–173 also differ in one refusal reason. An input under an obligation that the target's program does not declare is refused as `schema_invalid`; every other format says `route_denied`, because no input permission names it. An obligation the program declares but the provision did not grant is `route_denied` in every format.

These formats also log every **input admission**, not only the observation an accepted one creates. A refusal or a fence creates no observation, so in any other format a deleted fence goes unnoticed, and the store would then admit an input under a key it had promised never to admit. Here `Replay` and `Open` fail with `ErrCorrupt`. The record binds the whole admission, including the `Input.Attempt` another store's call carried, and only these formats accept a nonzero attempt. A store that a development build made in 136–145 before this coverage (record tag `alan/admission-record/v1` in `admission_profile`) still opens and replays with the coverage it was created with, and refuses an attempt with `ErrVersion`. No release made such a store.

## Timed waits

A store with a [sleep or timed receive](deadlines.md) (formats 162–165 and 170–173) decides between an answer and a timeout by the same rule. A timeout is an observation with its own record, so whichever was admitted first ends the wait. The clock only decides whether a timeout may be added:

- the commit that reaches a timed wait is followed by a `wait` record with the clock reading and the deadline;
- a timeout is added only when a reading is at or past the deadline and nothing pending can end the wait. It retains that reading;
- an observation that is admitted when the deadline has passed is preceded, in the same transaction, by the timeout;
- an observation admitted while the wait is open retains its reading, which shows that it was in time.

In formats 170–173 a wait can also be for a call, and the log shows whether the call had been sent when it timed out:

- a call that is sent while its run waits for it until a deadline retains the clock reading in its `gate` record, below the deadline;
- a timeout says that the call was sent exactly when the call's `gate` record comes first;
- a timeout of a call that was never sent is followed at once by the call's known result, `withdrawn`, and a `withdraw` record. No `gate` record of that call exists;
- a result and its observation are one commit.

`Replay` checks each of these and reads no clock. It cannot show that a reading was right: shifting every reading and deadline alike, with the log rewritten, is consistent.

alan-protocol 0.1 has no notion of time, so these stores are outside its scope. The order rule is alan-protocol 0.1.0's (OP-RUN-3, REPLAY-10, INV-14). [Protocol conformance](protocol-conformance.md)

## List-segment stores

Since v0.5, `Create` makes a list-segment form of a log format by default (`Provision.WithoutListSegments` keeps 110–119), which stores each list value once instead of in every history row. Its log is the twin's: each `commit` record hashes the reconstructed row, so record digests match the twin's for the same computation, and only the `store` record, which names the format, differs. [List segments](list-segments.md)

## Cost

Measured once with `BenchmarkAdmissionCost` (`internal/executor/admission_cost_bench_test.go`) on one fixture: admitting 100 or 1,000 observations took about 1.8 to 1.9 times as long with the log, the store was 18% to 35% larger, and `Replay` took 1.05 to 1.2 times as long. These are descriptive figures from one machine, not a bound.

## Where it comes from

The design and its qualification are alan-research Phase 2E. The port, with the regression cases and the independent checker, is described in [research-ports/admission-log.md](research-ports/admission-log.md). The format numbers are in the [format registry](releases/format-registry.md#admission-log-110119-assigned-2026-12-13-aln-81).
