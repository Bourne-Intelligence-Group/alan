package main

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func runPlanner(t *testing.T, subtasks []string, model effects.Adapter, replace ...map[string]effects.Adapter) (map[string]schema.Value, []runtime.TemplateAdmission, string) {
	t.Helper()
	p, err := Provision(subtasks)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "specialists.sqlite")
	s, err := runtime.Create(context.Background(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	adapters, err := Adapters(model)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range replace {
		maps.Copy(adapters, r)
	}
	opts := app.Options
	opts.Adapters = adapters
	if _, err = s.Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	state, err := s.Snapshot(context.Background(), planner)
	if err != nil {
		t.Fatal(err)
	}
	if state.Projection.Status != "succeeded" {
		t.Fatalf("planner %s", state.Projection.Status)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Replay(context.Background(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("replay: %v", err)
	}
	ins, err := runtime.Inspect(context.Background(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	return state.Projection.Data, ins.TemplateAdmissions, path
}

// The first two subtasks get the same helper (search); it is admitted once and
// spawned twice. The third gets a notebook helper, admitted separately.
func TestPlannerAdmitsEachHelperOnce(t *testing.T) {
	d, adm, _ := runPlanner(t, Subtasks, ScriptedModel{})
	if d["status1"].Text != "succeeded" || d["status2"].Text != "succeeded" || d["status3"].Text != "succeeded" {
		t.Fatalf("%v %v %v", d["status1"], d["status2"], d["status3"])
	}
	if d["answer1"].Text != "search: "+Subtasks[0] || d["answer3"].Text != "notebook: "+Subtasks[2] {
		t.Fatalf("%q %q", d["answer1"].Text, d["answer3"].Text)
	}
	if len(adm) != 2 || !adm[0].Accepted || !adm[1].Accepted || adm[0].TemplateID == adm[1].TemplateID {
		t.Fatalf("admissions %+v", adm)
	}
}

// A helper proposed with a tool the planner was not granted is compiled, then
// refused at admission (F3); the tool is never called.
func TestHelperAboveThePlannersAuthorityIsRefused(t *testing.T) {
	model := ScriptedModel{Propose: map[string]schema.Value{"search": schema.Bool(true), "notebook": schema.Bool(false), "payments": schema.Bool(true), "instructions": schema.Text("pay the fee")}}
	d, adm, _ := runPlanner(t, Subtasks[:1], model)
	if len(adm) != 1 || adm[0].Accepted || adm[0].Reason != "authority_denied" {
		t.Fatalf("%+v %v", adm, d)
	}
	if d["status1"].Text == "succeeded" {
		t.Fatalf("helper ran: %v", d)
	}
}

// A search that reports a known failure gives the helper nothing to answer
// with. The helper used to succeed with an empty answer.
func TestHelperFailsWhenItsToolFails(t *testing.T) {
	down := effects.Func("down/v1", map[string]effects.ToolFunc{"search": func(context.Context, effects.Request) (map[string]schema.Value, error) {
		return nil, effects.Known("service_down")
	}})
	d, _, _ := runPlanner(t, Subtasks[:1], ScriptedModel{}, map[string]effects.Adapter{"search": down})
	if d["status1"].Text != "failed" || d["present1"].Flag || d["answer1"].Text != "" {
		t.Fatalf("status %q, present %v, answer %q", d["status1"].Text, d["present1"].Flag, d["answer1"].Text)
	}
}

// Nobody knows which tools the helpers need until the model proposes them, so
// a missing one is found once its helper is admitted.
func TestMissingHelperToolIsFoundAfterAdmission(t *testing.T) {
	p, err := Provision(Subtasks)
	if err != nil {
		t.Fatal(err)
	}
	s, err := runtime.Create(t.Context(), filepath.Join(t.TempDir(), "specialists.sqlite"), p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	opts := app.Options
	opts.RequireAdapters = true
	if opts.Adapters, err = Adapters(ScriptedModel{}); err != nil {
		t.Fatal(err)
	}
	delete(opts.Adapters, "notebook")
	_, err = s.Run(t.Context(), opts)
	var missing *runtime.MissingAdaptersError
	if !errors.As(err, &missing) || len(missing.Missing) != 1 || missing.Missing[0].Capability != "notebook" {
		t.Fatal(err)
	}
}

// author.Check has nothing to say about the planner or any helper.
func TestProgramsPassCheck(t *testing.T) {
	planner, err := author.Compile(Planner(Subtasks))
	if err != nil {
		t.Fatal(err)
	}
	clean := func(name string, a author.Artifact) {
		t.Helper()
		found, err := author.Check(a)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range found {
			t.Errorf("%s: %v", name, d)
		}
	}
	clean("planner", planner)
	for n := range 1 << len(tools) {
		spec := map[string]schema.Value{"instructions": schema.Text("")}
		for i, tool := range tools {
			spec[tool] = schema.Bool(n>>i&1 == 1)
		}
		helper, err := Helper(spec)
		if err != nil {
			t.Fatal(err)
		}
		clean("helper", helper)
	}
}
