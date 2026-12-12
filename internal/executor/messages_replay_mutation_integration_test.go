//go:build integration

package executor

import (
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// Adapter-backed tamper cases for validateMessaging (ALN-33). They use the
// integration-tagged adapter fixture in adapters_test.go.

func settledAdapterStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	p := Provision{}
	addAdapterProgram(t, &p, "agent", true)
	addProgram(t, &p, "receiver", inputProgram(), map[string]Value{})
	p.Permissions = append(p.Permissions, Permission{Kind: "input", Source: "local", Target: "receiver", Operation: "input", Obligation: "work"})
	s, path := messageStore(t, p)
	next, err := s.Commit(t.Context(), current(t, s, "agent").Authority(), "")
	if err != nil {
		t.Fatal(err)
	}
	id := next.Projection.Data["pending"].Text
	if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, MaxInFlight: 1, Adapters: map[string]effects.Adapter{"model": callbackAdapter{}}}); err != nil {
		t.Fatal(err)
	}
	if count(t, s, "settlements") != 1 {
		t.Fatal("adapter result was not settled")
	}
	return s, path, id
}

// M4: an accepted adapter admission needs exactly one settlement that
// delivered its observation. A settlement pointing at another observation
// is refused. (The settlement ID is a primary key, so the count is 0 or 1.)
// The mutated guard is in the adapter branch only, and it is redundant there:
// validateAdapterAdmissions (adapters.go) requires the settlement row to link
// exactly the derived observation and refuses this with "adapter settlement
// binding". This test pins the refusal.
func TestMessagingReplayRejectsAdapterAdmissionWithoutSettlement(t *testing.T) {
	s, path, id := settledAdapterStore(t)
	other, err := s.AdmitInput(t.Context(), Input{TransportID: "t1", LogicalID: "l1", Target: "receiver", Obligation: "work", Payload: map[string]Value{"number": Int(5)}})
	if err != nil || !other.Accepted {
		t.Fatal(other, err)
	}
	lifecycleTamper(t, s, path, func() {
		if _, err := s.conn.ExecContext(t.Context(), "UPDATE settlements SET observation_id=? WHERE id=?", other.ObservationID, identity("adapter-outcome", id)); err != nil {
			t.Fatal(err)
		}
	})
}

// M6: a settlement transport is always accepted with reason "settled". For an
// adapter transport validateAdapterAdmissions also derives the whole
// admission result, so this case passes under the mutant; the lifecycle case
// in messages_replay_mutation_test.go kills it.
func TestMessagingReplayRejectsSettlementReason(t *testing.T) {
	s, path, id := settledAdapterStore(t)
	lifecycleTamper(t, s, path, func() {
		rewriteAdmission(t, s, "adapter", identity("adapter-delivery", id), func(_ *AdmissionDescriptor, r *AdmissionResult) { r.Reason = "accepted" })
	})
}
