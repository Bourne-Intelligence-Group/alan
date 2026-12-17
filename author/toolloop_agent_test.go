package author_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func agentText(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

// subAgent is a child tool loop that looks a word up and finishes.
func subAgent(t testing.TB) author.Template {
	t.Helper()
	child, err := author.ToolLoopAgent(author.ToolLoopOptions{
		Name: "researcher", Turns: 3, Instructions: "Look the word up, then finish.",
		ModelCapability: "researcher-model", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{
			"define": {Capability: "dictionary", Input: schema.Record{"word": agentText(32)}, Output: schema.Record{"text": agentText(128)}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func delegatingAgent(t testing.TB, child author.Template, parentScript, childScript []alantest.Proposal) alantest.Agent {
	return delegatingAgentWith(t, child, 3, parentScript, childScript)
}

func delegatingAgentWith(t testing.TB, child author.Template, maxInvocations int64, parentScript, childScript []alantest.Proposal) alantest.Agent {
	return delegatingAgentLimits(t, child, runtime.ResourceLimits{MaxInvocations: maxInvocations, MaxCreatedRuns: 3, MaxDepth: 1, MaxEffects: 32, MaxInFlight: 1}, parentScript, childScript)
}

func delegatingAgentLimits(t testing.TB, child author.Template, limits runtime.ResourceLimits, parentScript, childScript []alantest.Proposal) alantest.Agent {
	t.Helper()
	d, err := author.ToolLoop(author.ToolLoopOptions{
		Name: "lead", Turns: 3, Instructions: "Delegate the research, then answer.",
		ModelCapability: "lead-model", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{"research": {Agent: child}},
	})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"lead": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("what does durable mean?")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	p.Composition.Roots = []runtime.ResourceRoot{{Run: lead, Members: []runtime.RunID{lead}, Templates: []string{child.ID()}, Capabilities: []string{"dictionary", "lead-model", "researcher-model"},
		Limits: limits}}
	return alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{
				"lead-model":       alantest.Model(parentScript...),
				"researcher-model": alantest.Model(childScript...),
				"dictionary": effects.Func("agent-test/dictionary/v1", map[string]effects.ToolFunc{
					"define": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
						if r.Payload["word"].Text == "crash" {
							return nil, errors.New("connection lost after sending") // unknown outcome
						}
						if r.Payload["word"].Text != "durable" {
							return nil, effects.Known("no_entry")
						}
						return map[string]schema.Value{"text": schema.Text("able to last")}, nil
					},
				}),
			}
		},
	}
}

func agentResultRows(t testing.TB, snap *runtime.ExecutionSnapshot, run runtime.RunID) []string {
	t.Helper()
	r, ok := snap.Run(run)
	if !ok {
		t.Fatalf("no run %v", run)
	}
	rows, _ := r.Projection.Data["transcript"].Records()
	var out []string
	for _, row := range rows {
		if row["kind"].Text == "result" {
			out = append(out, row["text"].Text)
		}
	}
	return out
}

func TestToolLoopDelegatesToSubAgent(t *testing.T) {
	child := subAgent(t)
	a := delegatingAgent(t, child,
		[]alantest.Proposal{
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define durable")}),
			alantest.Finish("durable means able to last"),
		},
		[]alantest.Proposal{
			alantest.Call("define", map[string]schema.Value{"word": schema.Text("durable")}),
			alantest.Finish("able to last"),
		})
	snap := alantest.CheckRestarts(t, a)
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	r, _ := snap.Run(lead)
	if r.Projection.Status != "succeeded" || r.Projection.Data["answer"].Text != "durable means able to last" {
		t.Fatalf("lead %+v", r.Projection)
	}
	if got := strings.Join(agentResultRows(t, snap, lead), "|"); got != "able to last" {
		t.Fatalf("lead results %q", got)
	}
	run, ok := createdRun(snap, lead)
	if !ok || run.Projection.Status != "succeeded" || run.Projection.Data["answer"].Text != "able to last" {
		t.Fatalf("child %+v", run)
	}
	if got := strings.Join(agentResultRows(t, snap, run.ID), "|"); got != "able to last" {
		t.Fatalf("child results %q", got)
	}
}

// createdRun returns the one run in snap other than lead.
func createdRun(snap *runtime.ExecutionSnapshot, lead runtime.RunID) (*runtime.ExecutionRun, bool) {
	var found *runtime.ExecutionRun
	for _, r := range snap.Runs {
		if r.ID != lead {
			if found != nil {
				return nil, false
			}
			found = r
		}
	}
	return found, found != nil
}

// A child that fails sends no response. The lead sees its status as a known
// result and can choose again.
func TestToolLoopSubAgentFailureIsAResult(t *testing.T) {
	a := delegatingAgent(t, subAgent(t),
		[]alantest.Proposal{
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define durable")}),
			alantest.Finish("no answer"),
		},
		nil) // the child's model has no script: its first proposal is refused
	snap := alantest.CheckRestarts(t, a)
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	if r, _ := snap.Run(lead); r.Projection.Status != "succeeded" {
		t.Fatalf("lead %+v", r.Projection)
	}
	if got := strings.Join(agentResultRows(t, snap, lead), "|"); got != "failed" {
		t.Fatalf("lead results %q", got)
	}
	if child, ok := createdRun(snap, lead); !ok || child.Projection.Status != "failed" {
		t.Fatalf("child %+v", child)
	}
}

// An invocation the root refuses creates no child, and the lead sees
// "rejected".
func TestToolLoopSubAgentRefusedIsAResult(t *testing.T) {
	a := delegatingAgentWith(t, subAgent(t), 1,
		[]alantest.Proposal{
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define durable")}),
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define durable again")}),
			alantest.Finish("done"),
		},
		[]alantest.Proposal{
			alantest.Call("define", map[string]schema.Value{"word": schema.Text("durable")}),
			alantest.Finish("able to last"),
		})
	snap := alantest.CheckRestarts(t, a)
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	if got := strings.Join(agentResultRows(t, snap, lead), "|"); got != "able to last|rejected" {
		t.Fatalf("lead results %q", got)
	}
}

// A child whose own tool outcome is unknown stays open, and so does the
// lead at its call: nothing is sent again and the lead's model is not asked
// again.
func TestToolLoopSubAgentUnknownKeepsLeadWaiting(t *testing.T) {
	a := delegatingAgent(t, subAgent(t),
		[]alantest.Proposal{
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define crash")}),
			alantest.Finish("unreachable"),
		},
		[]alantest.Proposal{
			alantest.Call("define", map[string]schema.Value{"word": schema.Text("crash")}),
			alantest.Finish("unreachable"),
		})
	snap := alantest.CheckRestarts(t, a)
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	r, _ := snap.Run(lead)
	if r.Projection.Status != "open" || len(agentResultRows(t, snap, lead)) != 0 {
		t.Fatalf("lead %+v", r.Projection)
	}
	child, ok := createdRun(snap, lead)
	if !ok || child.Projection.Status != "open" {
		t.Fatalf("child %+v", child)
	}
}

func TestToolLoopAgentToolValidation(t *testing.T) {
	child := subAgent(t)
	base := author.ToolLoopOptions{Name: "lead", Turns: 2, Instructions: "x", ModelCapability: "m", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128}
	for name, tool := range map[string]author.Tool{
		"capability and agent": {Agent: child, Capability: "dictionary"},
		"other input":          {Agent: child, Input: schema.Record{"query": agentText(64)}},
		"other output":         {Agent: child, Output: schema.Record{"text": agentText(64)}},
	} {
		o := base
		o.Tools = map[string]author.Tool{"research": tool}
		if _, err := author.ToolLoop(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Declaring the template's own schemas is accepted.
	o := base
	o.Tools = map[string]author.Tool{"research": {Agent: child, Input: schema.Record{"task": agentText(64)}, Output: schema.Record{"text": agentText(128)}}}
	if _, err := author.ToolLoop(o); err != nil {
		t.Fatal(err)
	}
	// A child loop cannot ask an operator for approval.
	o = base
	o.Tools = map[string]author.Tool{"pay": {Capability: "bank", Approval: true, Input: schema.Record{}, Output: schema.Record{"text": agentText(64)}}}
	if _, err := author.ToolLoopAgent(o); err == nil {
		t.Fatal("approval accepted in a template")
	}
	// A child whose answer does not fit the lead's TextBytes is refused.
	o = base
	o.TextBytes = 64
	o.Tools = map[string]author.Tool{"research": {Agent: child}}
	if _, err := author.ToolLoop(o); err == nil {
		t.Fatal("oversized child answer accepted")
	}
}

// The root's MaxEffects counts the lead's and the child's calls together.
// With 3, the lead's first proposal, the child's proposal and its search
// fit, and the child's second proposal does not.
func TestToolLoopSubAgentSharesTheRootBudget(t *testing.T) {
	a := delegatingAgentLimits(t, subAgent(t), runtime.ResourceLimits{MaxInvocations: 3, MaxCreatedRuns: 3, MaxDepth: 1, MaxEffects: 3, MaxInFlight: 1},
		[]alantest.Proposal{
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define durable")}),
			alantest.Finish("unreachable"),
		},
		[]alantest.Proposal{
			alantest.Call("define", map[string]schema.Value{"word": schema.Text("durable")}),
			alantest.Finish("able to last"),
		})
	snap := alantest.CheckRestarts(t, a)
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	r, _ := snap.Run(lead)
	child, ok := createdRun(snap, lead)
	// The child's second proposal is refused, so it fails; the lead sees
	// "failed", and its own next proposal is refused too.
	if !ok || child.Projection.Status != "failed" || strings.Join(agentResultRows(t, snap, child.ID), "|") != "able to last" {
		t.Fatalf("child %+v", child)
	}
	if r.Projection.Status != "failed" || strings.Join(agentResultRows(t, snap, lead), "|") != "failed" {
		t.Fatalf("lead %+v", r.Projection)
	}
}

// Application.Root derives the root of a lead whose sub-agent has its own
// sub-agent: both templates and every capability, at any depth.
func TestApplicationRootCoversNestedSubAgents(t *testing.T) {
	researcher := subAgent(t)
	manager, err := author.ToolLoopAgent(author.ToolLoopOptions{
		Name: "manager", Turns: 3, Instructions: "Delegate, then finish.",
		ModelCapability: "manager-model", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{"research": {Agent: researcher}},
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := author.ToolLoop(author.ToolLoopOptions{
		Name: "lead", Turns: 3, Instructions: "Delegate, then answer.",
		ModelCapability: "lead-model", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{"manage": {Agent: manager}},
	})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	app := author.Application{"lead": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("what does durable mean?")}}}
	if _, err = app.Root("missing", runtime.ResourceLimits{}); err == nil {
		t.Fatal("root of a missing component")
	}
	limits := runtime.ResourceLimits{MaxInvocations: 2, MaxCreatedRuns: 2, MaxDepth: 2, MaxEffects: 32, MaxInFlight: 1}
	root, err := app.Root("lead", limits)
	if err != nil {
		t.Fatal(err)
	}
	lead := runtime.RunID{Subject: "lead", Generation: 1}
	wantTemplates := []string{manager.ID(), researcher.ID()}
	slices.Sort(wantTemplates)
	if root.Run != lead || !slices.Equal(root.Members, []runtime.RunID{lead}) || !slices.Equal(root.Templates, wantTemplates) ||
		!slices.Equal(root.Capabilities, []string{"dictionary", "lead-model", "manager-model", "researcher-model"}) || root.Limits != limits {
		t.Fatalf("root %+v", root)
	}
	p, err := app.Provision()
	if err != nil {
		t.Fatal(err)
	}
	p.Composition.Roots = []runtime.ResourceRoot{root}
	base := delegatingAgent(t, researcher, nil, nil)
	snap := alantest.CheckRestarts(t, alantest.Agent{Provision: p, Adapters: func() map[string]effects.Adapter {
		m := base.Adapters()
		m["lead-model"] = alantest.Model(
			alantest.Call("manage", map[string]schema.Value{"task": schema.Text("find out what durable means")}),
			alantest.Finish("durable means able to last"),
		)
		m["manager-model"] = alantest.Model(
			alantest.Call("research", map[string]schema.Value{"task": schema.Text("define durable")}),
			alantest.Finish("it means able to last"),
		)
		m["researcher-model"] = alantest.Model(
			alantest.Call("define", map[string]schema.Value{"word": schema.Text("durable")}),
			alantest.Finish("able to last"),
		)
		return m
	}})
	r, _ := snap.Run(lead)
	if r.Projection.Status != "succeeded" || len(snap.Runs) != 3 || strings.Join(agentResultRows(t, snap, lead), "|") != "it means able to last" {
		t.Fatalf("lead %+v, %d runs", r.Projection, len(snap.Runs))
	}
}
