package executor

import (
	"testing"
)

// Tamper cases that kill guard-removal mutants in validateMessaging (ALN-33).
// See lifecycle_replay_mutation_test.go for the method.

func rewriteAdmission(t *testing.T, s *Store, domain, transportID string, change func(*AdmissionDescriptor, *AdmissionResult)) {
	t.Helper()
	d, r, err := loadAdmission(t.Context(), s.conn, domain, transportID)
	if err != nil {
		t.Fatal(err)
	}
	change(&d, &r)
	res, err := s.conn.ExecContext(t.Context(), "UPDATE admissions SET descriptor=CAST(? AS BLOB), result=CAST(? AS BLOB) WHERE id=?", compositionJSON(d), compositionJSON(r), admissionKey(domain, transportID))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

// M2: a local input carries no terminal sequence. The observation derived
// from the admission does not include the field, so only the input-origin
// check sees a forged one.
func TestMessagingReplayRejectsInputTerminalSequence(t *testing.T) {
	s, path := messageStore(t, inputFixture(t))
	a, err := s.AdmitInput(t.Context(), Input{TransportID: "t1", LogicalID: "l1", Target: "receiver", Obligation: "work", Payload: map[string]Value{"number": Int(5)}})
	if err != nil || !a.Accepted {
		t.Fatal(a, err)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteAdmission(t, s, "input", "t1", func(d *AdmissionDescriptor, _ *AdmissionResult) { d.TerminalSequence = 3 })
	})
}

// M3 (denied-message check). A closed sender's message is refused with
// source_denied:source_closed. Rewriting the reason is refused. The guard is
// redundant for ordinary messages: bounds.valid, called in the same loop
// iteration, requires !Accepted and the same source_denied reason for a
// message whose source authorization was denied
// (inspection_causality_transport.go). Composition replies skip bounds.valid
// but their result must equal the retained composition reply, whose reason
// validateCompositionPrefix recomputes. This test pins the refusal.
func TestMessagingReplayRejectsChangedSourceDenial(t *testing.T) {
	p := Provision{}
	addProgram(t, &p, "sender", []Instruction{{Op: "emit", Effect: &Effect{Kind: "message", Target: Lit(Text("receiver")), Generation: Lit(Int(1)), Obligation: Lit(Text(""))}}, {Op: "end", Outcome: "succeeded"}}, map[string]Value{})
	addProgram(t, &p, "receiver", inputProgram(), map[string]Value{})
	s, path := messageStore(t, p)
	emitted, err := s.Commit(t.Context(), current(t, s, "sender").Authority(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Commit(t.Context(), emitted.Authority(), ""); err != nil {
		t.Fatal(err)
	}
	if r, err := s.DeliverMessage(t.Context(), `["sender",1,1,0]`, "denied"); err != nil || r.Reason != "source_denied:source_closed" {
		t.Fatal(r, err)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteAdmission(t, s, "message", "denied", func(_ *AdmissionDescriptor, r *AdmissionResult) { r.Reason = "route_denied" })
	})
}

// M5 (bound generation > 0). Binding an input to generation 0 is refused. The guard is redundant for a
// bound admission: the next check looks the bound run up among retained
// runs, and generations start at 1, so generation 0 is refused there as an
// unknown transport target generation. This test pins the refusal.
func TestMessagingReplayRejectsGenerationZeroBinding(t *testing.T) {
	s, path := messageStore(t, inputFixture(t))
	a, err := s.AdmitInput(t.Context(), Input{TransportID: "t1", LogicalID: "l1", Target: "receiver", Obligation: "work", Payload: map[string]Value{"number": Int(5)}})
	if err != nil || !a.Accepted {
		t.Fatal(a, err)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteAdmission(t, s, "input", "t1", func(_ *AdmissionDescriptor, r *AdmissionResult) { r.Bound.Generation = 0 })
	})
}

// M6 for a lifecycle settlement (the adapter case is in the integration
// file). The settled outcome of an accepted Retry is delivered to the
// requester; rewriting that admission's reason is refused.
func TestMessagingReplayRejectsLifecycleSettlementReason(t *testing.T) {
	s, path := messageStore(t, lifecycleFixture(t, []string{"Retry"}, false))
	if _, err := s.Commit(t.Context(), current(t, s, "worker").Authority(), ""); err != nil {
		t.Fatal(err)
	}
	request := committedRequest(t, s, "requester")
	if d := authorizedDecision(t, s, request); !d.Accepted {
		t.Fatal(d)
	}
	if r, err := s.SettleLifecycle(t.Context(), request.Intent.ID, "settle"); err != nil || !r.Accepted {
		t.Fatal(r, err)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteAdmission(t, s, "lifecycle", "settle", func(_ *AdmissionDescriptor, r *AdmissionResult) { r.Reason = "accepted" })
	})
}

// M7 (accepted admission generation). Readdressing an accepted input to
// another generation is refused. The guard is redundant: for ordinary
// transports bounds.valid, called earlier in the same iteration, accepts a
// generation mismatch only as a target_generation_changed refusal; settlement
// transports skip bounds.valid, but each settlement kind's descriptor is
// compared whole with the one its outcome derives. This test pins the refusal.
func TestMessagingReplayRejectsAddressedGeneration(t *testing.T) {
	s, path := messageStore(t, inputFixture(t))
	a, err := s.AdmitInput(t.Context(), Input{TransportID: "t1", LogicalID: "l1", Target: "receiver", Generation: 1, Obligation: "work", Payload: map[string]Value{"number": Int(5)}})
	if err != nil || !a.Accepted {
		t.Fatal(a, err)
	}
	lifecycleTamper(t, s, path, func() {
		rewriteAdmission(t, s, "input", "t1", func(d *AdmissionDescriptor, _ *AdmissionResult) { d.Generation = 2 })
	})
}
