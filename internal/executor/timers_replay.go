package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// timerLedger checks a timed store's waits, firings and readings against its
// history and its admission log (phase5b/02-production-design §6). It reads no
// clock. It cannot show that a reading was right: shifting every reading and
// deadline alike is consistent.
type timerLedger struct {
	order    *selectionOrder
	waits    map[ReductionRef]retainedWait
	readings map[string]int64
	reachedN int
	firings  map[string]bool // firings of waits the history reached
	closed   map[RunID]bool  // runs that are closed today
	calls    *callLedger     // deadlines on calls, or nil
	callsN   int
}

type retainedWait struct{ reading, deadline int64 }

// readTimerLedger returns nil for a format without timers.
func readTimerLedger(ctx context.Context, q queryer, order *selectionOrder, limits Limits) (*timerLedger, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !hasTimers(stored) {
		return nil, err
	}
	t := &timerLedger{order: order, waits: map[ReductionRef]retainedWait{}, readings: map[string]int64{}, firings: map[string]bool{}, closed: map[RunID]bool{}}
	rows, err := q.QueryContext(ctx, "SELECT subject,generation,sequence,reading,deadline FROM timed_waits")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ref ReductionRef
		var w retainedWait
		if err = rows.Scan(&ref.Run.Subject, &ref.Run.Generation, &ref.Sequence, &w.reading, &w.deadline); err != nil {
			rows.Close()
			return nil, err
		}
		t.waits[ref] = w
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if rows, err = q.QueryContext(ctx, "SELECT observation_id,reading FROM observation_readings"); err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var reading int64
		if err = rows.Scan(&id, &reading); err != nil {
			rows.Close()
			return nil, err
		}
		t.readings[id] = reading
	}
	if err = errors.Join(rows.Err(), rows.Close()); err == nil && hasCallTimers(stored) {
		t.calls, err = readCallLedger(ctx, q, order, limits)
	}
	return t, err
}

// reached checks the commit at seq, whose recomputed result is given, after
// the selection order has removed what it consumed. open tells whether the run
// is open today.
func (t *timerLedger) reached(p Program, id RunID, seq int64, result Reduction, open bool, limits Limits) error {
	ref := ReductionRef{id, seq}
	t.closed[id] = !open
	wait, ok := t.waits[ref]
	if ok != (result.Within != nil) {
		return corrupt("commit %+v sequence %d: timed wait and retained deadline disagree", id, seq)
	}
	if !ok {
		return nil
	}
	t.reachedN++
	key := admissionRef(id.Subject, id.Generation, seq)
	committed := t.order.positions["commit"+key]
	if t.order.positions["wait"+key] != committed+1 {
		return corrupt("the wait of %+v sequence %d was not logged with its commit", id, seq)
	}
	if wait.deadline < wait.reading || wait.deadline-wait.reading != *result.Within {
		return corrupt("the deadline of %+v sequence %d is not its reading plus %d ms", id, seq, *result.Within)
	}
	if t.calls != nil {
		if err := t.calls.reached(p, ref, result.Projection); err != nil {
			return err
		}
		if _, ok := t.calls.waits[ref]; ok {
			t.callsN++
		}
	}
	expected := firingFor(id, seq)
	firing, fired := t.order.observations[expected.ID]
	if fired && t.calls != nil {
		var err error
		if expected, err = t.calls.fired(ref, t.order.position(expected.ID)); err != nil {
			return err
		}
	}
	if fired {
		t.firings[expected.ID] = true
		reading, ok := t.readings[expected.ID]
		switch {
		case !reflect.DeepEqual(firing.Observation, expected):
			return corrupt("the timeout of %+v sequence %d is not the derived one", id, seq)
		case !ok || reading < wait.deadline:
			return corrupt("the timeout of %+v sequence %d has no reading at or after its deadline", id, seq)
		case t.order.position(expected.ID) < committed:
			return corrupt("the timeout of %+v sequence %d precedes its wait", id, seq)
		}
	}
	// The first pending observation that can end the wait decides it.
	for _, candidate := range t.order.pending[id] {
		o := t.order.observations[candidate]
		if t.order.passedOver(p, result.Projection, candidate, id, seq+1, limits) {
			continue
		}
		if fired && candidate != expected.ID {
			return corrupt("the timeout of %+v sequence %d was added although %s had ended the wait", id, seq, candidate)
		}
		// A closed run still receives results of old calls after its deadline
		// without firing, so an observation nothing consumed says nothing
		// about the cutoff there.
		consumed := o.consumed.Valid && o.consumed.Int64 == seq+1
		if !fired && t.order.position(candidate) > committed && (open || consumed) && t.readings[candidate] >= wait.deadline {
			return corrupt("%s ended the wait of %+v sequence %d at or after its deadline", candidate, id, seq)
		}
		return nil
	}
	if fired {
		return corrupt("the timeout of %+v sequence %d cannot end its wait", id, seq)
	}
	return nil
}

// finish checks what the history alone cannot: that nothing is left over, and
// that a reading is retained exactly for a firing and for an admission to a
// run that was waiting on time.
func (t *timerLedger) finish(ctx context.Context, q queryer) error {
	if t.reachedN != len(t.waits) {
		return corrupt("a retained deadline belongs to no commit")
	}
	byRef := make(map[string]string, len(t.order.observations))
	for id, o := range t.order.observations {
		if (o.Kind == timerKind || o.Provenance == timerProvenance) && !t.firings[id] {
			return corrupt("timeout %s belongs to no wait", id)
		}
		byRef[admissionRef(id)] = id
	}
	rows, err := q.QueryContext(ctx, "SELECT kind,ref FROM admission_log WHERE kind IN ('observation','commit','wait','gate') ORDER BY position")
	if err != nil {
		return err
	}
	defer rows.Close()
	waiting := map[RunID]bool{}
	reached := map[RunID]int64{} // the latest commit of each run
	for rows.Next() {
		var kind, ref string
		if err = rows.Scan(&kind, &ref); err != nil {
			return err
		}
		if kind == "gate" {
			if t.calls == nil {
				return corrupt("dispatch gate record in a store without them")
			}
			var id string
			if err = json.Unmarshal([]byte(ref), &[]any{&id}); err != nil || t.calls.calls[id] == nil {
				return corrupt("admission %s ref %s", kind, ref)
			}
			run := t.calls.calls[id].intent.Run
			var wait *ReductionRef
			if waiting[run] {
				wait = &ReductionRef{run, reached[run]}
			}
			var deadline int64
			if wait != nil {
				deadline = t.waits[*wait].deadline
			}
			if err = t.calls.gated(id, wait, deadline, t.closed[run]); err != nil {
				return err
			}
			continue
		}
		if kind != "observation" {
			var run RunID
			var seq int64
			if err = json.Unmarshal([]byte(ref), &[]any{&run.Subject, &run.Generation, &seq}); err != nil {
				return corrupt("admission %s ref %s", kind, ref)
			}
			waiting[run], reached[run] = kind == "wait", seq
			continue
		}
		id := byRef[ref]
		run := t.order.observations[id].Run
		_, read := t.readings[id]
		if read != waiting[run] {
			return corrupt("observation %s: %s", id, map[bool]string{true: "has a reading, but its run was not waiting on time", false: "was admitted to a run waiting on time without a reading"}[read])
		}
		if t.firings[id] {
			waiting[run] = false
		}
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("admission order: %w", err)
	}
	if t.calls != nil {
		return t.calls.finish(t.callsN)
	}
	return nil
}
