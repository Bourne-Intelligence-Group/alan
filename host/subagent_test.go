package host_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// subAgentApp is a lead whose "research" tool is a researcher sub-agent.
// The researcher's "define" call fails after sending when the word is
// "crash", so its outcome is unknown.
func subAgentApp(t *testing.T, words ...string) host.App {
	t.Helper()
	text := func(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }
	return host.App{
		Name: "lead",
		Provision: func([]string) (runtime.Provision, error) {
			researcher, err := author.ToolLoopAgent(author.ToolLoopOptions{
				Name: "researcher", Turns: 2, Instructions: "Look it up.", ModelCapability: "researcher-model",
				TaskBytes: 64, AnswerBytes: 64, TextBytes: 64,
				Tools: map[string]author.Tool{"define": {Capability: "dictionary", Input: schema.Record{"word": text(32)}, Output: schema.Record{"text": text(64)}}},
			})
			if err != nil {
				return runtime.Provision{}, err
			}
			d, err := author.ToolLoop(author.ToolLoopOptions{
				Name: "lead", Turns: 3, Instructions: "Delegate.", ModelCapability: "lead-model",
				TaskBytes: 64, AnswerBytes: 64, TextBytes: 64,
				Tools: map[string]author.Tool{"research": {Agent: researcher}},
			})
			if err != nil {
				return runtime.Provision{}, err
			}
			a, err := author.Compile(d)
			if err != nil {
				return runtime.Provision{}, err
			}
			app := author.Application{"lead": {Artifact: a, Inputs: map[string]schema.Value{"task": schema.Text("define words")}}}
			p, err := app.Provision()
			if err != nil {
				return runtime.Provision{}, err
			}
			root, err := app.Root("lead", runtime.ResourceLimits{MaxInvocations: 2, MaxCreatedRuns: 2, MaxDepth: 1, MaxEffects: 16, MaxInFlight: 1})
			p.Composition.Roots = []runtime.ResourceRoot{root}
			return p, err
		},
		Adapters: func(string, []string) (map[string]effects.Adapter, error) {
			// The researcher's script is found by its transcript, so each
			// child (a new transcript) starts at turn 0: look up the word
			// its task names, then finish.
			var lead []alantest.Proposal
			for _, w := range words {
				lead = append(lead, alantest.Call("research", map[string]schema.Value{"task": schema.Text(w)}))
			}
			lead = append(lead, alantest.Finish("done"))
			researcher := effects.Func("host-test/researcher/v1", map[string]effects.ToolFunc{
				"propose": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
					rows, _ := r.Payload["transcript"].Records()
					out := map[string]schema.Value{}
					for field, f := range r.Output.Record {
						out[field] = schema.Default(f)
					}
					if len(rows) == 0 {
						out["tool"], out["word"] = schema.Text("define"), r.Payload["task"]
					} else {
						out["tool"], out["text"] = schema.Text("finish"), rows[len(rows)-1]["text"]
					}
					return out, nil
				},
			})
			return map[string]effects.Adapter{
				"lead-model":       alantest.Model(lead...),
				"researcher-model": researcher,
				"dictionary": effects.Func("host-test/dictionary/v1", map[string]effects.ToolFunc{
					"define": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
						if r.Payload["word"].Text == "crash" {
							return nil, errors.New("connection lost after sending")
						}
						return map[string]schema.Value{"text": schema.Text("able to last")}, nil
					},
				}),
			}, nil
		},
	}
}

func TestStatusNamesSubAgentRuns(t *testing.T) {
	a := subAgentApp(t, "crash")
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	execute(t, a, "run", store)
	want := "lead/1 open waiting for sub-agent research\n" +
		"lead/1 > research open waiting for adapter define\n" +
		"  dictionary define: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again (in lead/1 > research)\n"
	if out := execute(t, a, "status", store); out != want {
		t.Fatalf("status:\n%s\nwant:\n%s", out, want)
	}
}

// A second invocation of the same tool is numbered.
func TestStatusNumbersRepeatedSubAgents(t *testing.T) {
	a := subAgentApp(t, "durable", "steady")
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	execute(t, a, "run", store)
	want := "lead/1 succeeded\nlead/1 > research succeeded\nlead/1 > research#2 succeeded\n"
	if out := execute(t, a, "status", store); out != want {
		t.Fatalf("status:\n%s\nwant:\n%s", out, want)
	}
}
