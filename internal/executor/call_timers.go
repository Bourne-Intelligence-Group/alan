package executor

// Deadlines on adapter calls (formats 170-173; alan-research
// phase5b/03-call-deadlines-design).
//
// A timed wait for a call ends with the call's result or with its timeout.
// The timeout says whether the call had been sent, and never what became of
// it:
//
//   - a call that had not been sent is withdrawn, in the same transaction as
//     the firing. It is never sent, and its known result is
//     "withdrawn";
//   - a call that had been sent stays as it is. Its outcome is unknown until a
//     result arrives, and the run may not send the same request again before it
//     has read that result (repeatsTimedOutCall).
//
// "Sent" means that the store admitted the call's dispatch gate. The process
// may have ended before the request left it, which nobody can know.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

// withdrawnDisposition is what a wait binds for a call that its deadline
// withdrew.
const withdrawnDisposition = "withdrawn"

// errCallWithdrawn reports that a call may no longer be sent.
var errCallWithdrawn = errors.New("the call was withdrawn at its deadline")

// callAwaited returns the call that projection waits for until a deadline.
func callAwaited(p Program, projection Projection) (string, bool, error) {
	if projection.Status != "open" {
		return "", false, nil
	}
	in := p.Code[projection.PC]
	if in.Within == nil || in.Match.Kind != "adapter" {
		return "", false, nil
	}
	call, err := stringOperand(in.Match.Operation, projection.Data)
	return call, err == nil, err
}

// callFiring is the timeout of a wait for a call.
func callFiring(id RunID, seq int64, sent bool) Observation {
	o := firingFor(id, seq)
	o.Payload["sent"] = recordschema.Bool(sent)
	return o
}

// firingLike is the timeout that a wait of the given receive kind can have, as
// far as the wait itself determines it. What o says about the call is Replay's
// to check, because it follows from the log and not from the run's state.
func firingLike(o Observation, kind string, id RunID, seq int64) Observation {
	if kind == "adapter" {
		return callFiring(id, seq, o.Payload["sent"].Flag)
	}
	return firingFor(id, seq)
}

type callState int

const (
	notACall    callState = iota // the wait is for a message or a time
	callUnsent                   // no attempt was made
	callSent                     // its dispatch gate was admitted
	callSettled                  // refused, already withdrawn, or no call of this run
)

// awaitedCall returns the call that w waits for and its state.
func awaitedCall(ctx context.Context, q queryer, w openWait) (retainedIntent, callState, error) {
	var none retainedIntent
	id, ok, err := waitedCall(ctx, q, w)
	if err != nil || !ok {
		return none, notACall, err
	}
	i, err := loadIntent(ctx, q, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (i.Kind != "adapter" || i.Run != w.run) {
		return none, callSettled, nil
	}
	if err != nil {
		return none, notACall, err
	}
	a, err := loadAdapterAttempt(ctx, q, id)
	switch {
	case err == nil && a.Allowed:
		return i, callSent, nil
	case err == nil:
		return i, callSettled, nil
	case !errors.Is(err, sql.ErrNoRows):
		return none, notACall, err
	}
	withdrawn, err := isWithdrawn(ctx, q, id)
	if withdrawn {
		return i, callSettled, err
	}
	return i, callUnsent, err
}

// waitedCall reads the retained name of the call that w waits for.
func waitedCall(ctx context.Context, q queryer, w openWait) (string, bool, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !hasCallTimers(stored) {
		return "", false, err
	}
	var id string
	err = q.QueryRowContext(ctx, "SELECT call FROM call_waits WHERE subject=? AND generation=? AND sequence=?", w.run.Subject, w.run.Generation, w.seq).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func isWithdrawn(ctx context.Context, q queryer, id string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM withdrawn_calls WHERE intent_id=?", id).Scan(&n)
	return n != 0, err
}

func withdrawalObservationID(operation string) string {
	return identity("observation", "adapter-withdrawal", operation)
}

// withdrawalObservation is the known result of a withdrawn call: valid=false,
// the disposition, and typed defaults for every field of its output.
func withdrawalObservation(i Intent, output recordschema.Record) Observation {
	values, _ := effects.Result(output, effects.Candidate{Disposition: withdrawnDisposition})
	o := observationFor(adapterDescriptor(AdapterAttempt{Intent: i}, AdapterResult{Values: values}), i.Run)
	o.ID = withdrawalObservationID(i.ID)
	return o
}

// withdraw retains that call will never be sent, because w fired first. The
// caller has just added the firing.
func withdraw(ctx context.Context, tx *sql.Tx, call retainedIntent, w openWait, limits Limits) error {
	output, err := callOutput(ctx, tx, call.Intent, limits)
	if err != nil {
		return err
	}
	o := withdrawalObservation(call.Intent, output)
	if err = insertObservation(ctx, tx, o, limits); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO withdrawn_calls VALUES(?,?,?,?,?)", call.ID, w.run.Subject, w.run.Generation, w.seq, o.ID); err != nil {
		return err
	}
	return appendAdmission(ctx, tx, "withdraw", admissionRef(call.ID))
}

// callOutput is the declared output record of a call.
func callOutput(ctx context.Context, q queryer, i Intent, limits Limits) (recordschema.Record, error) {
	run, err := loadRun(ctx, q, i.Run)
	if err != nil {
		return nil, err
	}
	p, err := loadProgram(ctx, q, run.ProgramID, limits)
	if err != nil {
		return nil, err
	}
	if p.Author == nil {
		return nil, corrupt("call %s of a program without declarations", i.ID)
	}
	effect, ok := p.Author.Effects[i.Obligation]
	if !ok {
		return nil, corrupt("call %s of an undeclared effect", i.ID)
	}
	return effect.Output.Record, nil
}

// cutOffDispatch decides, in the transaction that would reserve call's only
// attempt, whether its deadline allows it. If the run waits for the call and
// the wait is due, it fires the wait, which withdraws the call. reading is the
// evidence that the deadline was still ahead, or nil when the run does not
// wait for this call until a deadline.
func cutOffDispatch(ctx context.Context, tx *sql.Tx, call retainedIntent, limits Limits) (withdrawn bool, reading *int64, err error) {
	// An input admitted since the call was prepared can have fired the wait.
	if withdrawn, err = isWithdrawn(ctx, tx, call.ID); err != nil || withdrawn {
		return withdrawn, nil, err
	}
	waits, err := readOpenWaits(ctx, tx, openWaitQuery+" WHERE r.subject=? AND r.generation=?", call.Run.Subject, call.Run.Generation)
	if err != nil || len(waits) == 0 {
		return false, nil, err
	}
	id, ok, err := waitedCall(ctx, tx, waits[0])
	if err != nil || !ok || id != call.ID {
		return false, nil, err
	}
	now := storeclock.Read(ctx)
	if now >= waits[0].deadline {
		// A closed run never times out, and its call is never sent either:
		// the dispatch gate refuses a closed source (admitDispatch).
		due, err := undecided(ctx, tx, waits[0], limits)
		if err != nil {
			return false, nil, err
		}
		if due {
			return true, nil, fire(ctx, tx, waits[0], now, limits)
		}
	}
	return false, &now, nil
}

// waitFired reports whether the wait that run reached at seq has timed out.
func waitFired(ctx context.Context, q queryer, run RunID, seq int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM observations WHERE id=?", firingFor(run, seq).ID).Scan(&n)
	return n != 0, err
}

// repeatsTimedOutCall reports whether the run, when it committed intent, had
// read a timeout of a byte-identical call that had been sent, and had not read
// that call's result. The answer depends only on what the run consumed before
// intent, never on when a result arrived, so Replay recomputes it.
func repeatsTimedOutCall(ctx context.Context, q queryer, intent Intent, payload []byte) (bool, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !hasCallTimers(stored) {
		return false, err
	}
	// A receive is one instruction, so the commit after the one that reached a
	// wait ends it.
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT w.call FROM call_waits w
JOIN history h ON h.subject=w.subject AND h.generation=w.generation AND h.sequence=w.sequence+1
JOIN observations o ON o.id=h.selected_observation
WHERE w.subject=? AND w.generation=? AND h.sequence<? AND json_extract(CAST(o.descriptor AS TEXT),'$.Kind')=? AND json_extract(CAST(o.descriptor AS TEXT),'$.Payload.sent.Flag')`,
		intent.Run.Subject, intent.Run.Generation, intent.Sequence, timerKind)
	if err != nil {
		return false, err
	}
	var calls []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		calls = append(calls, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for _, id := range calls {
		prior, err := loadIntent(ctx, q, id)
		if err != nil {
			return false, err
		}
		encoded, err := json.Marshal(prior.Payload)
		if err != nil {
			return false, err
		}
		if prior.Kind != intent.Kind || prior.Target != intent.Target || prior.Obligation != intent.Obligation || !bytes.Equal(encoded, payload) {
			continue
		}
		var read sql.NullInt64
		err = q.QueryRowContext(ctx, "SELECT o.consumed_sequence FROM settlements s JOIN observations o ON o.id=s.observation_id WHERE s.id=?", identity("adapter-outcome", id)).Scan(&read)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if !read.Valid || read.Int64 >= intent.Sequence {
			return true, nil
		}
	}
	return false, nil
}

// withdrawnCall is a row of withdrawn_calls: the wait whose timeout withdrew
// the call, and the observation that says so.
type withdrawnCall struct {
	wait        ReductionRef
	observation string
}

// withdrawnCalls reads the withdrawn calls by operation. A format without
// them has none.
func withdrawnCalls(ctx context.Context, q queryer) (map[string]withdrawnCall, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !hasCallTimers(stored) {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT intent_id,subject,generation,sequence,observation_id FROM withdrawn_calls")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]withdrawnCall{}
	for rows.Next() {
		var id string
		var w withdrawnCall
		if err = rows.Scan(&id, &w.wait.Run.Subject, &w.wait.Run.Generation, &w.wait.Sequence, &w.observation); err != nil {
			return nil, err
		}
		out[id] = w
	}
	return out, rows.Err()
}
