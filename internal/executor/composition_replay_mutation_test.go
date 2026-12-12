package executor

import (
	"path/filepath"
	"testing"
)

// Tamper cases that kill guard-removal mutants in validateCompositionPrefix
// (ALN-33). See lifecycle_replay_mutation_test.go for the method.

// localCompositionStore adds a second composition root whose member makes
// two local steps, so its execution facts are consecutive and the last fact
// of the prefix is one that no other table references.
func localCompositionStore(t *testing.T) (*Store, string) {
	t.Helper()
	p, profile := invocationFixture(t, "succeeded", 1)
	addProgram(t, &p, "local", []Instruction{{Op: "set", Dst: "a", A: Lit(Int(1))}, {Op: "set", Dst: "b", A: Lit(Int(2))}, {Op: "end", Outcome: "succeeded"}}, map[string]Value{})
	local := RunID{"local", 1}
	profile.Roots = append(profile.Roots, compositionRoot{Run: local, Members: []RunID{local}, Limits: compositionLimits{MaxInvocations: 1, MaxCreatedRuns: 1, MaxDepth: 1, MaxEffects: 1, MaxInFlight: 1}})
	path := filepath.Join(t.TempDir(), "composition.sqlite")
	s, err := createInvocationStore(t.Context(), path, p, profile, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for range 2 {
		if _, err := s.Commit(t.Context(), current(t, s, "local").Authority(), ""); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.conn.QueryRowContext(t.Context(), "SELECT count(*) FROM composition_facts WHERE kind='execution'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("execution facts %d %v", n, err)
	}
	return s, path
}

// C1: the retained facts must be exactly the expected set. Dropping the
// final fact leaves the decision orders contiguous, so the per-fact identity
// and order check passes; only the count shows the missing fact.
func TestCompositionReplayRejectsMissingFinalFact(t *testing.T) {
	s, path := localCompositionStore(t)
	lifecycleTamper(t, s, path, func() {
		r, err := s.conn.ExecContext(t.Context(), "DELETE FROM composition_facts WHERE decision_order=2")
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	})
}

// C3: the two execution facts of one run swap decision orders. Each fact
// still equals its expected evidence (orders are not part of that
// comparison), so only the sequence-continuity check refuses the swap. The
// rows' retained Order fields are rewritten to match.
func TestCompositionReplayRejectsSwappedExecutionFacts(t *testing.T) {
	s, path := localCompositionStore(t)
	lifecycleTamper(t, s, path, func() {
		for _, q := range []string{"UPDATE composition_facts SET decision_order=1000 WHERE decision_order=1",
			"UPDATE composition_facts SET decision_order=1 WHERE decision_order=2",
			"UPDATE composition_facts SET decision_order=2 WHERE decision_order=1000",
			"UPDATE composition_facts SET descriptor=CAST(json_set(CAST(descriptor AS TEXT),'$.Order',decision_order) AS BLOB)"} {
			if _, err := s.conn.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// C5 (authorization reason). An allowed authorization in the composition
// prefix must carry reason "authorized". Rewriting the retained reason is
// refused.
func TestCompositionReplayRejectsAuthorizationReason(t *testing.T) {
	p, profile := invocationFixture(t, "succeeded", 1)
	path := filepath.Join(t.TempDir(), "composition.sqlite")
	s, err := createInvocationStore(t.Context(), path, p, profile, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a := invokeOnce(t, s)
	if !a.Accepted {
		t.Fatal("invocation refused")
	}
	id := identity("authorization", a.Invocation.OperationID)
	auth, err := loadAuthorization(t.Context(), s.conn, a.Invocation.OperationID)
	if err != nil || !auth.Allowed || auth.Reason != "authorized" {
		t.Fatal(auth, err)
	}
	lifecycleTamper(t, s, path, func() {
		auth.Reason = "granted"
		if _, err := s.conn.ExecContext(t.Context(), "UPDATE attempts SET result=CAST(? AS BLOB) WHERE id=?", compositionJSON(auth), id); err != nil {
			t.Fatal(err)
		}
	})
}
