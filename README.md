# ALAN

ALAN (Agentic Lambda Abstraction Network) is a Go library for agents that can outlive the process running them. It retains the program, its next instruction, typed data, model proposals and tool requests in SQLite. A model can choose the next tool, but only the retained program decides what is requested, and a tool call whose outcome was lost is reported rather than sent again. An application can inspect the state, continue in a new process, or replay the recorded decisions offline. ALAN is for bounded agents on a single host.

**New to ALAN?** Start with [Getting started](docs/getting-started.md): in about fifteen minutes, with no model or API key, you build a program that sends one welcome email, kill it with SIGKILL in the middle of sending, and see that ALAN does not send it again by itself (which prevents an automatic duplicate, not a promise of exactly-once delivery) and that it keeps what it cannot know as unknown until a person decides. Then [build your first durable agent](docs/first-agent.md): from `go mod init` to a support agent that looks up an order and refunds it once a person approves, with a test that restarts it after every step. It runs offline with a scripted model, or with Claude or OpenAI.

For a workflow with fixed steps and no model, see [Write a program without a model](docs/programs.md).

## When not to use ALAN

ALAN is designed for applications where external actions, uncertainty, recovery and inspectable execution history matter more than throughput or automatic completion.

ALAN may not be the right choice when:

- Your workflow is a short, deterministic sequence of ordinary application operations.
- External services provide reliable idempotency and reconciliation, and conventional retry mechanisms are sufficient.
- Interrupted workflows must complete automatically without external reconciliation or human intervention.
- Your workload requires distributed execution across multiple active hosts or high-throughput parallel workers.
- The cost of implementing conventional recovery logic is small relative to the complexity of adopting a separate execution model.

For these workloads, ordinary Go with SQLite, DBOS, Temporal or another established workflow system may be more appropriate.

ALAN is particularly useful when repeating an external action can be worse than stopping, when uncertainty must remain explicit, and when execution history must be independently inspectable. It is meant for:

- external actions that are irreversible or expensive, such as a payment or a message to a customer;
- workflows with low volume and high consequences, where recovery should be conservative: by default, a call whose outcome is unknown stops and waits instead of being sent again;
- steps that need explicit authorization, such as a grant for each capability or a person's approval of one call;
- a local or isolated environment, with one active process on one host.

ALAN guarantees properties of its execution and retained history within its documented trust assumptions. It cannot independently establish that an external provider or adapter has reported the truth. [What each guarantee covers](#what-each-guarantee-covers)

Stopping is ALAN's default, not a limit on what an application can do. In a store created with `Provision.UnknownRelease`, an application can [release the unknown call](docs/tool-loop.md#releasing-an-unknown-call) and go on, for example by looking the action up at the provider with a new call. An application that releases a call and then repeats the action can duplicate it, as it could with any other library.

## Run an agent that chooses its own tools

In the [research agent](examples/research-agent/README.md), Claude answers a question from a small document collection. Each turn it proposes `search`, `read`, `note` or `finish`. The program, built with [`author.ToolLoop`](docs/tool-loop.md), checks each proposal against the declared tools and their arguments before requesting anything. An argument can be a bounded list, such as the lines of an order ([list arguments](docs/tool-loop.md#list-arguments)), a tool can return typed fields and lists beside its text ([structured results](docs/tool-loop.md#structured-results)), the tools can come from an MCP server, run locally or reached over HTTPS ([using MCP server tools](docs/mcp.md)), a tool can require a person's approval of each call, which the store keeps waiting for as long as it takes ([approving a call](docs/tool-loop.md#approving-a-call)), and a tool can be another agent that runs as a child in the same store ([sub-agents](docs/tool-loop.md#handing-a-task-to-a-sub-agent)). Refusals and denied grants go back to the model as values. Kill the process at any point and the next `run` continues from SQLite.

Run it offline against the bundled loopback fixture. Start the fixture in one terminal with `python3 examples/research-agent/testdata/messages.py`, then use a second terminal:

```sh
work=$(mktemp -d)
go build -o "$work/research-agent" ./examples/research-agent
"$work/research-agent" init   "$work/agent.sqlite" examples/research-agent/testdata/case.json
"$work/research-agent" run    "$work/agent.sqlite"
"$work/research-agent" status "$work/agent.sqlite"
"$work/research-agent" replay "$work/agent.sqlite"
```

`status` prints the transcript of proposals and tool results, and the answer. To use Claude, pass `--live --model MODEL` to `run` with `ANTHROPIC_API_KEY` set; for OpenAI, add `--provider openai` with `OPENAI_API_KEY` set. `go test -tags integration ./examples/research-agent` kills the agent while Claude is answering, and again after a note was written but before its result was retained. In both cases the next run sends nothing twice.

## Build your own durable agent

The ticket router receives a priority, asks an application-owned adapter to choose a queue, and retains the answer in SQLite. Its [complete Go source](examples/ticket-routing/main.go) defines the record fields, the program, the ticket input and the routing desk. The [`host`](docs/host.md) package supplies the commands. ALAN retains the request identity and the result that the success branch consumes.

The minimum Go version is 1.27.5, and `go.mod` requires it. Go 1.27.4 carries security fixes to the cgo build path that ALAN depends on, and 1.27.5 fixes an HTTP/2 client vulnerability (GO-2026-7052) reachable from the HTTP adapters. v0.1.0 required 1.27.4. Enable CGO and use a C compiler and a local Unix filesystem with working locks, SQLite WAL and durable synchronization. [Requirements and troubleshooting](docs/troubleshooting.md)

**The module path is `github.com/Bourne-Intelligence-Group/alan`.** The repository moved from `JakeFAU/alan` on 2026-12-10, so pre-release code that imports `github.com/JakeFAU/alan/...` must change its imports.

**The latest release is [v0.4.0](docs/releases/v0.4.0.md).** Install it with the `go get` command below. This README describes `main`; changes since v0.4.0 are in the [unreleased notes](docs/releases/v0.5.0.md). v0.1.0 has no `host` package, and its ticket router uses the `start`, `resume`, `inspect` and `replay` commands in [its README](https://github.com/Bourne-Intelligence-Group/alan/blob/v0.1.0/README.md).

<!-- consumer-commands -->
```sh
mkdir ticket-routing
cd ticket-routing
export GOWORK=off
go mod init example.org/ticket-routing
go get github.com/Bourne-Intelligence-Group/alan@v0.4.0
alan_dir=$(go list -m -f '{{.Dir}}' github.com/Bourne-Intelligence-Group/alan)
cp "$alan_dir/examples/ticket-routing/main.go" main.go
go mod tidy
go build -mod=readonly -o triage .
./triage init tickets.sqlite
./triage admit tickets.sqlite ticket-783 3
./triage run tickets.sqlite --desk-closed
./triage status tickets.sqlite
./triage run tickets.sqlite
./triage status tickets.sqlite
./triage replay tickets.sqlite
```

`go mod tidy` adds the checksums of ALAN's own dependencies, such as the SQLite driver. Run it once your code imports ALAN; without it the build stops with `missing go.sum entry`.

Each `./triage` command starts a new process. `init` creates the store with one triager waiting for a ticket, and `admit` delivers ticket 783 with priority 3. The first `run` registers no routing desk, so the program commits its routing request and stops with nothing sent. `status` shows the request waiting. The second `run` registers the desk, which returns the original ID and key with the selected queue. `status` and `replay` read the store offline. Expected output follows.

<!-- consumer-output -->
```text
created tickets.sqlite: runs=1
accepted ticket-783 for triager
run: steps=2 dispatched=1; waiting for an adapter this process did not register (adapter capability unavailable: "routing-desk")
triager/1 open waiting for adapter route
  routing-desk route: requested, not yet sent
run: steps=3 dispatched=1 open=0
triager/1 succeeded
queue=expedited
replay: commits=5 requests=1 succeeded=1; no calls made
```

Edit the local `main.go` to change the agent. `program` defines its checked input, effect and output contracts. `routingDesk.Prepare` validates the request, and `routingDesk.Execute` implements the tool. The authored branch checks the runtime's `valid` field before publishing a queue. The `host.App` value names the hooks for each command. [Run an application with host](docs/host.md) · [API and store compatibility](docs/releases/compatibility.md)

## Test an agent

Package `alantest` tests an agent inside `go test` with no network or model provider. `alantest.Model` is a scripted model for a tool loop, and `alantest.CheckRestarts` runs the agent twice: straight through, and with the owner closed and reopened after every committed step. It fails the test unless both end the same way, `Replay` accepts both stores and no adapter call ran twice. Kills during an in-flight call are outside it. [Testing an agent](docs/testing.md)

`author.Check` reads a compiled program and reports likely mistakes, such as a step that uses a booking's seat without checking that the booking succeeded. It is advice: it changes nothing, and a program without reports can still be wrong. A test can fail on the reports you choose. [Checking a program](docs/program-checks.md)

## A durable weather agent

The [weather agent](examples/weather-agent/README.md) asks Open-Meteo for modeled
current temperature and humidity. Start with one authorized reading. The
program waits for its own response, validates it and retains the provider's
time and grid coordinates in SQLite. [Provider documentation](https://open-meteo.com/en/docs)

```sh
work=$(mktemp -d)
go build -o "$work/weather-agent" ./examples/weather-agent
"$work/weather-agent" start --db "$work/weather.sqlite" --lat 26.93 --lon -80.08 \
  --units fahrenheit --endpoint https://api.open-meteo.com/v1/forecast --allowance 1
"$work/weather-agent" run --db "$work/weather.sqlite"
"$work/weather-agent" status --db "$work/weather.sqlite"
```

After a restart, use `status` to see the retained result or unresolved
operation and the available next commands. `inspect --json` shows the
detailed evidence and `replay` checks the committed reductions offline.
Use the [archived reading](examples/weather-agent/README.md#reproduce-the-archived-reading-offline)
to try these commands without a provider connection. The
[authoring walkthrough](docs/weather-agent.md) follows the same Go program
from its request to the typed evidence.

The [weekend outing planner](examples/outing-planner/README.md) uses two retained programs to choose a walk from hourly forecast evidence and reproduce a circular wait offline.

## Run a computation

From an application module, import `github.com/Bourne-Intelligence-Group/alan/author` to define a program, `github.com/Bourne-Intelligence-Group/alan/runtime` to run it and, for the standard commands, `github.com/Bourne-Intelligence-Group/alan/host`. From a checkout, run the [quickstart](examples/quickstart/main.go).

```sh
work=$(mktemp -d)
go build -o "$work/quickstart" ./examples/quickstart
"$work/quickstart" init   "$work/reader.sqlite"
"$work/quickstart" run    "$work/reader.sqlite"
"$work/quickstart" status "$work/reader.sqlite"
"$work/quickstart" admit  "$work/reader.sqlite"
"$work/quickstart" run    "$work/reader.sqlite"
"$work/quickstart" replay "$work/reader.sqlite"
```

1. `init` calls `author.Compile` on an ordinary program, wires an instance named `reader` with `author.Application.Provision`, and retains the program and a two-line document with `runtime.Create`.
2. The first `run` opens the store with `runtime.Open` and calls `Store.Run`. The program saves the query “SQLite” and waits at a local input port (`run: steps=1 dispatched=0 open=1`). `status` reads the store with `runtime.InspectExecution` and prints `reader/1 open waiting for input continue`. No adapter has been called.
3. `admit` supplies a `continue` event with `Store.AdmitInput`. The second `run` registers a lookup adapter. The program consumes the correlated result and takes its success branch.
4. `replay` uses `runtime.Replay` to reconstruct the six commits and one request in a read-only transaction. Run `status` again to see `line="SQLite retains its state."`. Both read commands work without a registered adapter.

Use `Store.RunProgress` when the application needs per-call step and dispatch
counts and a quiescence flag. Call `Store.Run` for the full report, or
`runtime.InspectExecution` for a typed view of retained state and outstanding
work. [Execution progress and reporting](docs/execution-progress.md)

## Agents that live a long time

An ALAN agent is a store and a series of bounded runs, not a process that stays up. A run can serve a bounded number of requests that arrive while no process is running, wait for an operator to approve each paid step, or hand off to a new store. Each pattern has fixed limits. [Agents that live a long time](docs/long-lived-agents.md)

## Wait for a time

`author.Sleep` waits for a time. `author.ReceiveWithin` waits for a message, and `author.AwaitWithin` for a model or tool call, until a deadline and then takes another branch. The deadline survives restarts and is a cutoff: an answer counts only if the store admits it in time, by its own clock. Nothing runs in the background: a timer fires at the first run after its deadline, and `run` prints when that is due. A call that had been sent at its deadline keeps its unknown outcome, and one that had not is never sent. `ToolLoop` has timeouts for the model, each tool and each approval. [Sleeps and deadlines](docs/deadlines.md)

## Upgrade a running agent

`Store.UpgradeRun` moves an open run to a new version of its program. The store derives the new version's state by running it over the run's recorded messages and results, and refuses the upgrade unless it made the same requests and can show other agents only what the old version could. Nothing is sent again. The store must have been created with `Provision.Upgrades`. [Upgrading a running agent](docs/agent-upgrades.md)

## Supervise a worker

A supervisor is an ordinary program that waits for a worker's terminal outcome and may retry, cancel or retire it, within grants derived from its declaration. A process restart is not a retry, so it never spends the retry budget. A supervisor that is itself retried can still reach workers that set `FollowGenerations`, and `runtime.BlockedRuns` lists runs stuck waiting on each other. [Supervising a worker with `author`](docs/supervision.md)

## Run a document investigation

The [investigator example](examples/investigator/README.md) starts two retained workers, verifies their model-proposed quotations against local documents, and preserves agreement, disagreement or an unresolved call across process restarts. Run the bundled loopback provider in one terminal with `python3 examples/investigator/testdata/messages.py`, then use a second terminal.

```sh
work=$(mktemp -d)
go build -o "$work/investigator" ./examples/investigator
"$work/investigator" init "$work/case.sqlite" examples/investigator/testdata/case.json
"$work/investigator" run "$work/case.sqlite"
"$work/investigator" answer "$work/case.sqlite"
```

## Inspect an execution

An application can inspect a live, interrupted or completed store through `runtime.InspectExecution`. The returned snapshot connects each caller to its invoked members, the original effect and result, and the exact parent reduction that consumed a published outcome. A missing provider response remains attached to the original operation.

```sh
go run ./examples/inspect-execution "$work/case.sqlite"
```

The reader takes no ownership and needs no adapter registry. See the [typed inspection contract](docs/inspection.md) and the [completed, failed and interrupted investigator examples](examples/inspect-execution/README.md).

## Watch a run

Set `runtime.RunOptions.Observer` to see a run while it runs: each committed step, each model or tool call as it starts and finishes, its latency, retained disposition and reported token usage. `observe.Slog(logger)` writes them as structured log lines, and an application built on `host` or the `alan` command prints them with `run --events text|json`. Events are emitted only after the decision they describe commits, and the runner ignores the observer, so it cannot change what is recorded. Replay and recovery emit nothing. The separate module `observe/otel` sends the same events to OpenTelemetry traces and metrics. [Watching a run](docs/observability.md)

## Authorize and register an adapter

In the quickstart, the definition declares an effect named `search`, its capability `corpus`, and its input and output schemas. Provisioning derives an adapter grant in `p.Permissions` for subject `reader`, revision 1, capability `corpus` and operation/obligation `search`. Review the grants when creating the store. To withhold this authority, omit that adapter grant before calling `runtime.Create`. Bind the documents this capability needs in `p.AssetScopes`. [Capability-scoped inputs](docs/asset-scopes.md)

At execution time the quickstart's `Adapters` hook returns `map[string]effects.Adapter{"corpus": lookup.New()}`, which `host` passes in `runtime.RunOptions`. To write a tool of your own, `effects.Func` turns a Go function per effect into an adapter; an error it returns leaves the call unknown unless it is `effects.Known(disposition)` ([writing a tool](docs/tool-loop.md#writing-a-tool), [calling an HTTP service](docs/http-tools.md)). For an ordinary adapter, trusted `Prepare` code validates and serializes the request without I/O. The runner checks source authority and the retained grant, reserves an attempt and applies its local dispatch gate before calling `Execute`. That method performs one context-aware operation and returns the supplied request ID and key. `author.Request` saves the original operation ID and `author.Await` selects its result. A missing registry entry leaves the committed request available for the next run without spending an attempt. With `RunOptions.RequireAdapters`, which is off by default and which the quickstart sets, a run checks before its first external call that every effect the open runs can still request has an adapter, and otherwise sends nothing ([missing adapters](docs/host.md#missing-adapters)).

## Guarantees and limits

### What each guarantee covers

These are separate questions, and an answer to one does not answer the next.

| Question | What ALAN does | What it does not establish |
| --- | --- | --- |
| **Dispatch**: did the runtime call the adapter? | Calls the adapter at most once by itself for an ordinary committed request, within the fault model below. | That the adapter sent anything, or that the application asks only once: a new call after a release is a new request. |
| **Transmission**: how many requests left the machine? | Nothing. This belongs to the adapter and its HTTP client. | That one dispatch is one request. Go's `net/http` can send a request again by itself on a reused connection, including a `POST` with an `Idempotency-Key` header, and by default it follows redirects. [`adapters/httpcall`](docs/http-tools.md) sends at most one for each call to `Do`. |
| **External execution**: did the provider act, and how often? | Keeps the outcome unknown when no answer was retained. | Exactly-once execution, or that a call whose outcome is unknown did not happen. |
| **Result validation**: is the answer usable? | Checks the answer's request identity and declared schema, and sets `valid`. | That a valid answer means the action succeeded in business terms, or that an invalid one means nothing happened. |
| **History integrity**: is the retained record consistent? | Recomputes every committed decision offline. With an admission log it also detects the edits, insertions and deletions listed below. | Protection from a consistent rewrite, a rollback to an earlier copy, or a downgrade that drops the log. |
| **External truth**: is what the provider or adapter said true? | Retains what was reported. | Whether it is true. A history that replays can contain a false report. |
| **Settlement**: what may the program do about an unknown call? | Records an operator's [release](docs/tool-loop.md#releasing-an-unknown-call), or a [peer store's statement](docs/tool-loop.md#settling-a-send-between-two-stores) about exactly that call. | What happened, after a release: it is permission to continue, not evidence that the action did not happen. A later lookup is a separate call with its own evidence. A peer's statement is that store's own answer, which ALAN checks only for being about this call. |

### Details

- One active executor owns a store on a single host. With working filesystem locks, SQLite WAL and durable synchronization, a replacement process can recover committed decisions after the owner exits or is killed. Qualification exercised process interruption at specific commit boundaries. Physical power loss, storage-device failure and network filesystems are outside that fault model. The owner lock is the only exclusion between live processes. If its `.lock` file is unlinked or replaced while held, a second owner can open the store. The first owner then refuses its next write or dispatch with `ErrOwnershipLost` ([two-owner witness](internal/executor/stale_owner_test.go)). That is detection, not exclusion: a loss in the moment between the check and a commit, or an adapter call reserved before the loss, is not stopped ([technical guide, section 2.2](technical-guide.md)). For a retained program and selected observation, local reduction is deterministic. Replay checks committed decisions offline.
- **A store is one agent's identity and memory, so do not copy it to make another.** Copies of a provisioned store share effect keys, a restored backup has forgotten later calls and can send them again, and a database copied without its WAL can lose the record of a sent call. ALAN detects none of these and cannot tell a move from a copy. [Move, copy, back up and restore a store](docs/store-operations.md)
- **An adapter's word is taken as true.** The runtime checks the shape of a result, not whether it happened. [Writing an adapter](docs/writing-adapters.md) shows how to check a provider's answer and when to leave an outcome unknown.
- A new ordinary or composition store keeps a hash-chained admission log (formats 110–119, or by default since v0.5 their list-segment, admission-order form 136–145; since v0.5 also release and peer settlement stores, 146–157, protocol stores, 158–161, stores with timed waits, 162–165, stores whose agents can be upgraded, 166–169, and stores with deadlines on calls, 170–173) over every observation, every run's program binding and initial projection, and every history row. Replay and Open recompute it, so an out-of-band edit, insertion or deletion of that data fails with `ErrCorrupt`, including an edit to an observation that no decision reads. The log is in the same file: a consistent rewrite of the log itself, a rollback to an earlier copy of the whole store, or a downgrade that drops the log is not detected, so the store still assumes that nothing but the runtime writes to it. Stores created without a log, by `Provision.WithoutAdmissionLog`, by alan v0.2 or earlier, or on a line that has no log form (composition v1, asset-scoped reconciliation, dispatch admissions, continuations, request authority and template admission), keep the older limit: an observation is protected only as far as some committed decision recomputes it. `runtime.MigrateAdmissionLog` or `alan migrate-log` adds a log to an existing ordinary or v2 composition store. [Admission log](docs/admission-log.md)
- Since v0.5, a new store with an admission log is created in its list-segment form (formats 136–173; 126–135 in earlier stores). It keeps each list value, such as a tool loop's transcript, once in hash-chained segments instead of in every history row, so its size grows about linearly with the turns rather than quadratically. Rows read back byte for byte as the twin stores them, the log hashes the rebuilt rows, and Replay checks the chains; nothing is truncated or summarized. Set `Provision.WithoutListSegments` to keep the 110–119 form, or `Provision.ListSegments` to make `Create` fail when the segment form is unavailable. Stores created before v0.5 keep their format. [List segments](docs/list-segments.md)
- When several pending observations could satisfy one receive, a store in formats 136–173 consumes the one admitted first, and Replay checks every recorded choice. Every other format, including every store created before v0.5, consumes the one whose observation ID sorts first. [Admission order](docs/admission-log.md#admission-order)
- A deadline (`author.Sleep`, `author.ReceiveWithin`, `author.AwaitWithin`) is measured by the host's clock as it stands. A clock that jumps ahead fires timers early, and a deadline fixed while the clock was wrong stays wrong. A timeout records that no answer was admitted in time. It does not say that nobody answered, and it settles, cancels and undoes no call that was sent. After a timeout the run may ask for something similar, and only a byte-identical request is refused. Deadlines exist only in stores without composition (so without sub-agents), reconciliation or peer settlement. [Sleeps and deadlines](docs/deadlines.md)
- An upgrade of a run (`Store.UpgradeRun`) cannot change a request the run has made, or anything that decides the messages it can still send or its outcome, so an open tool loop keeps its system prompt. The check can refuse a harmless upgrade. An accepted version can still stop where the old one would have gone on, if one of its own calls stays unanswered or one of its own steps fails. Upgrades exist only in stores created with `Provision.Upgrades`, without composition, supervision by the upgraded run, reconciliation, release, peer settlement or timed waits. [Upgrading a running agent](docs/agent-upgrades.md)
- A lifecycle lookup records what existed at its decision boundary. A later invocation can legally create a worker that a controller previously found missing. Inspection, Replay and fresh-owner recovery preserve both events. [Worked example and retained witnesses](docs/lifecycle-recovery.md#worked-example)
- Revocation closes admission for covered dispatches. An already admitted call can still reach the endpoint. `Store.AwaitDispatchQuiescence` waits for covered local work and its accounting after revocation. An earlier remote mutation can still be unresolved.
- An attempt reservation records a local charge. The endpoint may already have acted even if its response was lost. A missing ordinary adapter result stays unknown across recovery. The built-in external protocol can retry its idempotent profile with the original key when the endpoint honors it. An unknown non-idempotent request stays unresolved. In a store created with `Provision.UnknownRelease`, a later owner can release a run's wait on an unknown adapter call: the program sees `released_unknown`, the call is not resent, and a byte-identical repeat in that run is refused. [Releasing an unknown call](docs/tool-loop.md#releasing-an-unknown-call) When the call sent a message into another ALAN store, that store can answer for the key with `Store.FenceStatement` (admitted, refused, or fenced so that the message can never arrive), and a store created with `Provision.PeerSettlement` and a route to that peer adopts the statement with `Store.AdoptStatement`, if it is about exactly that call: admitted becomes the call's result, refused or fenced a known not-applied result. [Settling a send between two stores](docs/tool-loop.md#settling-a-send-between-two-stores) The controlled reconciliation profile separates permission to read an original receipt from permission to adopt it. A published historical outcome stays fixed.
- **At-most-once dispatch, not exactly-once execution.** Within the fault model of the first bullet (one trusted writer on a local filesystem with working locks, WAL and durable synchronization; process interruption), ALAN dispatches an ordinary committed request at most once by itself: a call whose outcome is unknown is never sent again automatically, and Replay dispatches nothing. The built-in external protocol's idempotent profile is the one exception: it may resend with the original key, which the endpoint must honor. Outside the fault model, for example with two live owners after the owner lock is replaced, ALAN gives no such assurance.
  - This is a property of ALAN's own dispatch, not of the external system. The store records what was committed and dispatched; it does not record, and cannot guarantee, what the endpoint did or what state it now holds. An endpoint may have acted on a call whose response was lost.
  - Deduplication at the provider is the provider's guarantee, not ALAN's. An adapter can pass `effects.Request.Key`, which names one committed request, to a provider that refuses a second request with the same key. The key is not a business key: a supervisor's retry in a new generation, a new call after a release, or another store gets a different one, so a provider that must act only once per business object (one refund per order, say) also needs a key derived from that object.
  - An HTTP client below ALAN can send a request more than once. Go's own client repeats a request that carries an `Idempotency-Key` when a reused connection breaks. A tool that uses [`adapters/httpcall`](docs/http-tools.md) sends one request per call, and its evidence that nothing was sent is about the transport, not about what the provider did.
  - Reconciliation, by an operator who checks the provider's records before [releasing an unknown call](docs/tool-loop.md#releasing-an-unknown-call) or by [adopting a peer store's answer](docs/tool-loop.md#settling-a-send-between-two-stores), resolves what is known about an outcome. It does not make the action exactly-once: it reports what happened and cannot undo a duplicate or supply a missing action.
- A tool request passes ALAN's checks when it fits the declared tools, arguments and grants. That says nothing about whether the model chose well. A person's approval authorizes one specific retained proposal; it does not establish that the proposal is correct.
- Finite composition invokes retained templates under shared root bounds for depth, invocations, created runs and effects. The runner limits its own in-flight calls. A quiescent runner can have open runs waiting for input, a receipt or service. In a store created with `Provision.TemplateAdmission`, a run can also admit a template at run time, for example one a model wrote, and runs under the same root can spawn it; every spawn the provisioned catalogue did not approve is checked against the spawning run's own authority, and admissions are charged to the root. [Dynamic templates](docs/dynamic-templates.md) · [Agents a model proposes](docs/model-proposed-agents.md) ([example](examples/specialists/main.go)) Distributed ownership, PostgreSQL, history compaction and a managed provider or tool catalog remain unimplemented.
- Patch releases keep the documented public calls, error identities and configuration meanings. A v0 minor release can require source changes, and its notes say which. API compatibility does not imply store compatibility. Before upgrading, stop the owner and back up the database and its committed WAL together. [API and store upgrade policy](docs/releases/compatibility.md)
- Supported ALAN store formats are 3 (ordinary), 4 (complete composition) and 5 (reconciliation), plus 6, 7 and 8 after the corresponding store retains conflicting receipt evidence. Compositions with local dispatch evidence use 9/10. Protected continuations use 11/12. Request authority v1 uses 13/14 and exact request binding v2 uses 15/16. Composition with descendant draining (`alan/composition/v2`, the default for a new composition without dispatch admissions, continuations or request authority) uses 31/33, and with reconciliation 32/34. In each pair, the second format retains conflicting receipt evidence. A new store on the ordinary, composition v2 or reconciliation v2 line is created with an admission log ([admission log](docs/admission-log.md)): in 136–145 by default, which adds [list segments](docs/list-segments.md) and admission order, or in 110–119 with `Provision.WithoutListSegments`. Formats 126–135, list segments without admission order, came from `Provision.ListSegments` in v0.3 and v0.4 and stay supported. Stores with `Provision.UnknownRelease` use 146–149, with `Provision.PeerSettlement` 150–153, and with both 154–157; those created before v0.5, or without the log or list segments, use 47–54. Stores created with `Provision.Protocol` follow [alan-protocol](docs/protocol-conformance.md#protocol-stores) 0.1 and use 158–161, with its program documents, identities and object limits. A store whose program has a sleep or a message deadline uses 162–165, one created with `Provision.Upgrades` 166–169, and one whose program has a deadline on a call, or a sleep or deadline together with `Provision.UnknownRelease`, 170–173. Opening or replaying preserves the format. The original result and version-2 external key survive promotion. Programs written directly as instructions keep the semantics `alan/1d/v1`. Authored scalar and collection/invocation programs keep `alan/1e/v1` and `alan/1g/v1`, with compiler versions `alan/author/v1` and `alan/author/v2`. Programs that use supervision, generation following, template admission or timed waits get later versions, listed in the [technical guide](technical-guide.md). [Local dispatch admission](docs/dispatch-admissions.md) · [Protected continuations](docs/continuations.md) · [Request authority and exact request binding](examples/delegation/README.md)

- New deployments can select assets per capability. Scoped formats 17–30 and 35–38 preserve the matching ordinary, composition, reconciliation or authority protocol and record the selected asset identities and versions. [Bind assets to capabilities](docs/asset-scopes.md) · [Store compatibility and upgrade policy](docs/releases/compatibility.md) · [Format number registry](docs/releases/format-registry.md)

## Development

Performance work deferred beyond v0.1.0 includes measuring the elapsed cost of fallback observation scans and guarded candidate-list copies, and measuring creation latency and peak memory for larger provisions. The existing scheduler evidence counts work on fixed workloads. [Performance evidence and measured limits](docs/performance.md)

This runtime was extracted from [research commit `003dc9c4`](https://github.com/Bourne-Intelligence-Group/alan-research/commit/003dc9c45ac9b0c1f48565632f5be80f0f05beed). The research repository keeps the monograph, historical campaigns and their source-bound qualifications. See the [extraction inventory and verification commands](docs/extraction.md).

For a fix that applies to both repositories, record its originating commit and regression case. Port it manually in a separate pull request against the other repository and rerun that repository's checks. A changed research claim needs qualification against its new source.

Licensed under [Apache 2.0](LICENSE).
