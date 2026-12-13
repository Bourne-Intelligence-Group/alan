# Admission log (Phase 2E)

The runtime ports the alan-research Phase 2E admission log from research
[`fe78de10`](https://github.com/Bourne-Intelligence-Group/alan-research/commit/fe78de10107c49a7789724c2d101ef028a979664)
(qualification record merged as
[`25315554`](https://github.com/Bourne-Intelligence-Group/alan-research/commit/253155546ddcdd756f171de35a945132780edc65)),
based on runtime main `a41a8fac`, with the registry rows added to research in alan-research#110. It closes the gap that alan#36 recorded and
alan#75 tracked: `Replay` did not detect a canonical out-of-band edit of a
stored observation that no decision recomputes, or of a run's program binding
and initial projection. Sprint ticket ALN-81.

| Research commit | What |
| --- | --- |
| `b91d02dd` | Format and implementation (Task 3, research #72) |
| `ef31fafb`, merged as `e40ac3af` | Explicit migration (Task 4, research #87) |
| `fe78de10` | Independent checker E6 (Task 5a, research #95) |
| `25315554` | Qualification record and manuscript note (research #97) |

Contract: research [`docs/foundational/phase2e/00-contract.md`](https://github.com/Bourne-Intelligence-Group/alan-research/blob/253155546ddcdd756f171de35a945132780edc65/docs/foundational/phase2e/00-contract.md). Format: [`02-format.md`](https://github.com/Bourne-Intelligence-Group/alan-research/blob/253155546ddcdd756f171de35a945132780edc65/docs/foundational/phase2e/02-format.md). User guide: [docs/admission-log.md](../admission-log.md).

## What is the same as research

- **Records and encoding.** The record, chain and seed tags (`alan/admission-record/v1`, `alan/admission-chain/v1`, `alan/admission-seed/v1`), the field encoding, the record kinds (`store`, `binding`, `run`, `observation`, `commit`, `format`), the four tables and their constraints are research's 02-format §3, unchanged. `internal/executor/admission.go` and `admission_migration.go` are research's files with the differences below.
- **Transactions (F6).** Each record is appended in the transaction of the write it covers: observation admission, commit, initial and retry runs, invocation bindings and member runs, and receipt-conflict promotion.
- **Replay.** Replay checks the gate (lineage marker and tables against the number), contiguous positions, each previous and chain value, each digest recomputed from its rows, the head, one record per covered row and no record without a row, the format records that explain a promotion, migrated and admitted origins, and the seed.
- **Migration** is explicit, one transaction, under exclusive ownership, never on `Open`, refuses a store that fails Replay, and marks the migrated prefix.
- **Hypothesis.** Detection holds under (W_d): no writer other than the executor rewrites the log. A consistent rewrite, a rollback and a downgrade with the log dropped are not detected, and each keeps a passing witness.

## What differs

- **Numbers and lines.** alan takes 110–119 from its reserved block, with lineage markers `alan/<line>/log-v1`, for its own lines: ordinary 3 (110), composition drain v2 31 (111), reconciliation drain v2 32 (112), their promotions (113–115), and the asset-scoped forms of ordinary 17 (116, promoted 117) and composition drain v2 35 (118, promoted 119). Research's 100–109 cover its ordinary, composition v1 and v2 and reconciliation v1 and v2 lines; alan never reads them. The asset-scoped lines were added because the documented quickstart and most applications with tools create asset-scoped stores, so a log only for 3, 31 and 32 would have missed the common case. The block has no room for the other lines (see [the registry](../releases/format-registry.md#admission-log-110119-assigned-2026-12-13-aln-81)).
- **Body numbers.** alan has many more format predicates than research. Instead of teaching each one the new numbers, each log number has a body, the number without the log, and `storedSchemaNumber` returns the body. Only the log code, the version gate, receipt-conflict promotion and `ExecutionSnapshot.StorageVersion` read the number on disk (`physicalSchemaNumber`).
- **Asset scopes in the store record.** For 116–119, the store record also binds `metadata.asset_scope_digest`, so the scope manifest is covered. Research has no asset scopes.
- **Names.** Research's `Provision.LegacyFormat` is `Provision.WithoutAdmissionLog` here, and `ReplayReport.Admission`/`AdmissionReport` are `ReplayReport.AdmissionLog`/`AdmissionLogReport`, because "admission" already names dispatch and template admission in this runtime. The package tests opt in to the log through the context (`withAdmissionLogForTest`), because `runtime.Provision` converts to the executor's type and cannot carry an unexported field.
- **No frozen-evidence guard.** Research refuses to migrate a store under its `docs/foundational` evidence tree (`ErrFrozenEvidence`). That protects research's own evidence; a library call here takes any path, so the guard and its test are not ported.
- **Gate order.** A store whose number is edited to a promoted log number without the `receipt_conflicts` table is refused with `ErrVersion` by alan's protocol-table check before the log is read; research reports the missing format record. Both reject it. The test case keeps both forms.
- **Command line.** `alan migrate-log --db path` calls the migration and prints the replay report.

## Regression cases

All in `internal/executor`, ported from research's tests of the same names at `fe78de10`:

- **E1–E2** (`admission_log_test.go`): the inverted alan#36 witness (`TestAdmissionLogInvertedWitnessObservationEdit`), edits with the log untouched, log corruption, composition rows, the format and lineage gate, Create defaults, anchors, unconsumed observations of closed runs. `TestAdmissionLogCreateDefaultsEveryLine` is new: every line with a log form is created in it and promotes by lookup, and the lines without one are unchanged.
- **E3** boundary witnesses that must keep passing undetected (`admission_log_test.go`, `admission_legacy_witness_test.go`). The original witness, `TestWitnessReplayAcceptsUndetectableObservationEdit`, is kept for formats without a log.
- **F6** crash atomicity (`admission_log_transaction_test.go`).
- **E5** migration (`admission_migration_test.go`), over every format with a log form, promoted and not. `TestAdmissionLogMigrationRefusesLineWithoutLogForm` is new.
- Encoding and UTF-8 cases (`admission_log_encoding_test.go`, `admission_utf8_test.go`) and the cost benchmark (`admission_cost_bench_test.go`).

## Qualification run for this port

- **E6, independent checker.** [`tools/check_admission_log.py`](../../tools/check_admission_log.py) is research's checker with alan's numbers, markers and the asset-scope field. With `ALAN_E6_EXPORT` set, the admission tests exported 137 stores. The checker agreed with Replay on all 101 that have a log (72 accepted, 29 rejected; 36 without a log are out of its scope). Over the 72 accepted stores it rejected all 1,814 single-cell changes to logged state and accepted all 279 changes to the columns the log leaves out on purpose (02-format §3.3). Replay (`alan replay`) agreed with it on every logged cell.
- **E4, old stores.** Every `.sqlite` file tracked in this repository or inside its tracked archives, 1,895 stores, was replayed with `alan replay` built at `a41a8fac` and at this change. Exit code, output and error were identical for all of them (1,049 accepted, 846 refused by both).
- **Whole suite.** The default and `integration` test suites pass with the log as the default for every caller outside `internal/executor`: runtime, author, host, examples and the command line now create log formats.
- **Cost.** One run of `BenchmarkAdmissionCost`: admitting 1.8–1.9× slower, stores 18–35% larger, Replay 1.05–1.2× slower. Research measured 1.6–2.3×, 18–35% and 1.3–1.7×.

## What this does not change

- Every format without a log keeps the single-trusted-writer hypothesis (W). So does the migrated prefix of a migrated store.
- Lines without a log form: composition v1 (4, 5), dispatch admission and continuation (9–12, 39–46), request authority (13–16), asset-scoped reconciliation drain (36), release (47–50) and template admission (57–60). They need numbers beyond 119, reserved in both registries first.
- No manuscript change is needed: research's note on Theorem 6.6 Part I (anchor `thm66-part1-2e`) already states the (W_d) relaxation for logged formats, and this port implements the same format.
