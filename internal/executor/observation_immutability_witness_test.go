package executor

import (
	"reflect"
	"testing"
)

// Ported witness for Bourne-Intelligence-Group/alan#36, from Bourne-Intelligence-Group/alan-research@9b50c101
// (internal/executor/observation_immutability_witness_test.go,
// Bourne-Intelligence-Group/alan-research#66). Review finding T0-2 against Thm 6.6 Part I of the
// research monograph (paper/alan-dissertation.md:926).
//
// The manuscript's replay proof assumes Replay loads "the identical ...
// optional observation o_{s+1}". History retains only the selected
// observation's ID, not a digest of its descriptor, so Replay can detect a
// changed stored observation only when the change breaks canonical form,
// identity/match fields, or the recomputed successor/intents.
//
// These cases make out-of-band, canonical edits that leave every
// replayed result unchanged. They assert the CURRENT behavior: Replay
// accepts the edited store and returns an identical report. They are
// retained as evidence of the gap in formats without an admission log
// (newStore creates format 3 in this package's tests). The admission log
// (formats 110-119, alan#75) closes it: the inverted cases are
// TestAdmissionLogInvertedWitnessObservationEdit, where the same edits fail
// Replay.
func TestWitnessReplayAcceptsUndetectableObservationEdit(t *testing.T) {
	cases := []struct {
		name     string
		selected bool
	}{
		{"selected observation, unbound payload field", true},
		{"unconsumed observation, payload field", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, path := newStore(t, true)
			// The fixture's receive binds only "number"; "note" is never read.
			o := Observation{ID: "selected", Run: RunID{"worker", 42}, Kind: "input", Provenance: "trusted-fixture",
				Source: "sender", SourceGeneration: 1, Obligation: "ob",
				Payload: map[string]Value{"number": Int(8), "note": Text("original-note")}}
			if err := s.recordObservation(t.Context(), o); err != nil {
				t.Fatal(err)
			}
			if tc.selected {
				after, err := s.Commit(t.Context(), state(t, s).Authority(), o.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.Commit(t.Context(), after.Authority(), ""); err != nil {
					t.Fatal(err)
				}
			}
			before, err := Replay(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.conn.ExecContext(t.Context(),
				`UPDATE observations SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'original-note','tampered-note') AS BLOB) WHERE id=?`, o.ID)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n != 1 {
				t.Fatalf("edit touched %d rows, want 1", n)
			}
			var raw []byte
			if err = s.conn.QueryRowContext(t.Context(), "SELECT descriptor FROM observations WHERE id=?", o.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var stored Observation
			if err = decode(raw, &stored); err != nil {
				t.Fatal(err)
			}
			if got := stored.Payload["note"]; !reflect.DeepEqual(got, Text("tampered-note")) {
				t.Fatalf("edit not applied: note=%+v", got)
			}
			if !sameJSON(raw, stored) {
				t.Fatal("edit is not canonical; witness would be detected for the wrong reason")
			}
			after, err := Replay(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatalf("GAP CLOSED? Replay now detects the edit: %v", err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("replay report changed:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}
