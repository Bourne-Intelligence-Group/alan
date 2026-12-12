package executor

import (
	"errors"
	"testing"
)

// Tamper cases that kill guard-removal mutants in validateLifecycle (ALN-33).
// Each case edits one retained field of a genuine store so that exactly one
// guard explains the corruption, then requires Replay, InspectExecution and
// Open to refuse the store. Each comment names the mutant it kills; the full
// mutant table is in docs/replay-mutation.md.

func lifecycleTamper(t *testing.T, s *Store, path string, edit func()) {
	t.Helper()
	tamperRefused(t, s, path, edit, ErrCorrupt)
}

// tamperRefused requires Replay, InspectExecution and Open to refuse the
// edited store. With want nil any error counts as a refusal.
func tamperRefused(t *testing.T, s *Store, path string, edit func(), want error) {
	t.Helper()
	refused := func(err error) bool { return err != nil && (want == nil || errors.Is(err, want)) }
	if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("genuine store refused before tampering: %v", err)
	}
	edit()
	_, why := Replay(t.Context(), path, DefaultLimits())
	t.Logf("replay: %v", why)
	if _, err := Replay(t.Context(), path, DefaultLimits()); !refused(err) {
		t.Fatalf("replay accepted the tampered store: %v", err)
	}
	if cut, err := InspectExecution(t.Context(), path, DefaultLimits()); cut != nil || !refused(err) {
		t.Fatalf("inspection accepted the tampered store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if owner, err := Open(t.Context(), path, DefaultLimits()); err == nil {
		owner.Close()
		t.Fatal("Open accepted the tampered store")
	}
}

func rewriteLifecycleResult(t *testing.T, s *Store, id string, change func(*LifecycleResult)) {
	t.Helper()
	d, err := loadLifecycleResult(t.Context(), s.conn, id)
	if err != nil {
		t.Fatal(err)
	}
	change(&d)
	if _, err = s.conn.ExecContext(t.Context(), "UPDATE lifecycle_results SET result=CAST(? AS BLOB) WHERE id=?", compositionJSON(d), id); err != nil {
		t.Fatal(err)
	}
}

func reopenStore(t *testing.T, s *Store, path string) *Store {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return next
}

// L4: two denied decisions witness the same open target at sequence 0, the
// first at epoch 2 and the second at epoch 3. Lowering the second witness to
// epoch 1 stays inside the target's reduction prefix (the witness-epoch check
// passes) but goes back past the epoch the earlier decision already witnessed.
func TestLifecycleReplayRejectsWitnessEpochRegression(t *testing.T) {
	p := Provision{}
	emit := func() Instruction {
		return Instruction{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "lifecycle", Target: Lit(Text("worker")), Generation: Lit(Int(1)), Obligation: Lit(Text("obligation")), Payload: map[string]Operand{"operation": Lit(Text("CancelRun")), "revision": Lit(Int(1))}}}
	}
	addProgram(t, &p, "requester", []Instruction{emit(), emit(), {Op: "end", Outcome: "succeeded"}}, map[string]Value{})
	addProgram(t, &p, "worker", inputProgram(), map[string]Value{})
	// No lifecycle permission: each request is denied with the target's
	// before-state, and the worker stays open at sequence 0.
	s, path := messageStore(t, p)
	first := committedRequest(t, s, "requester")
	s = reopenStore(t, s, path)
	if d := authorizedDecision(t, s, first); d.Accepted || d.Before == nil || d.Before.Epoch != 2 {
		t.Fatalf("first decision %+v", d)
	}
	second := committedRequest(t, s, "requester")
	s = reopenStore(t, s, path)
	t.Cleanup(func() { s.Close() })
	if d := authorizedDecision(t, s, second); d.Accepted || d.Before == nil || d.Before.Epoch != 3 || d.Before.Sequence != 0 {
		t.Fatalf("second decision %+v", d)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteLifecycleResult(t, s, second.Intent.ID, func(d *LifecycleResult) {
			d.Before.Epoch = 1
			if d.After != nil {
				d.After.Epoch = 1
			}
		})
	})
}

// L6 and L7 share an accepted Retry followed by an accepted CancelRun of the
// successor. L6 changes the successor's retained origin descriptor; L7 changes
// the revision recorded on the successor's terminal obligation.
func retryThenCancel(t *testing.T) (*Store, string) {
	t.Helper()
	p := Provision{}
	emit := func(operation string, generation int64) Instruction {
		return Instruction{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "lifecycle", Target: Lit(Text("worker")), Generation: Lit(Int(generation)), Obligation: Lit(Text("obligation")), Payload: map[string]Operand{"operation": Lit(Text(operation)), "revision": Lit(Int(1))}}}
	}
	addProgram(t, &p, "requester", []Instruction{emit("Retry", 1), emit("CancelRun", 2), {Op: "end", Outcome: "succeeded"}}, map[string]Value{})
	addProgram(t, &p, "worker", []Instruction{{Op: "end", Outcome: "failed"}}, map[string]Value{"seed": Int(700)})
	for _, operation := range []string{"Retry", "CancelRun"} {
		p.Permissions = append(p.Permissions, Permission{Kind: "lifecycle", Source: "requester", Target: "worker", Operation: operation, Revision: 1})
	}
	s, path := messageStore(t, p)
	if _, err := s.Commit(t.Context(), current(t, s, "worker").Authority(), ""); err != nil {
		t.Fatal(err)
	}
	retry := authorizedDecision(t, s, committedRequest(t, s, "requester"))
	if !retry.Accepted || retry.Successor != 2 {
		t.Fatalf("retry %+v", retry)
	}
	cancel := authorizedDecision(t, s, committedRequest(t, s, "requester"))
	if !cancel.Accepted || cancel.After == nil || cancel.After.Run != (RunID{"worker", 2}) || cancel.After.Projection.Status != "cancelled" {
		t.Fatalf("cancel %+v", cancel)
	}
	return s, path
}

func TestLifecycleReplayRejectsChangedRetryOrigin(t *testing.T) {
	s, path := retryThenCancel(t)
	lifecycleTamper(t, s, path, func() {
		// Same JSON value, different retained bytes.
		r, err := s.conn.ExecContext(t.Context(), "UPDATE run_origins SET descriptor=CAST(' ' || CAST(descriptor AS TEXT) AS BLOB) WHERE subject='worker' AND generation=2 AND kind='retry'")
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	})
}

func TestLifecycleReplayRejectsTerminalObligationRevision(t *testing.T) {
	s, path := retryThenCancel(t)
	lifecycleTamper(t, s, path, func() {
		r, err := s.conn.ExecContext(t.Context(), "UPDATE terminal_obligations SET source_revision=source_revision+1 WHERE subject='worker' AND generation=2")
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	})
}

// L5 (closure sequence check). The worker reaches sequence 2 and is
// cancelled there, then a second CancelRun is answered already_terminal
// with the closed before-state. Moving that witness back to sequence 1 is refused. The
// closure guard is not the only check that refuses it: the earlier decision
// already set the run's last witnessed sequence to 2, and the before-state
// authority check refuses any later witness below it. A witness above it is
// impossible because the witness-epoch check bounds it by the closed run's
// sequence. This test pins the refusal; ALN-33 records the guard as redundant.
func TestLifecycleReplayRejectsWitnessAfterClosure(t *testing.T) {
	p := Provision{}
	emit := func() Instruction {
		return Instruction{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "lifecycle", Target: Lit(Text("worker")), Generation: Lit(Int(1)), Obligation: Lit(Text("obligation")), Payload: map[string]Operand{"operation": Lit(Text("CancelRun")), "revision": Lit(Int(1))}}}
	}
	addProgram(t, &p, "requester", []Instruction{emit(), emit(), {Op: "end", Outcome: "succeeded"}}, map[string]Value{})
	addProgram(t, &p, "worker", append([]Instruction{{Op: "set", Dst: "a", A: Lit(Int(1))}, {Op: "set", Dst: "b", A: Lit(Int(2))}}, inputProgram()...), map[string]Value{})
	p.Permissions = append(p.Permissions, Permission{Kind: "lifecycle", Source: "requester", Target: "worker", Operation: "CancelRun", Revision: 1})
	s, path := messageStore(t, p)
	for range 2 {
		if _, err := s.Commit(t.Context(), current(t, s, "worker").Authority(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if d := authorizedDecision(t, s, committedRequest(t, s, "requester")); !d.Accepted || d.After == nil || d.After.Projection.Status != "cancelled" || d.Before.Sequence != 2 {
		t.Fatalf("cancel %+v", d)
	}
	second := committedRequest(t, s, "requester")
	if d := authorizedDecision(t, s, second); d.Reason != "already_terminal" || d.Before == nil || d.Before.Sequence != 2 {
		t.Fatalf("second decision %+v", d)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteLifecycleResult(t, s, second.Intent.ID, func(d *LifecycleResult) {
			d.Before.Sequence = 1
			if d.After != nil {
				d.After.Sequence = 1
			}
		})
	})
}

// L3 (decision sequence). Lifecycle decisions are numbered 1, 2, ... in
// decision order. Renumbering the only decision to 5, in its column and in
// its retained result, is refused.
func TestLifecycleReplayRejectsDecisionSequenceGap(t *testing.T) {
	s, path := messageStore(t, lifecycleFixture(t, []string{"Retry"}, false))
	if _, err := s.Commit(t.Context(), current(t, s, "worker").Authority(), ""); err != nil {
		t.Fatal(err)
	}
	request := committedRequest(t, s, "requester")
	if d := authorizedDecision(t, s, request); !d.Accepted || d.DecisionSequence != 1 {
		t.Fatal(d)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteLifecycleResult(t, s, request.Intent.ID, func(d *LifecycleResult) { d.DecisionSequence = 5 })
		if _, err := s.conn.ExecContext(t.Context(), "UPDATE lifecycle_results SET decision_sequence=5 WHERE id=?", request.Intent.ID); err != nil {
			t.Fatal(err)
		}
	})
}
