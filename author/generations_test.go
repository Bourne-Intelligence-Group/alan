package author_test

// Phase 4G decisions A1 and A2 on the research executor (ALN-66, ported from alan-research ALN-65). The model
// rows R1-R3 are in alan-research research/supervisedwait/retry_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func intField() schema.Field { return schema.Field{Kind: "int"} }

// generationApp provisions two levels of supervision: a raw supervisor S
// that may retry P once, and a requester P that itself supervises its worker
// W (observe-only). Before Phase 4G a retried supervisor could not reach its
// own workers, which is the one-level limit in docs/supervision.md. P sends one request, then reads a local decision: on
// false it fails, on true it waits for the reply and outputs the generation
// the reply says it answers. W serves two requests and replies to each
// request's source generation.
func generationApp(t *testing.T, follow bool) (string, runtime.Provision) {
	t.Helper()
	p := author.Definition{
		Name:       "requester",
		Outputs:    schema.Record{"got": intField()},
		Supervises: map[string]author.Supervision{"worker": {Worker: "W", Obligation: "worker_done"}},
		Ports: map[string]author.Port{
			"req":    {Peer: "W", Obligation: "ask", Send: schema.Record{"n": intField()}},
			"reply":  {Peer: "W", Obligation: "answer", Receive: schema.Record{"for": intField()}},
			"decide": {Peer: "local", Obligation: "decide", Receive: schema.Record{"ok": {Kind: "bool"}}, Local: true},
		},
		Steps: []author.Step{
			author.Send("req", map[string]author.Expr{"n": author.Integer(7)}),
			author.Receive("decide", map[string]string{"ok": "ok"}),
			author.IfEqual(author.Var("ok"), author.Boolean(true),
				[]author.Step{author.Receive("reply", map[string]string{"for": "got"}), author.Success()},
				[]author.Step{author.Failure()}),
		},
	}
	serve := func(g string) []author.Step {
		if follow {
			return []author.Step{
				author.Receive("req", map[string]string{"n": "n", author.SourceGeneration: g}),
				author.SendTo("reply", author.Var(g), map[string]author.Expr{"for": author.Var(g)}),
			}
		}
		return []author.Step{
			author.Receive("req", map[string]string{"n": "n"}),
			author.Send("reply", map[string]author.Expr{"for": author.Integer(1)}),
		}
	}
	w := author.Definition{
		Name: "worker",
		Ports: map[string]author.Port{
			"req":   {Peer: "P", Obligation: "ask", Receive: schema.Record{"n": intField()}},
			"reply": {Peer: "P", Obligation: "answer", Send: schema.Record{"for": intField()}},
		},
		Steps:             append(append(serve("g1"), serve("g2")...), author.Success()),
		FollowGenerations: follow,
	}
	pa, err := author.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	wa, err := author.Compile(w)
	if err != nil {
		t.Fatal(err)
	}
	prov, err := author.Application{"P": {Artifact: pa}, "W": {Artifact: wa}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	retry := executor.Instruction{Op: "emit", Dst: "pending", Effect: &executor.Effect{Kind: "lifecycle", Target: executor.Lit(executor.Text("P")), Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text("supervise")), Payload: map[string]executor.Operand{"operation": executor.Lit(executor.Text("Retry")), "revision": executor.Lit(executor.Int(1))}}}
	raw, id, err := executor.EncodeProgram(executor.Program{Semantics: executor.SemanticVersion, Code: []executor.Instruction{retry, {Op: "end", Outcome: "succeeded"}}})
	if err != nil {
		t.Fatal(err)
	}
	prov.Programs = append(prov.Programs, runtime.Artifact{ID: id, Semantics: executor.SemanticVersion, Bytes: raw})
	prov.Subjects = append(prov.Subjects, runtime.Subject{ID: "S", Generation: 1, Owner: "owner:S", Revision: 1})
	prov.Runs = append(prov.Runs, runtime.InitialRun{ID: runtime.RunID{Subject: "S", Generation: 1}, ProgramID: id, Projection: runtime.Projection{Status: "open", Data: map[string]schema.Value{}}})
	prov.Permissions = append(prov.Permissions, runtime.Permission{Kind: "lifecycle", Source: "S", Target: "P", Operation: "Retry", Revision: 1})
	return filepath.Join(t.TempDir(), "generations.sqlite"), prov
}

type stepper struct {
	t *testing.T
	s *runtime.Store
}

func (x stepper) step(run runtime.RunID, selected string) runtime.RunState {
	x.t.Helper()
	cur, err := x.s.Snapshot(x.t.Context(), run)
	if err != nil {
		x.t.Fatal(err)
	}
	next, err := x.s.Commit(x.t.Context(), cur.Authority(), selected)
	if err != nil {
		x.t.Fatalf("commit %v: %v", run, err)
	}
	return next
}

func (x stepper) deliver(intent string) runtime.AdmissionResult {
	x.t.Helper()
	if auth, err := x.s.AuthorizeIntent(x.t.Context(), intent); err != nil || !auth.Allowed {
		x.t.Fatalf("authorize %s: %+v %v", intent, auth, err)
	}
	r, err := x.s.DeliverMessage(x.t.Context(), intent, "transport:"+intent)
	if err != nil {
		x.t.Fatalf("deliver %s: %v", intent, err)
	}
	return r
}

func (x stepper) decide(run runtime.RunID, ok bool) string {
	x.t.Helper()
	r, err := x.s.AdmitInput(x.t.Context(), runtime.Input{TransportID: "decide:" + run.Subject + string(rune('0'+run.Generation)), LogicalID: "decide:" + string(rune('0'+run.Generation)), Target: run.Subject, Generation: run.Generation, Obligation: "decide", Payload: map[string]schema.Value{"ok": schema.Bool(ok)}})
	if err != nil || !r.Accepted {
		x.t.Fatalf("decide %v: %+v %v", run, r, err)
	}
	return r.ObservationID
}

func intentID(subject string, generation, seq int64) string {
	raw, _ := json.Marshal([]any{subject, generation, seq, 0})
	return string(raw)
}

// The schedule of model row R2: P1 sends and fails, S retries P, P2 sends,
// and W takes P1's request first. Under A1 and A2 the reply to P1's request
// goes to generation 1, which has been replaced, so it is refused; P2 receives only
// the reply to its own request. Without FollowGenerations W cannot even admit
// P2's request.
func TestFollowGenerationsReplyGoesToRequestSource(t *testing.T) {
	path, prov := generationApp(t, true)
	s, err := runtime.Create(t.Context(), path, prov, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x := stepper{t, s}
	p1, p2, w := runtime.RunID{Subject: "P", Generation: 1}, runtime.RunID{Subject: "P", Generation: 2}, runtime.RunID{Subject: "W", Generation: 1}

	x.step(p1, "") // send request 1
	first := x.deliver(intentID("P", 1, 1))
	x.step(p1, x.decide(p1, false))
	x.step(p1, "") // branch
	if st := x.step(p1, ""); st.Projection.Status != "failed" {
		t.Fatalf("P1 status %s", st.Projection.Status)
	}
	retry := x.step(runtime.RunID{Subject: "S", Generation: 1}, "")
	request, err := s.LoadLifecycleRequest(t.Context(), retry.Projection.Data["pending"].Text)
	if err != nil {
		t.Fatal(err)
	}
	if auth, err := s.AuthorizeIntent(t.Context(), request.Intent.ID); err != nil || !auth.Allowed {
		t.Fatalf("retry authorization %+v %v", auth, err)
	}
	if result, err := s.DecideLifecycle(t.Context(), request); err != nil || !result.Accepted || result.Successor != 2 {
		t.Fatalf("retry %+v %v", result, err)
	}
	x.step(p2, "") // send request 2
	second := x.deliver(intentID("P", 2, 1))
	if !first.Accepted || !second.Accepted {
		t.Fatalf("requests not admitted: %+v %+v", first, second)
	}

	// W serves P1's request first and replies to its source, generation 1.
	if st := x.step(w, first.ObservationID); st.Projection.Data["g1"] != executor.Int(1) {
		t.Fatalf("bound generation %+v", st.Projection.Data)
	}
	x.step(w, "")
	stale := x.deliver(intentID("W", 1, 2))
	// Generation 1 has been replaced by 2, so the runtime refuses the reply
	// with target_generation_changed: a known refusal, never a redirect.
	if stale.Accepted || stale.Reason != "target_generation_changed" {
		t.Fatalf("reply to the closed generation: %+v", stale)
	}
	x.step(w, second.ObservationID)
	x.step(w, "")
	answer := x.deliver(intentID("W", 1, 4))
	if !answer.Accepted || answer.Bound == nil || *answer.Bound != p2 {
		t.Fatalf("reply to generation 2: %+v", answer)
	}
	x.step(p2, x.decide(p2, true))
	x.step(p2, "") // branch
	x.step(p2, answer.ObservationID)
	final := x.step(p2, "")
	if final.Projection.Status != "succeeded" || final.Projection.Data["got"] != executor.Int(2) {
		t.Fatalf("P2 consumed %+v", final.Projection)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Replay(context.Background(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

// Without FollowGenerations (alan/1h/v1 and earlier) the worker admits only
// generation 1 of its peer, so the retried requester is never answered (R1).
func TestWithoutFollowGenerationsRetriedPeerIsRefused(t *testing.T) {
	path, prov := generationApp(t, false)
	s, err := runtime.Create(t.Context(), path, prov, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x := stepper{t, s}
	p1, p2 := runtime.RunID{Subject: "P", Generation: 1}, runtime.RunID{Subject: "P", Generation: 2}
	x.step(p1, "")
	x.step(p1, x.decide(p1, false))
	x.step(p1, "")
	x.step(p1, "")
	retry := x.step(runtime.RunID{Subject: "S", Generation: 1}, "")
	request, err := s.LoadLifecycleRequest(t.Context(), retry.Projection.Data["pending"].Text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AuthorizeIntent(t.Context(), request.Intent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DecideLifecycle(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	x.step(p2, "")
	if r := x.deliver(intentID("P", 2, 1)); r.Accepted {
		t.Fatalf("1g worker admitted a later generation: %+v", r)
	}
}

// Binding a source generation or addressing a chosen generation needs
// FollowGenerations, and FollowGenerations compiles to alan/1j/v1.
func TestFollowGenerationsCompilation(t *testing.T) {
	port := map[string]author.Port{"req": {Peer: "P", Obligation: "ask", Receive: schema.Record{"n": intField()}}, "reply": {Peer: "P", Obligation: "answer", Send: schema.Record{"for": intField()}}}
	steps := []author.Step{
		author.Receive("req", map[string]string{"n": "n", author.SourceGeneration: "g"}),
		author.SendTo("reply", author.Var("g"), map[string]author.Expr{"for": author.Var("n")}),
		author.Success(),
	}
	if _, err := author.Compile(author.Definition{Name: "w", Ports: port, Steps: steps}); err == nil {
		t.Fatal("source generation compiled without FollowGenerations")
	}
	a, err := author.Compile(author.Definition{Name: "w", Ports: port, Steps: steps, FollowGenerations: true})
	if err != nil {
		t.Fatal(err)
	}
	var p executor.Program
	if err = json.Unmarshal(a.Bytes(), &p); err != nil || p.Semantics != author.GenerationSemanticVersion || p.Author.Compiler != executor.GenerationCompilerVersion {
		t.Fatalf("semantics %q compiler %q err %v", p.Semantics, p.Author.Compiler, err)
	}
	bad := []author.Step{
		author.Receive("req", map[string]string{"n": "n"}),
		author.SendTo("reply", author.String("two"), map[string]author.Expr{"for": author.Var("n")}),
		author.Success(),
	}
	if _, err = author.Compile(author.Definition{Name: "w", Ports: port, Steps: bad, FollowGenerations: true}); err == nil {
		t.Fatal("string generation compiled")
	}
	// Supervision and generation-following combine under alan/1j/v1.
	sup := author.Definition{Name: "w", Ports: port, Steps: steps, FollowGenerations: true, Supervises: map[string]author.Supervision{"peer": {Worker: "P", Obligation: "done"}}}
	if a, err = author.Compile(sup); err != nil {
		t.Fatal(err)
	}
	p = executor.Program{}
	if err = json.Unmarshal(a.Bytes(), &p); err != nil || p.Semantics != author.GenerationSemanticVersion || len(p.Author.Supervises) != 1 {
		t.Fatalf("supervising follower %q %+v %v", p.Semantics, p.Author, err)
	}
	// The runtime checks the binding itself: a raw alan/1d/v1 program may not bind it.
	raw := executor.Program{Semantics: executor.SemanticVersion, Code: []executor.Instruction{
		{Op: "receive", Match: &executor.Match{Kind: "message", Provenance: "ordinary-message", Source: executor.Lit(executor.Text("P")), Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text("ask")), Operation: executor.Lit(executor.Text(""))}, Bind: map[string]string{author.SourceGeneration: "g"}},
		{Op: "end", Outcome: "succeeded"},
	}}
	if _, _, err = executor.EncodeProgram(raw); !errors.Is(err, executor.ErrVersion) {
		t.Fatalf("raw program binding the source generation: %v", err)
	}
}
