# Agents that live a long time

An ALAN agent is not a process that stays up. It is a store and a series of runs. Each run is a separate process that opens the store, does the work that is ready, and exits. Nothing has to stay running between requests, and every run is bounded. This page shows how to build an agent that serves many requests over days, and what limits that.

## What survives between runs

Everything the agent needs to continue is in the SQLite store:

- the programs and each run's next instruction, variables and collections;
- every admitted input, including inputs that arrived while no process was running;
- every effect request, its authorization, its attempt and its result, if one was retained;
- operator approvals and the resource charges they spent;
- the deadline of every [sleep and timed wait](deadlines.md).

Nothing else survives: Go variables, adapter state, open connections, in-process timers. A call that was in flight when a process died has no retained result. It stays unresolved and is never sent again automatically. [Interrupts and crashes](host.md#interrupts-and-crashes)

## Pattern 1: one run serves a bounded number of requests

Put the request handling in a `Repeat`. The run waits at `Receive` between requests, so it uses no process while idle. Inputs admitted while the agent is stopped or busy wait in the store, and the next run serves them in order.

```go
author.Definition{
	Name: "serve", Outputs: schema.Record{"served": served}, Collections: map[string]schema.Field{"served": served},
	Ports:   map[string]author.Port{"jobs": {Peer: "local", Local: true, Obligation: "job", Receive: job}},
	Effects: map[string]author.Effect{"work": {Capability: "worker", Input: job, Output: answer}},
	Steps: []author.Step{
		author.Repeat(1000,
			author.Receive("jobs", map[string]string{"n": "n"}),
			author.Request("call", "work", map[string]author.Expr{"n": author.Var("n")}, nil),
			author.Await("work", "call", map[string]string{"text": "text"}),
			author.Append("served", map[string]author.Expr{"n": author.Var("n"), "text": author.Var("text")}),
		),
		author.Success(),
	},
}
```

With `host`, operate it as `admit` for each request and `run` whenever there is work (from a cron job or a queue consumer, for example). [Executable version](../host/serve_test.go)

Bounds:

- **The count is fixed.** `Repeat` takes a compile-time count, and `author` has no backward jump. After the last iteration the program ends and the store refuses further input with `target_closed`. To keep serving, create a new store (Pattern 3).
- **The record is bounded.** A retained collection has a `MaxItems` and a `MaxBytes`, and a run's data must also fit `runtime.Limits.MaxDataBytes` (1 MiB by default). Keep only what later steps need, and keep the rest in your own system through an adapter.
- **An unresolved call stops the loop.** If an adapter call ends with no known result, `Await` cannot proceed and the later requests wait behind it. Decide in the adapter what is known: a validated result or a known rejection lets the program continue. The runtime will not guess. `author.AwaitWithin` lets the program go on after a deadline, with the outcome still unknown.

To act when nobody writes, for example to send a reminder or stop waiting after two days, use `author.Sleep` or `author.ReceiveWithin`. The deadline survives restarts, and `run` prints when to run next. [Sleeps and deadlines](deadlines.md)

To change the instructions for requests that have not come yet, upgrade the run. [Upgrading a running agent](agent-upgrades.md)

## Pattern 2: each step needs an operator's approval

When every new spend should be approved, for example a paid observation each morning, use `author.BoundedSeries`. It declares N observations up front. The first is approved when the store is created. Each later one becomes eligible only after the previous one spent its opportunity, and runs only after an operator calls `Store.ApproveContinuation` with the evidence they reviewed. Each position has its own resource root and exactly one paid opportunity. [Bounded observation series](bounded-series.md) · [Continuations](continuations.md)

Bounds:

- **N is fixed when the store is created.** Position N+1 never exists.
- **Each successor is one effect.** A continuation slot admits one successor with the same prepared action as its predecessor. It cannot continue a multi-effect program such as a tool loop.
- **Approval is local.** The holder of the owner API approves. Authenticating the operator is the application's job.

## Pattern 3: a new store per period or per job

The simplest long-lived agent creates a store per job, per conversation or per day, runs it to completion and keeps it as a record. Stores are independent files. Use a naming scheme the application controls, and read old stores with `status` or `replay` whenever you need them. This is also the answer to the fixed bounds above. There is no compaction, so a single store only grows.

## Budgets

| Budget | Where it is set | What it limits |
| --- | --- | --- |
| `Repeat` count, `ToolLoopOptions.Turns` | The program | Iterations of one run over its whole life |
| Collection `MaxItems`, `MaxBytes` | The program's schema | Retained history inside one run |
| `RunOptions.MaxSteps`, `MaxDispatch` | Each `Store.Run` call (`host.App.Options`) | Work in one process invocation; the rest waits for the next run |
| Root effect allowance | Composition provisioning (`BoundedSeries` sets one per position) | Paid opportunities a root can ever spend |
| `runtime.Limits` | Each `Create`, `Open`, `InspectExecution` and `Replay` | Sizes the store accepts when reading and writing |

A run that hits `MaxSteps` or `MaxDispatch` stops with its state committed, and the next run continues. A program that reaches its `Repeat` count or its turn budget ends.

## Limits

- One trusted writer owns a store at a time, on one host. While one process runs, a second `run` fails with `store already active`. `status` and `replay` still work.
- By default a program starts new agents at run time only by invoking templates declared when the store was created. In a composition store created with `Provision.TemplateAdmission`, a run can also admit a new template, for example one built from a model's proposal, and spawn it within its own authority and the root's limits. Such a store has no admission log or list segments. [Dynamic templates](dynamic-templates.md)
- An outcome that may have happened and was not retained stays unknown. ALAN does not resend it, and a loop waiting on it does not continue on its own unless the wait has a [deadline](deadlines.md#deadlines-on-calls). In a store created with `Provision.UnknownRelease`, a later owner can release the wait, and the program then sees `released_unknown`. [Dispatch and uncertainty](dispatch-admissions.md) · [Releasing an unknown call](tool-loop.md#releasing-an-unknown-call)
- A store only grows, and how fast depends on its form.
  - **Since v0.5, by default:** a new store keeps each list, such as a tool loop's transcript, once, so its retained bytes grow about linearly with the turns. The rest of the run's data is still copied on every committed step. [List segments](list-segments.md)
  - **Otherwise:** every committed step keeps the run's whole projection, so retained bytes grow as steps × projection size, and a run whose projection grows each step grows quadratically. This applies to stores created by v0.4 or earlier without `Provision.ListSegments`, with `WithoutListSegments` or `WithoutAdmissionLog`, or on a line without a log form, such as `TemplateAdmission` and continuations (Pattern 2).
  - **In every form:** `Open` and `Replay` re-run every step of every run, so their time does not shrink with the storage. ALAN never truncates or summarizes committed history to save space. Bound a run with `Repeat`, `Turns` and collection limits, and use Pattern 3 for work without a natural end. [Tool loop limits](tool-loop.md#limits)
- Since v0.3 a new store on most lines keeps an admission log, so `Open` and `Replay` detect an out-of-band edit to its observations and history. They do not detect a consistent rewrite of the log or a rollback of the whole file. A store without the log, because it was created earlier and not migrated, with `WithoutAdmissionLog`, or on a line without a log form, keeps the [v0.1.0 limits](releases/v0.1.0.md) on out-of-band edits. [Admission log](admission-log.md)
