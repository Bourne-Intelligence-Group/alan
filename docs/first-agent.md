# Your first durable agent

This tutorial builds a small support agent from an empty directory. A model
reads a customer's message, looks up the order and may refund it once a person
approves. Every step, proposal, decision and tool result is kept in SQLite, so
the process can be killed at any point, or the agent left waiting for the
person for days, and a new process continues. A refund that may have happened
is never made again by itself.

You will write one Go file and one test file. The finished program is
[`examples/first-agent`](../examples/first-agent/main.go), and `go test` checks
that the code below matches it.

**Version.** The tutorial uses v0.3.0, the first release with `effects.Func`,
`alantest` and tool-call approvals ([release notes](releases/v0.3.0.md)). You
need Go 1.27.5 or later with CGO enabled and a C compiler. If a build fails, see
[requirements and troubleshooting](troubleshooting.md).

## 1. Create the module

<!-- tutorial-setup -->
```sh
mkdir support-agent && cd support-agent
go mod init example.org/support-agent
go get github.com/Bourne-Intelligence-Group/alan@v0.3.0
```

`go get` records which version of ALAN the module uses. Its checksums for
ALAN's own dependencies, such as the SQLite driver, are added by `go mod tidy`
once the code is written (step 6).

Create `main.go`. Start it with `package main` and put the following sections after it, in order.

<!-- tutorial:imports -->
```go
import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)
```

## 2. Write the tools

A tool is an adapter that ALAN calls once for each request the program commits.
`effects.Func` builds one from a Go function per tool. What the function returns
decides what the store keeps:

| The function returns | The store keeps |
| --- | --- |
| fields and `nil` | a validated result |
| `effects.Known("reason")` | a known outcome, which the model reads on its next turn |
| any other error | an **unknown** outcome. The call may have acted, so it is never sent again automatically and the agent waits. |

The refund writes to a ledger file, a real side effect outside the store. When
the file cannot be opened nothing was written, so that is a known outcome. An
error after the write may hide a refund that happened, so it is returned as a
plain error.

Within ALAN's fault model (one owner on a local filesystem; the process may be
killed), this makes the refund **at most once from ALAN's side**: once the call
may have happened, nothing sends it again by itself. It says nothing about the
payment provider's own state, which ALAN does not see. Whether a refund is
applied exactly once there is the provider's guarantee: a real payment API
should get an idempotency key so that it can refuse a duplicate itself.
`r.Key` names this one committed request and suits that purpose, but it is not
a business key: it changes if the agent is retried in a new generation or the
order is refunded from another store, so a provider that must refund an order
only once should also key on the order. When a call stays unknown, someone
checks the provider's records ([releasing an unknown call](tool-loop.md#releasing-an-unknown-call)).
That settles what happened; it cannot undo a duplicate or make a missing
refund happen.

<!-- tutorial:tools -->
```go
// orders stands in for the shop's order database.
var orders = map[string]string{
	"A-17": "delivered 2026-12-10, 1 teapot, 24.00 EUR, refundable",
	"B-04": "delivered 2026-10-02, 2 mugs, 18.00 EUR, return window closed",
}

// shop serves the read-only lookup tool. effects.Known reports an outcome
// the function knows; the model sees it on its next turn.
var shop = effects.Func("first-agent/shop/v1", map[string]effects.ToolFunc{
	"lookup": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
		order, ok := orders[r.Payload["order"].Text]
		if !ok {
			return nil, effects.Known("no_such_order")
		}
		return map[string]schema.Value{"text": schema.Text(order)}, nil
	},
})

// payments serves the refund tool. A refund is a real side effect, so any
// error after it may have happened is returned as a plain error: the call is
// then unknown and ALAN never sends it again by itself.
func payments(ledger string) effects.Adapter {
	return effects.Func("first-agent/payments/v1", map[string]effects.ToolFunc{
		"refund": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			order := r.Payload["order"].Text
			if !strings.HasSuffix(orders[order], "refundable") {
				return nil, effects.Known("not_refundable")
			}
			f, err := os.OpenFile(ledger, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, effects.Known("ledger_unavailable") // nothing was written
			}
			_, err = fmt.Fprintf(f, "%s refund %s\n", r.ID, order)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return nil, err // the line may be written: unknown
			}
			return map[string]schema.Value{"text": schema.Text("refunded " + order)}, nil
		},
	})
}
```

## 3. Declare the agent

`author.ToolLoop` builds the program. Each turn the model proposes `lookup`,
`refund` or `finish`. The retained program, not the model, decides what is
requested: it checks the proposal against the declared tools and their
arguments, and requests only a matching tool. A refused or failed tool comes
back to the model as text. After `Turns` turns without `finish`, the run
fails. `Approval: true` on the refund makes the loop stop before each refund
until a person approves or denies that exact call; a denial comes back to the
model as text too. The byte bounds cap what the model and tools can write. The transcript
bound is left out, so `ToolLoop` sizes it for the worst case: a transcript that
could overflow would let one long model reply stall the run.

`provision` is the hook for the `init` command. It compiles the program and
starts one agent with the customer's message as its task.

<!-- tutorial:program -->
```go
const agent = "support"

var agentRun = runtime.RunID{Subject: agent, Generation: 1}

func text(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

// program declares the loop: the model proposes lookup, refund or finish,
// and the retained program requests only a declared tool. A refund waits
// for a person to approve it.
func program() (author.Artifact, error) {
	d, err := author.ToolLoop(author.ToolLoopOptions{
		Name:  "first-agent",
		Turns: 5,
		Instructions: "You are a shop's support agent. Each turn choose exactly one tool. " +
			"lookup(order) returns the order's record. refund(order) refunds it. " +
			"Refund only a refundable order the customer asked about; a person approves each refund. " +
			"Leave unused arguments empty. " +
			"When done, choose finish and put your reply to the customer in text.",
		ModelCapability: "model",
		TaskBytes:       512,
		AnswerBytes:     512,
		TextBytes:       256,
		Tools: map[string]author.Tool{
			"lookup": {Capability: "shop", Input: schema.Record{"order": text(16)}, Output: schema.Record{"text": text(256)}},
			"refund": {Capability: "payments", Input: schema.Record{"order": text(16)}, Output: schema.Record{"text": text(256)}, Approval: true},
		},
	})
	if err != nil {
		return author.Artifact{}, err
	}
	return author.Compile(d)
}

// provision is init's hook: one agent with the customer's message as task.
func provision(args []string) (runtime.Provision, error) {
	if len(args) != 1 || args[0] == "" {
		return runtime.Provision{}, host.ErrUsage
	}
	artifact, err := program()
	if err != nil {
		return runtime.Provision{}, err
	}
	return author.Application{agent: {
		Artifact: artifact,
		Inputs:   map[string]schema.Value{"task": schema.Text(args[0])},
	}}.Provision()
}
```

## 4. Choose the model at run time

The `run` command asks for the adapters of this process. `--offline` uses
`alantest.Model`, a scripted model that answers each turn from a fixed list, so
you can try the agent without an API key. Otherwise `--provider` selects Claude
(the default) or OpenAI. Both adapters send the task and the transcript as JSON
and restrict the reply to the declared tools.

<!-- tutorial:adapters -->
```go
// offlineScript is what --offline answers in place of a provider's model.
var offlineScript = []alantest.Proposal{
	alantest.Call("lookup", map[string]schema.Value{"order": schema.Text("A-17")}),
	alantest.Call("refund", map[string]schema.Value{"order": schema.Text("A-17")}),
	alantest.Finish("Sorry about the teapot. Order A-17 is refunded."),
}

// adapters is run's hook: the trusted adapters for this process.
func adapters(store string, args []string) (map[string]effects.Adapter, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	offline := fs.Bool("offline", false, "answer with a scripted model")
	provider := fs.String("provider", "anthropic", "anthropic (ANTHROPIC_API_KEY) or openai (OPENAI_API_KEY)")
	model := fs.String("model", "", "the provider's model ID")
	endpoint := fs.String("endpoint", "", "another server with the provider's API, such as http://localhost:11434/v1/responses for Ollama")
	if err := fs.Parse(args); err != nil {
		return nil, host.ErrUsage
	}
	tools := map[string]effects.Adapter{"shop": shop, "payments": payments(store + ".refunds")}
	var err error
	switch {
	case *offline:
		tools["model"] = alantest.Model(offlineScript...)
	case *model == "":
		return nil, errors.New("run needs --offline, or --model and the provider's API key")
	case *provider == "anthropic":
		tools["model"], err = anthropic.New(anthropic.Config{APIKey: os.Getenv("ANTHROPIC_API_KEY"), Model: *model, MaxOutputTokens: 2048, MaxResponseBytes: 65536,
			Endpoint: *endpoint, AllowCustomEndpoint: *endpoint != ""})
	case *provider == "openai":
		tools["model"], err = openai.New(openai.Config{APIKey: os.Getenv("OPENAI_API_KEY"), Model: *model, MaxOutputTokens: 2048, MaxResponseBytes: 65536,
			Endpoint: *endpoint, AllowCustomEndpoint: *endpoint != ""})
	default:
		return nil, host.ErrUsage
	}
	return tools, err
}
```

## 5. Add the commands

Package `host` supplies `init`, `run`, `status` and `replay`, and with
`Approvals: true` also `approve` and `deny`, which decide the call a run waits
on. The application adds a `status` hook that prints the transcript.

<!-- tutorial:main -->
```go
// status is the status hook: the transcript and the reply.
func status(snap *runtime.ExecutionSnapshot, out io.Writer) error {
	host.Summarize(snap, out)
	r, ok := snap.Run(agentRun)
	if !ok {
		return errors.New("not a first-agent store")
	}
	rows, _ := r.Projection.Data["transcript"].Records()
	for _, row := range rows {
		detail := row["text"].Text
		if row["kind"].Text == "proposal" {
			detail = row["order"].Text
		}
		if note := row[author.ToolLoopApprovalNote].Text; note != "" {
			detail += " (" + note + ")"
		}
		line := fmt.Sprintf("  turn %d %-8s %-6s %s", row["turn"].Number, row["kind"].Text, row["tool"].Text, detail)
		fmt.Fprintln(out, strings.TrimRight(line, " "))
	}
	if r.Projection.Status == "succeeded" {
		fmt.Fprintf(out, "reply: %s\n", r.Projection.Data["answer"].Text)
	}
	return nil
}

var app = host.App{
	Name:      "first-agent",
	Provision: provision,
	Adapters:  adapters,
	Status:    status,
	Approvals: true,
	Options:   runtime.RunOptions{MaxSteps: 1000, MaxDispatch: 64},
}

func main() { app.Main() }
```

## 6. Run it

`go mod tidy` adds what the imports need to `go.mod` and `go.sum`; without it
`go build` stops with `missing go.sum entry`. It keeps the version step 1 chose.
Each `./support` command is a separate process.

<!-- tutorial-run -->
```sh
go mod tidy
go build -o support .
./support init    agent.sqlite "My order A-17 arrived broken. Can I get a refund?"
./support run     agent.sqlite --offline
./support status  agent.sqlite
./support approve agent.sqlite "Photo of the broken teapot checked"
./support run     agent.sqlite --offline
./support status  agent.sqlite
./support replay  agent.sqlite
```

<!-- tutorial-output -->
```text
created agent.sqlite: runs=1
run: steps=24 dispatched=3 open=1
support/1 open waiting for approval of refund order="A-17"
  turn 0 proposal lookup A-17
  turn 0 result   lookup delivered 2026-12-10, 1 teapot, 24.00 EUR, refundable
  turn 1 proposal refund A-17
approved refund for support/1 (turn 1); run again to continue
run: steps=21 dispatched=2 open=0
support/1 succeeded
  turn 0 proposal lookup A-17
  turn 0 result   lookup delivered 2026-12-10, 1 teapot, 24.00 EUR, refundable
  turn 1 proposal refund A-17
  turn 1 result   refund refunded A-17 (Photo of the broken teapot checked)
  turn 2 proposal finish
reply: Sorry about the teapot. Order A-17 is refunded.
replay: commits=45 requests=5 succeeded=1; no calls made
```

The first `run` stops before the refund: the model's proposal is retained and
nothing is sent. The process exits, and the decision can come any time later.
`approve` admits the person's decision for that call; `deny` would instead
give the model `approval_denied` and the note, and it would choose again. ALAN
checks that the proposal fits the declared tools and arguments, not that the
model chose well. Approval authorizes this one retained proposal; it does not
make it correct, so it is the person's judgement that this refund is right. The
second `run` makes the refund and finishes. `agent.sqlite.refunds` holds one
line. `replay` checks every committed step offline and calls nothing.

To use a real model, start again with a new store and pass a model ID:

```sh
export ANTHROPIC_API_KEY=...
./support init agent2.sqlite "My order A-17 arrived broken. Can I get a refund?"
./support run  agent2.sqlite --model MODEL_ID
./support status agent2.sqlite
./support approve agent2.sqlite    # or deny, if the model proposed a wrong refund
./support run  agent2.sqlite --model MODEL_ID
```

For OpenAI, set `OPENAI_API_KEY` and run with `--provider openai --model MODEL_ID`.
To use another server that speaks the same API, add `--endpoint URL`. For a
local Ollama, for example, run `--provider openai --model MODEL --endpoint
http://localhost:11434/v1/responses` with no key set. The endpoint must be
https, or http to localhost. Each prepared request records the endpoint, and
the model must support structured (JSON schema) output. ALAN checks every
reply against the declared schema either way.

Press Ctrl-C during `run` and run it again: it continues from the store. If the
process dies while a call is in flight, that call is reported as unresolved by
`status` and is not sent again; see [the tool loop limits](tool-loop.md#limits).

## 7. Test it

Create `main_test.go`, starting with `package main`. `alantest.CheckRestarts` runs the agent twice with the
scripted model: straight through, and with the owner closed and reopened after
every committed step. It fails unless both end the same way, `Replay` accepts
both stores and no tool call ran twice. `Decide` answers for the person each
time the agent waits for an approval.

<!-- tutorial:test -->
```go
import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

func newAgent(t *testing.T, script ...alantest.Proposal) (alantest.Agent, *[]string) {
	t.Helper()
	p, err := provision([]string{"My order A-17 arrived broken. Can I get a refund?"})
	if err != nil {
		t.Fatal(err)
	}
	var ledgers []string
	return alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			ledger := filepath.Join(t.TempDir(), "refunds")
			ledgers = append(ledgers, ledger)
			return map[string]effects.Adapter{"model": alantest.Model(script...), "shop": shop, "payments": payments(ledger)}
		},
		// Decide stands in for the person who approves refunds.
		Decide: func(author.ToolCall) (bool, string) { return true, "approved in test" },
	}, &ledgers
}

// TestRefundSurvivesRestarts stops the agent after every committed step and
// continues it in a new owner. The refund is made once per store.
func TestRefundSurvivesRestarts(t *testing.T) {
	a, ledgers := newAgent(t, offlineScript...)
	snap := alantest.CheckRestarts(t, a)
	r, _ := snap.Run(agentRun)
	if r == nil || r.Projection.Status != "succeeded" {
		t.Fatalf("run %+v", r)
	}
	for _, ledger := range *ledgers {
		raw, err := os.ReadFile(ledger)
		if err != nil || strings.Count(string(raw), "refund A-17") != 1 {
			t.Fatalf("ledger %s: %q %v", ledger, raw, err)
		}
	}
}
```

<!-- tutorial-test -->
```sh
go test ./...
```

`CheckRestarts` stops the owner between commits. It does not kill the process
during a call; [testing an agent](testing.md) says what it covers. The
[example's other tests](../examples/first-agent/outcomes_test.go) also check that a
refused or denied refund reaches the model as text and that a refund that failed
after it may have happened leaves the agent waiting, with the call unknown.

## 8. Hand a task to a sub-agent

A tool can be another agent. When the model calls it, ALAN starts that agent
as a child run in the same store, waits for it to finish, and gives its answer
back as the tool's result. The child has its own model, tools, transcript and
turn limit, and it survives restarts like the agent that called it. This
chapter follows the [sub-agent example](../examples/sub-agent/main.go), a lead
that hands research to a researcher. It is a separate program from the
support agent.

**Version.** Sub-agents are newer than v0.3.0 and not yet in a release
([unreleased notes](releases/v0.4.0.md)). To try them, run the example from a
checkout of the ALAN repository, or use `go get github.com/Bourne-Intelligence-Group/alan/runtime@main`
in your own module until v0.4.0 is tagged.

The researcher is an ordinary tool loop, built with `author.ToolLoopAgent`
instead of `author.ToolLoop`. That makes it a template that receives a `task`
and answers with `text`. Give it its own `ModelCapability`, so that its model
calls are told apart from the lead's:

<!-- subagent:researcher -->
```go
researcher, err := author.ToolLoopAgent(author.ToolLoopOptions{
	Name: "researcher", Turns: 4,
	Instructions:    "Search the notes, then finish with a one-line answer.",
	ModelCapability: "researcher-model",
	TaskBytes:       128, AnswerBytes: 256, TextBytes: 256,
	Tools: map[string]author.Tool{
		"search": {Capability: "notes", Input: schema.Record{"query": text(64)}, Output: schema.Record{"text": text(256)}},
	},
})
```

The lead's `research` tool names the researcher in `Agent` instead of a
capability. Its argument (`task`) and result (`text`) come from the template:

<!-- subagent:lead -->
```go
d, err := author.ToolLoop(author.ToolLoopOptions{
	Name: "lead", Turns: 4,
	Instructions:    "Delegate research with the research tool, then answer.",
	ModelCapability: "lead-model",
	TaskBytes:       128, AnswerBytes: 256, TextBytes: 256,
	Tools: map[string]author.Tool{"research": {Agent: researcher}},
})
```

A child runs under the lead's *resource root*, which lists what the lead may
start and use and bounds how much. `Application.Root` derives the templates and
capabilities from the compiled lead; you choose the limits:

<!-- subagent:root -->
```go
app := author.Application{"lead": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text(task)}}}
p, err := app.Provision()
if err != nil {
	return runtime.Provision{}, err
}
// The root bounds everything the lead starts: at most 3 researchers,
// 20 effects (model and tool calls) in all, one level deep. Root fills in
// the researcher's template and every capability the lead and the
// researcher use; a template that needs one not listed is refused.
root, err := app.Root("lead", runtime.ResourceLimits{MaxInvocations: 3, MaxCreatedRuns: 3, MaxDepth: 1, MaxEffects: 20, MaxInFlight: 1})
if err != nil {
	return runtime.Provision{}, err
}
p.Composition.Roots = []runtime.ResourceRoot{root}
```

Run it from the repository root. It uses scripted models for both agents, so
it needs no API key:

```sh
go run ./examples/sub-agent
```

<!-- subagent-output -->
```text
lead: succeeded, answer "The store opens at 10:00 on Saturday."
  turn 0 proposal research: 
  turn 0 result research: Saturdays: 10:00.
  turn 1 proposal finish: The store opens at 10:00 on Saturday.
researcher: succeeded, answer "Saturdays: 10:00."
  turn 0 proposal search: 
  turn 0 result search: The store opens at 9:00 on weekdays and 10:00 on Saturdays.
  turn 1 proposal finish: Saturdays: 10:00.
replay: accepted, no calls made
```

The researcher's answer is the lead's `research` result. If the researcher
fails (for example it runs out of turns), the lead's model sees `failed` as
that result and can choose again. If the root refuses to start it, the model
sees `rejected`. If the researcher gets stuck on a call whose outcome is
unknown, the lead waits at its `research` call, and nothing is sent twice.
The `host` `status` command then names the child after the lead and the tool:

<!-- subagent-stuck -->
```text
lead/1 open waiting for sub-agent research
lead/1 > research open waiting for adapter search
  notes search: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again (in lead/1 > research)
```

`alantest.CheckRestarts` covers the lead and its children together, as the
example's test shows. [Handing a task to a sub-agent](tool-loop.md#handing-a-task-to-a-sub-agent)
has the full rules.

## Next

- [A model that chooses tools](tool-loop.md): the loop's rules and limits, how
  an operator releases an unknown call, and [sub-agents](tool-loop.md#handing-a-task-to-a-sub-agent).
- [Run an application with `host`](host.md) and [watch a run](observability.md).
- [Agents that live a long time](long-lived-agents.md) and
  [supervising a worker](supervision.md).
