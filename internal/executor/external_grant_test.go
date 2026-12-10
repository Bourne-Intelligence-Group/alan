package executor

import (
	"sync/atomic"
	"testing"
)

// TestExternalWithoutApplyGrantIsDeniedBeforeContact pins the static
// external apply-grant check on a store without request authority. Every
// other external fixture adds the grant, and request-authority stores
// overwrite the attempt's decision, so without this test the check in
// prepareExternal can be removed with no test failing
// (test-effectiveness TE-20261210-1, mutant M02).
func TestExternalWithoutApplyGrantIsDeniedBeforeContact(t *testing.T) {
	var contacts atomic.Int64
	server := dispatchReceiptServer(t, &contacts)
	p := externalProvision(t, server.URL, "idempotent")
	p.Permissions = nil
	s, path := messageStore(t, p)
	if enabled, err := requestAuthorityEnabled(t.Context(), s.conn); err != nil || enabled {
		t.Fatalf("fixture must not use request authority: enabled=%v err=%v", enabled, err)
	}
	report, err := s.Run(t.Context(), RunOptions{MaxSteps: 100, MaxDispatch: 100})
	if err != nil {
		t.Fatal(err)
	}
	if contacts.Load() != 0 {
		t.Fatalf("ungranted external effect reached the endpoint %d times", contacts.Load())
	}
	if len(report.UnresolvedIntents) != 0 {
		t.Fatalf("denied effect left unresolved intents: %+v", report.UnresolvedIntents)
	}
	var id string
	if err = s.conn.QueryRowContext(t.Context(), "SELECT intent_id FROM external_attempts").Scan(&id); err != nil {
		t.Fatalf("expected exactly one durable external attempt: %v", err)
	}
	a, err := loadExternalAttempt(t.Context(), s.conn, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.Allowed || a.Reason != "grant_denied" {
		t.Fatalf("attempt allowed=%v reason=%q, want denied with grant_denied", a.Allowed, a.Reason)
	}
	if count(t, s, "external_receipts") != 0 {
		t.Fatal("denied effect recorded a receipt")
	}
	s.Close()
	if _, err = Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("replay rejected a correctly denied external effect: %v", err)
	}
}
