package executor

// Ported from alan-research internal/executor/admission_legacy_witness_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

// Phase 2E Task 2: (W) boundary witnesses for current formats.
//
// These pass at the base commit and must keep passing after Phase 2E: current
// formats (3-8, 17-20) keep hypothesis (W) for observations, run bindings and
// history (docs/foundational/phase2e/00-contract.md, "Tiers for Part I").
// Each case is an out-of-band change that leaves the store internally
// consistent, so Replay of a current-format store accepts it. The same edits
// against an admission-log store are the E2 negatives in admission_red_test.go,
// where Replay must fail. Together the pair shows that the E2 failure comes
// from the admission log and not from an existing cross-table check.
//
// The case for an edit to an unbound or unconsumed observation is already
// retained as TestWitnessReplayAcceptsUndetectableObservationEdit (9b50c101).

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

// newLegacyStore creates a store in the ordinary current format (3) through
// the named legacy option (Provision.WithoutAdmissionLog).
func newLegacyStore(t *testing.T, p Provision) (*Store, string) {
	t.Helper()
	p.WithoutAdmissionLog = true
	path := filepath.Join(t.TempDir(), "executor.sqlite")
	s, err := Create(t.Context(), path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if schema, user := schemaPair(t, s.conn); schema != SchemaVersion || user != SchemaVersion {
		t.Fatalf("legacy fixture has format %d/%d, want %d", schema, user, SchemaVersion)
	}
	return s, path
}

// TestWitnessCurrentFormatAcceptsConsistentEdits covers the E2 edits that a
// current format cannot see. Each must pass Replay with an unchanged
// report, apart from the fields the edit itself changes.
func TestWitnessCurrentFormatAcceptsConsistentEdits(t *testing.T) {
	cases := []struct {
		name   string
		closed bool
		edit   func(*testing.T, *Store, string)
	}{
		{"selected bound field, derived copies rewritten", true, func(t *testing.T, s *Store, _ string) { editSelectedBoundConsistent(t, s) }},
		{"run rebound to another stored program, run_origins rewritten", true, func(t *testing.T, s *Store, alt string) { rebindProgramConsistent(t, s, alt) }},
		{"initial projection, derived copies rewritten", true, func(t *testing.T, s *Store, _ string) { editInitialConsistent(t, s, true) }},
		{"unconsumed observation deleted", false, func(t *testing.T, s *Store, _ string) { deleteObservation(t, s, "unconsumed") }},
		{"terminal commit truncated, run reset", true, func(t *testing.T, s *Store, _ string) { truncateLastCommitConsistent(t, s) }},
		{"unlogged observation inserted", false, func(t *testing.T, s *Store, _ string) {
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
			s, path := newLegacyStore(t, p)
			if tc.closed {
				closedTamperRun(t, s)
			} else if err := s.recordObservation(t.Context(), tamperObservation("unconsumed", 3)); err != nil {
				t.Fatal(err)
			}
			if _, err := replayE6(t, path); err != nil {
				t.Fatal(err)
			}
			tc.edit(t, s, alt)
			if _, err := replayE6(t, path); err != nil {
				t.Fatalf("current format detected the edit, so it is not a (W) witness: %v", err)
			}
		})
	}
}

// TestWitnessCurrentFormatRollbackUndetected is E3f
// (00-contract.md, E3 and "Removal and rollback" row iii). A format-3 store is
// copied, advanced, and restored from the copy. Replay of the restored store
// passes with the older report. Nothing in a current format detects a restore,
// so rollback is excluded only by (W). The runtime has the same property with
// no external anchor (Bourne-Intelligence-Group/alan#36).
func TestWitnessCurrentFormatRollbackUndetected(t *testing.T) {
	before, advanced, restored := rollbackScenario(t, func(path string) *Store {
		p, _ := tamperProvision(t)
		p.WithoutAdmissionLog = true
		s, err := Create(t.Context(), path, p, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		if schema, _ := schemaPair(t, s.conn); schema != SchemaVersion {
			t.Fatalf("E3f fixture has format %d, want %d", schema, SchemaVersion)
		}
		return s
	})
	if advanced.HistoryCount != before.HistoryCount+2 {
		t.Fatalf("advance did not commit: before %d, advanced %d", before.HistoryCount, advanced.HistoryCount)
	}
	if !reflect.DeepEqual(restored, before) {
		t.Fatalf("restored report differs from the copied one:\nbefore   %+v\nrestored %+v", before, restored)
	}
}

// TestCompositionDynamicRowEditsDetectedWithoutLog is a positive control for
// the E2 composition case. In format 31, edits to a composition binding or
// member row are already rejected by the derivation checks, which rebuild
// those rows from the profile, the namespace and the admitted operation. So
// these rows are not a (W) gap on their own. The profile and templates they
// derive from are covered only by the store record. This is a bounded
// observation: one fixture and these three edits, not every possible edit.
func TestCompositionDynamicRowEditsDetectedWithoutLog(t *testing.T) {
	cases := []struct {
		name, from, to string
		col            blobColumn
	}{
		{"binding depth", `"Depth":1`, `"Depth":2`, blobColumn{"composition_bindings", "descriptor"}},
		{"member owner", `"Owner":"invocation:`, `"Owner":"invocatioN:`, blobColumn{"composition_members", "descriptor"}},
		{"member initial", `"Data":{}`, `"Data":{"x":{"Kind":"int","Number":1,"Text":"","Flag":false}}`, blobColumn{"composition_members", "descriptor"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, c := invocationFixture(t, "succeeded", 1)
			p.WithoutAdmissionLog = true
			path := filepath.Join(t.TempDir(), "inv.sqlite")
			s, err := createInvocationStore(t.Context(), path, p, c, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if schema, _ := schemaPair(t, s.conn); schema != compositionDrainSchema {
				t.Fatalf("fixture format %d, want %d (Task 3: set the legacy option)", schema, compositionDrainSchema)
			}
			invokeOnce(t, s)
			if _, err = replayE6(t, path); err != nil {
				t.Fatal(err)
			}
			rewriteText(t, s, tc.from, tc.to, tc.col)
			if _, err = replayE6(t, path); err == nil {
				t.Fatal("format 31 accepted the edit; this row is a (W) gap after all")
			}
		})
	}
}

// Migration is never a side effect of Open (F5). Green now; must stay green.
func TestOpenDoesNotMigrateCurrentFormat(t *testing.T) {
	p, _ := tamperProvision(t)
	s, path := newLegacyStore(t, p)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	o, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = o.Close(); err != nil {
		t.Fatal(err)
	}
	if schema, user := schemaPairAt(t, path); schema != SchemaVersion || user != SchemaVersion {
		t.Fatalf("Open changed the format to %d/%d", schema, user)
	}
	var tables int
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_master WHERE name LIKE 'admission\\_%' ESCAPE '\\'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("Open created %d admission_* objects", tables)
	}
}
