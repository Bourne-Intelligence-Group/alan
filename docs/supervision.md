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
| `AwaitTerminal` | Waits for one generation's terminal outcome and binds `outcome` from `author.TerminalRecord`: `succeeded`, `failed`, `cancelled` or `abandoned`. |
| `RequestLifecycle` | Requests a declared operation for one generation and stores the request identity. Its updates commit with the request. |
| `AwaitLifecycle` | Waits for the decision and binds from `author.LifecycleRecord`: `accepted`, `reason`, `successor` (the new generation after an accepted `Retry`) and `disposition`. |
| `SendTo` | Sends on a port to a given generation of a supervised worker. A retried worker is a new generation and needs its own message. |

`Application.Provision` derives two kinds of grant for each declaration: the worker's terminal outcome to the supervisor, and one lifecycle grant per listed operation. Neither implies the other. Without a lifecycle grant the request is refused with `reason = "grant_denied"` and the worker is left alone.

Compilation rejects a lifecycle step for an undeclared worker or an undeclared operation, so an observe-only declaration cannot retry. Provisioning rejects a declaration whose worker is not another component of the application.

## What a retry is, and what it is not

- **A process restart is not a retry.** If the process stops, the next run continues the same worker generation. It does not produce a terminal outcome, so it never charges the supervisor's retry budget. `TestSupervisionResumesAtEveryStepBoundary` stops the owner after every step and checks that exactly one retry happens.
- **A retry starts a new business attempt.** The successor is a new generation with its own effect keys. An effect that generation 1 left unresolved is not reconciled by the retry, and an idempotent endpoint will not deduplicate generation 2's request against it. Reconcile first, or carry an application-level business key. [Physical recovery versus logical retry](../technical-guide.md#22-physical-recovery-versus-logical-retry)
- **Retry, cancel and retire race.** A worker that failed before a `CancelRun` arrived can still be retried. Use `RetireSubject` to stop every future generation. [Lifecycle recovery](lifecycle-recovery.md)

## Limits

- **One level of supervision.** An `author` worker accepts messages only from generation 1 of its sender. A supervisor that is itself retried cannot message its workers from its new generation, so supervisors written with `author` must not be retried. Nested retry chains still need raw programs.
- **Reciprocal serial wait.** Two peers that each send a question and then wait for the answer, without serving the other's question first, both stay open forever. The runtime reports both runs open; it does not detect the cycle. Order the exchange so one side serves first, as in `TestTwoPeersExchangeMessages`. `TestReciprocalSerialWaitStaysOpen` keeps the limit visible.
- **Static topology.** Workers are components provisioned with the application. A supervisor cannot spawn a new kind of worker at run time.
- **Readers older than v0.2.0** refuse a store that holds an `alan/1h/v1` program with `unsupported version`. No store format number changed.

The research contract for this construction, including the attacks tried against it, is [Phase 4B](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase4b/00-contract.md) in alan-research.
