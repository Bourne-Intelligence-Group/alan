# Run an application with `host`

Every ALAN application needs the same commands around its programs: create a store, admit input, run with its adapters, show what is waiting and verify history. The `host` package supplies them. The application supplies what is its own.

```go
var app = host.App{
	Name:      "triage",
	Provision: provision, // init STORE [ARGS...]: the store's programs, assets and grants
	Input:     input,     // admit STORE [ARGS...]: one runtime.Input
	Adapters:  adapters,  // run STORE [ARGS...]: the trusted adapters for this run
	Status:    status,    // optional: replaces the default status summary
	Approvals: true,      // optional: approve and deny for tools that need approval

	// Recommended: send nothing if an adapter the program may need is missing.
	Options: runtime.RunOptions{RequireAdapters: true},
}

func main() { app.Main() }
```

[Ticket router](../examples/ticket-routing/main.go) · [Quickstart](../examples/quickstart/main.go) · [Research agent](../examples/research-agent/main.go)

## Commands

| Command | What it does |
| --- | --- |
| `init STORE [ARGS...]` | Calls `Provision` and `runtime.Create`. It refuses an existing store. |
| `admit STORE [ARGS...]` | Calls `Input` and `Store.AdmitInput`. A refused input is an error that wraps `host.ErrRejected`. Redelivering the same transport ID and content does not start a second job. Offered only when `Input` is set. |
| `run [--strict] [--events text\|json] STORE [ARGS...]` | Calls `Adapters`, opens the store and runs until no supported work remains. It prints steps, dispatched work, open runs and calls that ended without a known result, and `next deadline 2026-12-24 09:00 UTC` when a run waits for a [deadline](deadlines.md): schedule a run at or after that time. If it reaches a request for an adapter that this process did not register, it says so and exits 0, and the request stays unspent for a later run. It can check for that before its first call ([missing adapters](#missing-adapters)). `--events` (or `--events=FORMAT`) also logs each live event to `App.Events`, standard error by default, as text or JSON lines; see [watching a run](observability.md). `--strict` changes only the [exit status](#exit-status). |
| `approve STORE [--run SUBJECT] [NOTE]`, `deny STORE [--run SUBJECT] [NOTE]` | Decides the tool call a run waits to have approved ([approving a call](tool-loop.md#approving-a-call)): finds it with `author.PendingToolCall` and admits `ToolCall.Decide`. With several waiting, `--run` names the run's subject. The decision takes effect on the next `run`. Offered only when `Approvals` is set. |
| `status STORE` | Reads the store with `runtime.InspectExecution`. By default it prints each run's status, what an open run waits for (for a tool call that needs approval, the tool and its arguments), and every request that is waiting, sent without a retained result, or not yet delivered. A call sent without a retained result is in flight while a run is active and unresolved otherwise. A run that a [sub-agent](tool-loop.md#handing-a-task-to-a-sub-agent) tool or another invocation created is named after its caller and the tool (`lead/1 > research`, then `research#2` for a second call), listed after the provisioned runs, and its waiting or unresolved calls end with `(in lead/1 > research)`. A run waiting on one says `waiting for sub-agent research`. A run with a [deadline](deadlines.md) says `waiting for input approval until 2026-12-24 09:00 UTC`, or `waiting until …` for a sleep, or `waiting for adapter search until …` for a call, and adds `(passed; times out at the next run)` when the time has come. A call that timed out stays listed: `timed out after it was sent; its outcome is unknown and it is never sent again`, or `timed out before it was sent; it is never sent`. |
| `replay STORE` | Verifies retained history with `runtime.Replay`. It makes no calls. |

Each command is its own process, opens the store, and closes it before exiting. `ARGS` belong to the application: the hooks receive them and can return `host.ErrUsage`.

To receive events in code instead, set `App.Options.Observer`. With `--events` as well, both receive every event.

Use `App.Execute` to run a command from your own `main` or a test.

## Exit status

`Main` exits 0 when the command did its work, 2 for a usage error, 130 after an interrupt and 1 for any other error.

**An ordinary `run` that exits 0 does not mean that the agents succeeded.** It means that the run stopped cleanly: an agent may have failed, may be waiting, or may have a call whose outcome is unknown. A script that needs to know uses `run --strict`. It does the same work and prints the same output, then exits with:

| Status | Meaning | Error from `Execute` |
| --- | --- | --- |
| 0 | Every agent succeeded and no call is unresolved. | `nil` |
| 3 | A run ended `failed`, `cancelled` or `abandoned`. | `host.ErrFailed` |
| 4 | A call may have acted and has no retained result, even if its run has ended. Check the provider. Running again does not send it again. | `host.ErrUnresolved` |
| 5 | A run is still open, or a request has not been sent. An agent that waits for input, a deadline or an approval is here, and that may be what you expect. | `host.ErrIncomplete` |
| 1, 2, 130 | As above: the run itself did not finish cleanly. | |

If several apply, 4 comes before 3, and 3 before 5. The message on standard error counts them all.

Two failures do not count for 3. If a subject was [retried](supervision.md), only its latest generation counts. A run that another run invoked, such as a [sub-agent](tool-loop.md#handing-a-task-to-a-sub-agent), does not count, because its caller received the failure and decided what to do.

A call that [timed out](deadlines.md#deadlines-on-calls) after it was sent gives 4 until its result arrives, also when the program went on without it and succeeded. One that timed out before it was sent does not count.

The status covers the whole store, not only the work of this command, so a call left unresolved last week still gives 4. It says what the store records. It cannot tell whether an adapter reported the truth, or whether a program that ended in success did what you wanted.

`host.Outcome` gives the same verdict from an inspection snapshot, and `alan run --strict` uses the same statuses.

## Missing adapters

A program that books a seat and then sends an email needs two adapters. If the second is missing, finding out after the booking is too late. Set `Options: runtime.RunOptions{RequireAdapters: true}` in the `App`, and before its first external call `run` checks that the adapters serve every effect that the open runs can still request. If one is missing, nothing is sent:

```text
run: steps=1 dispatched=0; waiting for an adapter this process did not register (adapter capability unavailable: no adapter "email" for effect "send_confirmation")
```

The exit status is 0, or 5 with [`--strict`](#exit-status), since a process with the adapter can still do the work. It is 1 when an adapter is registered but its `effects.Func` map has no function for the effect, since that is a mistake in this process. New applications should set the option, as the quickstart does. The two tutorials do not yet, because they install v0.4.0, which does not have it. It is off by default, and then nothing changes from v0.4:

| | Option off (default) | Option on |
| --- | --- | --- |
| Adapter not registered | Sends the calls before it, then says it is waiting. Exit 0 | Sends nothing and says it is waiting. Exit 0 |
| Adapter registered without the effect's function | Sends the calls before it, then fails. Exit 1 | Sends nothing and fails. Exit 1 |
| Adapter missing only on a branch that the run does not take | Finishes. Exit 0 | Sends nothing and says it is waiting. Exit 0 |
| Another error, such as a spent `MaxDispatch`, before the missing adapter is reached | Fails with that error. Exit 1 | Sends nothing and says it is waiting. Exit 0 |

What counts:

- **Effects a run can still reach.** Steps the run has passed do not count, so a resumed run needs only what is left. A declared effect that no remaining step requests does not count either. A step behind a comparison counts whichever way the comparison would go, because the check does not guess values.
- **Every open run in the store,** since one `run` serves them all.
- **Sub-agents.** Those a reachable step can start, from their first step. For helpers that a [model proposes](model-proposed-agents.md), those admitted so far; a run checks again after each admission. A template that was provisioned and is chosen by a value in the program is not checked.
- **Workers that a supervisor can still retry,** from their first step.
- **The new version after an [upgrade](agent-upgrades.md),** also when the upgrade commits during the run.

The check reads the store and the adapter map. It calls no adapter. An `effects.Func` adapter without a function for the effect counts as missing. For any other adapter the check sees only the capability name, so an effect that it does not know is still found at its own call. Wrapping a `Func` adapter in one of your own has the same result.

Leave the option off when several processes each serve some of the capabilities on purpose. A run then sends what it can and stops at the first request it has no adapter for.

With the same option, `Store.Run` and `host.Run` return a `*runtime.MissingAdaptersError`, which matches `runtime.ErrCapabilityUnavailable` and lists each capability, effect and run.

## What the package does not change

`host` adds no semantics. The limits are the runtime's: one trusted writer on one host, at most one automatic attempt for each ordinary effect, and an outcome that stays unknown when no result was retained. `host.Run` and `host.Admit` are the same open, call and close steps without the command line.

## Interrupts and crashes

On the first SIGINT or SIGTERM, `Main` cancels the run. The runtime stops scheduling and ends the context of every call in progress. It then waits up to five seconds for those calls to return and retains what they report. **There is no grace period in which a call can finish normally:** an HTTP request made with that context is cut off at once, and its outcome is unknown unless the adapter knows better. The process then prints `interrupted; retained state is intact, run again to continue` and exits 130. A second signal ends the process at once.

| What happens during a call | What the next `run` does |
| --- | --- |
| SIGTERM, and the adapter still returns a result after its context has ended | Delivers the retained result. The adapter is not called again. An HTTP request made with that context does not. |
| SIGTERM, and the adapter returns without a result (the usual case: a request that honors its context is cut off and reports `unknown`) | Nothing for that call. `status` reports it as unresolved. It is never sent again automatically. |
| SIGKILL or a crash | The same as the previous row: the call may have happened and nothing records its outcome. |

`host/process_test.go` runs each row as separate processes against [a minimal application](../host/testdata/hostapp/main.go), with and without the race detector.

## Backups and copies

Run `init` once for each agent. A copied store is the same agent with the same effect keys, and a restored backup can send later calls again. [Move, copy, back up and restore a store](store-operations.md)
