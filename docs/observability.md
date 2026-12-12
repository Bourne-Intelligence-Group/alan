# Watching a run

`runtime.Inspect`, `runtime.InspectExecution`, `runtime.Replay` and `alan blocked` show what a store has recorded, after the fact. To see what a run is doing while it runs (which step committed, which model or tool call is in flight, how long it took and how many tokens it used), pass an observer in `runtime.RunOptions`:

```go
report, err := store.Run(ctx, runtime.RunOptions{
	MaxSteps: 500,
	Adapters: adapters,
	Observer: observe.Slog(logger), // or any observe.Observer
})
```

Package [`observe`](../observe/observe.go) has no dependencies outside the standard library and `effects`.

## Events

| Kind | When | Fields set |
| :--- | :--- | :--- |
| `run.started` | `Store.Run` or `Store.RunProgress` begins | none |
| `step.committed` | after one reduction is committed | `Subject`, `Generation`, `Sequence`, `Status` (the run's status after the step) |
| `delivery.completed` | after a local message, invocation, lifecycle or admission delivery is processed | `Operation`, `Delivery` |
| `call.started` | after an adapter or external call is reserved and admitted to dispatch, before it is sent | `Subject`, `Generation`, `Operation`, `Transport` (`adapter` or `external`), `Capability` |
| `call.finished` | after the call's result is accounted | as `call.started`, plus `Duration`, `Disposition` and, for an adapter that reported it, `Usage` (input, output and total tokens) |
| `run.finished` | when the call returns | `Steps`, `Dispatches`, `Quiescent`, `Err` |

`Disposition` is the disposition the store retained, such as `validated`, `connect_failed` or `applied`. When no result was retained, as when the transport ended without a response, it is `unknown`, which is also what the store records. `Duration` starts at `call.started` in the same run; a call that was in flight when an earlier process stopped has no duration.

`observe.Slog(logger)` logs each event at Info level with the event kind as the message and its nonzero fields as attributes. `observe.Attrs(e)` returns the same attributes for a logger of your own. `observe.Func` adapts a function.

## What an observer cannot do

Events are a view, never a record:

- The runner emits an event only after the decision it describes has committed. Nothing an observer returns or does is read back, and a panic in `Observe` is recovered and dropped.
- An observer receives copies. Changing `Usage` changes nothing in the store.
- `Replay`, `Inspect`, `InspectExecution` and recovery emit nothing, so attaching an observer cannot change what replay checks.
- A test runs one store with no observer and a copy whose observer sleeps and panics on every event: both record the same tables and both replay.

The runner calls `Observe` synchronously, from its scheduling goroutine, one event at a time. A slow observer slows the run but cannot reorder its decisions. Buffer inside the observer, or hand events to a channel, if that matters.

## Limits

- Events are not durable. A process that is killed loses events it had not yet emitted, and an observer that fails loses what it was given. Use `Inspect` and `Replay` for anything that must be complete.
- Token usage is what the provider reported, copied from the retained result. ALAN does not price it.
- There are no metrics, traces or dashboards in this module. An OpenTelemetry adapter is planned as a separate module so the core keeps no telemetry dependency.
