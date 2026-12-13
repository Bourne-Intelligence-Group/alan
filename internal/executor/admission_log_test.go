package executor

// Ported from alan-research internal/executor/admission_log_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

// Phase 2E admission-log tests (docs/foundational/phase2e/01-plan.md).
// Written red at Task 2 (docs/foundational/phase2e/task2-red.md); moved out
// from under the phase2e_red tag at Task 3, when they went green. The E5
// migration tests remain tagged in admission_migration_red_test.go until
// Task 4.
//
// Error vocabulary (pinned at Task 2). A failure caused by the admission log
// wraps ErrCorrupt, contains the word "admission", and names the covered row
// (observation id, run subject, history key) or the log position. A failure
// at the version gate is ErrVersion.

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const ordinaryLineage = "alan/ordinary/log-v1"

// requireAdmissionFormat fails unless q is a store in digest format want with
// the registry's lineage marker and all four admission_* tables.
func requireAdmissionFormat(t *testing.T, q queryer, want int, lineage string) {
	t.Helper()
	schema, user := schemaPair(t, q)
	if schema != want || user != want {
		t.Fatalf("RED: store format %d/%d, want digest format %d (Create default, 02-format §8 decision 5)", schema, user, want)
	}
	var got string
	if err := q.QueryRowContext(t.Context(), "SELECT lineage FROM metadata WHERE singleton=1").Scan(&got); err != nil {
		t.Fatalf("RED: no metadata.lineage (02-format §3.7): %v", err)
	}
	if got != lineage {
		t.Fatalf("lineage %q, want %q", got, lineage)
	}
	var tables int
	if err := q.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('admission_profile','admission_log','admission_head','admission_anchors')").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 4 {
		t.Fatalf("RED: %d of 4 admission_* tables present", tables)
	}
}

func newDigestStore(t *testing.T, p Provision) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "executor.sqlite")
	s, err := Create(withAdmissionLogForTest(t.Context()), path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	requireAdmissionFormat(t, s.conn, ordinaryLogSchema, ordinaryLineage)
	return s, path
}

func replayOK(t *testing.T, path string) ReplayReport {
	t.Helper()
	r, err := replayE6(t, path)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// requireAdmissionFailure checks the pinned error vocabulary.
func requireAdmissionFailure(t *testing.T, path, locator string) {
	t.Helper()
	_, err := replayE6(t, path)
	if err == nil {
		t.Fatal("Replay accepted a change to logged state with the log left alone")
	}
	if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "admission") || !strings.Contains(err.Error(), locator) {
		t.Fatalf("Replay failed for another reason (want ErrCorrupt naming admission and %q): %v", locator, err)
	}
}

func requireAdmissionLogReport(t *testing.T, r ReplayReport) AdmissionLogReport {
	t.Helper()
	if r.AdmissionLog == nil {
		t.Fatal("Replay reports no admission log (02-format §3.5)")
	}
	return *r.AdmissionLog
}

// digestInvocationStore is invocationFixture in the composition drain
// admission format (111).
func digestInvocationStore(t *testing.T, path string) *Store {
	t.Helper()
	p, c := invocationFixture(t, "succeeded", 1)
	s, err := createInvocationStore(withAdmissionLogForTest(t.Context()), path, p, c, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	requireAdmissionFormat(t, s.conn, compositionDrainLogSchema, "alan/composition-v2/log-v1")
	return s
}

// --- Create default (02-format §8 decision 5, §3.7) ---

func TestAdmissionLogCreateDefaultsToDigestFormats(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) {
		s, path := newDigestStore(t, fixture(t, true))
		var length int64
		if err := s.conn.QueryRowContext(t.Context(), "SELECT length FROM admission_head").Scan(&length); err != nil {
			t.Fatal(err)
		}
		log := readLog(t, s.conn)
		if int64(len(log)) != length || len(log) != 2 || log[0].Kind != "store" || log[1].Kind != "run" {
			t.Fatalf("fresh ordinary store log %+v, head length %d; want store then run", log, length)
		}
		for _, r := range log {
			if r.Origin != "admitted" {
				t.Fatalf("fresh store has a %s record", r.Origin)
			}
		}
		a := requireAdmissionLogReport(t, replayOK(t, path))
		if a.Length != 2 || a.MigrationBoundary != 0 || a.Anchors != 0 {
			t.Fatalf("report %+v", a)
		}
	})
	t.Run("composition drain (31 -> 111)", func(t *testing.T) {
		s := digestInvocationStore(t, filepath.Join(t.TempDir(), "inv.sqlite"))
		invokeOnce(t, s)
		var bindings int
		if err := s.conn.QueryRowContext(t.Context(), "SELECT count(*) FROM admission_log WHERE kind='binding'").Scan(&bindings); err != nil {
			t.Fatal(err)
		}
		if bindings != 1 {
			t.Fatalf("%d binding records after one admitted invocation", bindings)
		}
	})
}

// --- E1: inverted witness (contract E1; original at 9b50c101) ---

// TestAdmissionInvertedWitnessObservationEdit is the inversion of
// TestWitnessReplayAcceptsUndetectableObservationEdit (9b50c101), whose
// cases are kept unchanged for current formats. Here both edits must fail.
func TestAdmissionLogInvertedWitnessObservationEdit(t *testing.T) {
	for _, selected := range []bool{true, false} {
		name := "unconsumed observation, payload field"
		if selected {
			name = "selected observation, unbound payload field"
		}
		t.Run(name, func(t *testing.T) {
			p, _ := tamperProvision(t)
			s, path := newDigestStore(t, p)
			id := "unconsumed"
			if selected {
				closedTamperRun(t, s)
				id = "selected"
			} else if err := s.recordObservation(t.Context(), tamperObservation(id, 3)); err != nil {
				t.Fatal(err)
			}
			replayOK(t, path)
			editUnboundNote(t, s, id)
			requireAdmissionFailure(t, path, id)
		})
	}
}

// --- E2: coverage negatives, log and head left alone ---

func TestAdmissionLogDetectsEditsWithLogUntouched(t *testing.T) {
	cases := []struct {
		name, locator string
		closed        bool
		edit          func(*testing.T, *Store, string)
	}{
		{"selected bound field", "selected", true, func(t *testing.T, s *Store, _ string) { editSelectedBoundConsistent(t, s) }},
		{"selected unbound field", "selected", true, func(t *testing.T, s *Store, _ string) { editUnboundNote(t, s, "selected") }},
		{"unconsumed observation", "unconsumed", false, func(t *testing.T, s *Store, _ string) { editUnboundNote(t, s, "unconsumed") }},
		{"run rebound to another stored program", tamperSubject, true, func(t *testing.T, s *Store, alt string) { rebindProgramConsistent(t, s, alt) }},
		{"initial projection", tamperSubject, true, func(t *testing.T, s *Store, _ string) { editInitialConsistent(t, s, true) }},
		{"unconsumed observation deleted", "unconsumed", false, func(t *testing.T, s *Store, _ string) { deleteObservation(t, s, "unconsumed") }},
		{"terminal commit truncated, run reset", tamperSubject, true, func(t *testing.T, s *Store, _ string) { truncateLastCommitConsistent(t, s) }},
		{"unlogged observation inserted", "inserted", false, func(t *testing.T, s *Store, _ string) {
			raw, err := json.Marshal(tamperObservation("inserted", 4))
			if err != nil {
				t.Fatal(err)
			}
			execOne(t, s, "INSERT INTO observations(id,subject,generation,descriptor) VALUES('inserted',?,?,?)", tamperSubject, tamperGen, raw)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, alt := tamperProvision(t)
			s, path := newDigestStore(t, p)
			if tc.closed {
				closedTamperRun(t, s)
			} else if err := s.recordObservation(t.Context(), tamperObservation("unconsumed", 3)); err != nil {
				t.Fatal(err)
			}
			replayOK(t, path)
			tc.edit(t, s, alt)
			requireAdmissionFailure(t, path, tc.locator)
		})
	}
}

// threeObservations admits a, b, c (unconsumed) after the store and run records.
func threeObservations(t *testing.T) (*Store, string) {
	t.Helper()
	p, _ := tamperProvision(t)
	s, path := newDigestStore(t, p)
	for i, id := range []string{"a", "b", "c"} {
		if err := s.recordObservation(t.Context(), tamperObservation(id, int64(i))); err != nil {
			t.Fatal(err)
		}
	}
	replayOK(t, path)
	return s, path
}

func TestAdmissionLogDetectsLogCorruption(t *testing.T) {
	cases := []struct {
		name, locator string
		edit          func(*testing.T, *Store)
	}{
		{"middle observation and its record deleted (chain break)", "position", func(t *testing.T, s *Store) {
			p := positionOf(t, s.conn, "observation", refJSON(t, "b"))
			deleteObservation(t, s, "b")
			deleteRecordAndCompact(t, s, p)
		}},
		{"last observation and its record deleted (length below head)", "position", func(t *testing.T, s *Store) {
			p := positionOf(t, s.conn, "observation", refJSON(t, "c"))
			deleteObservation(t, s, "c")
			execOne(t, s, "DELETE FROM admission_log WHERE position=?", p)
		}},
		{"log suffix truncated, head left in place", "position", func(t *testing.T, s *Store) {
			execOne(t, s, "DELETE FROM admission_log WHERE position=(SELECT max(position) FROM admission_log)")
		}},
		{"extra record", "position", func(t *testing.T, s *Store) {
			execOne(t, s, "INSERT INTO admission_log SELECT position+1,'observation','[\"ghost\"]',digest,chain,chain,'admitted' FROM admission_log WHERE position=(SELECT max(position) FROM admission_log)")
		}},
		{"reordered positions", "position", func(t *testing.T, s *Store) {
			a := positionOf(t, s.conn, "observation", refJSON(t, "a"))
			b := positionOf(t, s.conn, "observation", refJSON(t, "b"))
			execOne(t, s, "UPDATE admission_log SET position=1000000 WHERE position=?", a)
			execOne(t, s, "UPDATE admission_log SET position=? WHERE position=?", a, b)
			execOne(t, s, "UPDATE admission_log SET position=? WHERE position=1000000", b)
		}},
		{"edited digest", "position", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE admission_log SET digest=zeroblob(32) WHERE kind='observation' AND ref=?", refJSON(t, "b"))
		}},
		{"edited chain value", "position", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE admission_log SET chain=zeroblob(32) WHERE kind='observation' AND ref=?", refJSON(t, "b"))
		}},
		{"edited head length", "head", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE admission_head SET length=length+1")
		}},
		{"edited head chain", "head", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE admission_head SET chain=zeroblob(32)")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, path := threeObservations(t)
			tc.edit(t, s)
			requireAdmissionFailure(t, path, tc.locator)
		})
	}
}

// Composition binding and member rows. At the base commit these edits are
// already rejected in format 17 by the derivation checks
// (TestCompositionDynamicRowEditsDetectedWithoutLog), so this case requires
// only that Replay fails, not that the log is the reason.
func TestAdmissionLogCompositionRowEditFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inv.sqlite")
	s := digestInvocationStore(t, path)
	invokeOnce(t, s)
	replayOK(t, path)
	rewriteText(t, s, `"Depth":1`, `"Depth":2`, blobColumn{"composition_bindings", "descriptor"})
	if _, err := replayE6(t, path); err == nil {
		t.Fatal("Replay accepted an edited composition binding")
	}
}

func TestAdmissionLogFormatAndLineageGate(t *testing.T) {
	cases := []struct {
		name    string
		edit    func(*testing.T, *Store)
		version bool // ErrVersion expected; otherwise the admission vocabulary
		locator string
	}{
		{"downgrade to 3, admission tables left in place", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE metadata SET schema_version=3")
			if _, err := s.conn.ExecContext(t.Context(), "PRAGMA user_version=3"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.conn.ExecContext(t.Context(), "ALTER TABLE metadata DROP COLUMN lineage"); err != nil {
				t.Fatal(err)
			}
		}, true, ""},
		{"schema_version 113 with no format record", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE metadata SET schema_version=113, lineage=?", ordinaryLineage+"+receipt-conflict")
			if _, err := s.conn.ExecContext(t.Context(), "PRAGMA user_version=113"); err != nil {
				t.Fatal(err)
			}
			// alan reads 113 as body 6, whose receipt_conflicts table is
			// missing, so the protocol-table check refuses it with ErrVersion
			// before the log is read. Research reports the missing format
			// record instead; both reject the edit.
		}, true, ""},
		{"schema_version 113 with its tables but no format record", func(t *testing.T, s *Store) {
			if _, err := s.conn.ExecContext(t.Context(), "CREATE TABLE receipt_conflicts(intent_id TEXT NOT NULL REFERENCES intents(id), winner_digest TEXT NOT NULL, offer_digest TEXT NOT NULL, descriptor BLOB NOT NULL, PRIMARY KEY(intent_id,offer_digest))"); err != nil {
				t.Fatal(err)
			}
			execOne(t, s, "UPDATE metadata SET schema_version=113, lineage=?", ordinaryLineage+"+receipt-conflict")
			if _, err := s.conn.ExecContext(t.Context(), "PRAGMA user_version=113"); err != nil {
				t.Fatal(err)
			}
		}, false, "format"},
		{"foreign repo lineage", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE metadata SET lineage='alan-research/ordinary/log-v1'")
		}, true, ""},
		{"other format line's lineage", func(t *testing.T, s *Store) {
			execOne(t, s, "UPDATE metadata SET lineage='alan/composition-v2/log-v1'")
		}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := tamperProvision(t)
			s, path := newDigestStore(t, p)
			tc.edit(t, s)
			if !tc.version {
				requireAdmissionFailure(t, path, tc.locator)
				return
			}
			if _, err := replayE6(t, path); !errors.Is(err, ErrVersion) {
				t.Fatalf("Replay: %v, want ErrVersion", err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if o, err := Open(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrVersion) {
				if o != nil {
					o.Close()
				}
				t.Fatalf("Open: %v, want ErrVersion", err)
			}
		})
	}
}

// F3: a reader built for (a) accepts anchor rows and reports them unverified.
func TestAdmissionLogAnchorRowsReportedUnverified(t *testing.T) {
	s, path := threeObservations(t)
	execOne(t, s, "INSERT INTO admission_anchors SELECT position,chain,'test:anchor','2026-12-08T00:00:00Z' FROM admission_log WHERE position=2")
	a := requireAdmissionLogReport(t, replayOK(t, path))
	if a.Anchors != 1 {
		t.Fatalf("anchors %d, want 1", a.Anchors)
	}
}

// 02-format §8 decision 4: count unconsumed observations of closed runs.
func TestAdmissionLogReportsUnconsumedObservationsOfClosedRuns(t *testing.T) {
	p, _ := tamperProvision(t)
	s, path := newDigestStore(t, p)
	if err := s.recordObservation(t.Context(), tamperObservation("spare", 5)); err != nil {
		t.Fatal(err)
	}
	closedTamperRun(t, s)
	if a := requireAdmissionLogReport(t, replayOK(t, path)); a.UnconsumedClosed != 1 {
		t.Fatalf("unconsumed observations of closed runs %d, want 1", a.UnconsumedClosed)
	}
}

// --- E3: (W_d) boundary witnesses. Each PASSES Replay: non-detection. ---

// E3a, observation variant ("Removal and rollback", edit row, right column).
func TestAdmissionLogBoundaryConsistentObservationRewrite(t *testing.T) {
	p, _ := tamperProvision(t)
	s, path := newDigestStore(t, p)
	closedTamperRun(t, s)
	before := replayOK(t, path)
	recordTag, _, _ := readProfileTags(t, s.conn)
	editUnboundNote(t, s, "selected")
	ref := refJSON(t, "selected")
	execOne(t, s, "UPDATE admission_log SET digest=? WHERE kind='observation' AND ref=?", observationDigest(t, s.conn, recordTag, "selected"), ref)
	rechainFrom(t, s, positionOf(t, s.conn, "observation", ref))
	after, err := replayE6(t, path)
	if err != nil {
		t.Fatalf("E3a: consistent rewrite was detected, so the test encoder disagrees with the format: %v", err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("report changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// E3a, run-binding variant.
func TestAdmissionLogBoundaryConsistentProgramRebind(t *testing.T) {
	p, alt := tamperProvision(t)
	s, path := newDigestStore(t, p)
	closedTamperRun(t, s)
	replayOK(t, path)
	recordTag, _, _ := readProfileTags(t, s.conn)
	rebindProgramConsistent(t, s, alt)
	ref := refJSON(t, tamperSubject, tamperGen)
	execOne(t, s, "UPDATE admission_log SET digest=? WHERE kind='run' AND ref=?", runDigest(t, s.conn, recordTag, tamperSubject, tamperGen), ref)
	rechainFrom(t, s, positionOf(t, s.conn, "run", ref))
	if _, err := replayE6(t, path); err != nil {
		t.Fatalf("E3a: consistent rebind was detected: %v", err)
	}
}

// E3b: middle deletion with later positions, chains and head rewritten.
func TestAdmissionLogBoundaryMiddleDeletionRewritten(t *testing.T) {
	s, path := threeObservations(t)
	p := positionOf(t, s.conn, "observation", refJSON(t, "b"))
	deleteObservation(t, s, "b")
	deleteRecordAndCompact(t, s, p)
	rechainFrom(t, s, p)
	if _, err := replayE6(t, path); err != nil {
		t.Fatalf("E3b: rewritten deletion was detected: %v", err)
	}
}

// E3c: suffix truncation of observations, commits and records, head rewound.
func TestAdmissionLogBoundarySuffixTruncationRewound(t *testing.T) {
	p, _ := tamperProvision(t)
	s, path := newDigestStore(t, p)
	closedTamperRun(t, s)
	if err := s.recordObservation(t.Context(), tamperObservation("late", 4)); err != nil {
		t.Fatal(err)
	}
	replayOK(t, path)
	cut := positionOf(t, s.conn, "commit", refJSON(t, tamperSubject, tamperGen, 2))
	if late := positionOf(t, s.conn, "observation", refJSON(t, "late")); late <= cut {
		t.Fatalf("fixture order: late at %d, commit 2 at %d", late, cut)
	}
	deleteObservation(t, s, "late")
	truncateLastCommitConsistent(t, s)
	if _, err := s.conn.ExecContext(t.Context(), "DELETE FROM admission_log WHERE position>=?", cut); err != nil {
		t.Fatal(err)
	}
	execOne(t, s, "UPDATE admission_head SET length=?, chain=(SELECT chain FROM admission_log WHERE position=?)", cut-1, cut-1)
	if _, err := replayE6(t, path); err != nil {
		t.Fatalf("E3c: rewound truncation was detected: %v", err)
	}
}

// E3d: whole-store rollback in a digest format.
func TestAdmissionLogBoundaryRollbackUndetected(t *testing.T) {
	before, advanced, restored := rollbackScenario(t, func(path string) *Store {
		p, _ := tamperProvision(t)
		s, err := Create(withAdmissionLogForTest(t.Context()), path, p, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		requireAdmissionFormat(t, s.conn, ordinaryLogSchema, ordinaryLineage)
		return s
	})
	if advanced.HistoryCount != before.HistoryCount+2 {
		t.Fatalf("advance did not commit")
	}
	if !reflect.DeepEqual(restored, before) {
		t.Fatalf("restored report differs:\nbefore   %+v\nrestored %+v", before, restored)
	}
}

// E3e: downgrade with the log removed (02-format §3.6).
func TestAdmissionLogBoundaryDowngradeWithLogDropped(t *testing.T) {
	p, _ := tamperProvision(t)
	s, path := newDigestStore(t, p)
	closedTamperRun(t, s)
	replayOK(t, path)
	for _, q := range []string{
		"DROP TABLE admission_anchors", "DROP TABLE admission_head", "DROP TABLE admission_log", "DROP TABLE admission_profile",
		"ALTER TABLE metadata DROP COLUMN lineage", "UPDATE metadata SET schema_version=3", "PRAGMA user_version=3",
	} {
		if _, err := s.conn.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := replayE6(t, path); err != nil {
		t.Fatalf("E3e: downgrade with the log dropped was detected: %v", err)
	}
}

// Create gives every line with a log form its log format, and leaves the
// others alone. Each created store records a receipt, replays, and promotes
// by lookup on a conflicting receipt (110->113, 111->114, 112->115,
// 116->117, 118->119).
func TestAdmissionLogCreateDefaultsEveryLine(t *testing.T) {
	for _, tc := range []struct{ body, created, promoted int }{
		{SchemaVersion, ordinaryLogSchema, ordinaryLogConflictSchema},
		{SchemaVersion + assetScopeFormatOffset, scopedOrdinaryLogSchema, scopedOrdinaryLogConflictSchema},
		{compositionDrainSchema, compositionDrainLogSchema, compositionDrainLogConflictSchema},
		{reconciliationDrainSchema, reconciliationDrainLogSchema, reconciliationDrainLogConflictSchema},
		{scopedCompositionDrainSchema, scopedCompositionDrainLogSchema, scopedCompositionDrainLogConflictSchema},
	} {
		t.Run(fmt.Sprint(tc.created), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "effect.sqlite")
			id := identity("client", 1, 1, 0)
			seedEffect(t, withAdmissionLogForTest(t.Context()), path, tc.body, id, false)
			if schema, user := schemaPairAt(t, path); schema != tc.created || user != tc.created {
				t.Fatalf("created %d/%d, want %d", schema, user, tc.created)
			}
			if a := requireAdmissionLogReport(t, replayOK(t, path)); a.MigrationBoundary != 0 || a.Length < 3 {
				t.Fatalf("report %+v", a)
			}
			s, err := Open(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a, err := loadExternalAttempt(t.Context(), s.conn, id)
			if err != nil {
				t.Fatal(err)
			}
			loser := receiptFor(a.Request)
			loser.Total = 10
			if err = s.recordExternalReceipt(t.Context(), a, loser); !errors.Is(err, ErrConflict) {
				t.Fatalf("conflicting receipt: %v", err)
			}
			requireAdmissionFormat(t, s.conn, tc.promoted, admissionLines[tc.promoted].lineage)
			positionOf(t, s.conn, "format", refJSON(t, tc.created, tc.promoted))
			if r := replayOK(t, path); len(r.ReceiptEvidence) != 1 {
				t.Fatalf("promoted report %+v", r)
			}
		})
	}
	t.Run("lines without a log form and the opt-out keep their format", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "plain.sqlite")
		seedEffect(t, withAdmissionLogForTest(t.Context()), path, SchemaVersion, identity("client", 1, 1, 0), true)
		if schema, _ := schemaPairAt(t, path); schema != SchemaVersion {
			t.Fatalf("WithoutAdmissionLog created %d, want 3", schema)
		}
		p := externalProvision(t, "http://127.0.0.1:1", "non-idempotent")
		p.UnknownRelease = true
		release := filepath.Join(t.TempDir(), "release.sqlite")
		s, err := Create(withAdmissionLogForTest(t.Context()), release, p, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		if schema, _ := schemaPairAt(t, release); schema != releaseSchema {
			t.Fatalf("release store created as %d, want 47 (no log form)", schema)
		}
	})
}
