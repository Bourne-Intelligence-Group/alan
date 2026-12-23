package executor

// Replay of upgrades. A transition is not believed: the rules are applied
// again to the run's past, and must give the retained state.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// versionInForce returns the version a run executes now. first is the version
// it started with.
func versionInForce(ctx context.Context, q queryer, id RunID, first string) (string, error) {
	var program string
	err := q.QueryRowContext(ctx, "SELECT to_program FROM run_transitions WHERE subject=? AND generation=? ORDER BY after DESC,ordinal DESC LIMIT 1", id.Subject, id.Generation).Scan(&program)
	if errors.Is(err, sql.ErrNoRows) {
		return first, nil
	}
	return program, err
}

// firstVersion returns the version a run started with.
func firstVersion(ctx context.Context, q queryer, id RunID) (string, error) {
	var program string
	err := q.QueryRowContext(ctx, "SELECT program_id FROM runs WHERE subject=? AND generation=?", id.Subject, id.Generation).Scan(&program)
	return program, err
}

func transitionRefs(ctx context.Context, q queryer) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT subject,generation,after,ordinal FROM run_transitions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t runTransition
		if err = rows.Scan(&t.run.Subject, &t.run.Generation, &t.after, &t.ordinal); err != nil {
			return nil, err
		}
		out = append(out, t.ref())
	}
	return out, rows.Err()
}

// readTransitions returns a run's upgrades in order, none in a store that
// does not retain them.
func readTransitions(ctx context.Context, q queryer, id RunID) ([]runTransition, error) {
	if ok, err := upgradeStore(ctx, q); err != nil || !ok {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT after,ordinal,from_program,to_program,epoch,carried,guard,successor FROM run_transitions WHERE subject=? AND generation=? ORDER BY after,ordinal", id.Subject, id.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []runTransition
	for rows.Next() {
		t := runTransition{run: id}
		var carried, successor []byte
		if err = rows.Scan(&t.after, &t.ordinal, &t.from, &t.to, &t.epoch, &carried, &t.guard, &successor); err != nil {
			return nil, err
		}
		if decode(carried, &t.carried) != nil || !sameJSON(carried, t.carried) || decode(successor, &t.successor) != nil || !sameJSON(successor, t.successor) {
			return nil, corrupt("upgrade %s: encoding", t.ref())
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// checkTransitionChain checks what can be read off the rows of one run: each
// upgrade starts from the version before it, and they are numbered from zero
// at each place.
func checkTransitionChain(first string, sequence int64, all []runTransition) error {
	version, after, next := first, int64(-1), int64(0)
	for _, t := range all {
		if t.after != after {
			after, next = t.after, 0
		}
		if t.from != version || t.to == version || t.ordinal != next || t.after > sequence || t.guard != upgradeGuard || t.successor.Status != "open" {
			return corrupt("upgrade %s does not follow from the run's history", t.ref())
		}
		version = t.to
		next++
	}
	return nil
}

// versionState is a state a run was in between two commits, with the version
// in force.
type versionState struct {
	program    string
	projection Projection
}

// statesAt lists the states a run was in after the commit at sequence: the
// one that commit left, then one for each upgrade before the next.
func statesAt(ctx context.Context, q queryer, id RunID, sequence int64) ([]versionState, error) {
	program, err := firstVersion(ctx, q, id)
	if err != nil {
		return nil, err
	}
	projection, err := projectionAt(ctx, q, id, sequence)
	if err != nil {
		return nil, err
	}
	all, err := readTransitions(ctx, q, id)
	if err != nil {
		return nil, err
	}
	out := []versionState{{program, projection}}
	for _, t := range all {
		switch {
		case t.after < sequence:
			out[0].program = t.to
		case t.after == sequence:
			out = append(out, versionState{t.to, t.successor})
		}
	}
	return out, nil
}

// transitionReplay applies a run's upgrades while Replay walks its history.
type transitionReplay struct {
	order        *selectionOrder
	programs     map[string]Program
	limits       Limits
	run          RunState
	all          []runTransition
	observations []pastObservation // the run's, in admission order
	initial      Projection
}

func newTransitionReplay(ctx context.Context, q queryer, run RunState, first string, initial Projection, programs map[string]Program, order *selectionOrder, limits Limits) (*transitionReplay, error) {
	all, err := readTransitions(ctx, q, run.ID)
	if err != nil || len(all) == 0 {
		return &transitionReplay{}, err
	}
	if err = checkTransitionChain(first, run.Sequence, all); err != nil {
		return nil, err
	}
	x := &transitionReplay{order: order, programs: programs, limits: limits, run: run, all: all, initial: initial}
	for id, o := range order.observations {
		if o.Run == run.ID {
			x.observations = append(x.observations, pastObservation{o, order.position(id)})
		}
	}
	(&upgradePast{observations: x.observations}).sort()
	return x, nil
}

// apply applies the upgrades that follow the commit at sequence `after`. low
// and high bound the epoch of an owner between that commit and the next. It
// returns the program and state the next commit starts from.
func (x *transitionReplay) apply(ctx context.Context, q queryer, p Program, projection Projection, after, low, high int64) (Program, Projection, error) {
	for len(x.all) > 0 && x.all[0].after == after {
		t := x.all[0]
		x.all = x.all[1:]
		if t.epoch < low || t.epoch > high {
			return p, projection, corrupt("upgrade %s: owner epoch", t.ref())
		}
		low = t.epoch
		if projection.Status != "open" {
			return p, projection, corrupt("upgrade %s of a run that had ended", t.ref())
		}
		// The log orders the upgrade between the two commits and tells which
		// observations it found.
		position := x.order.positions["upgrade"+t.ref()]
		commit := func(seq int64) int64 {
			return x.order.positions["commit"+admissionRef(t.run.Subject, t.run.Generation, seq)]
		}
		earlier := commit(after)
		if after == 0 {
			earlier = x.order.positions["run"+admissionRef(t.run.Subject, t.run.Generation)]
		}
		if t.ordinal > 0 {
			before := t
			before.ordinal--
			earlier = x.order.positions["upgrade"+before.ref()]
		}
		if later := commit(after + 1); position <= earlier || later != 0 && position >= later {
			return p, projection, corrupt("upgrade %s is out of its place in the admission log", t.ref())
		}
		past := &upgradePast{run: t.run, after: after, initial: x.initial}
		for _, o := range x.observations {
			if o.position < position {
				past.observations = append(past.observations, o)
			}
		}
		if !slices.Equal(past.carried(), t.carried) {
			return p, projection, corrupt("upgrade %s: pending messages and results", t.ref())
		}
		to, ok := x.programs[t.to]
		if !ok {
			return p, projection, corrupt("upgrade %s: missing program", t.ref())
		}
		state := x.run
		state.Sequence, state.Projection = after, projection
		successor, err := checkUpgrade(ctx, q, p, to, state, past, x.limits)
		if errors.Is(err, ErrUpgradeRefused) {
			err = fmt.Errorf("%w: upgrade %s: %w", ErrCorrupt, t.ref(), err)
		}
		if err != nil {
			return p, projection, err
		}
		if !sameEncoding(successor, t.successor) {
			return p, projection, corrupt("upgrade %s: the new version would continue from another state", t.ref())
		}
		p, projection = to, successor
	}
	return p, projection, nil
}

// RunUpgrade is one upgrade of a run, as inspection shows it. It took effect
// after the commit at sequence After, zero for one before the first commit.
type RunUpgrade struct {
	After                      int64
	FromProgramID, ToProgramID string
}

// readUpgrades decodes the upgrades and checks what does not need the
// derivation, which only Replay repeats.
func (b *inspectionBuilder) readUpgrades() error {
	b.upgrades = map[RunID][]runTransition{}
	for _, row := range b.tables["run_transitions"] {
		t := runTransition{run: inspectionRun(row), after: inspectInt(row, "after"), ordinal: inspectInt(row, "ordinal"), from: inspectText(row, "from_program"), to: inspectText(row, "to_program"), epoch: inspectInt(row, "epoch"), guard: inspectText(row, "guard")}
		var err error
		if t.carried, err = inspectionDecode[[]string](row, "carried"); err != nil {
			return err
		}
		if t.successor, err = inspectionDecode[Projection](row, "successor"); err != nil {
			return err
		}
		b.upgrades[t.run] = append(b.upgrades[t.run], t)
	}
	for _, all := range b.upgrades {
		slices.SortFunc(all, func(x, y runTransition) int {
			return cmp.Or(cmp.Compare(x.after, y.after), cmp.Compare(x.ordinal, y.ordinal))
		})
	}
	return nil
}

// checkUpgrades checks the upgrades of a run that started with version first
// and returns the version in force.
func (b *inspectionBuilder) checkUpgrades(id RunID, first string, sequence, epoch int64) (string, error) {
	all := b.upgrades[id]
	if err := checkTransitionChain(first, sequence, all); err != nil {
		return "", err
	}
	for _, t := range all {
		p, ok := b.programs[t.to]
		if !ok || t.epoch < 1 || t.epoch > epoch {
			return "", corrupt("upgrade %s: program or owner epoch", t.ref())
		}
		if err := validateProjection(t.successor, p, b.limits); err != nil {
			return "", corrupt("upgrade %s: %v", t.ref(), err)
		}
		first = t.to
	}
	return first, nil
}

// programAt returns the version that made the commit at seq.
func (b *inspectionBuilder) programAt(id RunID, seq int64) Program {
	all := b.upgrades[id]
	if len(all) == 0 {
		return b.resolved[id]
	}
	program := all[0].from
	for _, t := range all {
		if t.after < seq {
			program = t.to
		}
	}
	return b.programs[program]
}

// continuedFrom returns the state the commit after seq started from: left,
// unless an upgrade followed the commit at seq.
func (b *inspectionBuilder) continuedFrom(id RunID, seq int64, left Projection) Projection {
	for _, t := range b.upgrades[id] {
		if t.after == seq {
			left = t.successor
		}
	}
	return left
}

// witnessed reports whether a run was in the given state, under the given
// version, between the commits at seq and seq+1. left is the state the commit
// at seq left.
func (b *inspectionBuilder) witnessed(run *ExecutionRun, seq int64, program string, state, left Projection) bool {
	version := run.ProgramID
	if all := b.upgrades[run.ID]; len(all) > 0 {
		version = all[0].from
		for _, t := range all {
			if t.after < seq {
				version = t.to
			} else if t.after == seq && t.to == program && reflect.DeepEqual(t.successor, state) {
				return true
			}
		}
	}
	return version == program && reflect.DeepEqual(left, state)
}

// firstVersion returns the version a run started with.
func (r *ExecutionRun) firstVersion() string {
	if len(r.Upgrades) > 0 {
		return r.Upgrades[0].FromProgramID
	}
	return r.ProgramID
}

// hadVersion reports whether a run ever executed the given version.
func (r *ExecutionRun) hadVersion(program string) bool {
	return program == r.firstVersion() || slices.ContainsFunc(r.Upgrades, func(u RunUpgrade) bool { return u.ToProgramID == program })
}
