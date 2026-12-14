package author_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// A model chooses the next tool; the retained program checks the proposal
// and requests only a declared tool. This example uses a scripted model in
// place of Claude, so it runs offline.
func ExampleToolLoop() {
	ctx := context.Background()
	text := func(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

	// 1. Declare the loop and its tools, compile it, and provision one agent.
	definition, err := author.ToolLoop(author.ToolLoopOptions{
		Name:            "glossary",
		Turns:           3,
		Instructions:    "Look the word up, then answer.",
		ModelCapability: "model",
		TaskBytes:       64, AnswerBytes: 128, TextBytes: 128, TranscriptBytes: 4096,
		Tools: map[string]author.Tool{
			"define": {Capability: "dictionary", Input: schema.Record{"word": text(32)}, Output: schema.Record{"text": text(128)}},
		},
	})
	if err != nil {
		panic(err)
	}
	artifact, err := author.Compile(definition)
	if err != nil {
		panic(err)
	}
	provision, err := author.Application{"agent": {
		Artifact: artifact,
		Inputs:   map[string]schema.Value{"task": schema.Text("What does durable mean?")},
	}}.Provision()
	if err != nil {
		panic(err)
	}

	// 2. Create the store.
	dir, err := os.MkdirTemp("", "alan-toolloop-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "agent.sqlite")
	store, err := runtime.Create(ctx, path, provision, runtime.DefaultLimits())
	if err != nil {
		panic(err)
	}
	defer store.Close()

	// 3. Run with a model and the tool. effects.Func turns a Go function
	// into the tool's adapter.
	dictionary := effects.Func("example/dictionary/v1", map[string]effects.ToolFunc{
		"define": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			if r.Payload["word"].Text != "durable" {
				return nil, effects.Known("no_entry")
			}
			return map[string]schema.Value{"text": schema.Text("able to last")}, nil
		},
	})
	model := alantest.Model(
		alantest.Call("define", map[string]schema.Value{"word": schema.Text("durable")}),
		alantest.Finish("Durable means able to last."),
	)
	_, err = store.Run(ctx, runtime.RunOptions{
		MaxSteps: 1000, MaxDispatch: 100,
		Adapters: map[string]effects.Adapter{"model": model, "dictionary": dictionary},
	})
	if err != nil {
		panic(err)
	}

	// 4. Read the outcome from the store.
	snapshot, err := runtime.InspectExecution(ctx, path, runtime.DefaultLimits())
	if err != nil {
		panic(err)
	}
	run, _ := snapshot.Run(runtime.RunID{Subject: "agent", Generation: 1})
	rows, _ := run.Projection.Data["transcript"].Records()
	for _, row := range rows {
		fmt.Println(strings.TrimSpace(fmt.Sprintf("turn %d %s %s: %s", row["turn"].Number, row["kind"].Text, row["tool"].Text, row["text"].Text)))
	}
	fmt.Println(run.Projection.Status, run.Projection.Data["answer"].Text)
	// Output:
	// turn 0 proposal define:
	// turn 0 result define: able to last
	// turn 1 proposal finish: Durable means able to last.
	// succeeded Durable means able to last.
}
