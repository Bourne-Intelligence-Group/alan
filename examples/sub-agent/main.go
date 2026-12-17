// Command sub-agent runs a lead agent that hands a subtask to a sub-agent.
// Both are author.ToolLoop programs. The lead's tool "research" names the
// researcher's template, so a proposal to call it starts the researcher as a
// child run in the same store, and its answer comes back as the tool's
// result. It runs offline with scripted models.
//
//	go run ./examples/sub-agent
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var lead = runtime.RunID{Subject: "lead", Generation: 1}

func text(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

// provision builds the researcher template and the lead, and the resource
// root that lets the lead start researchers.
func provision(task string) (runtime.Provision, error) {
	// subagent:begin researcher
	researcher, err := author.ToolLoopAgent(author.ToolLoopOptions{
		Name: "researcher", Turns: 4,
		Instructions:    "Search the notes, then finish with a one-line answer.",
		ModelCapability: "researcher-model",
		TaskBytes:       128, AnswerBytes: 256, TextBytes: 256,
		Tools: map[string]author.Tool{
			"search": {Capability: "notes", Input: schema.Record{"query": text(64)}, Output: schema.Record{"text": text(256)}},
		},
	})
	// subagent:end researcher
	if err != nil {
		return runtime.Provision{}, err
	}
	// subagent:begin lead
	d, err := author.ToolLoop(author.ToolLoopOptions{
		Name: "lead", Turns: 4,
		Instructions:    "Delegate research with the research tool, then answer.",
		ModelCapability: "lead-model",
		TaskBytes:       128, AnswerBytes: 256, TextBytes: 256,
		Tools: map[string]author.Tool{"research": {Agent: researcher}},
	})
	// subagent:end lead
	if err != nil {
		return runtime.Provision{}, err
	}
	artifact, err := author.Compile(d)
	if err != nil {
		return runtime.Provision{}, err
	}
	// subagent:begin root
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
	// subagent:end root
	return p, nil
}

// adapters returns scripted models for both agents and a notes tool.
func adapters() map[string]effects.Adapter {
	notes := map[string]string{
		"store hours": "The store opens at 9:00 on weekdays and 10:00 on Saturdays.",
	}
	return map[string]effects.Adapter{
		"lead-model": alantest.Model(
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("When does the store open on Saturday?")}),
			alantest.Finish("The store opens at 10:00 on Saturday."),
		),
		"researcher-model": alantest.Model(
			alantest.Call("search", map[string]schema.Value{"query": schema.Text("store hours")}),
			alantest.Finish("Saturdays: 10:00."),
		),
		"notes": effects.Func("sub-agent/notes/v1", map[string]effects.ToolFunc{
			"search": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
				line, ok := notes[r.Payload["query"].Text]
				if !ok {
					return nil, effects.Known("no_match")
				}
				return map[string]schema.Value{"text": schema.Text(line)}, nil
			},
		}),
	}
}

func run(ctx context.Context, path string, out io.Writer) error {
	p, err := provision("When does the store open on Saturday?")
	if err != nil {
		return err
	}
	store, err := runtime.Create(ctx, path, p, runtime.DefaultLimits())
	if err != nil {
		return err
	}
	if _, err = store.Run(ctx, runtime.RunOptions{MaxSteps: 10000, MaxDispatch: 100, Adapters: adapters()}); err != nil {
		store.Close()
		return err
	}
	if err = store.Close(); err != nil {
		return err
	}
	snapshot, err := runtime.InspectExecution(ctx, path, runtime.DefaultLimits())
	if err != nil {
		return err
	}
	// The researcher's run ID is derived from the store, so print the lead
	// first and every other run after it.
	runs := []*runtime.ExecutionRun{}
	for _, r := range snapshot.Runs {
		if r.ID == lead {
			runs = append([]*runtime.ExecutionRun{r}, runs...)
		} else {
			runs = append(runs, r)
		}
	}
	for _, r := range runs {
		name := "lead"
		if r.ID != lead {
			name = "researcher"
		}
		fmt.Fprintf(out, "%s: %s, answer %q\n", name, r.Projection.Status, r.Projection.Data["answer"].Text)
		rows, _ := r.Projection.Data["transcript"].Records()
		for _, row := range rows {
			fmt.Fprintf(out, "  turn %d %s %s: %s\n", row["turn"].Number, row["kind"].Text, row["tool"].Text, row["text"].Text)
		}
	}
	if _, err = runtime.Replay(ctx, path, runtime.DefaultLimits()); err != nil {
		return err
	}
	fmt.Fprintln(out, "replay: accepted, no calls made")
	return nil
}

func main() {
	dir, err := os.MkdirTemp("", "alan-sub-agent-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)
	if err = run(context.Background(), filepath.Join(dir, "agents.sqlite"), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
