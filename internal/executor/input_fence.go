package executor

// Input fences: fence-if-absent at a receiver. This is the runtime port of
// alan-research ALN-84 (docs/research-ports/peer-settlement.md); the contract
// is alan-research docs/foundational/phase4i/00-contract.md P2, P3 and P6.
//
// A fence is an input admission under the sender's key whose target is the
// reserved subject InputFenceTarget, which no store may create. It is
// therefore always refused with reason target_missing and retained in the
// same UNIQUE(domain, transport_id) slot an arriving send under that key would
// take. Checking the slot and writing the fence is one transaction, so exactly
// one of "admitted", "refused" and "fenced" can ever hold for a key, and the
// answer never changes afterwards. No table is added and no format changes:
// every store with input admissions can fence.
//
// A fence is exactly as durable as the store (P3). Restoring the store from a
// backup that predates the fence removes it (Phase 4I witness X7).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"
)

// InputFenceTarget is the reserved subject that every input fence names.
// Create refuses a subject with this ID.
const InputFenceTarget = "alan/input-fence"

// inputFenceObligation is the obligation a fence admission names.
const inputFenceObligation = "fence"

// ErrInputFenced reports an input admission under a key that holds a fence.
// It is an ErrConflict: the key's slot is taken and nothing was admitted.
var ErrInputFenced = fmt.Errorf("%w: input key fenced", ErrConflict)

// InputFence is what a store holds under one input key, as FenceInput and
// inspection report it. State is PeerAdmitted, PeerRefused or PeerFenced.
type InputFence struct {
	TransportID string
	State       string
	// Reason is the admission's reason for an admitted or refused key, and
	// target_missing for a fence.
	Reason string
}

func fenceDescriptor(transportID string) AdmissionDescriptor {
	return AdmissionDescriptor{TransportID: transportID, Kind: "input", LogicalID: transportID, Source: RunID{"local", 1}, Target: InputFenceTarget, Obligation: inputFenceObligation, Payload: map[string]Value{}}
}

func isFenceDescriptor(d AdmissionDescriptor) bool {
	return d.Kind == "input" && d.Target == InputFenceTarget
}

func fenceState(d AdmissionDescriptor, r AdmissionResult) InputFence {
	f := InputFence{TransportID: d.TransportID, Reason: r.Reason}
	switch {
	case isFenceDescriptor(d):
		f.State = PeerFenced
	case r.Accepted:
		f.State = PeerAdmitted
	default:
		f.State = PeerRefused
	}
	return f
}

// fenceSubjectExists reports a store that predates the reservation and holds
// a subject named InputFenceTarget. Such a store cannot fence.
func fenceSubjectExists(ctx context.Context, q queryer) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM subjects WHERE id=?", InputFenceTarget).Scan(&n)
	return n != 0, err
}

// FenceInput is fence-if-absent for one input key. If the store holds an
// input admission under transportID, it reports that admission's state:
// admitted, refused, or fenced. Otherwise it writes a fence under the key and
// reports fenced. After it returns, the answer for the key can never change:
// AdmitInput under a fenced key returns ErrInputFenced, and a fence never
// replaces an admission. It never answers "absent".
func (s *Store) FenceInput(ctx context.Context, transportID string) (InputFence, error) {
	d, r, err := s.fence(ctx, transportID)
	if err != nil {
		return InputFence{}, err
	}
	return fenceState(d, r), nil
}

// PeerStatement is a store's complete answer for one input key, which another
// store can check against its own call (alan-protocol 0.1.0 EFF-24).
type PeerStatement struct {
	// Issuer is the namespace of the store that made the statement.
	Issuer string
	// Key is the transport ID the statement is about.
	Key string
	// Answer is PeerAdmitted, PeerRefused or PeerFenced.
	Answer string
	// Subject and Obligation are the target of the admission under the key.
	// They are empty for PeerFenced.
	Subject    string `json:",omitempty"`
	Obligation string `json:",omitempty"`
	// Payload is the admitted input's payload; nil for any other answer.
	Payload map[string]Value `json:",omitzero"`
	// Attempt is the attempt the admitted input carried; zero for none and
	// for any other answer.
	Attempt int64 `json:",omitempty"`
}

// FenceStatement is FenceInput with the full statement as its answer.
func (s *Store) FenceStatement(ctx context.Context, transportID string) (PeerStatement, error) {
	d, r, err := s.fence(ctx, transportID)
	if err != nil {
		return PeerStatement{}, err
	}
	st := PeerStatement{Issuer: s.namespace, Key: transportID, Answer: fenceState(d, r).State}
	if st.Answer != PeerFenced {
		st.Subject, st.Obligation = d.Target, d.Obligation
	}
	if st.Answer == PeerAdmitted {
		st.Payload, st.Attempt = d.Payload, d.Attempt
	}
	return st, nil
}

// fence returns the input admission retained under transportID, after writing
// a fence if there was none.
func (s *Store) fence(ctx context.Context, transportID string) (d AdmissionDescriptor, r AdmissionResult, err error) {
	if transportID == "" || !utf8.ValidString(transportID) {
		return d, r, errors.New("invalid transport id")
	}
	if err = s.limits.protocol.checkInput(fenceDescriptor(transportID)); err != nil {
		return d, r, invalidArgument(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return d, r, sql.ErrConnDone
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return d, r, err
	}
	defer tx.Rollback()
	if s.statements {
		if err = checkFenceDirection(ctx, tx, transportID); err != nil {
			return d, r, err
		}
	}
	if exists, err := fenceSubjectExists(ctx, tx); err != nil {
		return d, r, err
	} else if exists {
		return d, r, fmt.Errorf("subject %s exists: %w", InputFenceTarget, ErrConflict)
	}
	d, r, err = loadAdmission(ctx, tx, "input", transportID)
	if !errors.Is(err, sql.ErrNoRows) {
		return d, r, err
	}
	d = fenceDescriptor(transportID)
	if r, err = admit(ctx, tx, d, s.limits, ""); err != nil {
		return d, r, err
	}
	if r.Accepted || r.Reason != "target_missing" {
		return d, r, corrupt("fence admission was not refused as target_missing")
	}
	return d, r, s.commitOwnedTx(ctx, tx)
}

// readInputFences lists the fences a store holds, in key order, and checks
// their shape. A store that holds a subject named InputFenceTarget predates
// the reservation: its admissions to that subject are ordinary admissions,
// and it reports no fences.
func readInputFences(ctx context.Context, q queryer) ([]InputFence, error) {
	if exists, err := fenceSubjectExists(ctx, q); err != nil || exists {
		return nil, err
	}
	ids, err := stringList(ctx, q, "SELECT transport_id FROM admissions WHERE domain='input' ORDER BY transport_id")
	if err != nil {
		return nil, err
	}
	var out []InputFence
	for _, id := range ids {
		d, r, err := loadAdmission(ctx, q, "input", id)
		if err != nil {
			return nil, err
		}
		if d.Target != InputFenceTarget {
			continue
		}
		want := fenceDescriptor(id)
		if !reflect.DeepEqual(d, want) || r.Accepted || r.Reason != "target_missing" || r.Bound != nil || r.ObservationID != "" {
			return nil, corrupt("input fence shape")
		}
		out = append(out, fenceState(d, r))
	}
	return out, nil
}
