package author_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func boundOptions() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Name: "bounded", Turns: 3, Instructions: "Look it up.", ModelCapability: "model",
		TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{
			"define": {Capability: "dictionary", Input: schema.Record{"word": str(32)}, Output: schema.Record{"text": str(128)}},
		},
	}
}

// ALN-97: a transcript bound below the worst case is refused, with the
// required value in the error; 0 selects that value.
func TestToolLoopRefusesUndersizedTranscript(t *testing.T) {
	o := boundOptions()
	need, err := author.ToolLoopTranscriptBytes(o)
	if err != nil {
		t.Fatal(err)
	}
	o.TranscriptBytes = need - 1
	if _, err := author.ToolLoop(o); err == nil || !strings.Contains(err.Error(), "use "+strconv.Itoa(need)) {
		t.Fatalf("bound %d: want refusal naming %d, got %v", need-1, need, err)
	}
	for _, bound := range []int{0, need, need + 100} {
		o.TranscriptBytes = bound
		f, err := author.ToolLoopTranscript(o)
		if err != nil {
			t.Fatalf("bound %d: %v", bound, err)
		}
		if want := max(bound, need); f.MaxBytes != want {
			t.Fatalf("bound %d: transcript MaxBytes %d, want %d", bound, f.MaxBytes, want)
		}
	}
	o.TranscriptBytes = -1
	if _, err := author.ToolLoop(o); err == nil {
		t.Fatal("negative bound accepted")
	}
	huge := boundOptions()
	huge.Turns, huge.TextBytes, huge.AnswerBytes = 2000, 4096, 4096
	huge.Tools = map[string]author.Tool{"define": {Capability: "dictionary", Output: schema.Record{"text": str(4096)}}}
	if _, err := author.ToolLoop(huge); err == nil || !strings.Contains(err.Error(), "list limit") {
		t.Fatalf("worst case above the list limit: got %v", err)
	}
}

// ALN-97 regression: before the fix, a model writing escaped text at every
// bound overflowed an undersized transcript on append, and the run stayed
// open with every later Run failing at the same step. With the default bound
// the same adversarial run uses every turn and ends by the loop's own rule.
func TestToolLoopWorstCaseTranscriptCannotStrand(t *testing.T) {
	o := boundOptions()
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text(strings.Repeat("<", 64))}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	call := alantest.Proposal{Tool: "define", Text: strings.Repeat("<", 128), Args: map[string]schema.Value{"word": schema.Text(strings.Repeat("<", 32))}}
	model := alantest.Model(call, call, call)
	tool := effects.Func("bound-test/dictionary/v1", map[string]effects.ToolFunc{
		"define": func(context.Context, effects.Request) (map[string]schema.Value, error) {
			return map[string]schema.Value{"text": schema.Text(strings.Repeat("<", 128))}, nil
		},
	})
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{"model": model, "dictionary": tool}
		},
	})
	r, ok := snap.Run(runtime.RunID{Subject: "agent", Generation: 1})
	if !ok || r.Projection.Status != "failed" {
		t.Fatalf("run %+v", r)
	}
	rows, _ := r.Projection.Data["transcript"].Records()
	if len(rows) != 2*o.Turns {
		t.Fatalf("transcript rows %d, want %d", len(rows), 2*o.Turns)
	}
}
