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
| `timer.fired` | after a run's [deadline](deadlines.md) passed and its timeout is retained | `Subject`, `Generation` |
| `delivery.completed` | after a local delivery is processed | `Delivery`: `message`, `invocation`, `lifecycle`, `adapter` or `external` (a retained call result handed to its run), each with `Operation`; or `terminal` (a run's outcome sent to whoever waits for it), with the ended run's `Subject` and `Generation` |
| `call.started` | after an adapter or external call is reserved and admitted to dispatch, before it is sent | `Subject`, `Generation`, `Operation`, `Transport` (`adapter` or `external`), `Capability` |
| `call.finished` | after the call's result is accounted | as `call.started`, plus `Duration`, `Disposition` and, for an adapter that reported it, `Usage` (input, output and total tokens) |
| `run.finished` | when the call returns | `Steps`, `Dispatches`, `Quiescent`, `Err` |

`Disposition` is the disposition the store retained, such as `validated`, `connect_failed` or `applied`. When no result was retained, as when the transport ended without a response, it is `unknown`, which is also what the store records. `Duration` starts at `call.started` in the same run; a call that was in flight when an earlier process stopped has no duration.

## From the command line

An application built on [`host`](host.md) takes `run --events text STORE` or `run --events json STORE`, and the `alan` command takes `alan run --db PATH --events text|json`. Both write one line per event to standard error, so the command's own output is unchanged, through `observe.Log`. The [research agent example](../examples/research-agent/README.md#watch-the-run) shows the output of a tool loop.

## In code

`observe.Slog(logger)` logs each event at Info level with the event kind as the message and its nonzero fields as attributes. `observe.Attrs(e)` returns the same attributes for a logger of your own. `observe.Func` adapts a function.

## OpenTelemetry

[`observe/otel`](../observe/otel/otel.go) is a separate Go module, `github.com/Bourne-Intelligence-Group/alan/observe/otel`, so the alan module itself gains no dependency. It is versioned with alan. `observe/otel` v0.3.0 requires alan v0.3.0. `observe/otel` v0.4.0 also requires alan v0.3.0, because its tag went on before the release bump, so on its own it builds against v0.3.0; require alan v0.4.0 next to it to get v0.4.0, as below. Package `observe` first shipped in v0.2.0.

```sh
go get github.com/Bourne-Intelligence-Group/alan/observe/otel@v0.4.0 github.com/Bourne-Intelligence-Group/alan@v0.4.0
go mod tidy   # once your code imports it
```

Both v0.4.0 tags are on the same commit. To build it against an unreleased checkout instead, add `replace github.com/Bourne-Intelligence-Group/alan => /path/to/alan` and `replace github.com/Bourne-Intelligence-Group/alan/observe/otel => /path/to/alan/observe/otel` to your `go.mod`.

It turns events into spans and metrics on the providers you configure:

```go
o, err := otel.New(otel.Options{TracerProvider: tp, MeterProvider: mp}) // nil means the global providers
report, err := store.Run(ctx, runtime.RunOptions{Adapters: adapters, Observer: o})
```

| Signal | Name | Attributes |
| :--- | :--- | :--- |
| Span per `Run` call, child of any span in `ctx` | `alan.run` | `alan.run.steps`, `alan.run.dispatches`, `alan.run.quiescent`; error status when the run returned an error |
| Span per adapter or external call, child of the run span | `alan.call` | `alan.subject`, `alan.generation`, `alan.operation`, `alan.transport`, `alan.capability`, `alan.disposition`, and `gen_ai.usage.input_tokens` / `gen_ai.usage.output_tokens` when the adapter reported usage |
| Counter | `alan.steps` | `alan.status` |
| Counter | `alan.deliveries` | `alan.delivery` |
| Counter | `alan.calls` | `alan.capability`, `alan.transport`, `alan.disposition` |
| Histogram, seconds | `alan.call.duration` | as `alan.calls` |
| Histogram, tokens | `gen_ai.client.token.usage` | `gen_ai.token.type` (`input` or `output`), `alan.capability` |

A call span runs from dispatch admission to accounting. A call whose start this observer did not see, such as one admitted by an earlier process, gets `alan.call.resumed=true` and no latency sample. A call span still open when its run returns gets `alan.call.unfinished=true` and no disposition, because the observer did not see one; inspect the store for its outcome. Exporters, sampling and resources are configured on the providers, through the OpenTelemetry SDK.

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
- The alan module has no metrics or traces of its own and no dashboards. For those, use the OpenTelemetry adapter below, which is a separate module.
- One `observe/otel` Observer follows one `Run` call at a time. Give each concurrent run its own.
