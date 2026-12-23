package runtime_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// serving is the example of docs/agent-upgrades.md: an agent that answers up
// to ten jobs, each with one model call.
func serving(steps ...author.Step) author.Definition {
	text := schema.Record{"text": {Kind: "string", MaxBytes: 200}}
	request := schema.Record{"instructions": {Kind: "string", MaxBytes: 200}, "job": {Kind: "string", MaxBytes: 200}}
	return author.Definition{
		Name:    "serve",
		Ports:   map[string]author.Port{"jobs": {Peer: "local", Local: true, Obligation: "job", Receive: text}},
		Effects: map[string]author.Effect{"answer": {Capability: "model", Input: request, Output: text}},
		Steps:   append(steps, author.Success()),
	}
}

func jobs(count int, instructions string) author.Step {
	return author.Repeat(count,
		author.Receive("jobs", map[string]string{"text": "job"}),
		author.Request("call", "answer", map[string]author.Expr{"instructions": author.String(instructions), "job": author.Var("job")}, nil),
		author.Await("answer", "call", map[string]string{"text": "text"}))
}

type recorder struct{ instructions []string }

func (r *recorder) Prepare(q effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: q, Protocol: "test/recorder", MaxResponseBytes: 1024}, nil
}

func (r *recorder) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	r.instructions = append(r.instructions, p.Request.Payload["instructions"].Text)
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: map[string]schema.Value{"text": p.Request.Payload["job"]}}
}

// The instructions of the calls a run has not made yet can change. Those of
// the calls it has made cannot.
func TestUpgradeRunServing(t *testing.T) {
	compile := func(steps ...author.Step) author.Artifact {
		t.Helper()
		a, err := author.Compile(serving(steps...))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	provision, err := (author.Application{"agent": {Artifact: compile(jobs(10, "Be brief."))}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	provision.Upgrades = true
	path := filepath.Join(t.TempDir(), "agent.sqlite")
	store, err := runtime.Create(t.Context(), path, provision, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	model := &recorder{}
	serve := func(key string) {
		t.Helper()
		if _, err := store.AdmitInput(t.Context(), runtime.Input{TransportID: key, LogicalID: key, Target: "agent", Obligation: "job", Payload: map[string]schema.Value{"text": {Kind: "string", Text: key}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 10, Adapters: map[string]effects.Adapter{"model": model}}); err != nil {
			t.Fatal(err)
		}
	}
	serve("one")
	serve("two")

	run := runtime.RunID{Subject: "agent", Generation: 1}
	_, err = store.UpgradeRun(t.Context(), run, compile(jobs(10, "Cite sources.")).Program())
	var refusal *runtime.UpgradeRefusal
	if !errors.Is(err, runtime.ErrUpgradeRefused) || !errors.As(err, &refusal) || refusal.Reason != runtime.UpgradeHistoryDiffers {
		t.Fatalf("changed the requests of the past: %v", err)
	}
	next := compile(jobs(2, "Be brief."), jobs(8, "Cite sources."))
	state, err := store.UpgradeRun(t.Context(), run, next.Program())
	if err != nil || state.ProgramID != next.ID() {
		t.Fatalf("%+v, %v", state, err)
	}
	serve("three")
	if got := model.instructions; len(got) != 3 || got[1] != "Be brief." || got[2] != "Cite sources." {
		t.Fatalf("calls %q", got)
	}
	snapshot, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if view, ok := snapshot.Run(run); !ok || len(view.Upgrades) != 1 || view.Upgrades[0].ToProgramID != next.ID() || view.ProgramID != next.ID() {
		t.Fatalf("%+v", view)
	}
	if _, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
}
