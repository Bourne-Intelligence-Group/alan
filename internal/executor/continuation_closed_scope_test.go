//go:build integration

package executor

import (
	"errors"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// TestContinuationApprovalRefusedAfterScopeClosed pins that ApproveContinuation
// returns ErrClosed, and admits nothing, once the target's composition scope
// has closed (test-effectiveness TE-20261210-2). Before this test no schedule
// returned ErrClosed from ApproveContinuation.
//
// The audit's mutant M11b removes only the compositionScopeClosed half of the
// guard. On provisions that pass validateContinuationSlots it is equivalent:
// a continuation target is the run and sole member of its own root, is never
// an invoked child, and every way its scope closes (the root run leaving
// "open", a freeze from a member's terminal transition, or a retirement
// closure, which cancels the run) also leaves the target non-open. This test
// shows the retirement case: the scope is closed and the target is cancelled.
func TestContinuationApprovalRefusedAfterScopeClosed(t *testing.T) {
	p, slot := continuationProvision(t, false)
	addRetirementController(t, &p, []string{"RetireSubject"})
	p.Permissions = append(p.Permissions, Permission{Kind: "lifecycle", Source: "retirement-controller", Target: slot.Target.Subject, Operation: "RetireSubject", Revision: 1})
	for _, r := range p.Runs {
		p.Composition.Roots = append(p.Composition.Roots, ResourceRoot{Run: r.ID, Members: []RunID{r.ID}, Capabilities: []string{"model"}, Limits: ResourceLimits{MaxEffects: 1, MaxInFlight: 1}})
	}
	s, path := messageStore(t, p)
	defer s.Close()
	ctx, l := t.Context(), DefaultLimits()
	options := RunOptions{MaxSteps: 30, MaxDispatch: 30, Adapters: map[string]effects.Adapter{"model": callbackAdapter{}}}
	if _, err := s.Run(ctx, options); err != nil {
		t.Fatal(err)
	}
	cut, err := InspectExecution(ctx, path, l)
	if err != nil {
		t.Fatal(err)
	}
	basis, err := cut.ContinuationBasis(slot.Target)
	if err != nil {
		t.Fatal(err)
	}

	controller := RunID{"retirement-controller", 1}
	input, err := s.AdmitInput(ctx, Input{TransportID: "retire-target", LogicalID: "retire-target", Target: controller.Subject, Generation: 1, Obligation: "control", Payload: map[string]Value{"target": Text(slot.Target.Subject)}})
	if err != nil || !input.Accepted {
		t.Fatal(input, err)
	}
	retirementStep(t, s, controller, input.ObservationID)
	decision := authorizedDecision(t, s, committedRequest(t, s, controller.Subject))
	if !decision.Accepted || !decision.After.Retired {
		t.Fatalf("fixture: retirement not accepted: %+v", decision)
	}

	if got := current(t, s, slot.Target.Subject).Projection.Status; got != "cancelled" {
		t.Fatalf("fixture: target run %s after retirement, want cancelled", got)
	}
	closed, err := compositionScopeClosed(ctx, s.conn, slot.Target)
	if err != nil || !closed {
		t.Fatalf("fixture: scope closed=%v err=%v, want closed", closed, err)
	}
	before := count(t, s, "admissions")
	if _, err = s.ApproveContinuation(ctx, basis, "fresh"); !errors.Is(err, ErrClosed) {
		t.Fatalf("approval into a closed scope: err=%v, want ErrClosed", err)
	}
	if after := count(t, s, "admissions"); after != before {
		t.Fatalf("refused approval wrote %d admission rows", after-before)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = Replay(ctx, path, l); err != nil {
		t.Fatalf("replay after refused approval: %v", err)
	}
}
