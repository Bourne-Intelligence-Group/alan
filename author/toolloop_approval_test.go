package author_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var approvalRun = runtime.RunID{Subject: "desk", Generation: 1}

func approvalOptions() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Name: "approvals", Turns: 6, Instructions: "Look the order up, refund it if asked, then finish.",
		ModelCapability: "model", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{
			"lookup": {Capability: "shop", Input: schema.Record{"order": str(16)}, Output: schema.Record{"text": str(128)}},
			"refund": {Capability: "payments", Input: schema.Record{"order": str(16)}, Output: schema.Record{"text": str(128)}, Approval: true},
		},
	}
}

func approvalProvision(t *testing.T) runtime.Provision {
	t.Helper()
	d, err := author.ToolLoop(approvalOptions())
	if err != nil {
		t.Fatal(err)
	}
	a, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{approvalRun.Subject: {Artifact: a, Inputs: map[string]schema.Value{"task": schema.Text("Refund A-17")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// refunds counts the refund tool's calls.
type refunds struct {
	mu    sync.Mutex
	calls []string
}

func (r *refunds) n() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.calls) }

func (r *refunds) adapters(script ...alantest.Proposal) map[string]effects.Adapter {
	return map[string]effects.Adapter{
		"model": alantest.Model(script...),
		"shop": effects.Func("test/shop/v1", map[string]effects.ToolFunc{"lookup": func(_ context.Context, q effects.Request) (map[string]schema.Value, error) {
			return map[string]schema.Value{"text": schema.Text(q.Payload["order"].Text + " refundable")}, nil
		}}),
		"payments": effects.Func("test/payments/v1", map[string]effects.ToolFunc{"refund": func(_ context.Context, q effects.Request) (map[string]schema.Value, error) {
			r.mu.Lock()
			r.calls = append(r.calls, q.Payload["order"].Text)
			r.mu.Unlock()
			return map[string]schema.Value{"text": schema.Text("refunded " + q.Payload["order"].Text)}, nil
		}}),
	}
}

var refundScript = []alantest.Proposal{
	alantest.Call("lookup", map[string]schema.Value{"order": schema.Text("A-17")}),
	alantest.Call("refund", map[string]schema.Value{"order": schema.Text("A-17")}),
	alantest.Finish("Refunded."),
}

type approvalStore struct {
	t    *testing.T
	path string
}

func newApprovalStore(t *testing.T) *approvalStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approvals.sqlite")
	s, err := runtime.Create(t.Context(), path, approvalProvision(t), runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	return &approvalStore{t: t, path: path}
}

// run opens a new owner, runs until nothing more can happen, and closes it.
func (a *approvalStore) run(adapters map[string]effects.Adapter) {
	a.t.Helper()
	s, err := runtime.Open(a.t.Context(), a.path, runtime.DefaultLimits())
	if err != nil {
		a.t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Run(a.t.Context(), runtime.RunOptions{MaxSteps: 1000, MaxDispatch: 50, Adapters: adapters}); err != nil {
		a.t.Fatal(err)
	}
}

func (a *approvalStore) admit(in runtime.Input) (runtime.AdmissionResult, error) {
	a.t.Helper()
	s, err := runtime.Open(a.t.Context(), a.path, runtime.DefaultLimits())
	if err != nil {
		a.t.Fatal(err)
	}
	defer s.Close()
	return s.AdmitInput(a.t.Context(), in)
}

func (a *approvalStore) snapshot() *runtime.ExecutionSnapshot {
	a.t.Helper()
	snap, err := runtime.InspectExecution(a.t.Context(), a.path, runtime.DefaultLimits())
	if err != nil {
		a.t.Fatal(err)
	}
	return snap
}

func (a *approvalStore) state() runtime.RunState {
	a.t.Helper()
	r, ok := a.snapshot().Run(approvalRun)
	if !ok {
		a.t.Fatal("run missing")
	}
	return r.RunState
}

// resultRows returns the transcript's result rows as "tool text note".
func resultRows(t *testing.T, state runtime.RunState) []string {
	t.Helper()
	rows, err := state.Projection.Data["transcript"].Records()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, row := range rows {
		if row["kind"].Text == "result" {
			out = append(out, strings.TrimSpace(row["tool"].Text+" "+row["text"].Text+" "+row[author.ToolLoopApprovalNote].Text))
		}
	}
	return out
}

func TestToolLoopApprovalWaitsAcrossRestartAndCallsOnce(t *testing.T) {
	a := newApprovalStore(t)
	tools := &refunds{}
	a.run(tools.adapters(refundScript...))
	if tools.n() != 0 {
		t.Fatal("refund ran before approval")
	}
	if a.state().Projection.Status != "open" {
		t.Fatalf("status %s", a.state().Projection.Status)
	}
	call, ok := author.PendingToolCall(a.snapshot(), approvalRun)
	if !ok || call.Turn != 1 || call.Tool != "refund" || call.Arguments["order"].Text != "A-17" || call.Proposal == "" {
		t.Fatalf("pending call %+v %v", call, ok)
	}
	// A new process with every adapter still waits: nothing is decided.
	a.run(tools.adapters(refundScript...))
	if tools.n() != 0 {
		t.Fatal("refund ran before approval")
	}
	res, err := a.admit(call.Decide(true, "ok by Dana"))
	if err != nil || !res.Accepted {
		t.Fatalf("admit %+v %v", res, err)
	}
	if _, ok := author.PendingToolCall(a.snapshot(), approvalRun); ok {
		t.Fatal("decided call still pending")
	}
	a.run(tools.adapters(refundScript...))
	state := a.state()
	if state.Projection.Status != "succeeded" || tools.n() != 1 {
		t.Fatalf("status %s refunds %d", state.Projection.Status, tools.n())
	}
	got := strings.Join(resultRows(t, state), "|")
	if got != "lookup A-17 refundable|refund refunded A-17 ok by Dana" {
		t.Fatalf("rows %q", got)
	}
	// The same decision again is the same admission; another is refused.
	if res, err = a.admit(call.Decide(true, "ok by Dana")); err != nil || !res.Accepted {
		t.Fatalf("repeat admission: %+v %v", res, err)
	}
	if _, err = a.admit(call.Decide(false, "no")); !errors.Is(err, runtime.ErrConflict) {
		t.Fatalf("changed decision: %v", err)
	}
	if _, err = runtime.Replay(t.Context(), a.path, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if tools.n() != 1 {
		t.Fatal("replay called the tool")
	}
}

func TestToolLoopApprovalDeniedReachesModel(t *testing.T) {
	a := newApprovalStore(t)
	tools := &refunds{}
	script := []alantest.Proposal{refundScript[0], refundScript[1], alantest.Finish("I could not refund it.")}
	model := alantest.Model(script...)
	adapters := tools.adapters()
	adapters["model"] = model
	a.run(adapters)
	call, ok := author.PendingToolCall(a.snapshot(), approvalRun)
	if !ok {
		t.Fatal("no pending call")
	}
	if _, err := a.admit(call.Decide(false, "over the limit")); err != nil {
		t.Fatal(err)
	}
	a.run(adapters)
	state := a.state()
	if state.Projection.Status != "succeeded" || tools.n() != 0 {
		t.Fatalf("status %s refunds %d", state.Projection.Status, tools.n())
	}
	if got := resultRows(t, state)[1]; got != "refund "+author.ToolLoopApprovalDenied+" over the limit" {
		t.Fatalf("row %q", got)
	}
	reqs := model.Requests()
	last := reqs[len(reqs)-1].Payload["transcript"]
	rows, _ := last.Records()
	if len(rows) != 4 || rows[3]["text"].Text != author.ToolLoopApprovalDenied || rows[3][author.ToolLoopApprovalNote].Text != "over the limit" {
		t.Fatalf("model did not see the denial: %+v", rows)
	}
}

func TestToolLoopApprovalForAnotherCallIsNotACall(t *testing.T) {
	a := newApprovalStore(t)
	tools := &refunds{}
	// The model proposes the refund at turns 1, 2 and 3.
	script := []alantest.Proposal{refundScript[0], refundScript[1], refundScript[1], refundScript[1], alantest.Finish("Refunded.")}
	a.run(tools.adapters(script...))
	first, ok := author.PendingToolCall(a.snapshot(), approvalRun)
	if !ok || first.Turn != 1 {
		t.Fatalf("pending %+v %v", first, ok)
	}
	// A decision written by hand for turn 3, ahead of its proposal, reaches
	// the turn-1 call first: it is used up there without a call.
	forged := author.ToolCall{Run: approvalRun, Proposal: "forged", Turn: 3, Tool: "refund"}
	if res, err := a.admit(forged.Decide(true, "forged")); err != nil || !res.Accepted {
		t.Fatalf("admit forged %+v %v", res, err)
	}
	a.run(tools.adapters(script...))
	second, ok := author.PendingToolCall(a.snapshot(), approvalRun)
	if !ok || second.Turn != 2 || second.Proposal == first.Proposal || tools.n() != 0 {
		t.Fatalf("second pending %+v %v refunds %d", second, ok, tools.n())
	}
	// The turn-1 decision, admitted late, reaches the turn-2 call: no call.
	if _, err := a.admit(first.Decide(true, "late")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.admit(first.Decide(false, "")); !errors.Is(err, runtime.ErrConflict) {
		t.Fatalf("changed decision: %v", err)
	}
	a.run(tools.adapters(script...))
	third, ok := author.PendingToolCall(a.snapshot(), approvalRun)
	if !ok || third.Turn != 3 || tools.n() != 0 {
		t.Fatalf("third pending %+v %v refunds %d", third, ok, tools.n())
	}
	// The real turn-3 decision has its own identity, so the forged one
	// cannot stand in for it.
	if res, err := a.admit(third.Decide(true, "approved")); err != nil || !res.Accepted {
		t.Fatalf("admit %+v %v", res, err)
	}
	a.run(tools.adapters(script...))
	state := a.state()
	got := strings.Join(resultRows(t, state), "|")
	want := "lookup A-17 refundable|refund " + author.ToolLoopApprovalMismatch + " forged|refund " + author.ToolLoopApprovalMismatch + " late|refund refunded A-17 approved"
	if state.Projection.Status != "succeeded" || tools.n() != 1 || got != want {
		t.Fatalf("status %s refunds %d rows %q", state.Projection.Status, tools.n(), got)
	}
	if _, err := runtime.Replay(t.Context(), a.path, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
}

func TestToolLoopApprovalRefusesMalformedDecision(t *testing.T) {
	a := newApprovalStore(t)
	for name, c := range map[string]author.ToolCall{
		"long note":         {Run: approvalRun, Proposal: "p1", Tool: "refund"},
		"tool with no gate": {Run: approvalRun, Proposal: "p2", Tool: "lookup"},
		"undeclared tool":   {Run: approvalRun, Proposal: "p3", Tool: "wire"},
		"other subject":     {Run: runtime.RunID{Subject: "elsewhere", Generation: 1}, Proposal: "p4", Tool: "refund"},
	} {
		note := ""
		if name == "long note" {
			note = strings.Repeat("x", 129)
		}
		if res, err := a.admit(c.Decide(true, note)); err == nil && res.Accepted {
			t.Fatalf("%s: admitted", name)
		}
	}
	if _, ok := author.PendingToolCall(a.snapshot(), approvalRun); ok {
		t.Fatal("pending call before any run")
	}
}

func TestToolLoopApprovalCheckRestarts(t *testing.T) {
	for _, approve := range []bool{true, false} {
		tools := &refunds{}
		var asked []string
		snap := alantest.CheckRestarts(t, alantest.Agent{
			Provision: approvalProvision(t),
			Adapters:  func() map[string]effects.Adapter { return tools.adapters(refundScript...) },
			Decide: func(c author.ToolCall) (bool, string) {
				asked = append(asked, c.Tool+" "+c.Arguments["order"].Text)
				return approve, "operator"
			},
		})
		r, _ := snap.Run(approvalRun)
		want := 0
		if approve {
			want = 2 // once in each of the two stores
		}
		if r.Projection.Status != "succeeded" || tools.n() != want || strings.Join(asked, ",") != "refund A-17,refund A-17" {
			t.Fatalf("approve=%v status %s refunds %d asked %v", approve, r.Projection.Status, tools.n(), asked)
		}
	}
}

func TestToolLoopApprovalDeclaration(t *testing.T) {
	o := approvalOptions()
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	port, ok := d.Ports["approval"]
	if !ok || !port.Local || port.Obligation != author.ToolLoopApprovalObligation || len(port.Receive) != 4 || strings.Join(port.Receive["tool"].Enum, ",") != "refund" {
		t.Fatalf("port %+v", d.Ports)
	}
	transcript, err := author.ToolLoopTranscript(o)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := transcript.Element[author.ToolLoopApprovalNote]; !ok || f.MaxBytes != o.TextBytes {
		t.Fatalf("note column %+v", transcript.Element)
	}
	// Without a gated tool there is no port and no note column.
	plain := approvalOptions()
	refund := plain.Tools["refund"]
	refund.Approval = false
	plain.Tools["refund"] = refund
	if d, err = author.ToolLoop(plain); err != nil || d.Ports != nil {
		t.Fatalf("plain loop ports %+v %v", d.Ports, err)
	}
	if transcript, _ = author.ToolLoopTranscript(plain); transcript.Element[author.ToolLoopApprovalNote].Kind != "" {
		t.Fatal("note column without approval")
	}
	// A loop with no gated tool compiles to the bytes it compiled to before
	// approvals existed, so its artifact ID is unchanged.
	a, err := author.Compile(mustLoop(t, loopOptions()))
	if err != nil || a.ID() != "488552c1c732ff4bbdc878b22add6e7f088f23a089fed9b616526c3e1ec32287" {
		t.Fatalf("plain loop artifact %s %v", a.ID(), err)
	}
	// The note column's name is reserved once a tool needs approval.
	clash := approvalOptions()
	clash.Tools["lookup"] = author.Tool{Capability: "shop", Input: schema.Record{author.ToolLoopApprovalNote: str(8)}, Output: schema.Record{"text": str(128)}}
	if _, err = author.ToolLoop(clash); err == nil {
		t.Fatal("argument named approval_note accepted")
	}
}

func mustLoop(t *testing.T, o author.ToolLoopOptions) author.Definition {
	t.Helper()
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
