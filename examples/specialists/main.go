// Command specialists runs a planner that has a model design the helper
// agents it needs, then starts them (alan-research Phase 4K, design D4).
//
// The model never writes a program. It answers with a small closed record:
// which of the operator's tools a helper should hold and what it is told.
// author.ProposalCompiler, wrapped around the model's adapter, turns that
// record into a template with the operator's build function before the
// observation is recorded. The planner admits the template, and the runtime
// checks it against the planner's own authority: a helper proposed with a
// tool the planner may not use is refused (authority_denied). The planner
// spawns first and admits only when the template is not yet known, so a
// helper proposed twice is admitted once.
//
// The model here is scripted so that the example runs offline: it gives the
// helper the search tool for a question about a date, and the notebook tool
// otherwise. Run "specialists init STORE", then "specialists run STORE", then
// "specialists status STORE".
package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var planner = runtime.RunID{Subject: "planner", Generation: 1}

func text(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

var (
	taskRecord   = schema.Record{"task": text(256)}
	answerRecord = schema.Record{"answer": text(512)}
)

// tools are the operator's tools a helper may be given. The planner's root
// holds search and notebook; payments exists on the host but was not granted.
var tools = []string{"search", "notebook", "payments"}

// Spec is the closed record the model answers with.
var Spec = schema.Record{
	"search":       {Kind: "bool"},
	"notebook":     {Kind: "bool"},
	"payments":     {Kind: "bool"},
	"instructions": text(256),
}

// Build is the operator's instantiator. It is deterministic: the same spec
// always gives the same template, and so the same template ID. The helper
// calls each tool it holds once, in a fixed order, and answers with the last
// result. If a tool gives no valid result, the helper fails without an answer,
// and the planner records that status. The instructions become a string in the program's data, never code.
func Build(spec map[string]schema.Value) (author.Template, error) {
	a, err := Helper(spec)
	if err != nil {
		return author.Template{}, err
	}
	return author.NewTemplate(author.Application{"entry": {Artifact: a}}, "entry", "public")
}

// Helper compiles the program of the helper that spec describes.
func Helper(spec map[string]schema.Value) (author.Artifact, error) {
	effects := map[string]author.Effect{}
	steps := []author.Step{author.Receive("public", map[string]string{"task": "task"})}
	last := author.String("")
	for _, t := range tools {
		if !spec[t].Flag {
			continue
		}
		effects[t] = author.Effect{Capability: t, Input: schema.Record{"query": text(256)}, Output: schema.Record{"text": text(256)}}
		steps = append(steps,
			author.Request("call_"+t, t, map[string]author.Expr{"query": author.Var("task")}, nil),
			author.Await(t, "call_"+t, map[string]string{"text": "result_" + t, schema.ResultValid: "valid_" + t}),
			author.IfEqual(author.Var("valid_"+t), author.Boolean(true), nil, []author.Step{author.Failure()}),
		)
		last = author.Var("result_" + t)
	}
	steps = append(steps,
		author.Set("instructions", author.String(spec["instructions"].Text)),
		author.Send("public", map[string]author.Expr{"answer": last}),
		author.Success(),
	)
	return author.Compile(author.Definition{
		Name:    "helper",
		Values:  map[string]schema.Value{"instructions": schema.Text("")},
		Effects: effects,
		Ports:   map[string]author.Port{"public": {Peer: "caller", Obligation: "work", Receive: taskRecord, Send: answerRecord}},
		Steps:   steps,
	})
}

// Planner returns the planner's definition for the given subtasks. Each
// subtask asks the model for a helper and runs it.
func Planner(subtasks []string) author.Definition {
	values := map[string]schema.Value{}
	outputs := schema.Record{}
	steps := []author.Step{}
	for i, task := range subtasks {
		n := fmt.Sprint(i + 1)
		for _, name := range []string{"status" + n, "reason" + n, "answer" + n} {
			values[name] = schema.Text("")
			outputs[name] = text(4096)
		}
		values["present"+n] = schema.Bool(false)
		steps = append(steps, author.SpawnProposed(author.ProposedSpawn{
			Effect:     "propose",
			Input:      map[string]author.Expr{"task": author.String(task)},
			Admission:  "helper",
			Invocation: "run",
			Values:     map[string]author.Expr{"task": author.String(task)},
			Outcome:    author.InvocationOutcomeBindings{Status: "status" + n, Reason: "reason" + n, ResponsePresent: "present" + n, Response: map[string]string{"answer": "response" + n}},
			Prefix:     "p" + n + "_",
		})...)
		// A response field is bound only when the helper answered.
		steps = append(steps, author.IfEqual(author.Var("present"+n), author.Boolean(true), []author.Step{author.Set("answer"+n, author.Var("response"+n))}, nil))
	}
	return author.Definition{
		Name:    "planner",
		Values:  values,
		Outputs: outputs,
		Effects: map[string]author.Effect{
			"propose": {Capability: "model", Input: taskRecord, Output: author.ProposalOutput(schema.MaxStringBytes)},
		},
		Admissions:         []string{"helper"},
		DynamicInvocations: map[string]author.Boundary{"run": {Input: taskRecord, Output: answerRecord}},
		Steps:              append(steps, author.Success()),
	}
}

// Subtasks is what the example's planner works on. The first two need the
// same helper, so it is admitted once and spawned twice.
var Subtasks = []string{"find the reading room's opening date", "find the archive's opening date", "summarize the visiting rules"}

// Provision builds the store: one planner root that holds the model, search
// and notebook, may admit up to four helpers, and may start up to four runs.
func Provision(subtasks []string) (runtime.Provision, error) {
	program, err := author.Compile(Planner(subtasks))
	if err != nil {
		return runtime.Provision{}, err
	}
	p, err := (author.Application{planner.Subject: {Artifact: program}}).Provision()
	if err != nil {
		return p, err
	}
	p.Composition = &runtime.CompositionProvision{Version: "alan/composition/v2", Roots: []runtime.ResourceRoot{{
		Run: planner, Members: []runtime.RunID{planner},
		Capabilities: []string{"model", "search", "notebook"},
		Limits:       runtime.ResourceLimits{MaxInvocations: 8, MaxCreatedRuns: 4, MaxDepth: 1, MaxInFlight: 1, MaxEffects: 16, MaxAdmissions: 4, MaxAdmissionBytes: 1 << 20},
	}}}
	p.TemplateAdmission = true
	return p, nil
}

// ScriptedModel stands in for a model adapter. It answers the spec record:
// search for a question about a date, notebook otherwise. Propose overrides
// that choice for every task, as a test of what the runtime refuses.
type ScriptedModel struct{ Propose map[string]schema.Value }

func (m ScriptedModel) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "examples/specialists/scripted-model/v1", MaxResponseBytes: 4096}, nil
}

func (m ScriptedModel) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	answer := m.Propose
	if answer == nil {
		date := strings.Contains(p.Request.Payload["task"].Text, "date")
		answer = map[string]schema.Value{"search": schema.Bool(date), "notebook": schema.Bool(!date), "payments": schema.Bool(false), "instructions": schema.Text("cite the source")}
	}
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: effects.Copy(answer)}
}

// Tool is a stand-in for a real tool.
type Tool struct{ Name string }

func (t Tool) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "examples/specialists/" + t.Name + "/v1", MaxResponseBytes: 4096}, nil
}

func (t Tool) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: map[string]schema.Value{"text": schema.Text(t.Name + ": " + p.Request.Payload["query"].Text)}}
}

// Adapters wires the model through the proposal compiler, and the tools.
func Adapters(model effects.Adapter) (map[string]effects.Adapter, error) {
	compiled, err := author.ProposalCompiler(model, Spec, Build)
	if err != nil {
		return nil, err
	}
	out := map[string]effects.Adapter{"model": compiled}
	for _, t := range tools {
		out[t] = Tool{Name: t}
	}
	return out, nil
}

var app = host.App{
	Name: "specialists",
	Provision: func(args []string) (runtime.Provision, error) {
		if len(args) != 0 {
			return runtime.Provision{}, host.ErrUsage
		}
		return Provision(Subtasks)
	},
	Adapters: func(_ string, args []string) (map[string]effects.Adapter, error) {
		if len(args) != 0 {
			return nil, host.ErrUsage
		}
		return Adapters(ScriptedModel{})
	},
	Status: func(snapshot *runtime.ExecutionSnapshot, out io.Writer) error {
		host.Summarize(snapshot, out)
		r, ok := snapshot.Run(planner)
		if !ok {
			return nil
		}
		keys := []string{}
		for k := range r.Projection.Data {
			if strings.HasPrefix(k, "answer") || strings.HasPrefix(k, "status") {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(out, "%s=%q\n", k, r.Projection.Data[k].Text)
		}
		return nil
	},
	Options: runtime.RunOptions{MaxSteps: 500, MaxDispatch: 64, MaxInFlight: 1, RequireAdapters: true},
}

func main() { app.Main() }
