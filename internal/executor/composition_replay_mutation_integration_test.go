//go:build integration

package executor

import (
	"encoding/json"
	"testing"
)

// C7 (receipt read spend order, ALN-33). A read ordinal retains the prefix
// at which it was spent, and its fact sits right after that prefix. Moving the
// retained prefix forward onto the read fact itself, with the fact's record
// digest kept canonical, is refused. The eligibility check (verifyReadPrefix)
// runs after the fact at the retained prefix, and the read fact changes no
// prefix state, so it still passes; only the spend-order check sees this.
// (Moving the prefix back by one is caught by the eligibility check in this
// fixture, so it would not isolate the guard.) Uses the post-SIGKILL cut from inspection_effect_test.go.
func TestCompositionReplayRejectsReadSpendOrder(t *testing.T) {
	s, path := openReceiptCut(t, "unrecorded-read")
	const query = `["resolver",1,4,0]`
	o, err := readOrdinal(t.Context(), s.conn, query, 1)
	if err != nil {
		t.Fatal(err)
	}
	fid := compositionIdentity("alan/fact/receipt-read/v1", []any{query, 1})
	var original []byte
	if err = s.conn.QueryRowContext(t.Context(), "SELECT descriptor FROM composition_facts WHERE id=?", fid).Scan(&original); err != nil {
		t.Fatal(err)
	}
	var f compositionFact
	if err = json.Unmarshal(original, &f); err != nil {
		t.Fatal(err)
	}
	if o.Prefix != f.Order-1 || o.Prefix < 1 {
		t.Fatalf("unexpected genuine prefix %d for fact order %d", o.Prefix, f.Order)
	}
	lifecycleTamper(t, s, path, func() {
		o.Prefix++
		f.RecordDigest = compositionIdentity("alan/receipt-read-ordinal/v1", o)
		if _, err := s.conn.ExecContext(t.Context(), "UPDATE receipt_read_ordinals SET descriptor=CAST(? AS BLOB) WHERE intent_id=? AND ordinal=1", compositionJSON(o), query); err != nil {
			t.Fatal(err)
		}
		if _, err := s.conn.ExecContext(t.Context(), "UPDATE composition_facts SET descriptor=CAST(? AS BLOB) WHERE id=?", compositionJSON(f), fid); err != nil {
			t.Fatal(err)
		}
	})
}

// C10 (attempt without reservation). Every adapter or external attempt of a
// composition member needs its reservation. Removing the reservation row of
// an attempt is refused. The guard is redundant: the per-attempt validators
// (validateAdapterAttempts via retainedCompositionReservation, and the
// external equivalent) load that same row for each attempt of a member run,
// and every reservation row must appear as a reservation fact, which is what
// sets the guard's map. This test pins the refusal. The refusal is the
// loader's sql.ErrNoRows, not ErrCorrupt, so any error is accepted here.
func TestCompositionReplayRejectsAttemptWithoutReservation(t *testing.T) {
	s, path := openReceiptCut(t, "unrecorded-read")
	var id string
	if err := s.conn.QueryRowContext(t.Context(), "SELECT a.intent_id FROM adapter_attempts a JOIN composition_reservations r ON r.operation_id=a.intent_id LIMIT 1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	tamperRefused(t, s, path, func() {
		for _, q := range []string{"PRAGMA foreign_keys=OFF", "DELETE FROM composition_reservations WHERE operation_id=?", "PRAGMA foreign_keys=ON"} {
			args := []any{}
			if q[0] == 'D' {
				args = append(args, id)
			}
			if _, err := s.conn.ExecContext(t.Context(), q, args...); err != nil {
				t.Fatal(err)
			}
		}
	}, nil)
}
