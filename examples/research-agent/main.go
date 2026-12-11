// Command research-agent is a durable agent in which Claude chooses tools.
//
// It answers a question from a small local corpus. On each turn the model
// proposes one of three tools (search, read, note) or finishes. The retained
// program, built with author.ToolLoop, checks every proposal and requests only
// a declared tool. Every process can be killed and a new one continues from
// SQLite. See README.md.
//
// The host package supplies the commands:
//
//	research-agent init STORE CASE.json
//	research-agent run STORE [--endpoint URL] [--model ID] [--live]
//	research-agent status STORE
//	research-agent replay STORE
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// FixtureEndpoint is the loopback Messages fixture in testdata/messages.py.
const FixtureEndpoint = "http://127.0.0.1:18484/v1/messages"

const agent = "researcher"

var agentRun = runtime.RunID{Subject: agent, Generation: 1}

func text(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

func options() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Name:  "research-agent",
		Turns: 6,
		Instructions: "You answer the task from a private document collection. Each turn, choose exactly one tool. " +
			"search(query) returns the best matching line and its document. read(document) returns a whole document. " +
			"note(body) saves a note for the user. Leave unused arguments empty. When you can answer, choose finish and put the answer in text. " +
			"The transcript lists your earlier proposals and each tool's result or error.",
		ModelCapability: "model",
		TaskBytes:       512,
		AnswerBytes:     512,
		TextBytes:       1024,
		TranscriptBytes: 32768,
		Tools: map[string]author.Tool{
			"search": {Capability: "corpus", Input: schema.Record{"query": text(128)}, Output: schema.Record{"text": text(1024)}},
			"read":   {Capability: "corpus", Input: schema.Record{"document": text(64)}, Output: schema.Record{"text": text(1024)}},
			"note":   {Capability: "notebook", Input: schema.Record{"body": text(256)}, Output: schema.Record{"text": text(1024)}},
		},
	}
}

// Case is the operator's input: a task and the documents the agent may read.
type Case struct {
	Task      string            `json:"task"`
	Documents map[string]string `json:"documents"`
}

func provision(c Case) (runtime.Provision, error) {
	d, err := author.ToolLoop(options())
	if err != nil {
		return runtime.Provision{}, err
	}
	artifact, err := author.Compile(d)
	if err != nil {
		return runtime.Provision{}, err
	}
	p, err := author.Application{agent: {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text(c.Task)}}}.Provision()
	if err != nil {
		return p, err
	}
	ids := make([]string, 0, len(c.Documents))
	for id := range c.Documents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	p.AssetScopes = map[string][]string{"corpus": nil}
	for _, id := range ids {
		asset, err := effects.NewAsset(id, "case", []byte(c.Documents[id]))
		if err != nil {
			return p, fmt.Errorf("document %q: %w", id, err)
		}
		p.Assets = append(p.Assets, asset)
		p.AssetScopes["corpus"] = append(p.AssetScopes["corpus"], id)
	}
	return p, nil
}

// corpus serves search and read over the retained documents in each request.
// It is deterministic and has no side effects.
type corpus struct{}

func (corpus) Prepare(r effects.Request) (effects.Prepared, error) {
	if r.Capability != "corpus" || (r.Effect != "search" && r.Effect != "read") {
		return effects.Prepared{}, errors.New("unknown corpus request")
	}
	if err := r.Input.Record.Validate(r.Payload); err != nil {
		return effects.Prepared{}, err
	}
	return effects.Prepared{Request: effects.Copy(r), Protocol: "research-agent/corpus/v1", MaxResponseBytes: 2048}, nil
}

func (corpus) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	if ctx.Err() != nil {
		return c
	}
	reply := func(s string) effects.Candidate {
		if len(s) > 1024 {
			s = strings.ToValidUTF8(s[:1024], "")
		}
		c.Disposition, c.Payload = "validated", map[string]schema.Value{"text": schema.Text(s)}
		return c
	}
	switch p.Request.Effect {
	case "read":
		for _, a := range p.Request.Assets {
			if a.ID == p.Request.Payload["document"].Text {
				return reply(a.Content)
			}
		}
		c.Disposition = "no_such_document"
		return c
	default:
		words := strings.Fields(strings.ToLower(p.Request.Payload["query"].Text))
		best, score := "", 0
		for _, a := range p.Request.Assets {
			for _, line := range strings.Split(a.Content, "\n") {
				n := 0
				for _, w := range words {
					if strings.Contains(strings.ToLower(line), w) {
						n++
					}
				}
				if n > score {
					best, score = a.ID+": "+strings.TrimSpace(line), n
				}
			}
		}
		if score == 0 {
			c.Disposition = "no_match"
			return c
		}
		return reply(best)
	}
}

// notebook appends each note to a file beside the store. It is a real,
// non-idempotent side effect: if the process dies after the write and before
// the result is retained, the note exists but the store cannot know that.
type notebook struct{ path string }

func (n notebook) Prepare(r effects.Request) (effects.Prepared, error) {
	if r.Capability != "notebook" || r.Effect != "note" {
		return effects.Prepared{}, errors.New("unknown notebook request")
	}
	if err := r.Input.Record.Validate(r.Payload); err != nil {
		return effects.Prepared{}, err
	}
	return effects.Prepared{Request: effects.Copy(r), Protocol: "research-agent/notebook/v1", MaxResponseBytes: 256}, nil
}

func (n notebook) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	if ctx.Err() != nil {
		return c
	}
	f, err := os.OpenFile(n.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return c
	}
	_, err = fmt.Fprintf(f, "%s\t%s\n", p.Request.ID, p.Request.Payload["body"].Text)
	if cerr := f.Close(); err != nil || cerr != nil {
		return c
	}
	// A test hook that stands in for a crash between the write and the receipt.
	if os.Getenv("RESEARCH_AGENT_EXIT_AFTER_NOTE") == "1" {
		os.Exit(3)
	}
	c.Disposition, c.Payload = "validated", map[string]schema.Value{"text": schema.Text("saved")}
	return c
}

func notesPath(store string) string { return store + ".notes" }

// readCase parses init's CASE.json argument.
func readCase(args []string) (runtime.Provision, error) {
	if len(args) != 1 {
		return runtime.Provision{}, host.ErrUsage
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		return runtime.Provision{}, err
	}
	var c Case
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&c); err != nil {
		return runtime.Provision{}, fmt.Errorf("case: %w", err)
	}
	if c.Task == "" || len(c.Documents) == 0 {
		return runtime.Provision{}, errors.New("case needs a task and at least one document")
	}
	return provision(c)
}

// adapters parses run's flags and returns the model, corpus and notebook.
func adapters(store string, args []string) (map[string]effects.Adapter, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	endpoint := fs.String("endpoint", FixtureEndpoint, "Messages endpoint")
	model := fs.String("model", "controlled-fixture", "Claude model ID")
	live := fs.Bool("live", false, "use the official endpoint with ANTHROPIC_API_KEY")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	key := "fixture-key"
	if *live {
		*endpoint, key = anthropic.OfficialEndpoint, os.Getenv("ANTHROPIC_API_KEY")
		if key == "" || *model == "controlled-fixture" {
			return nil, errors.New("--live needs ANTHROPIC_API_KEY and --model")
		}
	}
	claude, err := anthropic.New(anthropic.Config{APIKey: key, Model: *model, Endpoint: *endpoint, MaxOutputTokens: 4096, MaxResponseBytes: 65536})
	if err != nil {
		return nil, err
	}
	return map[string]effects.Adapter{"model": claude, "corpus": corpus{}, "notebook": notebook{path: notesPath(store)}}, nil
}

func status(snap *runtime.ExecutionSnapshot, out io.Writer) error {
	r, ok := snap.Run(agentRun)
	if !ok {
		return errors.New("not a research-agent store")
	}
	fmt.Fprintf(out, "status: %s\n", r.Projection.Status)
	rows, _ := r.Projection.Data["transcript"].Records()
	for _, row := range rows {
		detail := row["text"].Text
		if row["kind"].Text == "proposal" {
			detail = strings.TrimSpace(row["query"].Text + row["document"].Text + row["body"].Text + " " + row["text"].Text)
		}
		detail = strings.Join(strings.Fields(detail), " ")
		fmt.Fprintf(out, "  turn %d %-8s %-6s %s\n", row["turn"].Number, row["kind"].Text, row["tool"].Text, detail)
	}
	if r.Projection.Status == "succeeded" {
		fmt.Fprintf(out, "answer: %s\n", r.Projection.Data["answer"].Text)
	}
	for _, e := range snap.Effects {
		if e.State == runtime.EffectReservedUnknown {
			fmt.Fprintf(out, "unresolved: %s call %s was sent and has no result; it will not be sent again\n", e.Name, e.OperationID)
		}
	}
	return nil
}

var app = host.App{
	Name:      "research-agent",
	Provision: readCase,
	Adapters:  adapters,
	Status:    status,
	Options:   runtime.RunOptions{MaxSteps: 1000, MaxDispatch: 32},
}

func main() { app.Main() }
