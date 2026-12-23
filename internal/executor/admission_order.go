package executor

// Admission order: formats 136-145 (alan-protocol 0.1.0 OP-RUN-3, REPLAY-10
// and INV-14; alan #112, ALN-136).
//
// An admission-order format is a list-segment format (126-135) with one rule
// changed: a receive consumes the eligible pending observation that was
// admitted first. Every other format consumes the eligible observation whose
// ID sorts first, which follows the spelling of a sender's identities.
//
// The order is the position of each observation's record in the admission log,
// written in the transaction that admits it. It is never a timestamp or a
// SQLite rowid. Commit refuses a selection that passes over an earlier
// eligible observation, and Replay checks every retained selection.
//
// The rule decides which history a store computes, so it belongs to the
// format: a store created without it keeps ID order for its whole life.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// Admission-order formats, registered in docs/releases/format-registry.md and
// in alan-research's registry.
const (
	ordinaryOrderedSchema                       = 136
	compositionDrainOrderedSchema               = 137
	reconciliationDrainOrderedSchema            = 138
	ordinaryOrderedConflictSchema               = 139
	compositionDrainOrderedConflictSchema       = 140
	reconciliationDrainOrderedConflictSchema    = 141
	scopedOrdinaryOrderedSchema                 = 142
	scopedOrdinaryOrderedConflictSchema         = 143
	scopedCompositionDrainOrderedSchema         = 144
	scopedCompositionDrainOrderedConflictSchema = 145
)

// The assigned block is 136-145; keep every number inside it.
const _ = uint(ordinaryOrderedSchema - 136)
const _ = uint(145 - scopedCompositionDrainOrderedConflictSchema)

// orderedTwins maps each admission-order format to its list-segment twin.
var orderedTwins = map[int]int{
	ordinaryOrderedSchema:                       ordinarySegmentSchema,
	compositionDrainOrderedSchema:               compositionDrainSegmentSchema,
	reconciliationDrainOrderedSchema:            reconciliationDrainSegmentSchema,
	ordinaryOrderedConflictSchema:               ordinarySegmentConflictSchema,
	compositionDrainOrderedConflictSchema:       compositionDrainSegmentConflictSchema,
	reconciliationDrainOrderedConflictSchema:    reconciliationDrainSegmentConflictSchema,
	scopedOrdinaryOrderedSchema:                 scopedOrdinarySegmentSchema,
	scopedOrdinaryOrderedConflictSchema:         scopedOrdinarySegmentConflictSchema,
	scopedCompositionDrainOrderedSchema:         scopedCompositionDrainSegmentSchema,
	scopedCompositionDrainOrderedConflictSchema: scopedCompositionDrainSegmentConflictSchema,
}

// addOrderedLines derives the admission-order lines from their twins. The
// init function in segments.go calls it once the twins themselves exist.
func addOrderedLines() {
	for n, twin := range orderedTwins {
		line := admissionLines[twin]
		promoted := 0
		if line.promoted != 0 {
			promoted = orderedFormatFor(line.promoted)
		}
		admissionLines[n] = admissionLine{lineageWith(line.lineage, "/admission-order-v1"), line.body, promoted}
	}
}

// orderedFormatFor maps a list-segment format to its admission-order twin, or 0.
func orderedFormatFor(segmented int) int {
	for n, twin := range orderedTwins {
		if twin == segmented {
			return n
		}
	}
	return 0
}

// consumesInAdmissionOrder reports whether a stored number is an
// admission-order format: 136-145, a settlement format, a timed format
// or an upgrade format.
func consumesInAdmissionOrder(physical int) bool {
	_, ok := orderedTwins[physical]
	return ok || isSettlementLogFormat(physical) || hasTimers(physical) || hasUpgrades(physical)
}

// refusesUndeclaredInput reports whether a format refuses an input under an
// obligation the target's program does not declare as schema_invalid, the
// reason alan-protocol 0.1.0 gives (OP-ADMIT-1, ALN-140). Earlier formats
// refuse it as route_denied, because no input permission names it, and
// versions that read them accept no other reason. An obligation the program
// declares but nobody granted is route_denied in every format.
func refusesUndeclaredInput(physical int) bool { return consumesInAdmissionOrder(physical) }

// pendingObservationsIndex keeps the order check of Commit proportional to a
// run's pending observations rather than to everything it ever received.
const pendingObservationsIndex = `CREATE INDEX observations_pending ON observations(subject,generation) WHERE consumed_sequence IS NULL`

// observationPosition is an observation's place in admission order: the
// position of its admission-log record. It never changes.
func observationPosition(ctx context.Context, q queryer, id string) (int64, error) {
	var position int64
	err := q.QueryRowContext(ctx, "SELECT position FROM admission_log WHERE kind='observation' AND ref=?", admissionRef(id)).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, corrupt("admission log has no record for observation %s", id)
	}
	return position, err
}

// sortByAdmission sorts observation IDs into admission order.
func sortByAdmission(ctx context.Context, q queryer, ids []string) error {
	positions := make(map[string]int64, len(ids))
	for _, id := range ids {
		position, err := observationPosition(ctx, q, id)
		if err != nil {
			return err
		}
		positions[id] = position
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(positions[a], positions[b]) })
	return nil
}

// passedOver reports whether a receive may leave o pending and consume a later
// observation: only an ineligible one may be left. A fault in reducing o stops
// the run at o, so it may not be passed over either.
func passedOver(p Program, projection Projection, o Observation, id RunID, seq int64, limits Limits) bool {
	_, err := reduceInstruction(p, projection, &o, id, seq, limits)
	return errors.Is(err, ErrIneligible) && !errors.Is(err, ErrCorrupt)
}

// checkAdmissionOrder refuses a selection that passes over an earlier admitted
// observation the receive could consume. The caller has reduced selected.
func checkAdmissionOrder(ctx context.Context, tx *sql.Tx, p Program, r RunState, selected string, limits Limits) error {
	position, err := observationPosition(ctx, tx, selected)
	if err != nil {
		return err
	}
	pending, err := pendingObservations(ctx, tx, r.ID)
	if err != nil {
		return err
	}
	for _, id := range pending {
		earlier, err := observationPosition(ctx, tx, id)
		if err != nil {
			return err
		}
		if earlier >= position {
			continue
		}
		o, err := loadObservation(ctx, tx, id, limits)
		if err != nil {
			return err
		}
		if passedOver(p, r.Projection, o.Observation, r.ID, r.Sequence+1, limits) {
			continue
		}
		superseded, err := supersededIn(ctx, tx, o.Observation)
		if err != nil {
			return err
		}
		if !superseded {
			return fmt.Errorf("observation %q was admitted before %q and is still pending: %w", id, selected, ErrIneligible)
		}
	}
	return nil
}

func pendingObservations(ctx context.Context, q queryer, id RunID) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT id FROM observations WHERE subject=? AND generation=? AND consumed_sequence IS NULL", id.Subject, id.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// selectionOrder checks a store's retained selections against its admission
// log (alan-protocol REPLAY-10).
type selectionOrder struct {
	positions    map[string]int64 // log position by kind and ref
	observations map[string]retainedObservation
	pending      map[RunID][]string // in admission order, not yet consumed by the replayed prefix
	released     map[string]string  // releasedOperations: a late result of these is never eligible
}

// readSelectionOrder returns nil for a format without the admission-order rule.
// The log itself is already validated.
func readSelectionOrder(ctx context.Context, q queryer, observations map[string]retainedObservation) (*selectionOrder, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !consumesInAdmissionOrder(stored) {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT kind,ref,position FROM admission_log WHERE kind IN ('observation','commit','wait','run','upgrade','gate','withdraw','late')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	x := &selectionOrder{positions: map[string]int64{}, observations: observations, pending: map[RunID][]string{}}
	for rows.Next() {
		var kind, ref string
		var position int64
		if err = rows.Scan(&kind, &ref, &position); err != nil {
			return nil, err
		}
		x.positions[kind+ref] = position
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for id, o := range observations {
		x.pending[o.Run] = append(x.pending[o.Run], id)
	}
	for _, ids := range x.pending {
		slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(x.position(a), x.position(b)) })
	}
	x.released, err = releasedOperations(ctx, q)
	return x, err
}

func (x *selectionOrder) position(observation string) int64 {
	return x.positions["observation"+admissionRef(observation)]
}

// passedOver reports whether the receive at projection may leave the candidate
// pending.
func (x *selectionOrder) passedOver(p Program, projection Projection, candidate string, id RunID, seq int64, limits Limits) bool {
	o := x.observations[candidate].Observation
	return passedOver(p, projection, o, id, seq, limits) || supersededByRelease(x.released, o)
}

// consume checks that the commit at seq consumed the earliest eligible
// observation admitted before it, and removes it from the pending ones.
func (x *selectionOrder) consume(p Program, projection Projection, id RunID, seq int64, selected string, limits Limits) error {
	if x.position(selected) >= x.positions["commit"+admissionRef(id.Subject, id.Generation, seq)] {
		return corrupt("observation %s was admitted after the commit %+v sequence %d that consumed it", selected, id, seq)
	}
	pending := x.pending[id]
	for i, candidate := range pending {
		if candidate == selected {
			x.pending[id] = slices.Delete(pending, i, i+1)
			return nil
		}
		if !x.passedOver(p, projection, candidate, id, seq, limits) {
			return corrupt("%+v sequence %d consumed observation %s, but %s was admitted earlier and was eligible", id, seq, selected, candidate)
		}
	}
	return corrupt("%+v sequence %d consumed observation %s, which was not pending", id, seq, selected)
}
