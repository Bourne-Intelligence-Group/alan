package executor

// Adoption of a peer's settlement statement (alan-protocol 0.1.0 EFF-19 to
// EFF-30, ALN-137), for formats 150-157.
//
// A statement settles a call only if it is internally consistent and is about
// exactly this call: its key, the peer, subject and obligation of the
// capability's route, and the attempt this store dispatched. What remains
// assumed is that the statement is authentic, which the caller establishes,
// and true, which nothing here can check. Evidence against an adoption is
// retained and shown as contested; it never changes the adoption.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

// ErrFenceRefused reports a fence for the call of a peer this store settles
// its own calls with. Nothing was recorded.
var ErrFenceRefused = errors.New("fence refused")

func (st PeerStatement) evidence() PeerEvidence {
	return PeerEvidence{Key: st.Key, Answer: st.Answer, Payload: st.Payload}
}

// consistent is EFF-29: the statement's own fields agree with each other.
func (st PeerStatement) consistent() error {
	target := st.Subject != "" && st.Obligation != ""
	switch st.Answer {
	case PeerAdmitted:
		if !target || st.Payload == nil || st.Attempt < 1 {
			return errors.New("an admitted statement needs a subject, an obligation, a payload and an attempt")
		}
		if !validAdmissionPayload(st.Payload) {
			return errors.New("invalid payload")
		}
	case PeerRefused:
		if !target || st.Payload != nil || st.Attempt != 0 {
			return errors.New("a refused statement has a subject and an obligation only")
		}
	case PeerFenced:
		if st.Subject != "" || st.Obligation != "" || st.Payload != nil || st.Attempt != 0 {
			return errors.New("a fenced statement has no subject, obligation, payload or attempt")
		}
	default:
		return errors.New("unknown answer")
	}
	if st.Issuer == "" || st.Key == "" {
		return errors.New("no issuer or key")
	}
	for _, s := range []string{st.Issuer, st.Key, st.Subject, st.Obligation} {
		if !utf8.ValidString(s) {
			return errors.New("invalid UTF-8")
		}
	}
	return nil
}

var errNoRoute = errors.New("no_route")

// checkStatement reports why st cannot settle the call of attempt a, which the
// owner of gateEpoch dispatched. errNoRoute is a fault of the call; any other
// error is one of the statement (EFF-25, EFF-29).
func checkStatement(st PeerStatement, a AdapterAttempt, routes map[string]PeerRoute, gateEpoch int64, limits Limits) error {
	route, ok := routes[a.Intent.Target]
	if !ok {
		return errNoRoute
	}
	if err := st.consistent(); err != nil {
		return err
	}
	if err := limits.protocol.checkStatement(st); err != nil {
		return err
	}
	switch {
	case st.Key != a.Prepared.Request.Key:
		return errors.New("key_mismatch")
	case st.Issuer != route.Namespace:
		return errors.New("issuer_mismatch")
	case st.Answer != PeerFenced && (st.Subject != route.Subject || st.Obligation != route.Obligation):
		return errors.New("scope_mismatch")
	case st.Answer == PeerAdmitted && st.Attempt != gateEpoch:
		return errors.New("attempt_mismatch")
	}
	o, err := peerAdoptionObservation(a, st.evidence())
	if err != nil {
		return err
	}
	if checkSize(o, limits.MaxObservationBytes) != nil {
		return errors.New("payload_too_large")
	}
	return nil
}

func invalidStatement(err error) error {
	if errors.Is(err, errNoRoute) {
		return fmt.Errorf("%w: %w: the capability has no peer route", ErrAdoptionRefused, err)
	}
	return fmt.Errorf("%w: %w: %w", ErrAdoptionRefused, fs.ErrInvalid, err)
}

func sameStatement(a, b PeerStatement) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// AdoptStatement adopts a peer's statement as the result of one gated adapter
// send whose outcome is unknown. basis is the one UnknownBasis reports, and
// the rules for the call are a release's.
//
// The caller vouches that the statement came from the store it names as its
// issuer, for example from that store's FenceStatement. This store checks that
// the statement is consistent and applies to the call. It cannot check that
// the statement is true.
//
// Repeating a committed adoption returns it. A different applicable statement
// is retained as a conflict, at most 16 per call, and returns the original
// adoption with ErrAdoptionConflict. ErrAdoptionRefused reports a call that
// cannot be adopted now; a statement at fault also matches fs.ErrInvalid.
func (s *Store) AdoptStatement(ctx context.Context, basis ReleaseBasis, statement PeerStatement) (PeerAdoption, error) {
	if err := s.limits.protocol.checkStatement(statement); err != nil {
		return PeerAdoption{}, invalidStatement(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return PeerAdoption{}, sql.ErrConnDone
	}
	if !s.peerSettlement {
		return PeerAdoption{}, fmt.Errorf("%w: no_peer_settlement: the store was created without PeerSettlement", ErrAdoptionRefused)
	}
	if !s.statements {
		return PeerAdoption{}, fmt.Errorf("this store holds no peer routes, use AdoptPeerAnswer: %w", ErrVersion)
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return PeerAdoption{}, err
	}
	defer tx.Rollback()
	routes, err := readPeerRoutes(ctx, tx)
	if err != nil {
		return PeerAdoption{}, err
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT descriptor FROM peer_adoptions WHERE intent_id=?", basis.Operation).Scan(&raw)
	if err == nil {
		var prior PeerAdoption
		if decode(raw, &prior) != nil || !sameJSON(raw, prior) || prior.Statement == nil {
			return PeerAdoption{}, corrupt("adoption encoding")
		}
		if prior.Basis != basis {
			return PeerAdoption{}, ErrStale
		}
		a, err := loadAdapterAttempt(ctx, tx, basis.Operation)
		if err != nil {
			return PeerAdoption{}, err
		}
		if err = checkStatement(statement, a, routes, basis.GateEpoch, s.limits); err != nil {
			return PeerAdoption{}, invalidStatement(err)
		}
		if sameStatement(statement, *prior.Statement) {
			return prior, nil
		}
		if err = s.recordConflictingStatement(ctx, tx, basis, statement); err != nil {
			return PeerAdoption{}, err
		}
		return prior, ErrAdoptionConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return PeerAdoption{}, err
	}
	var fault error
	_, run, o, why, err := checkUnknownAwait(ctx, tx, basis, s.limits, func(a AdapterAttempt) (Observation, error) {
		if fault = checkStatement(statement, a, routes, basis.GateEpoch, s.limits); fault != nil {
			return Observation{}, fault
		}
		return peerAdoptionObservation(a, statement.evidence())
	})
	if err != nil {
		return PeerAdoption{}, err
	}
	if fault != nil {
		return PeerAdoption{}, invalidStatement(fault)
	}
	if why != "" {
		return PeerAdoption{}, fmt.Errorf("%w: %s", ErrAdoptionRefused, why)
	}
	return s.recordAdoption(ctx, tx, run, o, PeerAdoption{Basis: basis, Statement: &statement})
}

// recordConflictingStatement retains a statement that contradicts an
// adoption, once, up to the bound. The first is always retained.
func (s *Store) recordConflictingStatement(ctx context.Context, tx *sql.Tx, basis ReleaseBasis, statement PeerStatement) error {
	prior, err := readConflictingStatements(ctx, tx, basis.Operation)
	if err != nil {
		return err
	}
	for _, st := range prior {
		if sameStatement(st, statement) {
			return nil
		}
	}
	if len(prior) >= maxPeerConflictsPerKey {
		return nil
	}
	raw, err := json.Marshal(statement)
	if err != nil {
		return err
	}
	var position int64
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(position),0)+1 FROM peer_adoption_conflicts").Scan(&position); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO peer_adoption_conflicts(position,intent_id,descriptor) VALUES(?,?,?)", position, basis.Operation, raw); err != nil {
		return err
	}
	if err = appendAdmission(ctx, tx, "conflict", admissionRef(basis.Operation, position)); err != nil {
		return err
	}
	event := boundary.Event{Boundary: "contest.staged", Phase: "pre-commit", Subject: basis.Run.Subject, Generation: basis.Run.Generation, Intent: basis.Operation}
	if err = boundary.Reached(ctx, event); err != nil {
		return err
	}
	return s.commitOwnedTx(ctx, tx)
}

func readConflictingStatements(ctx context.Context, q queryer, operation string) ([]PeerStatement, error) {
	rows, err := q.QueryContext(ctx, "SELECT descriptor FROM peer_adoption_conflicts WHERE intent_id=? ORDER BY position", operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PeerStatement
	for rows.Next() {
		var raw []byte
		var st PeerStatement
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if decode(raw, &st) != nil || !sameJSON(raw, st) {
			return nil, corrupt("conflicting statement encoding")
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func validateConflictingStatements(ctx context.Context, q queryer, adoption PeerAdoption, a AdapterAttempt, routes map[string]PeerRoute, limits Limits) error {
	conflicts, err := readConflictingStatements(ctx, q, adoption.Basis.Operation)
	if err != nil {
		return err
	}
	if len(conflicts) > maxPeerConflictsPerKey {
		return corrupt("conflicting statement count")
	}
	for i, st := range conflicts {
		if err = checkStatement(st, a, routes, adoption.Basis.GateEpoch, limits); err != nil {
			return corrupt("conflicting statement: %v", err)
		}
		if sameStatement(st, *adoption.Statement) {
			return corrupt("conflicting statement equals the adopted one")
		}
		for _, earlier := range conflicts[:i] {
			if sameStatement(st, earlier) {
				return corrupt("repeated conflicting statement")
			}
		}
	}
	return nil
}

// adoptionContested reports whether retained evidence contradicts an adoption
// (EFF-30): a differing answer, or a late result with an output that is not
// the adopted one. It is computed from rows Replay has checked.
func adoptionContested(ctx context.Context, q queryer, adoption PeerAdoption) (bool, error) {
	operation := adoption.Basis.Operation
	var conflicts, late int
	if err := q.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM peer_adoption_conflicts WHERE intent_id=?),(SELECT count(*) FROM peer_late_results WHERE intent_id=?)", operation, operation).Scan(&conflicts, &late); err != nil {
		return false, err
	}
	if conflicts != 0 || late == 0 {
		return conflicts != 0, nil
	}
	result, err := loadAdapterResult(ctx, q, operation)
	if err != nil {
		return false, err
	}
	if !result.Values["valid"].Flag {
		return false, nil
	}
	a, err := loadAdapterAttempt(ctx, q, operation)
	if err != nil {
		return false, err
	}
	adopted, _ := effects.Result(a.Prepared.Request.Output.Record, peerCandidate(a, adoption.answer()))
	for name, value := range result.Values {
		if !value.Equal(adopted[name]) {
			return true, nil
		}
	}
	return false, nil
}

func countContested(ctx context.Context, q queryer) (int, error) {
	peer, err := peerSettlementFormatIn(ctx, q)
	if err != nil || !peer {
		return 0, err
	}
	adoptions, err := readPeerAdoptions(ctx, q)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range adoptions {
		contested, err := adoptionContested(ctx, q, r.PeerAdoption)
		if err != nil {
			return 0, err
		}
		if contested {
			n++
		}
	}
	return n, nil
}

// checkFenceDirection refuses to answer for a call of a peer this store has a
// route to. Settlement in both directions between two stores needs a protocol
// that alan-protocol 0.1 does not have.
func checkFenceDirection(ctx context.Context, q queryer, transportID string) error {
	// Any spelling of an external key counts: [version, namespace, intent].
	var key []any
	if json.Unmarshal([]byte(transportID), &key) != nil || len(key) != 3 {
		return nil
	}
	sender, ok := key[1].(string)
	if !ok {
		return nil
	}
	routes, err := readPeerRoutes(ctx, q)
	if err != nil {
		return err
	}
	for capability, r := range routes {
		if r.Namespace == sender {
			return fmt.Errorf("%w: this store settles capability %q with that peer, and settlement between two stores runs in one direction", ErrFenceRefused, capability)
		}
	}
	return nil
}
