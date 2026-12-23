// Command first-agent is the program built in docs/first-agent.md: a support
// agent in which a model looks up an order and may refund it.
//
//	first-agent init   STORE TASK
//	first-agent run    STORE [--offline | [--provider anthropic|openai] --model ID [--endpoint URL]]
//	first-agent approve STORE [NOTE]
//	first-agent deny   STORE [NOTE]
//	first-agent status STORE
//	first-agent replay STORE
package main

// tutorial:begin imports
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

// tutorial:end imports

// tutorial:begin tools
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

// tutorial:end tools

// tutorial:begin program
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

// tutorial:end program

// tutorial:begin adapters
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

// tutorial:end adapters

// tutorial:begin main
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
	// RequireAdapters: send nothing if a tool the agent may need is missing.
	Options: runtime.RunOptions{MaxSteps: 1000, MaxDispatch: 64, RequireAdapters: true},
}

func main() { app.Main() }

// tutorial:end main
