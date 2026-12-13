# Supervising a worker with `author`

A supervisor in ALAN is an ordinary program. It waits for a worker's terminal outcome and may ask the runtime to retry, cancel or retire that worker. There is no privileged supervisor role; what a supervisor may do comes only from the grants in the store. Since v0.2.0 you can write one with `author` instead of raw `alan/1d/v1` programs.

## A supervisor that retries a failed worker once

```go
work := schema.Record{"mode": {Kind: "string", MaxBytes: 16}}
retry := []author.Step{
	// The request and the counter update commit together, so a stop right
	// after this step cannot lose the charge or charge it twice.
	author.RequestLifecycle("req", "w", "Retry", author.Var("expected"), map[string]author.Expr{"retries": author.Offset("retries", 1)}),
	author.AwaitLifecycle("w", "req", author.Var("expected"), map[string]string{"accepted": "accepted", "successor": "successor"}),
	author.IfEqual(author.Var("accepted"), author.Boolean(false), []author.Step{author.Failure()}, nil),
	author.Set("expected", author.Var("successor")),
	author.SendTo("work", author.Var("expected"), map[string]author.Expr{"mode": author.String("again")}),
}
supervisor := author.Definition{
	Ports:      map[string]author.Port{"work": {Peer: "worker", Obligation: "job", Send: work}},
	Supervises: map[string]author.Supervision{"w": {Worker: "worker", Obligation: "outcome", Operations: []string{"Retry"}}},
	Steps: []author.Step{
		author.Set("expected", author.Integer(1)),
		author.Set("retries", author.Integer(0)),
		author.SendTo("work", author.Var("expected"), map[string]author.Expr{"mode": author.String("first")}),
		author.Repeat(2,
			author.AwaitTerminal("w", author.Var("expected"), map[string]string{"outcome": "outcome"}),
			author.IfEqual(author.Var("outcome"), author.String("succeeded"), []author.Step{author.Success()}, nil),
			author.IfEqual(author.Var("retries"), author.Integer(1), []author.Step{author.Failure()}, retry),
		),
		author.Failure(),
	},
}
```

The worker is any `author` program of the same `Application` whose port names the supervisor as its peer. [Executable version](../author/supervision_test.go)

## The pieces

| Piece | What it does |
| --- | --- |
| `Definition.Supervises` | Declares each supervised worker: its component name, the obligation its terminal outcomes arrive on, and the lifecycle operations the supervisor may request (`Retry`, `CancelRun`, `RetireSubject`). With no operations the worker is observed only. A definition with any entry compiles to `alan/1h/v1` (compiler `alan/author/v3`); one without compiles exactly as before. |
| `AwaitTerminal` | Waits for one generation's terminal outcome and binds `outcome` from `author.NewTerminalRecord()`: `succeeded`, `failed`, `cancelled` or `abandoned`. |
| `RequestLifecycle` | Requests a declared operation for one generation and stores the request identity. Its updates commit with the request. |
| `AwaitLifecycle` | Waits for the decision and binds from `author.NewLifecycleRecord()`: `accepted`, `reason`, `successor` (the new generation after an accepted `Retry`) and `disposition`. |
| `SendTo` | Sends on a port to a given generation of a supervised worker. A retried worker is a new generation and needs its own message. With `FollowGenerations` it can also reply to any generation of a declared peer. |
| `Definition.FollowGenerations` | Makes every peer `Receive` admit and match a message from any generation of its declared peer, so a peer that was retried can still reach this program. Binding `author.SourceGeneration` in the `Receive` gives the generation that sent the request; reply to it with `SendTo`. A definition with it compiles to `alan/1j/v1` (compiler `alan/author/v5`), with or without `Supervises`. |

`Application.Provision` derives two kinds of grant for each declaration: the worker's terminal outcome to the supervisor, and one lifecycle grant per listed operation. Neither implies the other. Without a lifecycle grant the request is refused with `reason = "grant_denied"` and the worker is left alone.

Compilation rejects a lifecycle step for an undeclared worker or an undeclared operation, so an observe-only declaration cannot retry. Provisioning rejects a declaration whose worker is not another component of the application.

## What a retry is, and what it is not

- **A process restart is not a retry.** If the process stops, the next run continues the same worker generation. It does not produce a terminal outcome, so it never charges the supervisor's retry budget. `TestSupervisionResumesAtEveryStepBoundary` stops the owner after every step and checks that exactly one retry happens.
- **A retry starts a new business attempt.** The successor is a new generation with its own effect keys. An effect that generation 1 left unresolved is not reconciled by the retry, and an idempotent endpoint will not deduplicate generation 2's request against it. Reconcile first, or carry an application-level business key. [Physical recovery versus logical retry](../technical-guide.md#22-physical-recovery-versus-logical-retry)
- **Retry, cancel and retire race.** A worker that failed before a `CancelRun` arrived can still be retried. Use `RetireSubject` to stop every future generation. [Lifecycle recovery](lifecycle-recovery.md)

## Limits

- **Retried senders need `FollowGenerations`.** By default an `author` program accepts messages only from generation 1 of its sender, so a supervisor that is itself retried cannot reach its workers from its new generation. Set `FollowGenerations` on the workers that a retried program must reach (or on any program whose peer may be retried). Each reply goes to the generation that sent the request. If that generation has been replaced by the time the reply is delivered, the reply is refused with `target_generation_changed`. It is never redirected to the new generation, which sends its own request. `TestFollowGenerationsReplyGoesToRequestSource` runs this with two levels of supervision.
- **Reciprocal serial wait.** Two peers that each send a question and then wait for the answer, without serving the other's question first, both stay open forever. The runtime does not break the cycle. `runtime.BlockedRuns` (and `alan blocked --db path`) reports both runs, what each waits for, and the chain of runs it waits on. Order the exchange so one side serves first, as in `TestTwoPeersExchangeMessages`. `TestReciprocalSerialWaitIsReported` keeps the case visible. [Finding blocked runs](#finding-blocked-runs)
- **Static topology.** Workers are components provisioned with the application. A supervisor cannot spawn a new kind of worker at run time.
- **Readers older than v0.2.0** refuse a store that holds an `alan/1h/v1` or `alan/1j/v1` program with `unsupported version`. No store format number changed.

## Finding blocked runs

`runtime.BlockedRuns(ctx, path, limits)` reads one snapshot and lists the open runs that cannot step again without operator or host input. For each it gives the receive it is stuck at (`Wait`, `Source`, `Obligation`) and `Chain`, the runs it waits on, following each source until a run that is not blocked or a repeat. The CLI prints the same report with `alan blocked --db path`.

- **It is sound.** It counts every message and terminal outcome that may still arrive: unconsumed observations, committed messages not yet delivered, sends that any open run may still reach, and retries that are pending or that a supervisor may still request. A reported run has no path on which it steps.
- **It is not complete.** It is complete for straight-line programs. A run whose loop or branch might still serve another is not reported, even if in fact it never will. `TestBlockedRunsStraightLineFamily` checks 961 straight-line scenarios against direct execution, with no false report and no miss.
- **It reports only.** It changes nothing and does not cancel or retry anything. A run waiting for local input, an adapter or invocation result, or a lifecycle decision is never reported, because that input can still come.
- Composition stores return `ErrVersion`.

The research contract for this construction, including the attacks tried against it, is [Phase 4B](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase4b/00-contract.md) in alan-research. Generation-following and the blocked-runs query are [Phase 4G](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase4g/00-contract.md).
