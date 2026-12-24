# Testing an agent

Package [`alantest`](../alantest/alantest.go) tests an ALAN application in
`go test`, without a network, a model provider or a fixture server.

```go
func TestAgent(t *testing.T) {
	p, err := provision() // your runtime.Provision
	if err != nil {
		t.Fatal(err)
	}
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{
				"model": alantest.Model(
					alantest.Call("search", map[string]schema.Value{"query": schema.Text("opening hours")}),
					alantest.Finish("Monday at 9:00."),
				),
				"corpus": corpus,
			}
		},
	})
	r, _ := snap.Run(runtime.RunID{Subject: "researcher", Generation: 1})
	if r.Projection.Status != "succeeded" {
		t.Fatalf("status %s", r.Projection.Status)
	}
}
```

The [research agent's test](../examples/research-agent/agent_test.go) is a
complete example.

Before running a program, `author.Check` can look for likely mistakes in it, such as a result used without checking that it is valid. [Checking a program](program-checks.md)

## A scripted model

`alantest.Model(proposals...)` is a model adapter for an
[`author.ToolLoop`](tool-loop.md). Register it under the loop's
`ModelCapability`. It answers turn *n* with the *n*th proposal: `Call(tool,
args)` proposes a tool and `Finish(answer)` ends the loop. Arguments a
proposal leaves out are sent empty, as a model leaves unused arguments empty.

The model finds the turn by counting the proposals in the transcript it
receives, not by counting its own calls. It therefore gives the same answer to
the same request in a new process or in a second store, which is what a
restart test needs. A turn beyond the script gets the known disposition
`script_exhausted`, and the loop fails the run. `Requests()` returns what the
program sent on each turn, so a test can check the transcript the model saw.

## Running a store

`alantest.Run(t, agent)` creates a store in `t.TempDir()`, admits
`Agent.Inputs`, runs until no supported work remains, checks the store with
`runtime.Replay` and returns its `runtime.InspectExecution` snapshot. Any error
fails the test.

## Checking restarts

`alantest.CheckRestarts(t, agent)` runs the agent twice, each time in a new
store with a fresh set of adapters from `Agent.Adapters`:

1. straight through, with one owner;
2. with the owner closed after every committed step and a new owner opened,
   until the store is quiescent.

It fails the test unless every run ends with the same projection (status,
data and position) in both stores, both stores hold the same number of
operations and of effects in each state, `Replay` accepts both, and no adapter
call was executed more than once in either store. It returns the second
store's snapshot.

A run created while the agent runs, such as a [sub-agent](tool-loop.md#handing-a-task-to-a-sub-agent),
has an ID derived from its store, so the two stores name it differently.
`CheckRestarts` matches such runs by program, generation and projection, with
the IDs of created runs written as a placeholder, and compares the rest by ID.

### Rebuilding the adapters

Both owners live in the test's process, so by default an adapter keeps its
memory across the restart. A real process loses it. A tool that counts the
seats it has sold in a Go variable passes the check above, and sells a seat
twice in production.

`Agent.AdaptersPerOwner` rebuilds the adapters for every owner. Set it instead
of `Adapters`:

```go
agent.AdaptersPerOwner = func() func() map[string]effects.Adapter {
	provider := newFakeProvider() // once for each store: what outlives a process
	return func() map[string]effects.Adapter {
		return map[string]effects.Adapter{"seats": newSeats(provider)} // for each owner
	}
}
```

Put in the outer function only what a restart would not lose, such as a fake
provider or a file. The straight run keeps one owner, so an adapter that
depends on its own memory makes the two runs differ, and the test fails.

This is still a simulated restart:

| | `Adapters` | `AdaptersPerOwner` | Processes |
| --- | --- | --- | --- |
| Store closed and opened again | yes | yes | yes |
| Adapter memory lost | no | yes | yes |
| Package variables, caches and captured variables lost | no | no | yes |
| Stopped in the middle of a call | no | no | with a kill |

Only running the real binary, as described [below](#what-it-does-not-check),
tests the last two rows.

### Deadlines

An agent that [waits on time](deadlines.md) runs on a test clock that starts at
`alantest.Start`. Whenever the agent has no more work, `Run` and both runs of
`CheckRestarts` move the clock to the next deadline or arrival and run again,
so a wait of 48 hours takes milliseconds. `Agent.Arrivals` says which inputs
arrive when:

```go
agent.Arrivals = []alantest.Arrival{
	{After: 47 * time.Hour, Input: approval}, // in time for a 48-hour deadline
}
```

An input that arrives at or after a deadline is too late for it. The clock
moves only this way: a test cannot set it back, or make it jump during a run.

A call takes no time on this clock. To test what an agent does when a
[deadline on a call](deadlines.md#deadlines-on-calls) passes, keep the call open:

| The call | Use | The timeout says |
| --- | --- | --- |
| is sent and never answered | `alantest.NoAnswer(adapter)` in place of the adapter | sent |
| is not sent in time | its capability in `Agent.Unsent` | not sent |
| is a scripted model request | `Proposal.Unanswered`, the number of requests for that turn that get no answer first | sent |

### Tool calls that need approval

When a tool loop waits for a person to approve a call
([approving a call](tool-loop.md#approving-a-call)), `Agent.Decide` answers
for the person. Whenever the agent has no more work, `Run` and both runs of
`CheckRestarts` give every waiting call the decision `Decide` returns and run
again. With `Decide` nil the call stays waiting.

```go
agent.Decide = func(c author.ToolCall) (bool, string) {
	return c.Arguments["order"].Text == "A-17", "checked by the test"
}
```

### What it does not check

- **Kills during a call.** The owner stops cleanly between commits. A process
  killed while an adapter call is in flight is covered by the runtime's own
  crash tests, and that call stays unknown instead of being sent again (see
  [`host`](host.md#interrupts-and-crashes) and the
  [tool loop limits](tool-loop.md#limits)). To test your application under
  real kills, run its binary as a child process, as the
  [research agent's process tests](../examples/research-agent/process_test.go) do.
- **Nondeterministic adapters.** Both stores must get the same answer to the
  same request. An adapter that answers differently, or a program whose result
  depends on the order in which concurrent calls finish, makes the two runs
  differ.
- **Your adapters' own idempotency.** The check counts `Execute` calls by
  request ID within one store. It cannot see what a tool did outside ALAN.
