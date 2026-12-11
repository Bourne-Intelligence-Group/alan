package host_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// One run serves a bounded number of requests. docs/long-lived-agents.md
// describes this pattern; this test is its executable witness.
func TestOneRunServesABoundedNumberOfRequests(t *testing.T) {
	d := &doubler{disposition: "validated"}
	served := schema.Field{Kind: "list", MaxItems: 3, MaxBytes: 1024, Element: schema.Record{"n": {Kind: "int"}, "text": {Kind: "string", MaxBytes: 64}}}
	a := host.App{
		Name: "serve",
		Provision: func([]string) (runtime.Provision, error) {
			art, err := author.Compile(author.Definition{
				Name: "serve", Outputs: schema.Record{"served": served}, Collections: map[string]schema.Field{"served": served},
				Ports:   map[string]author.Port{"jobs": {Peer: "local", Local: true, Obligation: "job", Receive: job}},
				Effects: map[string]author.Effect{"work": {Capability: "worker", Input: job, Output: answer}},
				Steps: []author.Step{
					author.Repeat(3,
						author.Receive("jobs", map[string]string{"n": "n"}),
						author.Request("call", "work", map[string]author.Expr{"n": author.Var("n")}, nil),
						author.Await("work", "call", map[string]string{"text": "text"}),
						author.Append("served", map[string]author.Expr{"n": author.Var("n"), "text": author.Var("text")}),
					),
					author.Success(),
				},
			})
			if err != nil {
				return runtime.Provision{}, err
			}
			return author.Application{"server": {Artifact: art}}.Provision()
		},
		Input: func(args []string) (runtime.Input, error) {
			return runtime.Input{TransportID: "t-" + args[0], LogicalID: "job-" + args[0], Target: "server", Generation: 1,
				Obligation: "job", Payload: map[string]schema.Value{"n": schema.Int(int64(len(args[0])))}}, nil
		},
		Adapters: func(string, []string) (map[string]effects.Adapter, error) {
			return map[string]effects.Adapter{"worker": d}, nil
		},
	}
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	// Inputs admitted while the agent is busy or stopped wait in the store.
	execute(t, a, "admit", store, "a")
	execute(t, a, "admit", store, "bb")
	if out := execute(t, a, "run", store); !strings.Contains(out, "open=1") || d.calls.Load() != 2 {
		t.Fatalf("first run: %q calls=%d", out, d.calls.Load())
	}
	execute(t, a, "admit", store, "ccc")
	if out := execute(t, a, "run", store); !strings.Contains(out, "open=0") || d.calls.Load() != 3 {
		t.Fatalf("second run: %q calls=%d", out, d.calls.Load())
	}
	// The bound is spent and the run has ended: a fourth request is refused.
	err := a.Execute(t.Context(), []string{"admit", store, "dddd"}, new(strings.Builder))
	if !errors.Is(err, host.ErrRejected) || !strings.Contains(err.Error(), "target_closed") {
		t.Fatalf("fourth admit: %v", err)
	}
	snap, err2 := runtime.InspectExecution(t.Context(), store, runtime.DefaultLimits())
	if err2 != nil {
		t.Fatal(err2)
	}
	r, _ := snap.Run(runtime.RunID{Subject: "server", Generation: 1})
	rows, _ := r.Projection.Data["served"].Records()
	if r.Projection.Status != "succeeded" || len(rows) != 3 {
		t.Fatalf("status %s rows %d", r.Projection.Status, len(rows))
	}
}
