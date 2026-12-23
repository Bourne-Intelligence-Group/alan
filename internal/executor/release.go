package executor

// Phase 4E: operator release of one settled unknown adapter await. This is
// the runtime port of alan-research commit 657722cc (ALN-55); the contract is
// alan-research docs/foundational/phase4e/00-contract.md, rules R1-R7, and
// the port note is docs/research-ports/unknown-release.md.
//
// Only formats 47-50 hold release facts (see release_formats.go). A release binds a known
// non-result (valid=false, disposition released_unknown) to the program's
// Await for one adapter operation whose dispatch gate was admitted by an
// earlier owner epoch and which has no retained result. It never records a
// result, never settles the operation, and never authorizes another send.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

const (
	// releasedDisposition is what the program's Await binds after a release.
	releasedDisposition = "released_unknown"
	// duplicateDisposition is the R4 fence's known refusal.
	duplicateDisposition = "unresolved_duplicate"

	maxReleaseReasonBytes = 512
)

const releaseSchemaDDL = `
CREATE TABLE dispatch_gates(intent_id TEXT PRIMARY KEY REFERENCES adapter_attempts(intent_id), epoch INTEGER NOT NULL CHECK(epoch>0));
CREATE TABLE unknown_releases(intent_id TEXT PRIMARY KEY REFERENCES dispatch_gates(intent_id), decision INTEGER NOT NULL UNIQUE CHECK(decision>0), descriptor BLOB NOT NULL, observation_id TEXT NOT NULL UNIQUE REFERENCES observations(id));
CREATE TABLE late_results(intent_id TEXT PRIMARY KEY REFERENCES unknown_releases(intent_id));
`

var releaseTables = []string{"dispatch_gates", "unknown_releases", "late_results"}

// ErrReleaseRefused reports a release whose preconditions do not hold. Its
// message names the reason. A changed basis is ErrStale instead (R2).
var ErrReleaseRefused = errors.New("release refused")

// ReleaseBasis is what an operator reads from inspection and submits. Every
// field is rechecked in the release transaction (R2).
type ReleaseBasis struct {
	Run            RunID
	Operation      string
	PreparedDigest string
	GateEpoch      int64
}

// UnknownRelease is the retained release fact.
type UnknownRelease struct {
	Basis ReleaseBasis
	// Epoch is the releasing owner's epoch for the run. It exceeds GateEpoch.
	Epoch int64
	// RunSequence is the run's sequence while it waited at the Await.
	RunSequence   int64
	Reason        string
	ObservationID string
}

func releaseFormatIn(ctx context.Context, q queryer) (bool, error) {
	stored, err := storedSchemaNumber(ctx, q)
	return isReleaseFormat(stored), err
}

// deniedDisposition is the disposition a refused attempt's program observes.
func deniedDisposition(a AdapterAttempt) string {
	switch {
	case a.Reason == duplicateDisposition:
		return duplicateDisposition
	case a.Reason == "grant_denied" || a.Authority != nil && !a.Authority.Allowed:
		return "grant_denied"
	}
	return "source_denied"
}

func releaseObservationID(operation string) string {
	return identity("observation", "adapter-release", operation)
}

// releaseObservation is the adapter observation a release delivers. It equals
// the observation a settled result would deliver, except for its identity and
// its payload, which carries no evidence: valid=false, released_unknown, and
// typed defaults for every result field (R3).
func releaseObservation(a AdapterAttempt) Observation {
	values, _ := effects.Result(a.Prepared.Request.Output.Record, effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: releasedDisposition})
	o := observationFor(adapterDescriptor(a, AdapterResult{Values: values}), a.Intent.Run)
	o.ID = releaseObservationID(a.Intent.ID)
	return o
}

// recordDispatchGate retains the epoch of the owner that admits an allowed
// adapter gate, in the gate's own transaction.
// reading is the clock at the gate when the run waits for the call until a
// deadline, and nil otherwise.
func recordDispatchGate(ctx context.Context, tx *sql.Tx, id string, epoch int64, reading *int64) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO dispatch_gates VALUES(?,?)", id, epoch); err != nil {
		return err
	}
	if reading != nil {
		if _, err := tx.ExecContext(ctx, "INSERT INTO gate_readings VALUES(?,?)", id, *reading); err != nil {
			return err
		}
	}
	return appendAdmission(ctx, tx, "gate", admissionRef(id))
}

// fencedDuplicate reports whether intent repeats a released operation of its
// own run byte for byte (R4): same effect, capability and typed parameters,
// committed after the release. It reads only retained rows, so Replay
// recomputes the same answer. A store with deadlines on calls also refuses a
// repeat of a call that timed out (repeatsTimedOutCall).
func fencedDuplicate(ctx context.Context, q queryer, intent Intent) (bool, error) {
	releases, err := readReleases(ctx, q)
	if err != nil {
		return false, err
	}
	payload, err := json.Marshal(intent.Payload)
	if err != nil {
		return false, err
	}
	for _, r := range releases {
		if r.Basis.Run != intent.Run || intent.Sequence <= r.RunSequence {
			continue
		}
		released, err := loadIntent(ctx, q, r.Basis.Operation)
		if err != nil {
			return false, err
		}
		prior, err := json.Marshal(released.Payload)
		if err != nil {
			return false, err
		}
		if released.Kind == intent.Kind && released.Target == intent.Target && released.Obligation == intent.Obligation && bytes.Equal(prior, payload) {
			return true, nil
		}
	}
	return repeatsTimedOutCall(ctx, q, intent, payload)
}

type retainedRelease struct {
	UnknownRelease
	decision int64
	raw      []byte
}

func readReleases(ctx context.Context, q queryer) ([]retainedRelease, error) {
	rows, err := q.QueryContext(ctx, "SELECT intent_id,decision,descriptor,observation_id FROM unknown_releases ORDER BY decision")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []retainedRelease
	for rows.Next() {
		var r retainedRelease
		var id, observation string
		if err = rows.Scan(&id, &r.decision, &r.raw, &observation); err != nil {
			return nil, err
		}
		if decode(r.raw, &r.UnknownRelease) != nil || !sameJSON(r.raw, r.UnknownRelease) || r.Basis.Operation != id || r.ObservationID != observation || observation != releaseObservationID(id) {
			return nil, corrupt("release encoding")
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// releasedOperations maps each released or adopted operation to its release
// or adoption observation. Only that observation can satisfy the operation's
// Await (R5, R7, and the same rule for adoptions).
func releasedOperations(ctx context.Context, q queryer) (map[string]string, error) {
	out, err := adoptedOperations(ctx, q)
	if err != nil {
		return nil, err
	}
	release, err := releaseFormatIn(ctx, q)
	if err != nil || !release {
		return out, err
	}
	rows, err := q.QueryContext(ctx, "SELECT intent_id,observation_id FROM unknown_releases")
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

// supersededByRelease reports whether o is an adapter observation for a
// released or adopted operation other than the release or adoption itself.
func supersededByRelease(released map[string]string, o Observation) bool {
	if o.Kind != "adapter" {
		return false
	}
	id, ok := released[o.Operation]
	return ok && id != o.ID
}

// supersededIn is supersededByRelease for one observation of a store.
func supersededIn(ctx context.Context, q queryer, o Observation) (bool, error) {
	if o.Kind != "adapter" {
		return false, nil
	}
	released, err := releasedOperations(ctx, q)
	return supersededByRelease(released, o), err
}

// UnknownBasis reads the release basis for one gated adapter operation. It
// does not check that a release would be accepted.
func (s *Store) UnknownBasis(ctx context.Context, operation string) (ReleaseBasis, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ReleaseBasis{}, sql.ErrConnDone
	}
	if !s.release {
		return ReleaseBasis{}, ErrVersion
	}
	a, err := loadAdapterAttempt(ctx, s.conn, operation)
	if errors.Is(err, sql.ErrNoRows) {
		return ReleaseBasis{}, fmt.Errorf("%w: not_gated", ErrReleaseRefused)
	}
	if err != nil {
		return ReleaseBasis{}, err
	}
	var epoch int64
	if err = s.conn.QueryRowContext(ctx, "SELECT epoch FROM dispatch_gates WHERE intent_id=?", operation).Scan(&epoch); errors.Is(err, sql.ErrNoRows) {
		return ReleaseBasis{}, fmt.Errorf("%w: not_gated", ErrReleaseRefused)
	} else if err != nil {
		return ReleaseBasis{}, err
	}
	return ReleaseBasis{Run: a.Intent.Run, Operation: operation, PreparedDigest: a.Prepared.Digest, GateEpoch: epoch}, nil
}

// ReleaseUnknown releases one settled unknown adapter await (R1-R3, R6). The
// operator is trusted local code with owner authority. reason is retained
// verbatim; it records why the operator accepts that the call's outcome
// stays unknown. Repeating a committed release with the same basis and reason
// returns the original decision.
func (s *Store) ReleaseUnknown(ctx context.Context, basis ReleaseBasis, reason string) (UnknownRelease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return UnknownRelease{}, sql.ErrConnDone
	}
	if !s.release {
		return UnknownRelease{}, ErrVersion
	}
	if !s.permitsRelease {
		return UnknownRelease{}, fmt.Errorf("%w: no_release: the store was created without UnknownRelease", ErrReleaseRefused)
	}
	if s.limits.protocol != nil && (len(reason) > maxReleaseReasonBytes || !utf8.ValidString(reason)) {
		return UnknownRelease{}, invalidArgument(errors.New("the release reason is over 512 bytes or not UTF-8"))
	}
	if reason == "" && s.limits.protocol == nil || len(reason) > maxReleaseReasonBytes || !utf8.ValidString(reason) {
		return UnknownRelease{}, fmt.Errorf("%w: invalid reason", ErrReleaseRefused)
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return UnknownRelease{}, err
	}
	defer tx.Rollback()
	refuse := func(why string) (UnknownRelease, error) {
		return UnknownRelease{}, fmt.Errorf("%w: %s", ErrReleaseRefused, why)
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT descriptor FROM unknown_releases WHERE intent_id=?", basis.Operation).Scan(&raw)
	if err == nil {
		var prior UnknownRelease
		if decode(raw, &prior) != nil || !sameJSON(raw, prior) {
			return UnknownRelease{}, corrupt("release encoding")
		}
		if prior.Basis != basis || prior.Reason != reason {
			return UnknownRelease{}, ErrStale
		}
		return prior, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return UnknownRelease{}, err
	}
	_, run, o, why, err := checkUnknownAwait(ctx, tx, basis, s.limits, func(a AdapterAttempt) (Observation, error) { return releaseObservation(a), nil })
	if err != nil {
		return UnknownRelease{}, err
	}
	if why != "" {
		return refuse(why)
	}
	var decision int64
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(decision),0)+1 FROM unknown_releases").Scan(&decision); err != nil {
		return UnknownRelease{}, err
	}
	release := UnknownRelease{Basis: basis, Epoch: run.Epoch, RunSequence: run.Sequence, Reason: reason, ObservationID: o.ID}
	if raw, err = json.Marshal(release); err != nil {
		return UnknownRelease{}, err
	}
	if err = insertObservation(ctx, tx, o, s.limits); err != nil {
		return UnknownRelease{}, err
	}
	// The timeout may have been recorded before, or just now because it was
	// due. It ends the wait, so the release would be left behind.
	if timedOut, err := waitFired(ctx, tx, run.ID, run.Sequence); err != nil {
		return UnknownRelease{}, err
	} else if timedOut {
		return refuse("timed_out")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO unknown_releases VALUES(?,?,?,?)", basis.Operation, decision, raw, o.ID); err != nil {
		return UnknownRelease{}, err
	}
	if err = appendAdmission(ctx, tx, "release", admissionRef(basis.Operation)); err != nil {
		return UnknownRelease{}, err
	}
	event := boundary.Event{Boundary: "release.staged", Phase: "pre-commit", Subject: run.ID.Subject, Generation: run.ID.Generation, Epoch: run.Epoch, Sequence: run.Sequence, Intent: basis.Operation}
	if err = boundary.Reached(ctx, event); err != nil {
		return UnknownRelease{}, err
	}
	if err = s.commitOwnedTx(ctx, tx, executionDelta{run: run.ID, observations: []string{o.ID}}); err != nil {
		return UnknownRelease{}, err
	}
	return release, nil
}

// checkUnknownAwait checks, inside tx, that basis names a gated adapter
// operation with no result and no operator disposition, whose gate owner has
// ended (R1), on an open run of a current subject (R6) that is waiting at the
// operation's Await now, so that observe(a) is consumed by the run's next step
// and by nothing else. A refusal is returned as a reason, and so is an error
// from observe; a changed basis, a result or an earlier disposition is
// ErrStale (R2). Release and peer adoption share it (alan-research ALN-83).
func checkUnknownAwait(ctx context.Context, tx *sql.Tx, basis ReleaseBasis, limits Limits, observe func(AdapterAttempt) (Observation, error)) (AdapterAttempt, RunState, Observation, string, error) {
	var a AdapterAttempt
	var run RunState
	var o Observation
	a, err := loadAdapterAttempt(ctx, tx, basis.Operation)
	if errors.Is(err, sql.ErrNoRows) {
		return a, run, o, "not_gated", nil
	}
	if err != nil {
		return a, run, o, "", err
	}
	if !a.Allowed {
		return a, run, o, "not_gated", nil
	}
	var gateEpoch int64
	if err = tx.QueryRowContext(ctx, "SELECT epoch FROM dispatch_gates WHERE intent_id=?", basis.Operation).Scan(&gateEpoch); errors.Is(err, sql.ErrNoRows) {
		return a, run, o, "", corrupt("allowed adapter gate without its epoch")
	} else if err != nil {
		return a, run, o, "", err
	}
	if a.Intent.Run != basis.Run || a.Prepared.Digest != basis.PreparedDigest || gateEpoch != basis.GateEpoch {
		return a, run, o, "", ErrStale
	}
	if _, err = loadAdapterResult(ctx, tx, basis.Operation); err == nil {
		return a, run, o, "", ErrStale
	} else if !errors.Is(err, sql.ErrNoRows) {
		return a, run, o, "", err
	}
	// One operator disposition per operation: a release and an adoption
	// exclude each other.
	disposed, err := releasedOperations(ctx, tx)
	if err != nil {
		return a, run, o, "", err
	}
	if _, ok := disposed[basis.Operation]; ok {
		return a, run, o, "", ErrStale
	}
	run, err = loadRun(ctx, tx, a.Intent.Run)
	if err != nil {
		return a, run, o, "", err
	}
	// R6: no disposition on a closed run or a retired or replaced subject.
	// These lines have no composition, so no scope can be closed.
	var generation int64
	var retired bool
	if err = tx.QueryRowContext(ctx, "SELECT generation,retired FROM subjects WHERE id=?", run.ID.Subject).Scan(&generation, &retired); err != nil {
		return a, run, o, "", err
	}
	switch {
	case generation != run.ID.Generation:
		return a, run, o, "source_generation_changed", nil
	case retired:
		return a, run, o, "source_retired", nil
	case run.Projection.Status != "open":
		return a, run, o, "source_closed", nil
	}
	// R1: the gate's owner has ended. A later owner never sends gated work.
	if gateEpoch >= run.Epoch {
		return a, run, o, "gate_owner_current", nil
	}
	if run.Sequence == math.MaxInt64 {
		return a, run, o, "", ErrLimit
	}
	// The run must be waiting at this operation's Await now, so the
	// disposition is consumed by its next step and by nothing else.
	if o, err = observe(a); err != nil {
		return a, run, o, err.Error(), nil
	}
	p, err := loadProgram(ctx, tx, run.ProgramID, limits)
	if err != nil {
		return a, run, o, "", err
	}
	if _, err = Reduce(p, run.Projection, &o, run.ID, run.Sequence+1, limits); err != nil {
		if errors.Is(err, ErrIneligible) {
			return a, run, o, "not_awaiting", nil
		}
		return a, run, o, "", err
	}
	return a, run, o, "", nil
}

// recordLateResult marks a result recorded after its operation's release, in
// the result's own transaction (R5). Replay uses it to show that no result
// preceded the release.
func recordLateResult(ctx context.Context, tx *sql.Tx, id string) error {
	release, err := releaseFormatIn(ctx, tx)
	if err != nil || !release {
		return err
	}
	var n int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM unknown_releases WHERE intent_id=?", id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return recordPeerLateResult(ctx, tx, id)
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO late_results VALUES(?)", id); err != nil {
		return err
	}
	return appendAdmission(ctx, tx, "late", admissionRef(id))
}

// validateReleases is Replay's independent check of every release (R7). It
// uses no adapter and no reducer beyond the ordinary history check, which
// already reduced each consumed release observation.
func validateReleases(ctx context.Context, q queryer, limits Limits) (map[string]bool, error) {
	explained := map[string]bool{}
	release, err := releaseFormatIn(ctx, q)
	if err != nil || !release {
		return explained, err
	}
	releases, err := readReleases(ctx, q)
	if err != nil {
		return nil, err
	}
	if physical, err := physicalSchemaNumber(ctx, q); err != nil {
		return nil, err
	} else if len(releases) != 0 && !permitsRelease(physical) {
		return nil, corrupt("release in a store created without it")
	}
	observations, err := readObservations(ctx, q, limits)
	if err != nil {
		return nil, err
	}
	for i, r := range releases {
		if r.decision != int64(i+1) {
			return nil, corrupt("release decision order")
		}
		a, err := loadAdapterAttempt(ctx, q, r.Basis.Operation)
		if err != nil {
			return nil, err
		}
		var gateEpoch int64
		if err = q.QueryRowContext(ctx, "SELECT epoch FROM dispatch_gates WHERE intent_id=?", r.Basis.Operation).Scan(&gateEpoch); err != nil {
			return nil, err
		}
		if !a.Allowed || a.Intent.Run != r.Basis.Run || a.Prepared.Digest != r.Basis.PreparedDigest || gateEpoch != r.Basis.GateEpoch {
			return nil, corrupt("release basis does not match its gate")
		}
		if r.Basis.GateEpoch >= r.Epoch {
			return nil, corrupt("release by the gate's own owner")
		}
		if r.Reason == "" && limits.protocol == nil || len(r.Reason) > maxReleaseReasonBytes || !utf8.ValidString(r.Reason) {
			return nil, corrupt("release reason")
		}
		run, err := loadRun(ctx, q, r.Basis.Run)
		if err != nil {
			return nil, err
		}
		if r.Epoch > run.Epoch || r.RunSequence < a.Intent.Sequence || r.RunSequence > run.Sequence {
			return nil, corrupt("release epoch or sequence")
		}
		// No result precedes the release: a retained result must carry the
		// late marker written in its own transaction.
		var results, late int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM adapter_results WHERE intent_id=?", r.Basis.Operation).Scan(&results); err != nil {
			return nil, err
		}
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM late_results WHERE intent_id=?", r.Basis.Operation).Scan(&late); err != nil {
			return nil, err
		}
		if results != late {
			return nil, corrupt("result for a released operation is not marked late")
		}
		o, ok := observations[r.ObservationID]
		if !ok || !reflect.DeepEqual(o.Observation, releaseObservation(a)) {
			return nil, corrupt("release observation")
		}
		// The release observation is consumed by the run's next step, or the
		// run is still waiting for it.
		if o.consumed.Valid {
			if o.consumed.Int64 != r.RunSequence+1 {
				return nil, corrupt("release consumed out of order")
			}
			var epoch int64
			if err = q.QueryRowContext(ctx, "SELECT epoch FROM history WHERE subject=? AND generation=? AND sequence=?", run.ID.Subject, run.ID.Generation, o.consumed.Int64).Scan(&epoch); err != nil {
				return nil, err
			}
			if epoch < r.Epoch {
				return nil, corrupt("release consumed before it was made")
			}
		} else if run.Sequence != r.RunSequence {
			return nil, corrupt("run moved past an unconsumed release")
		}
		if r.RunSequence > 0 {
			var epoch int64
			if err = q.QueryRowContext(ctx, "SELECT epoch FROM history WHERE subject=? AND generation=? AND sequence=?", run.ID.Subject, run.ID.Generation, r.RunSequence).Scan(&epoch); err != nil {
				return nil, err
			}
			if epoch > r.Epoch {
				return nil, corrupt("release precedes the step it waited at")
			}
		}
		// The await consumed the release, never a result.
		for id, other := range observations {
			if id != r.ObservationID && other.Kind == "adapter" && other.Operation == r.Basis.Operation && other.consumed.Valid {
				return nil, corrupt("released await consumed a result")
			}
		}
		explained[r.ObservationID] = true
	}
	// Every gate belongs to an allowed attempt, and every allowed attempt has a gate.
	for _, query := range []string{
		"SELECT count(*) FROM dispatch_gates g LEFT JOIN adapter_attempts a ON a.intent_id=g.intent_id WHERE a.intent_id IS NULL",
		"SELECT count(*) FROM late_results l LEFT JOIN unknown_releases r ON r.intent_id=l.intent_id WHERE r.intent_id IS NULL",
	} {
		var n int
		if err = q.QueryRowContext(ctx, query).Scan(&n); err != nil {
			return nil, err
		}
		if n != 0 {
			return nil, corrupt("orphan release record")
		}
	}
	ids, err := stringList(ctx, q, "SELECT intent_id FROM adapter_attempts ORDER BY intent_id")
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		a, err := loadAdapterAttempt(ctx, q, id)
		if err != nil {
			return nil, err
		}
		var n int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_gates WHERE intent_id=?", id).Scan(&n); err != nil {
			return nil, err
		}
		if a.Allowed != (n == 1) {
			return nil, corrupt("adapter gate epoch binding")
		}
	}
	return explained, nil
}

// ReleaseStatus is inspection's view of one release. A late result is
// evidence retained after the release; it is never consumed (R5).
type ReleaseStatus struct {
	Release    UnknownRelease
	Consumed   bool
	LateResult bool
}

func releaseStatuses(ctx context.Context, q queryer) ([]ReleaseStatus, error) {
	releases, err := readReleases(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []ReleaseStatus{}
	for _, r := range releases {
		st := ReleaseStatus{Release: r.UnknownRelease}
		var consumed sql.NullInt64
		if err = q.QueryRowContext(ctx, "SELECT consumed_sequence FROM observations WHERE id=?", r.ObservationID).Scan(&consumed); err != nil {
			return nil, err
		}
		st.Consumed = consumed.Valid
		var n int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM late_results WHERE intent_id=?", r.Basis.Operation).Scan(&n); err != nil {
			return nil, err
		}
		st.LateResult = n == 1
		out = append(out, st)
	}
	return out, nil
}

// UnknownBases lists the basis of every gated adapter operation that has no
// result and no release, in operation order. Whether each can be released
// now depends on the owner epoch and on what its run is waiting for.
func (s *Store) UnknownBases(ctx context.Context) ([]ReleaseBasis, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, sql.ErrConnDone
	}
	if !s.release {
		return nil, ErrVersion
	}
	ids, err := stringList(ctx, s.conn, `SELECT g.intent_id FROM dispatch_gates g
WHERE NOT EXISTS (SELECT 1 FROM adapter_results r WHERE r.intent_id=g.intent_id)
AND NOT EXISTS (SELECT 1 FROM unknown_releases u WHERE u.intent_id=g.intent_id) ORDER BY g.intent_id`)
	if err != nil {
		return nil, err
	}
	adopted, err := adoptedOperations(ctx, s.conn)
	if err != nil {
		return nil, err
	}
	out := []ReleaseBasis{}
	for _, id := range ids {
		if _, ok := adopted[id]; ok {
			continue
		}
		a, err := loadAdapterAttempt(ctx, s.conn, id)
		if err != nil {
			return nil, err
		}
		var epoch int64
		if err = s.conn.QueryRowContext(ctx, "SELECT epoch FROM dispatch_gates WHERE intent_id=?", id).Scan(&epoch); err != nil {
			return nil, err
		}
		out = append(out, ReleaseBasis{Run: a.Intent.Run, Operation: id, PreparedDigest: a.Prepared.Digest, GateEpoch: epoch})
	}
	return out, nil
}
