# Mutation coverage of the replay validators

Replay, `Open` and `InspectExecution` refuse a store whose retained evidence does not explain itself. The largest validators sit in three files: `composition_replay.go`, `messages.go` and `lifecycle_replay.go`, in `internal/executor`. Audit synthesis 2026-12-06 (finding 3) found that none of them had been mutation-tested. This page records the campaign for ALN-33 and the tests it added.

## Method

Each mutant removes one guard or flips one comparison, at alan `6c6c775` (the three files are unchanged at `0bf385c`). A mutant where removing a whole condition left a variable unused was rewritten as `false && …` and run again; those carry a `b` suffix. Each mutant ran against

```sh
go test -tags integration -count=1 -failfast -p 2 -timeout 30m \
  ./internal/executor ./runtime ./internal/durabletest ./compose ./examples/delegation
```

which took 3 to 6 minutes per mutant on a 4-CPU container. The unmutated suite passed in 3m11s.

A surviving mutant is resolved in one of two ways. Either a new test tampers one retained field of a genuine store so that the mutated guard is the check that refuses it, and the test then fails under the mutant. Or the guard is recorded as redundant, with the check that refuses the same corruption, and where possible a test that pins the refusal and still passes under the mutant. The new tests are in `internal/executor/*_replay_mutation_test.go` and `*_replay_mutation_integration_test.go`. Each requires Replay, `InspectExecution` and `Open` to refuse the tampered store.

## Results

25 mutants: 7 killed by existing tests, 7 killed by tests added here, 11 redundant or equivalent. None is unexplained.

| ID | File:line | Mutation | Killed by / reason |
| --- | --- | --- | --- |
| L1 | lifecycle_replay.go:37 | drop `epoch > run.Epoch` | `TestRecoveryModelStoreComparison/unscoped/source_epoch` (existing) |
| L2 | lifecycle_replay.go:51 | remove witness epoch interval check | `TestInspectRejectsFabricatedAuthority/source_epoch_before_emission` (existing) |
| L3b | lifecycle_replay.go:118 | disable `DecisionSequence != index+1` | Redundant. Decision sequences are unique and positive (schema), and the lifecycle creation check (`lifecycle_creation.go:155`) refuses any sequence above the decision count, so the sequences are exactly 1..n and equal index+1 in that order. `TestLifecycleReplayRejectsDecisionSequenceGap` pins the refusal. |
| L4 | lifecycle_replay.go:157 | drop `before.Epoch < last.Epoch` | Redundant. The shared-activation epoch solver refuses the same regression ("retained authority contradicts shared activation epochs"). `TestLifecycleReplayRejectsWitnessEpochRegression` pins it. |
| L5 | lifecycle_replay.go:168 | remove closure sequence check | Redundant. The closing decision already set the run's last witnessed sequence, so the before-state authority check refuses a lower witness, and the witness-epoch check bounds a higher one by the closed run's sequence. `TestLifecycleReplayRejectsWitnessAfterClosure` pins it. |
| L6 | lifecycle_replay.go:282 | drop retry origin bytes check | `TestLifecycleReplayRejectsChangedRetryOrigin` (new) |
| L7 | lifecycle_replay.go:309 | drop terminal obligation revision check | `TestLifecycleReplayRejectsTerminalObligationRevision` (new) |
| M1 | messages.go:707 | remove admission header and payload validation | `TestCausalRecoveryRejectsMalformedPresenceWitness/empty_transport_ID` (existing) |
| M2 | messages.go:715 | drop local input `TerminalSequence != 0` | `TestMessagingReplayRejectsInputTerminalSequence` (new) |
| M3 | messages.go:734 | remove denied-message check | Redundant. `bounds.valid`, in the same loop, accepts a message whose source was denied only as `!Accepted` with the same `source_denied:` reason. Composition replies skip it but must equal the retained reply, whose reason the composition prefix recomputes. `TestMessagingReplayRejectsChangedSourceDenial` pins it. |
| M4 | messages.go:765 | adapter settlement `count != 1` → `count > 1` | Redundant (the settlement ID is a primary key, so the count is 0 or 1). `validateAdapterAdmissions` requires the settlement to link exactly the derived observation. `TestMessagingReplayRejectsAdapterAdmissionWithoutSettlement` pins it. |
| M5 | messages.go:813 | drop `Bound.Generation <= 0` | Redundant. The next check looks the bound run up among retained runs, whose generations start at 1. `TestMessagingReplayRejectsGenerationZeroBinding` pins it. |
| M6 | messages.go:877 | drop settlement reason `"settled"` | `TestMessagingReplayRejectsLifecycleSettlementReason` (new). For adapter settlements the guard is redundant with `validateAdapterAdmissions`; for lifecycle settlements Replay relies on it. |
| M7 | messages.go:888 | remove accepted admission generation check | Redundant. `bounds.valid` accepts a generation mismatch only as a `target_generation_changed` refusal, and settlement descriptors are compared whole with their derived descriptor. `TestMessagingReplayRejectsAddressedGeneration` pins it. |
| M8 | messages.go:919 | remove unexplained-observation check | `TestReplayRejectsAdmissionAndAuthenticatedOriginCorruption/DELETE_FROM_admissions` (existing) |
| C1 | composition_replay.go:492 | remove fact count check | `TestCompositionReplayRejectsMissingFinalFact` (new) |
| C2 | composition_replay.go:506 | drop duplicate-fact check | Redundant. `composition_facts.id` is `UNIQUE`, and a duplicate would also make the fact count exceed the expected set (C1). No test: SQLite refuses the row. |
| C3 | composition_replay.go:515 | drop execution sequence continuity | `TestCompositionReplayRejectsSwappedExecutionFacts` (new) |
| C4 | composition_replay.go:571 | drop authorization source sequence check | `TestCompositionSourceDeniedLifecycleAuthorizationPrefix` (existing) |
| C5b | composition_replay.go:595 | disable authorization reason comparison | Redundant for the tested case. The ordinary authorization validator (`messages.go`, "unsupported authorization") recomputes the allowed reason from the retained source projection. The two checks derive the reason by different routes, at the fact's prefix and at the authorized sequence. `TestCompositionReplayRejectsAuthorizationReason` pins the refusal. |
| C6b | composition_replay.go:662 | disable grant requirement for an allowed reservation | `TestScopedAssetDeniedReceiptProtocols/phase2c.receipt-read` (existing) |
| C7b | composition_replay.go:718 | disable receipt read spend order | `TestCompositionReplayRejectsReadSpendOrder` (new). Moving the prefix forward onto the read fact passes the eligibility check, so only this guard sees it. |
| C8 | composition_replay.go:789 | lifecycle order `<=` → `<` | Equivalent. `lifecycle_results.decision_sequence` is `UNIQUE`, so two facts cannot carry the same sequence. |
| C9 | composition_replay.go:856 | drop root publication order check | `TestCompositionReconstructionRejectsMissingAndConflictingRows/root_column` (existing) |
| C10b | composition_replay.go:905 | disable attempt-without-reservation check | Redundant. The per-attempt validators load the same reservation row for every attempt of a member run, and every reservation row must appear as a reservation fact. `TestCompositionReplayRejectsAttemptWithoutReservation` pins it. |

## Observations

- Six of the seven guards that new tests kill (L6, L7, M2, M6 for lifecycle settlements, C1, C3) guarded corruption that Replay accepted under the mutant with no error. C7b is the seventh. These are real coverage gaps the existing suite left open, now closed by a test.
- A missing composition reservation row (C10b test) is refused with `sql: no rows in result set` rather than `ErrCorrupt`. The store is still refused, but callers that branch on `ErrCorrupt` see a different error. (Since v0.5 `Replay` and `Open` report it as `ErrCorrupt`, ALN-140.)
- "Redundant" means another check refuses the same corruption on the paths exercised here. It is a code-reading argument backed by the pinned tests, not a proof that the guard can never matter. Removing a redundant guard is a separate decision, and none was removed.

## Limits

25 mutants over 2,340 lines is a sample, chosen by hand among guard conditions, not an exhaustive mutation score. Mutants of arithmetic, of the expected-value builders and of the functions these validators call were not run. Mutants ran only against the packages listed above.
