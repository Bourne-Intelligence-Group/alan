# Composition drain v2

This runtime ports composition drain (`alan/composition/v2`) from ALAN Research commit `3d1d63fa6a69f590f145768745793d80f9839268`, based on runtime commit `e81ad32028ad82c23e16f7e89e6b457b090e46d7`. Ticket ALN-11. The pending-invocation half of the same research commit was ported earlier ([rejected invocation inspection](rejected-invocation-inspection.md)).

## The defect

Under `alan/composition/v1`, a root run that ends with `succeeded` closes its whole composition scope. A child the root invoked but never awaited is then fenced: its authorizations and adapter reservations fail with `scope_closed`. The root's publication still waits for that child's outcome, so the root stays pending indefinitely. This is Finding 3 and Counterexample C of the 2026-11-15 adversarial review of research.

## The rule under v2

A succeeded root closes only its static members. A descendant bound to an invocation stays open until a freeze that did not succeed, a closure, or a publication ends a scope on its path, including the root's own publication. A failed, cancelled or retired root still closes everything. Three places apply the rule, as in research:

- `compositionScopeClosed` (`invocation.go`) for live authorization and reservation;
- `compositionPrefix.closed` (`composition_prefix.go`) for replay and reopen;
- `effectPrefix.indexScopeEnds` (`inspection_effect_order.go`) for `InspectExecution`, which recomputes each reservation's reason independently of the store. 3d1d63fa changes no file of that name, so this part is new in the port.

The root check in `compositionScopeClosed` now reads `composition_root_publications`, as in research. Under v1 that branch is reached only while the root is open, so v1 behavior is unchanged.

## Formats

| Runtime | Research | Meaning |
| --- | --- | --- |
| 31 | 17 | Composition drain on the tables of 4 |
| 32 | 18 | Reconciliation drain on the tables of 5 |
| 33 | 19 | 31 with conflicting receipt evidence |
| 34 | 20 | 32 with conflicting receipt evidence |
| 35–38 | none | Asset-scoped 31–34 |

Research's numbers mean asset scopes here, so the port takes the block 31–40 that the [format registry](../releases/format-registry.md) reserved for it. The numbers are a table, not an offset. The composition profile's version string is the lineage marker that readers check against the number.

## Differences from research

- **Create default.** Research's `Create` gives every composition v2. This runtime first gave v2 only when the composition did not record dispatch admissions, declare continuations or use request authority. Since ALN-52 (2026-12-11), dispatch admissions and continuations have v2 lines (39–46, [format registry](../releases/format-registry.md#drain-for-dispatch-admission-and-continuation-3946-assigned-2026-12-11-aln-52)) and get v2 by default. Request authority keeps v1: it admits no templates, so there is nothing to drain, and an explicit v2 for it returns `ErrVersion`. The `author.BoundedSeries` profile names v1 and is unchanged.
- **Inspection oracle.** Described above.
- **Test fixtures.** The executor's invocation fixture no longer names v1, so the existing invocation tests now run under the default (v2). They all pass. The v1 fence keeps its own regression test.

## Qualification

Ported regressions in `internal/executor/composition_drain_test.go` and `composition_drain_adapter_integration_test.go`:

- `TestAcceptedDescendantScopeRemainsOpenAfterRootSuccess`: also checks that the root's static member is closed.
- `TestLegacyCompositionRetainsRootSuccessFenceAcrossReopen`: v1 at format 4 keeps the fence across replay, inspection and reopen.
- `TestDrainLineageCannotBeChangedOnOneSide`: changing the profile or the number alone, in either direction, is refused by `Replay`, `InspectExecution` and `Open`.
- `TestFailedCancelledAndRetiredRootFenceAcceptedDescendant`.
- `TestAcceptedChildAdapterDrainsAfterRootSuccess` (integration): under v2 a child's adapter call runs after the root succeeded and the root then settles; under v1, and after retirement under v2, it is refused with `scope_closed`. Each mode passes `Replay`, `InspectExecution` and `Open`.
- New here: `TestDrainFormatTable` and `TestCreateDefaultsToDrainOnlyWhereALineExists`.
- `TestReceiptConflictCrash` (integration) now also kills the recorder at 31 and 32 and checks promotion to 33 and 34.

Mutants, each run against the final tests:

1. Make `compositionScopeClosed` close every scope after root success: the descendant and adapter tests fail.
2. Disable the drain rule in the inspection oracle: inspection of the drained adapter store fails with "reservation contradicts historical scope or budget".
3. Disable the drain rule in the replay prefix: replay fails with "reservation prefix decision".

```sh
go test -count=1 -v ./internal/executor -run 'Drain|RootSuccess|LegacyComposition|RootFence|CreateDefaults'
go test -count=1 -tags integration -v ./internal/executor -run 'TestAcceptedChildAdapterDrainsAfterRootSuccess|TestReceiptConflictCrash'
```

These are finite single-host checks on the tested cuts. The crash test covers receipt promotion at 31 and 32; no crash schedule was run inside a drained descendant's adapter call.
