# Generation-following ports and the blocked-runs query

The runtime ports Phase 4G from ALAN Research b424a885883a788e9d26900e22f26f5b19a76b4a (research PR #102,
implementation commit `7936f382`), based on runtime main `58f101e4`. The
contract is research's
[Phase 4G](https://github.com/Bourne-Intelligence-Group/alan-research/blob/b424a885883a788e9d26900e22f26f5b19a76b4a/docs/foundational/phase4g/00-contract.md),
and its bounded model is `research/supervisedwait`. Sprint ticket ALN-66.

## Program semantics

Research implements the rules as `alan/1i/v1` on top of its `alan/1g/v1`.
This repository also has `alan/1h/v1` supervision, so the port takes its own
registry entry, `alan/1j/v1` (compiler `alan/author/v5`): `alan/1h/v1` plus
the 1i rules, with supervision declarations optional. Both strings are in
research's program semantics registry. No store format number is used.

- **A1, admission.** A `alan/1j/v1` program admits a message from any
  generation of a declared peer. A peer receive compiled with
  `FollowGenerations` has no generation operand and matches any generation.
  Only an open run can send, so the admitted generation was current at
  admission.
- **A2, replies.** `Receive` can bind `author.SourceGeneration`
  (`@generation`), and `SendTo` may name any generation of a declared peer. A
  reply to a generation that has been replaced is refused at delivery with
  `target_generation_changed`, never redirected. The runtime refuses the
  `@generation` binding in any program that is not `alan/1j/v1` or on a
  receive that is not a message.
- Programs without `FollowGenerations` compile to the same bytes as before.

## Blocked-runs query

`executor.BlockedRuns` is research's query with one change: this repository
has no separate reconciliation schema number, so only composition stores
(with or without the reconciliation profile) return `ErrVersion`. Runtime
features research lacks do not affect soundness. A run waiting at an adapter,
invocation, local input or lifecycle receive is treated as live, which covers
operator releases (Phase 4E). Messages addressed to a replaced generation are
counted as possibly arriving, which can only hide a report, never add one.

`runtime.BlockedRuns` exposes it, and `alan blocked --db path` prints it.

## Regression cases

| Research | Here |
| --- | --- |
| `author/generations_test.go` (R2 schedule, refusal without the flag, compile errors) | `author/generations_test.go`, with P itself a supervisor of W, so the schedule has two levels of supervision; plus a supervising follower compiling to `alan/1j/v1` and a raw program's `@generation` binding refused |
| `internal/executor/blocked_runs_test.go` (witnesses and the 961-scenario straight-line family) | Same file, unchanged apart from the import path |
| — | `author/supervision_test.go` `TestReciprocalSerialWaitIsReported` replaces `TestReciprocalSerialWaitStaysOpen` and checks the report and chains |
| — | `cmd/alan` `TestCLIInitRunInputInspectReplay` runs `blocked` on a run waiting for input and expects no report |
