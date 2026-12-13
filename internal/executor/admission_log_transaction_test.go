package executor

// Ported from alan-research internal/executor/admission_log_transaction_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

// Phase 2E Task 3: the remaining record kinds (retry run, format) and the F6
// transaction tests.
//
// F6 requires that no crash cut separates a covered insert from its log
// record and head advance. All three are statements in one SQLite
// transaction, so the cut tests abort that transaction at the two points
// between them:
//   - "record": the log record's insert fails (a trigger after the covered
//     insert raises an abort on admission_log);
//   - "head": the record is written, but the head advance fails.
// Each must leave neither the covered row nor the record, and the store must
// replay. These are in-process aborts. A process or power cut relies on
// SQLite's atomic commit under the existing WAL/FULL contract, which this
// phase does not re-test (00-contract.md, "Not claimed").

import (
	"errors"
	"strings"
	"testing"
)

func admissionLength(t *testing.T, s *Store) int64 {
	t.Helper()
	var n int64
	if err := s.conn.QueryRowContext(t.Context(), "SELECT length FROM admission_head").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func recordCount(t *testing.T, s *Store, kind string) int {
	t.Helper()
	var n int
	if err := s.conn.QueryRowContext(t.Context(), "SELECT count(*) FROM admission_log WHERE kind=?", kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var admissionCuts = map[string]string{
	"record": "CREATE TEMP TRIGGER phase2e_cut BEFORE INSERT ON main.admission_log BEGIN SELECT RAISE(ABORT,'injected cut before record'); END",
	"head":   "CREATE TEMP TRIGGER phase2e_cut BEFORE UPDATE ON main.admission_head BEGIN SELECT RAISE(ABORT,'injected cut before head'); END",
}

// withCut runs op with the cut installed on the store's pinned connection,
// then removes it. It requires op to fail with the injected abort.
func withCut(t *testing.T, s *Store, cut string, op func() error) {
	t.Helper()
	if _, err := s.conn.ExecContext(t.Context(), admissionCuts[cut]); err != nil {
		t.Fatal(err)
	}
	err := op()
	if _, e := s.conn.ExecContext(t.Context(), "DROP TRIGGER temp.phase2e_cut"); e != nil {
		t.Fatal(e)
	}
	if err == nil || !strings.Contains(err.Error(), "injected cut") {
		t.Fatalf("operation under cut %q returned %v, want the injected abort", cut, err)
	}
}

func TestAdmissionLogCutObservationAndCommit(t *testing.T) {
	for cut := range admissionCuts {
		t.Run(cut, func(t *testing.T) {
			p, _ := tamperProvision(t)
			s, path := newDigestStore(t, p)
			length := admissionLength(t, s)
			withCut(t, s, cut, func() error { return s.recordObservation(t.Context(), tamperObservation("selected", 8)) })
			if count(t, s, "observations") != 0 || admissionLength(t, s) != length {
				t.Fatal("observation insert survived the cut")
			}
			if err := s.recordObservation(t.Context(), tamperObservation("selected", 8)); err != nil {
				t.Fatal(err)
			}
			length = admissionLength(t, s)
			withCut(t, s, cut, func() error {
				_, err := s.Commit(t.Context(), state(t, s).Authority(), "selected")
				return err
			})
			if count(t, s, "history") != 0 || admissionLength(t, s) != length || state(t, s).Sequence != 0 {
				t.Fatal("commit survived the cut")
			}
			replayOK(t, path)
		})
	}
}

func TestAdmissionLogCutInvocationBindingAndMembers(t *testing.T) {
	for cut := range admissionCuts {
		t.Run(cut, func(t *testing.T) {
			path := t.TempDir() + "/inv.sqlite"
			s := digestInvocationStore(t, path)
			r, err := s.Commit(t.Context(), current(t, s, "root").Authority(), "")
			if err != nil {
				t.Fatal(err)
			}
			runs, length := count(t, s, "runs"), admissionLength(t, s)
			withCut(t, s, cut, func() error {
				_, err := s.AdmitInvocation(t.Context(), r.Projection.Data["pending"].Text)
				return err
			})
			if count(t, s, "composition_bindings") != 0 || count(t, s, "runs") != runs || admissionLength(t, s) != length {
				t.Fatal("invocation admission survived the cut")
			}
			replayOK(t, path)
			a, err := s.AdmitInvocation(t.Context(), r.Projection.Data["pending"].Text)
			if err != nil || !a.Accepted {
				t.Fatalf("admission after the cut: %+v %v", a, err)
			}
			if recordCount(t, s, "binding") != 1 || recordCount(t, s, "run") != count(t, s, "runs") {
				t.Fatalf("binding records %d, run records %d for %d runs", recordCount(t, s, "binding"), recordCount(t, s, "run"), count(t, s, "runs"))
			}
			replayOK(t, path)
		})
	}
}

func digestLifecycleStore(t *testing.T) (*Store, string) {
	t.Helper()
	p := lifecycleFixture(t, []string{"Retry"}, false)
	s, path := loggedMessageStore(t, p)
	requireAdmissionFormat(t, s.conn, ordinaryLogSchema, ordinaryLineage)
	if _, err := s.Commit(t.Context(), current(t, s, "worker").Authority(), ""); err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestAdmissionLogRetryRunRecorded(t *testing.T) {
	s, path := digestLifecycleStore(t)
	request := committedRequest(t, s, "requester")
	if result := authorizedDecision(t, s, request); !result.Accepted || result.Successor != 2 {
		t.Fatalf("retry not accepted: %+v", result)
	}
	positionOf(t, s.conn, "run", refJSON(t, "worker", 2))
	replayOK(t, path)
	// The retry run's binding is logged like any other run's (E2 rebinding).
	execOne(t, s, `UPDATE runs SET initial=CAST(replace(CAST(initial AS TEXT),'"Number":700','"Number":701') AS BLOB) WHERE subject='worker' AND generation=2`)
	requireAdmissionFailure(t, path, "worker")
}

func TestAdmissionLogCutRetryRun(t *testing.T) {
	for cut := range admissionCuts {
		t.Run(cut, func(t *testing.T) {
			s, path := digestLifecycleStore(t)
			request := committedRequest(t, s, "requester")
			auth, err := s.AuthorizeIntent(t.Context(), request.Intent.ID)
			if err != nil || !auth.Allowed {
				t.Fatalf("authorization %+v %v", auth, err)
			}
			runs, length := count(t, s, "runs"), admissionLength(t, s)
			withCut(t, s, cut, func() error {
				_, err := s.DecideLifecycle(t.Context(), request)
				return err
			})
			if count(t, s, "runs") != runs || admissionLength(t, s) != length {
				t.Fatal("retry run survived the cut")
			}
			replayOK(t, path)
		})
	}
}

func digestReceiptStore(t *testing.T) (*Store, string, ExternalAttempt, func() error) {
	t.Helper()
	p := externalProvision(t, "http://127.0.0.1:1", "idempotent")
	s, path := loggedMessageStore(t, p)
	requireAdmissionFormat(t, s.conn, ordinaryLogSchema, ordinaryLineage)
	r, err := s.Commit(t.Context(), current(t, s, "client").Authority(), "")
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := s.prepareExternal(t.Context(), r.Projection.Data["pending"].Text)
	if err != nil {
		t.Fatal(err)
	}
	first := receiptFor(a.Request)
	if err = s.recordExternalReceipt(t.Context(), a, first); err != nil {
		t.Fatal(err)
	}
	loser := first
	loser.Total++
	return s, path, a, func() error { return s.recordExternalReceipt(t.Context(), a, loser) }
}

// Receipt-conflict promotion in a digest format: 110 -> 113 by lookup, the
// lineage moves with the number, and one format record binds the pair.
func TestAdmissionLogReceiptConflictPromotion(t *testing.T) {
	s, path, _, conflict := digestReceiptStore(t)
	if err := conflict(); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting receipt: %v, want ErrConflict", err)
	}
	requireAdmissionFormat(t, s.conn, ordinaryLogConflictSchema, ordinaryLineage+"+receipt-conflict")
	positionOf(t, s.conn, "format", refJSON(t, ordinaryLogSchema, ordinaryLogConflictSchema))
	r := replayOK(t, path)
	if len(r.ReceiptEvidence) != 1 || r.AdmissionLog == nil {
		t.Fatalf("promoted report %+v", r)
	}
	// Moving the number back without the log is a downgrade the log explains away
	// only through its format record: it must fail.
	execOne(t, s, "UPDATE metadata SET schema_version=110, lineage=?", ordinaryLineage)
	if _, err := s.conn.ExecContext(t.Context(), "PRAGMA user_version=110"); err != nil {
		t.Fatal(err)
	}
	if _, err := replayE6(t, path); err == nil {
		t.Fatal("Replay accepted an unlogged reversal of the promotion")
	}
}

func TestAdmissionLogCutPromotion(t *testing.T) {
	for cut := range admissionCuts {
		t.Run(cut, func(t *testing.T) {
			s, path, _, conflict := digestReceiptStore(t)
			length := admissionLength(t, s)
			withCut(t, s, cut, conflict)
			if schema, _ := schemaPair(t, s.conn); schema != ordinaryLogSchema || admissionLength(t, s) != length {
				t.Fatalf("promotion survived the cut: format %d", schema)
			}
			replayOK(t, path)
		})
	}
}
