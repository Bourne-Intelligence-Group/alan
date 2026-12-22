package executor

// Peer settlement: adoption of a peer's stable answer for one unknown adapter
// send. This is the runtime port of alan-research ALN-83 (the originating
// commit is cited in docs/research-ports/peer-settlement.md); the contract is
// alan-research docs/foundational/phase4i/00-contract.md P5 and review
// decision D1 in docs/foundational/phase4j/01-decisions.md.
//
// Formats 51-54 (release_formats.go) and 150-157 (settlement_formats.go) hold
// adoptions, in three tables. The latter adopt a full statement that is checked
// against the call and its route (statement.go); this file has what both
// share, and AdoptPeerAnswer of the former. An adoption binds the peer's answer for the send's
// own key to the program's Await for that send:
//
//   - "admitted": the peer durably accepted the send. The Await binds a
//     validated result whose fields are the peer's output payload.
//   - "fenced" or "refused": the peer durably holds a fence or a refusal under
//     the key, so the send can never apply. The Await binds a known
//     not-applied result (valid=false, disposition peer_not_applied).
//
// Unlike a release, an adoption is a result: it claims what happened, on the
// strength of the peer's answer, and it settles the operation. The executor
// checks the binding of that answer to the send's key, not its truth; a
// truthful, non-rolled-back peer stays an assumption (Phase 4I P3, Phase 4J
// W5 and W6).
//
// First answer wins (D1). Once an adoption commits, a different answer for the
// same send is retained as a conflict and never replaces it. A transport result
// that arrives after the adoption is retained as late evidence and never
// consumed, as after a release (R5).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

const (
	// PeerAdmitted, PeerRefused and PeerFenced are the stable answers a peer
	// may give for a key (Phase 4I P2). A peer never answers "absent".
	PeerAdmitted = "admitted"
	PeerRefused  = "refused"
	PeerFenced   = "fenced"

	// peerNotAppliedDisposition is what the Await binds after a fenced or
	// refused answer is adopted.
	peerNotAppliedDisposition = "peer_not_applied"

	maxPeerReceiptBytes    = 512
	maxPeerConflictsPerKey = 16
)

const peerSettlementDDL = `
CREATE TABLE peer_adoptions(intent_id TEXT PRIMARY KEY REFERENCES dispatch_gates(intent_id), decision INTEGER NOT NULL UNIQUE CHECK(decision>0), descriptor BLOB NOT NULL, observation_id TEXT NOT NULL UNIQUE REFERENCES observations(id));
CREATE TABLE peer_adoption_conflicts(position INTEGER PRIMARY KEY CHECK(position>0), intent_id TEXT NOT NULL REFERENCES peer_adoptions(intent_id), descriptor BLOB NOT NULL);
CREATE TABLE peer_late_results(intent_id TEXT PRIMARY KEY REFERENCES peer_adoptions(intent_id));
`

var peerSettlementTables = []string{"peer_adoptions", "peer_adoption_conflicts", "peer_late_results"}

// ErrAdoptionRefused reports an adoption whose preconditions do not hold. Its
// message names the reason. A changed basis or a settled operation is ErrStale.
var ErrAdoptionRefused = errors.New("adoption refused")

// ErrAdoptionConflict reports a peer answer that differs from the answer
// already adopted for the same send. The answer was retained as a conflict;
// the adoption is unchanged.
var ErrAdoptionConflict = fmt.Errorf("%w: adoption conflict", ErrConflict)

// PeerEvidence is a peer's answer for one key.
type PeerEvidence struct {
	// Key is the key the peer answered for. It must equal the send's own key
	// (its external key), so evidence for one attempt cannot settle another.
	Key string
	// Answer is PeerAdmitted, PeerRefused or PeerFenced.
	Answer string
	// Payload is the send's output record as the peer reports it. Required,
	// and validated against the effect's output schema, for PeerAdmitted;
	// empty otherwise.
	Payload map[string]Value `json:",omitempty"`
	// Receipt is optional opaque peer evidence, retained verbatim (at most
	// 512 bytes of UTF-8).
	Receipt string `json:",omitempty"`
}

// PeerAdoption is the retained adoption.
type PeerAdoption struct {
	Basis ReleaseBasis
	// Evidence is the answer AdoptPeerAnswer adopted (formats 51-54).
	Evidence PeerEvidence `json:",omitzero"`
	// Statement is the statement AdoptStatement adopted (formats 150-157).
	Statement *PeerStatement `json:",omitempty"`
	// Epoch is the adopting owner's epoch. It exceeds Basis.GateEpoch.
	Epoch int64
	// RunSequence is the run's sequence while it waited at the Await.
	RunSequence   int64
	ObservationID string
}

// Applied reports whether the adoption claims that the send applied.
func (a PeerAdoption) Applied() bool { return a.answer().Answer == PeerAdmitted }

// answer is what the adoption binds, whichever form it was given in.
func (a PeerAdoption) answer() PeerEvidence {
	if a.Statement != nil {
		return a.Statement.evidence()
	}
	return a.Evidence
}

func peerSettlementFormatIn(ctx context.Context, q queryer) (bool, error) {
	stored, err := storedSchemaNumber(ctx, q)
	return isPeerSettlementFormat(stored), err
}

func (e PeerEvidence) check() error {
	if e.Key == "" || !utf8.ValidString(e.Key) || len(e.Receipt) > maxPeerReceiptBytes || !utf8.ValidString(e.Receipt) {
		return errors.New("invalid_evidence")
	}
	switch e.Answer {
	case PeerAdmitted:
		if e.Payload == nil || !validAdmissionPayload(e.Payload) {
			return errors.New("invalid_evidence")
		}
	case PeerRefused, PeerFenced:
		if len(e.Payload) != 0 {
			return errors.New("invalid_evidence")
		}
	default:
		return errors.New("invalid_answer")
	}
	return nil
}

func peerAdoptionObservationID(operation string) string {
	return identity("observation", "peer-adoption", operation)
}

// peerCandidate is the candidate an adoption stands for. An admitted answer is
// a validated candidate carrying the peer's payload; any other answer is a
// known not-applied candidate with no payload.
func peerCandidate(a AdapterAttempt, e PeerEvidence) effects.Candidate {
	c := effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: peerNotAppliedDisposition}
	if e.Answer == PeerAdmitted {
		c.Disposition = "validated"
		c.Payload = e.Payload
	}
	return c
}

// peerAdoptionObservation is the adapter observation an adoption delivers. It
// equals the observation a settled result with the same candidate would
// deliver, except for its identity.
func peerAdoptionObservation(a AdapterAttempt, e PeerEvidence) (Observation, error) {
	values, d := effects.Result(a.Prepared.Request.Output.Record, peerCandidate(a, e))
	if e.Answer == PeerAdmitted && d != "validated" {
		return Observation{}, errors.New("payload_invalid")
	}
	o := observationFor(adapterDescriptor(a, AdapterResult{Values: values}), a.Intent.Run)
	o.ID = peerAdoptionObservationID(a.Intent.ID)
	return o, nil
}

type retainedAdoption struct {
	PeerAdoption
	decision int64
	raw      []byte
}

func readPeerAdoptions(ctx context.Context, q queryer) ([]retainedAdoption, error) {
	rows, err := q.QueryContext(ctx, "SELECT intent_id,decision,descriptor,observation_id FROM peer_adoptions ORDER BY decision")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []retainedAdoption
	for rows.Next() {
		var r retainedAdoption
		var id, observation string
		if err = rows.Scan(&id, &r.decision, &r.raw, &observation); err != nil {
			return nil, err
		}
		if decode(r.raw, &r.PeerAdoption) != nil || !sameJSON(r.raw, r.PeerAdoption) || r.Basis.Operation != id || r.ObservationID != observation || observation != peerAdoptionObservationID(id) {
			return nil, corrupt("adoption encoding")
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func readPeerConflicts(ctx context.Context, q queryer, operation string) ([]PeerEvidence, error) {
	rows, err := q.QueryContext(ctx, "SELECT descriptor FROM peer_adoption_conflicts WHERE intent_id=? ORDER BY position", operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PeerEvidence{}
	for rows.Next() {
		var raw []byte
		var e PeerEvidence
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if decode(raw, &e) != nil || !sameJSON(raw, e) {
			return nil, corrupt("adoption conflict encoding")
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AdoptPeerAnswer adopts a peer's stable answer as the result of one gated
// adapter send whose outcome is unknown (Phase 4I P5, D1). The basis is the
// one UnknownBasis reports; the rules are a release's (R1, R2, R6, the run
// waits at the send's Await), plus: the evidence is bound to the send's own
// key, and an admitted answer's payload satisfies the effect's output schema.
//
// The caller is trusted local code that obtained the answer from the peer, for
// example from the peer's Store.FenceInput. The executor does not contact the
// peer and cannot check that the answer is true.
//
// Repeating a committed adoption with the same basis and evidence returns it.
// Different evidence for an adopted send is retained as a conflict and
// returns the original adoption with ErrAdoptionConflict.
func (s *Store) AdoptPeerAnswer(ctx context.Context, basis ReleaseBasis, evidence PeerEvidence) (PeerAdoption, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return PeerAdoption{}, sql.ErrConnDone
	}
	if !s.peerSettlement {
		return PeerAdoption{}, ErrVersion
	}
	if s.statements {
		return PeerAdoption{}, fmt.Errorf("this store checks a peer's whole statement, use AdoptStatement: %w", ErrVersion)
	}
	if err := evidence.check(); err != nil {
		return PeerAdoption{}, fmt.Errorf("%w: %v", ErrAdoptionRefused, err)
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return PeerAdoption{}, err
	}
	defer tx.Rollback()
	refuse := func(why string) (PeerAdoption, error) {
		return PeerAdoption{}, fmt.Errorf("%w: %s", ErrAdoptionRefused, why)
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT descriptor FROM peer_adoptions WHERE intent_id=?", basis.Operation).Scan(&raw)
	if err == nil {
		var prior PeerAdoption
		if decode(raw, &prior) != nil || !sameJSON(raw, prior) {
			return PeerAdoption{}, corrupt("adoption encoding")
		}
		if prior.Basis != basis {
			return PeerAdoption{}, ErrStale
		}
		if evidence.Key != prior.Evidence.Key {
			return refuse("key_mismatch")
		}
		if reflect.DeepEqual(evidence, prior.Evidence) {
			return prior, nil
		}
		return prior, s.recordPeerConflict(ctx, tx, basis.Operation, evidence)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return PeerAdoption{}, err
	}
	_, run, o, why, err := checkUnknownAwait(ctx, tx, basis, s.limits, func(a AdapterAttempt) (Observation, error) {
		// D1, AD3: evidence for another key never settles this send.
		if evidence.Key != a.Prepared.Request.Key {
			return Observation{}, errors.New("key_mismatch")
		}
		return peerAdoptionObservation(a, evidence)
	})
	if err != nil {
		return PeerAdoption{}, err
	}
	if why != "" {
		return refuse(why)
	}
	return s.recordAdoption(ctx, tx, run, o, PeerAdoption{Basis: basis, Evidence: evidence})
}

// recordAdoption commits an adoption the caller has checked, with the
// observation o it delivers to run.
func (s *Store) recordAdoption(ctx context.Context, tx *sql.Tx, run RunState, o Observation, adoption PeerAdoption) (PeerAdoption, error) {
	basis := adoption.Basis
	adoption.Epoch, adoption.RunSequence, adoption.ObservationID = run.Epoch, run.Sequence, o.ID
	var decision int64
	err := tx.QueryRowContext(ctx, "SELECT coalesce(max(decision),0)+1 FROM peer_adoptions").Scan(&decision)
	if err != nil {
		return PeerAdoption{}, err
	}
	raw, err := json.Marshal(adoption)
	if err != nil {
		return PeerAdoption{}, err
	}
	if err = insertObservation(ctx, tx, o, s.limits); err != nil {
		return PeerAdoption{}, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO peer_adoptions VALUES(?,?,?,?)", basis.Operation, decision, raw, o.ID); err != nil {
		return PeerAdoption{}, err
	}
	if err = appendAdmission(ctx, tx, "adoption", admissionRef(basis.Operation)); err != nil {
		return PeerAdoption{}, err
	}
	event := boundary.Event{Boundary: "adoption.staged", Phase: "pre-commit", Subject: run.ID.Subject, Generation: run.ID.Generation, Epoch: run.Epoch, Sequence: run.Sequence, Intent: basis.Operation}
	if err = boundary.Reached(ctx, event); err != nil {
		return PeerAdoption{}, err
	}
	if err = s.commitOwnedTx(ctx, tx, executionDelta{run: run.ID, observations: []string{o.ID}}); err != nil {
		return PeerAdoption{}, err
	}
	return adoption, nil
}

// recordPeerConflict retains evidence that contradicts an adoption, once per
// distinct evidence, and reports ErrAdoptionConflict. The adoption is never
// rewritten (D1).
func (s *Store) recordPeerConflict(ctx context.Context, tx *sql.Tx, operation string, evidence PeerEvidence) error {
	prior, err := readPeerConflicts(ctx, tx, operation)
	if err != nil {
		return err
	}
	for _, e := range prior {
		if reflect.DeepEqual(e, evidence) {
			return ErrAdoptionConflict
		}
	}
	if len(prior) >= maxPeerConflictsPerKey {
		return ErrLimit
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO peer_adoption_conflicts(position,intent_id,descriptor) VALUES((SELECT coalesce(max(position),0)+1 FROM peer_adoption_conflicts),?,?)", operation, raw); err != nil {
		return err
	}
	if err = s.commitOwnedTx(ctx, tx); err != nil {
		return err
	}
	return ErrAdoptionConflict
}

// adoptedOperations maps each adopted operation to its adoption observation.
func adoptedOperations(ctx context.Context, q queryer) (map[string]string, error) {
	out := map[string]string{}
	peer, err := peerSettlementFormatIn(ctx, q)
	if err != nil || !peer {
		return out, err
	}
	rows, err := q.QueryContext(ctx, "SELECT intent_id,observation_id FROM peer_adoptions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, observation string
		if err = rows.Scan(&id, &observation); err != nil {
			return nil, err
		}
		out[id] = observation
	}
	return out, rows.Err()
}

// recordPeerLateResult marks a transport result recorded after its operation's
// adoption, in the result's own transaction. Replay uses it to show that no
// result preceded the adoption.
func recordPeerLateResult(ctx context.Context, tx *sql.Tx, id string) error {
	peer, err := peerSettlementFormatIn(ctx, tx)
	if err != nil || !peer {
		return err
	}
	var n int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM peer_adoptions WHERE intent_id=?", id).Scan(&n); err != nil || n == 0 {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO peer_late_results VALUES(?)", id); err != nil {
		return err
	}
	return appendAdmission(ctx, tx, "peer-late", admissionRef(id))
}

// validatePeerAdoptions is Replay's independent check of every adoption. It
// checks the binding of each answer to its send and to the run's history; it
// cannot check that the peer's answer was true (Phase 4J, replay result).
func validatePeerAdoptions(ctx context.Context, q queryer, limits Limits) error {
	peer, err := peerSettlementFormatIn(ctx, q)
	if err != nil || !peer {
		return err
	}
	adoptions, err := readPeerAdoptions(ctx, q)
	if err != nil {
		return err
	}
	observations, err := readObservations(ctx, q, limits)
	if err != nil {
		return err
	}
	statements, err := adoptsStatementsIn(ctx, q)
	if err != nil {
		return err
	}
	var routes map[string]PeerRoute
	if statements {
		namespace, err := readNamespace(ctx, q)
		if err != nil {
			return err
		}
		if routes, err = validatePeerRoutes(ctx, q, namespace); err != nil {
			return err
		}
	}
	for i, r := range adoptions {
		if r.decision != int64(i+1) {
			return corrupt("adoption decision order")
		}
		if statements != (r.Statement != nil) || statements && !reflect.DeepEqual(r.Evidence, PeerEvidence{}) {
			return corrupt("adoption form does not match the store's format")
		}
		if !statements && r.Evidence.check() != nil {
			return corrupt("adoption evidence")
		}
		a, err := loadAdapterAttempt(ctx, q, r.Basis.Operation)
		if err != nil {
			return err
		}
		var gateEpoch int64
		if err = q.QueryRowContext(ctx, "SELECT epoch FROM dispatch_gates WHERE intent_id=?", r.Basis.Operation).Scan(&gateEpoch); err != nil {
			return err
		}
		if !a.Allowed || a.Intent.Run != r.Basis.Run || a.Prepared.Digest != r.Basis.PreparedDigest || gateEpoch != r.Basis.GateEpoch {
			return corrupt("adoption basis does not match its gate")
		}
		if r.answer().Key != a.Prepared.Request.Key {
			return corrupt("adoption evidence bound to another key")
		}
		if statements {
			if err = checkStatement(*r.Statement, a, routes, gateEpoch, limits); err != nil {
				return corrupt("adopted statement: %v", err)
			}
		}
		if r.Basis.GateEpoch >= r.Epoch {
			return corrupt("adoption by the gate's own owner")
		}
		var released int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM unknown_releases WHERE intent_id=?", r.Basis.Operation).Scan(&released); err != nil {
			return err
		}
		if released != 0 {
			return corrupt("adopted operation was also released")
		}
		run, err := loadRun(ctx, q, r.Basis.Run)
		if err != nil {
			return err
		}
		if r.Epoch > run.Epoch || r.RunSequence < a.Intent.Sequence || r.RunSequence > run.Sequence {
			return corrupt("adoption epoch or sequence")
		}
		var results, late int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM adapter_results WHERE intent_id=?", r.Basis.Operation).Scan(&results); err != nil {
			return err
		}
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM peer_late_results WHERE intent_id=?", r.Basis.Operation).Scan(&late); err != nil {
			return err
		}
		if results != late {
			return corrupt("result for an adopted operation is not marked late")
		}
		want, err := peerAdoptionObservation(a, r.answer())
		if err != nil {
			return corrupt("adoption payload")
		}
		o, ok := observations[r.ObservationID]
		if !ok || !reflect.DeepEqual(o.Observation, want) {
			return corrupt("adoption observation")
		}
		if err = checkDispositionConsumed(ctx, q, run, o, r.Epoch, r.RunSequence); err != nil {
			return err
		}
		for id, other := range observations {
			if id != r.ObservationID && other.Kind == "adapter" && other.Operation == r.Basis.Operation && other.consumed.Valid {
				return corrupt("adopted await consumed a result")
			}
		}
		if statements {
			if err = validateConflictingStatements(ctx, q, r.PeerAdoption, a, routes, limits); err != nil {
				return err
			}
			continue
		}
		conflicts, err := readPeerConflicts(ctx, q, r.Basis.Operation)
		if err != nil {
			return err
		}
		for j, e := range conflicts {
			if e.check() != nil || e.Key != r.Evidence.Key || reflect.DeepEqual(e, r.Evidence) {
				return corrupt("adoption conflict")
			}
			for _, f := range conflicts[:j] {
				if reflect.DeepEqual(e, f) {
					return corrupt("repeated adoption conflict")
				}
			}
		}
		if len(conflicts) > maxPeerConflictsPerKey {
			return corrupt("adoption conflict count")
		}
	}
	for _, query := range []string{
		"SELECT count(*) FROM peer_adoption_conflicts c LEFT JOIN peer_adoptions a ON a.intent_id=c.intent_id WHERE a.intent_id IS NULL",
		"SELECT count(*) FROM peer_late_results l LEFT JOIN peer_adoptions a ON a.intent_id=l.intent_id WHERE a.intent_id IS NULL",
	} {
		var n int
		if err = q.QueryRowContext(ctx, query).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return corrupt("orphan adoption record")
		}
	}
	var positions, top int
	if err = q.QueryRowContext(ctx, "SELECT count(*),coalesce(max(position),0) FROM peer_adoption_conflicts").Scan(&positions, &top); err != nil {
		return err
	}
	if positions != top {
		return corrupt("adoption conflict positions")
	}
	return nil
}

// checkDispositionConsumed checks that a release or adoption observation was
// consumed by the run's next step after it was made, or that the run is still
// waiting for it.
func checkDispositionConsumed(ctx context.Context, q queryer, run RunState, o retainedObservation, epoch, runSequence int64) error {
	if o.consumed.Valid {
		if o.consumed.Int64 != runSequence+1 {
			return corrupt("disposition consumed out of order")
		}
		var at int64
		if err := q.QueryRowContext(ctx, "SELECT epoch FROM history WHERE subject=? AND generation=? AND sequence=?", run.ID.Subject, run.ID.Generation, o.consumed.Int64).Scan(&at); err != nil {
			return err
		}
		if at < epoch {
			return corrupt("disposition consumed before it was made")
		}
	} else if run.Sequence != runSequence {
		return corrupt("run moved past an unconsumed disposition")
	}
	if runSequence > 0 {
		var at int64
		if err := q.QueryRowContext(ctx, "SELECT epoch FROM history WHERE subject=? AND generation=? AND sequence=?", run.ID.Subject, run.ID.Generation, runSequence).Scan(&at); err != nil {
			return err
		}
		if at > epoch {
			return corrupt("disposition precedes the step it waited at")
		}
	}
	return nil
}

// PeerAdoptionStatus is inspection's view of one adoption. Conflicts are peer
// answers that disagree with it, in arrival order; LateResult is a transport
// result retained after it. Neither is ever consumed.
type PeerAdoptionStatus struct {
	Adoption   PeerAdoption
	Consumed   bool
	Conflicts  []PeerEvidence
	LateResult bool
	// ConflictingStatements is Conflicts for a store that adopts statements
	// (formats 150-157): at most 16, the first ones that arrived.
	ConflictingStatements []PeerStatement `json:",omitempty"`
	// Contested reports that retained evidence contradicts the adoption: a
	// different answer for the same call, or a late result with an output the
	// adoption did not bind. It is permanent, and never changes the adoption.
	Contested bool `json:",omitempty"`
}

func peerAdoptionStatuses(ctx context.Context, q queryer) ([]PeerAdoptionStatus, error) {
	adoptions, err := readPeerAdoptions(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []PeerAdoptionStatus{}
	for _, r := range adoptions {
		st := PeerAdoptionStatus{Adoption: r.PeerAdoption}
		var consumed sql.NullInt64
		if err = q.QueryRowContext(ctx, "SELECT consumed_sequence FROM observations WHERE id=?", r.ObservationID).Scan(&consumed); err != nil {
			return nil, err
		}
		st.Consumed = consumed.Valid
		if r.Statement == nil {
			st.Conflicts, err = readPeerConflicts(ctx, q, r.Basis.Operation)
		} else {
			st.Conflicts = []PeerEvidence{}
			st.ConflictingStatements, err = readConflictingStatements(ctx, q, r.Basis.Operation)
		}
		if err != nil {
			return nil, err
		}
		var n int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM peer_late_results WHERE intent_id=?", r.Basis.Operation).Scan(&n); err != nil {
			return nil, err
		}
		st.LateResult = n == 1
		if st.Contested, err = adoptionContested(ctx, q, r.PeerAdoption); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}
