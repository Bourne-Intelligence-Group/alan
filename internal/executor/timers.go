package executor

// Timed waits: deadlines that survive a restart.
//
// A timed wait is a receive with a duration. The commit that reaches it
// retains an absolute deadline. A timeout is a firing: an ordinary retained
// observation of kind "timer" with its own place in admission order, which
// only that wait can consume. The clock decides only whether a firing may be
// added. Which observation ends the wait is decided by admission order alone,
// so replay needs no clock.
//
// A deadline is a cutoff. insertObservation adds a due firing before the
// observation it was called for, in the same transaction, so a reply that is
// admitted at or after the deadline always follows the timeout in the log.
//
// A firing says that no answer was admitted in time. It never says that
// nobody answered, and it neither settles nor withdraws anything that was
// sent. call_timers.go adds what a deadline on an adapter call needs.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
)

const (
	timerKind       = "timer"
	timerProvenance = "runtime-timer"
	tokenTag        = "alan/token/v1"
)

// MaxWait is the longest duration of a timed wait: 3,650 days.
const MaxWait = 3650 * 24 * time.Hour

// token is the text the token instruction stores. It differs for every step
// of every run of a store. It is an identifier, not a secret.
func token(id RunID, seq int64) string {
	h := sha256.Sum256([]byte(identity(tokenTag, id.Subject, id.Generation, seq)))
	return hex.EncodeToString(h[:])
}

// firingFor is the only firing the wait reached at position seq can have.
func firingFor(id RunID, seq int64) Observation {
	return Observation{
		ID:               identity("timer-firing", id.Subject, id.Generation, seq),
		Run:              id,
		Kind:             timerKind,
		Provenance:       timerProvenance,
		Source:           id.Subject,
		SourceGeneration: id.Generation,
		Operation:        identity("timed-wait", id.Subject, id.Generation, seq),
		Payload:          map[string]Value{},
	}
}

// endsTimedWait reports whether o is the firing of the timed wait that the
// commit at seq would end. A receive is one instruction, so that wait was
// reached by the commit before it.
func endsTimedWait(in Instruction, o Observation, id RunID, seq int64) bool {
	return in.Within != nil && o.Kind == timerKind && reflect.DeepEqual(o, firingLike(o, in.Match.Kind, id, seq-1))
}

// waitDuration returns the duration in milliseconds of the timed wait that
// projection has reached, or nil when it is not at one.
func waitDuration(p Program, projection Projection) (*int64, error) {
	if projection.Status != "open" || p.Code[projection.PC].Within == nil {
		return nil, nil
	}
	ms, err := intOperand(*p.Code[projection.PC].Within, projection.Data)
	if err != nil {
		return nil, fmt.Errorf("wait at pc %d: %w", projection.PC, err)
	}
	if ms < 0 || ms > MaxWait.Milliseconds() {
		return nil, fmt.Errorf("wait at pc %d: %d ms is outside 0 to 3650 days: %w", projection.PC, ms, ErrLimit)
	}
	if _, _, err = callAwaited(p, projection); err != nil {
		return nil, fmt.Errorf("wait at pc %d: %w", projection.PC, err)
	}
	return &ms, nil
}

// armWait retains the deadline of the wait that the latest commit of r reached.
func armWait(ctx context.Context, tx *sql.Tx, p Program, r RunState, duration int64) error {
	id, seq := r.ID, r.Sequence
	reading := storeclock.Read(ctx)
	if reading > math.MaxInt64-duration {
		return fmt.Errorf("deadline: %w", ErrLimit)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO timed_waits VALUES(?,?,?,?,?)", id.Subject, id.Generation, seq, reading, reading+duration); err != nil {
		return err
	}
	if call, ok, err := callAwaited(p, r.Projection); err != nil {
		return err
	} else if ok {
		if _, err = tx.ExecContext(ctx, "INSERT INTO call_waits VALUES(?,?,?,?)", id.Subject, id.Generation, seq, call); err != nil {
			return err
		}
	}
	return appendAdmission(ctx, tx, "wait", admissionRef(id.Subject, id.Generation, seq))
}

// openWait is a timed wait that its run has reached and that has not fired.
type openWait struct {
	run      RunID
	seq      int64
	deadline int64
}

// openWaitQuery finds the wait of the latest commit of a run. The firing of a
// wait has a derived ID, so its absence is checked separately.
const openWaitQuery = "SELECT w.subject,w.generation,w.sequence,w.deadline FROM runs r JOIN timed_waits w ON w.subject=r.subject AND w.generation=r.generation AND w.sequence=r.sequence"

func readOpenWaits(ctx context.Context, q queryer, query string, args ...any) ([]openWait, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var all []openWait
	for rows.Next() {
		var w openWait
		if err = rows.Scan(&w.run.Subject, &w.run.Generation, &w.seq, &w.deadline); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, w)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var out []openWait
	for _, w := range all {
		var fired int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM observations WHERE id=?", firingFor(w.run, w.seq).ID).Scan(&fired); err != nil {
			return nil, err
		}
		if fired == 0 {
			out = append(out, w)
		}
	}
	return out, nil
}

// undecided reports whether the timer of w may still fire: the run is open,
// it is the current generation of a subject that is not retired, and no
// pending observation could end the wait.
func undecided(ctx context.Context, q queryer, w openWait, limits Limits) (bool, error) {
	var generation int64
	var retired bool
	if err := q.QueryRowContext(ctx, "SELECT generation,retired FROM subjects WHERE id=?", w.run.Subject).Scan(&generation, &retired); err != nil {
		return false, err
	}
	r, err := loadRun(ctx, q, w.run)
	if err != nil {
		return false, err
	}
	if retired || generation != w.run.Generation || r.Projection.Status != "open" {
		return false, nil
	}
	p, err := loadProgram(ctx, q, r.ProgramID, limits)
	if err != nil {
		return false, err
	}
	pending, err := pendingObservations(ctx, q, w.run)
	if err != nil {
		return false, err
	}
	for _, id := range pending {
		o, err := loadObservation(ctx, q, id, limits)
		if err != nil {
			return false, err
		}
		if passedOver(p, r.Projection, o.Observation, r.ID, r.Sequence+1, limits) {
			continue
		}
		superseded, err := supersededIn(ctx, q, o.Observation)
		if err != nil {
			return false, err
		}
		if !superseded {
			return false, nil
		}
	}
	return true, nil
}

// fire adds the firing of a due, undecided wait. reading is the evidence that
// it was due. If the wait is for a call that was never sent, the call is
// withdrawn with it.
func fire(ctx context.Context, tx *sql.Tx, w openWait, reading int64, limits Limits) error {
	o := firingFor(w.run, w.seq)
	call, state, err := awaitedCall(ctx, tx, w)
	if err != nil {
		return err
	}
	if state != notACall {
		o = callFiring(w.run, w.seq, state == callSent)
	}
	descriptor, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if err = retainObservation(ctx, tx, o, descriptor, &reading); err != nil || state != callUnsent {
		return err
	}
	return withdraw(ctx, tx, call, w, limits)
}

// beforeAdmission is called for every new observation, before it is retained.
// When its run waits on time, it reads the clock once. If the deadline has
// passed and the wait is undecided, it fires the wait, and the observation
// needs no reading of its own. Otherwise it returns the reading to retain.
func beforeAdmission(ctx context.Context, tx *sql.Tx, run RunID, limits Limits) (*int64, error) {
	stored, err := physicalSchemaNumber(ctx, tx)
	if err != nil || !hasTimers(stored) {
		return nil, err
	}
	waits, err := readOpenWaits(ctx, tx, openWaitQuery+" WHERE r.subject=? AND r.generation=?", run.Subject, run.Generation)
	if err != nil || len(waits) == 0 {
		return nil, err
	}
	reading := storeclock.Read(ctx)
	if reading >= waits[0].deadline {
		due, err := undecided(ctx, tx, waits[0], limits)
		if err != nil {
			return nil, err
		}
		if due {
			return nil, fire(ctx, tx, waits[0], reading, limits)
		}
	}
	return &reading, nil
}

// fireDue fires every wait that is due and undecided, and returns the runs
// that timed out and the earliest deadline still ahead, or 0.
func (s *Store) fireDue(ctx context.Context) ([]RunID, int64, error) {
	if !s.timers {
		return nil, 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, 0, sql.ErrConnDone
	}
	waits, err := readOpenWaits(ctx, s.conn, openWaitQuery)
	if err != nil {
		return nil, 0, err
	}
	var fired []RunID
	var next int64
	now := storeclock.Read(ctx)
	for _, w := range waits {
		if w.deadline > now {
			if next == 0 || w.deadline < next {
				next = w.deadline
			}
			continue
		}
		ok, err := s.fireOne(ctx, w)
		if err != nil {
			return fired, 0, err
		}
		if ok {
			fired = append(fired, w.run)
		}
	}
	return fired, next, nil
}

// fireOne re-reads the clock inside its transaction, because a firing retains
// the reading that justifies it.
func (s *Store) fireOne(ctx context.Context, w openWait) (bool, error) {
	due, err := undecided(ctx, s.conn, w, s.limits)
	if err != nil || !due {
		return false, err
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	reading := storeclock.Read(ctx)
	if reading < w.deadline {
		return false, nil
	}
	if err = fire(ctx, tx, w, reading, s.limits); err != nil {
		return false, err
	}
	return true, s.commitOwnedTx(ctx, tx)
}

// nextDeadline is the earliest deadline of an undecided wait, zero when no run
// waits on time. It can lie in the past when Run stopped early.
func (s *Store) nextDeadline(ctx context.Context) (time.Time, error) {
	if !s.timers {
		return time.Time{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return time.Time{}, nil // the caller reports the closed store
	}
	waits, err := readOpenWaits(ctx, s.conn, openWaitQuery+" ORDER BY w.deadline")
	if err != nil {
		return time.Time{}, err
	}
	for _, w := range waits {
		open, err := undecided(ctx, s.conn, w, s.limits)
		if err != nil {
			return time.Time{}, err
		}
		if open {
			return time.UnixMilli(w.deadline).UTC(), nil
		}
	}
	return time.Time{}, nil
}
