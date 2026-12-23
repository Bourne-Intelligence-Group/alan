package executor

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
)

// callLedger holds what Replay needs to check deadlines on calls
// (phase5b/03-call-deadlines-design §6). It is nil for formats without them.
type callLedger struct {
	order     *selectionOrder
	waits     map[ReductionRef]string // the call each wait is for
	calls     map[string]*replayedCall
	readings  map[string]int64 // of dispatch gates
	releases  []retainedRelease
	withdrawn map[string]bool // operations whose withdrawal a timeout explained
}

// replayedCall is one adapter call and where the log placed its events, 0 for
// one that did not happen.
type replayedCall struct {
	intent     Intent
	output     func() (Observation, error) // the withdrawal observation it would have
	attempted  bool
	gate       int64
	refusal    int64
	withdrawal *withdrawnCall
}

func readCallLedger(ctx context.Context, q queryer, order *selectionOrder, limits Limits) (*callLedger, error) {
	c := &callLedger{order: order, waits: map[ReductionRef]string{}, calls: map[string]*replayedCall{}, readings: map[string]int64{}, withdrawn: map[string]bool{}}
	rows, err := q.QueryContext(ctx, "SELECT subject,generation,sequence,call FROM call_waits")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ref ReductionRef
		var call string
		if err = rows.Scan(&ref.Run.Subject, &ref.Run.Generation, &ref.Sequence, &call); err != nil {
			rows.Close()
			return nil, err
		}
		c.waits[ref] = call
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if rows, err = q.QueryContext(ctx, "SELECT intent_id,reading FROM gate_readings"); err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var reading int64
		if err = rows.Scan(&id, &reading); err != nil {
			rows.Close()
			return nil, err
		}
		c.readings[id] = reading
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	withdrawn, err := withdrawnCalls(ctx, q)
	if err != nil {
		return nil, err
	}
	intents, err := readIntents(ctx, q)
	if err != nil {
		return nil, err
	}
	for id, i := range intents {
		if i.Kind != "adapter" {
			continue
		}
		call := &replayedCall{intent: i.Intent, gate: order.positions["gate"+admissionRef(id)]}
		call.output = func() (Observation, error) {
			output, err := callOutput(ctx, q, i.Intent, limits)
			return withdrawalObservation(i.Intent, output), err
		}
		if w, ok := withdrawn[id]; ok {
			call.withdrawal = &w
		}
		if err = c.readOutcome(ctx, q, id, call); err != nil {
			return nil, err
		}
		c.calls[id] = call
	}
	for id := range withdrawn {
		if c.calls[id] == nil {
			return nil, corrupt("withdrawal of %s, which is not an adapter call", id)
		}
	}
	c.releases, err = readReleases(ctx, q)
	return c, err
}

// readOutcome checks that a result is retained together with its observation,
// and that a refusal always is.
func (c *callLedger) readOutcome(ctx context.Context, q queryer, id string, call *replayedCall) error {
	a, err := loadAdapterAttempt(ctx, q, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // validateAdapterEdges refuses a result without an attempt
	}
	if err != nil {
		return err
	}
	call.attempted = true
	if call.withdrawal != nil {
		return corrupt("call %s was withdrawn and also attempted", id)
	}
	var results int
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM adapter_results WHERE intent_id=?", id).Scan(&results); err != nil {
		return err
	}
	var observation string
	err = q.QueryRowContext(ctx, "SELECT observation_id FROM settlements WHERE id=?", identity("adapter-outcome", id)).Scan(&observation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if (results == 1) != (err == nil) {
		return corrupt("the result of call %s was not retained with its observation", id)
	}
	if !a.Allowed {
		if results == 0 {
			return corrupt("the refusal of call %s was not retained with its attempt", id)
		}
		call.refusal = c.order.position(observation)
	}
	if late := c.order.positions["late"+admissionRef(id)]; late != 0 && late != c.order.position(observation)+1 {
		return corrupt("the late result of call %s was not logged with its observation", id)
	}
	return nil
}

// reached checks the call that the wait at ref is for.
func (c *callLedger) reached(p Program, ref ReductionRef, projection Projection) error {
	want, timed, err := callAwaited(p, projection)
	if err != nil {
		return corrupt("the wait of %+v sequence %d: %v", ref.Run, ref.Sequence, err)
	}
	if got, ok := c.waits[ref]; ok != timed || got != want {
		return corrupt("the wait of %+v sequence %d is for call %q and retained as for %q", ref.Run, ref.Sequence, want, got)
	}
	return nil
}

// fired returns the timeout that the wait at ref has when it is logged at
// position at, and checks that the wait's call was withdrawn with it exactly
// when it had not been sent.
func (c *callLedger) fired(ref ReductionRef, at int64) (Observation, error) {
	id, timed := c.waits[ref]
	if !timed {
		return firingFor(ref.Run, ref.Sequence), nil
	}
	before := func(position int64) bool { return position != 0 && position < at }
	call := c.calls[id]
	if call == nil || call.intent.Run != ref.Run {
		return callFiring(ref.Run, ref.Sequence, false), nil
	}
	expected := callFiring(ref.Run, ref.Sequence, before(call.gate))
	w := call.withdrawal
	settled := before(call.gate) || before(call.refusal) || w != nil && before(c.order.position(w.observation))
	withdrew := w != nil && w.wait == ref
	if withdrew == settled {
		if settled {
			return expected, corrupt("the timeout of %+v sequence %d withdrew call %s, which was already sent or settled", ref.Run, ref.Sequence, id)
		}
		return expected, corrupt("the timeout of %+v sequence %d left call %s, which had not been sent, in place", ref.Run, ref.Sequence, id)
	}
	if !withdrew {
		return expected, nil
	}
	o, err := call.output()
	if err != nil {
		return expected, err
	}
	if w.observation != o.ID || !reflect.DeepEqual(c.order.observations[o.ID].Observation, o) {
		return expected, corrupt("the withdrawal of call %s is not the derived one", id)
	}
	if c.order.position(o.ID) != at+1 || c.order.positions["withdraw"+admissionRef(id)] != at+2 {
		return expected, corrupt("the withdrawal of call %s was not logged with its timeout", id)
	}
	c.withdrawn[id] = true
	return expected, nil
}

// gated checks one dispatch gate. wait is the unfired timed wait its run was
// in, if any, and closed tells whether the run has closed since.
func (c *callLedger) gated(id string, wait *ReductionRef, deadline int64, closed bool) error {
	awaited := wait != nil && c.waits[*wait] == id
	reading, ok := c.readings[id]
	if ok != awaited {
		return corrupt("the dispatch gate of call %s and its clock reading disagree about a deadline", id)
	}
	// A closed run never times out. Its call can still pass this gate, and is
	// refused by the source gate that follows.
	if ok && reading >= deadline && !closed {
		return corrupt("call %s was dispatched at or after its deadline", id)
	}
	return nil
}

// finish checks what no single wait shows.
func (c *callLedger) finish(waits int) error {
	if waits != len(c.waits) {
		return corrupt("a call's deadline belongs to no commit")
	}
	for id, call := range c.calls {
		if call.withdrawal != nil && !c.withdrawn[id] {
			return corrupt("the withdrawal of call %s belongs to no timeout", id)
		}
	}
	for _, r := range c.releases {
		firing := c.order.position(firingFor(r.Basis.Run, r.RunSequence).ID)
		if firing != 0 && firing < c.order.position(r.ObservationID) {
			return corrupt("call %s was released after its wait had timed out", r.Basis.Operation)
		}
	}
	return nil
}
