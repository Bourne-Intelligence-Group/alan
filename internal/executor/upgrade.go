package executor

// Agent upgrades: an open run moves to another version of its program
// (ALN-151; alan-research phase5a/04-production-design).
//
// A run keeps its identity, its messages and its requests. The version it
// executes is part of its history: runs.program_id names the version it
// started with, and each row of run_transitions a later one.
//
// Nobody writes the new version's state. It is derived: the new version is
// executed again from the run's recorded start, over the observations the run
// consumed and the requests it made, in their order, and must make exactly
// the same requests. Nothing is sent meanwhile. Where the new version would
// have behaved differently, the upgrade is refused.
//
// The derivation covers the past. For the future, UpgradeRun compares what
// other agents can still be shown (upgrade_slice.go). A refusal can be
// overcautious; it changes nothing. Under the assumptions H2 to H5 of the
// design, what other agents see of an accepted upgrade never conflicts with
// what the old version would have shown them. They may see less of it, or see
// it later, if one version stops where the other goes on.

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

// ErrUpgradeRefused reports an upgrade the store refused. The error is an
// *UpgradeRefusal, which names the reason. Nothing changed.
var ErrUpgradeRefused = errors.New("upgrade refused")

// UpgradeRefusal says why UpgradeRun refused an upgrade. It matches
// ErrUpgradeRefused.
type UpgradeRefusal struct {
	// Reason is one of the Upgrade constants. Detail is for people.
	Reason, Detail string
}

func (r *UpgradeRefusal) Error() string {
	return fmt.Sprintf("upgrade refused (%s): %s", r.Reason, r.Detail)
}

// Is matches ErrUpgradeRefused.
func (r *UpgradeRefusal) Is(target error) bool { return target == ErrUpgradeRefused }

// Reasons for refusing an upgrade.
const (
	// UpgradeRunMissing: the store has no such run.
	UpgradeRunMissing = "run_missing"
	// UpgradeRunNotCurrent: the run has ended, its subject is retired, or a
	// retry has replaced it.
	UpgradeRunNotCurrent = "run_not_current"
	// UpgradeUnsupportedProgram: one of the versions uses something upgrades do
	// not cover, such as supervision, or was not compiled by package author.
	UpgradeUnsupportedProgram = "unsupported_program"
	// UpgradeStartInvalid: the new version cannot start from the run's
	// recorded inputs.
	UpgradeStartInvalid = "start_invalid"
	// UpgradeHistoryDiffers: given the same messages and results, the new
	// version would not have done what the run did.
	UpgradeHistoryDiffers = "history_differs"
	// UpgradeDeclarationChanged: the new version declares an effect the run has
	// already requested with another capability, input or output.
	UpgradeDeclarationChanged = "declaration_changed"
	// UpgradeResultAbandoned: the new version could not use the result of a
	// request that is still open and that the running version may wait for.
	UpgradeResultAbandoned = "result_abandoned"
	// UpgradeProtocolChanged: the new version could show other agents, or the
	// run's outcome, something else.
	UpgradeProtocolChanged = "protocol_changed"
	// UpgradeStateDiffers: the new version would decide what to show other
	// agents from different values.
	UpgradeStateDiffers = "state_differs"
	// UpgradePortsChanged: the new version accepts other messages or inputs.
	UpgradePortsChanged = "ports_changed"
	// UpgradeNotGranted: the new version can request an effect the store does
	// not permit this subject.
	UpgradeNotGranted = "effect_not_granted"
	// UpgradeLimit: the new version's state exceeds a store limit.
	UpgradeLimit = "limit"
)

func refuseUpgrade(reason, format string, args ...any) *UpgradeRefusal {
	return &UpgradeRefusal{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// upgradeGuard names the rules a transition was admitted under: the
// preconditions, D1 to D3 and R1 to R3 of the design. Replay applies the same
// rules again. It is a registry entry: never change what it means.
const upgradeGuard = "alan/upgrade-guard/v1"

// runTransition is one retained upgrade.
type runTransition struct {
	run            RunID
	after, ordinal int64
	from, to       string
	epoch          int64
	// carried lists the observations admitted before the upgrade and not yet
	// consumed at it, in admission order. The version before it judged them.
	carried   []string
	guard     string
	successor Projection
}

func (t runTransition) ref() string {
	return admissionRef(t.run.Subject, t.run.Generation, t.after, t.ordinal)
}

// UpgradeRun moves an open run to another version of its program and returns
// its state under it. It takes effect at once or not at all, in one
// transaction, and it sends nothing. It is safe while Run is active.
//
// The error matches ErrUpgradeRefused when the upgrade is not one the store
// can show to be safe, and ErrVersion when the store was not created with
// Provision.Upgrades. Upgrading a run to the version it already has does
// nothing, so a caller that does not know whether an upgrade was committed can
// ask again.
func (s *Store) UpgradeRun(ctx context.Context, id RunID, program Artifact) (RunState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return RunState{}, sql.ErrConnDone
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return RunState{}, err
	}
	defer tx.Rollback()
	if ok, err := upgradeStore(ctx, tx); err != nil {
		return RunState{}, err
	} else if !ok {
		return RunState{}, fmt.Errorf("this store was created without Provision.Upgrades: %w", ErrVersion)
	}
	if program.ID != programHash(program.Bytes) {
		return RunState{}, fmt.Errorf("program ID does not match its bytes")
	}
	run, err := loadRun(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return RunState{}, refuseUpgrade(UpgradeRunMissing, "%s has no generation %d", id.Subject, id.Generation)
	}
	if err != nil {
		return RunState{}, err
	}
	if run.ProgramID == program.ID {
		return run, nil
	}
	subject, err := loadSubject(ctx, tx, id.Subject)
	if err != nil {
		return RunState{}, err
	}
	switch {
	case subject.Generation != id.Generation:
		return RunState{}, refuseUpgrade(UpgradeRunNotCurrent, "a retry replaced generation %d with %d", id.Generation, subject.Generation)
	case subject.Retired:
		return RunState{}, refuseUpgrade(UpgradeRunNotCurrent, "%s is retired", id.Subject)
	case run.Projection.Status != "open":
		return RunState{}, refuseUpgrade(UpgradeRunNotCurrent, "the run has %s", run.Projection.Status)
	}
	var to Program
	if err = decode(program.Bytes, &to); err != nil {
		return RunState{}, fmt.Errorf("program: %w", err)
	}
	// Refuse these before retaining a program this store line cannot hold.
	if to.Semantics == TimedSemanticVersion || programHasInvocations(to) || programUsesAdmission(to) {
		return RunState{}, refuseUpgrade(UpgradeUnsupportedProgram, "the new version waits on time or starts agents from templates")
	}
	if err = insertArtifact(ctx, tx, program, s.limits); err != nil {
		return RunState{}, fmt.Errorf("program: %w", err)
	}
	from, err := loadProgram(ctx, tx, run.ProgramID, s.limits)
	if err != nil {
		return RunState{}, err
	}
	past, err := loadUpgradePast(ctx, tx, id, run.Sequence, s.limits)
	if err != nil {
		return RunState{}, err
	}
	successor, err := checkUpgrade(ctx, tx, from, to, run, past, s.limits)
	if err != nil {
		return RunState{}, err
	}
	t := runTransition{run: id, after: run.Sequence, from: run.ProgramID, to: program.ID, epoch: run.Epoch, carried: past.carried(), guard: upgradeGuard, successor: successor}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM run_transitions WHERE subject=? AND generation=? AND after=?", id.Subject, id.Generation, t.after).Scan(&t.ordinal); err != nil {
		return RunState{}, err
	}
	if err = retainTransition(ctx, tx, t); err != nil {
		return RunState{}, err
	}
	run.ProgramID, run.Projection = t.to, successor
	event := boundary.Event{Boundary: "upgrade.staged", Phase: "pre-commit", Subject: id.Subject, Generation: id.Generation, Epoch: run.Epoch, Sequence: run.Sequence}
	if err = boundary.Reached(ctx, event); err != nil {
		return RunState{}, err
	}
	// A runner may already have picked a step of the old version. Its commit
	// fails or runs under the new one, and the count tells it to pick again.
	if err = s.commitOwnedTx(ctx, tx); err != nil {
		return RunState{}, err
	}
	s.transitions++
	event.Boundary, event.Phase = "upgrade.committed", "post-commit"
	return run, boundary.Reached(ctx, event)
}

// upgradedSince reports whether an upgrade was committed after a runner read
// the count.
func (s *Store) upgradedSince(transitions int) bool { return s.transitionCount() != transitions }

func (s *Store) transitionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transitions
}

func retainTransition(ctx context.Context, tx *sql.Tx, t runTransition) error {
	carried, err := json.Marshal(t.carried)
	if err != nil {
		return err
	}
	successor, err := json.Marshal(t.successor)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO run_transitions VALUES(?,?,?,?,?,?,?,?,?,?)", t.run.Subject, t.run.Generation, t.after, t.ordinal, t.from, t.to, t.epoch, carried, t.guard, successor); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runs SET projection=? WHERE subject=? AND generation=?", successor, t.run.Subject, t.run.Generation); err != nil {
		return err
	}
	return appendAdmission(ctx, tx, "upgrade", t.ref())
}

// pastObservation is an observation with its place in admission order.
type pastObservation struct {
	retainedObservation
	position int64
}

// pendingAt reports whether the commit at seq found the observation
// unconsumed, or consumed it.
func (o pastObservation) pendingAt(seq int64) bool {
	return !o.consumed.Valid || o.consumed.Int64 >= seq
}

// upgradePast is what a run had done when it was upgraded.
type upgradePast struct {
	run          RunID
	after        int64 // the last commit before the upgrade
	initial      Projection
	observations []pastObservation // admitted before the upgrade, in admission order
}

func (p *upgradePast) carried() []string {
	out := []string{}
	for _, o := range p.observations {
		if o.pendingAt(p.after + 1) {
			out = append(out, o.ID)
		}
	}
	return out
}

// loadUpgradePast reads the past of a run that is being upgraded now.
func loadUpgradePast(ctx context.Context, q queryer, id RunID, after int64, limits Limits) (*upgradePast, error) {
	past := &upgradePast{run: id, after: after}
	var err error
	if past.initial, err = projectionAt(ctx, q, id, 0); err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT id,subject,generation,descriptor,consumed_sequence FROM observations WHERE subject=? AND generation=?", id.Subject, id.Generation)
	if err != nil {
		return nil, err
	}
	observations, err := readObservationRows(rows, limits)
	if err != nil {
		return nil, err
	}
	for name, o := range observations {
		position, err := observationPosition(ctx, q, name)
		if err != nil {
			return nil, err
		}
		past.observations = append(past.observations, pastObservation{o, position})
	}
	past.sort()
	return past, nil
}

func (p *upgradePast) sort() {
	slices.SortFunc(p.observations, func(a, b pastObservation) int { return cmp.Compare(a.position, b.position) })
}

// checkUpgrade applies every rule of upgradeGuard to moving run from one
// version to the other, and returns the state the run continues from. run is
// the state under the old version. An *UpgradeRefusal is the only error that
// is a verdict.
func checkUpgrade(ctx context.Context, q queryer, from, to Program, run RunState, past *upgradePast, limits Limits) (Projection, error) {
	for _, v := range []struct {
		name    string
		program Program
	}{{"running", from}, {"new", to}} {
		why := "it was not compiled by package author"
		if v.program.Author != nil {
			why = upgradableProgram(v.program)
		}
		if why != "" {
			return Projection{}, refuseUpgrade(UpgradeUnsupportedProgram, "the %s version is not covered: %s", v.name, why)
		}
	}
	if err := validateAuthorInitial(to, past.initial); err != nil {
		return Projection{}, refuseUpgrade(UpgradeStartInvalid, "%v", err)
	}
	if err := validateReductionInput(to, past.initial, past.run, 1, limits); err != nil {
		if errors.Is(err, ErrLimit) {
			return Projection{}, refuseUpgrade(UpgradeLimit, "%v", err)
		}
		return Projection{}, refuseUpgrade(UpgradeStartInvalid, "%v", err)
	}
	// R3. Equal ports also mean that the new version refuses every message
	// the old one refused, so nothing refused in the past would now be in the
	// run's history.
	if refusal := comparePorts(from, to); refusal != nil {
		return Projection{}, refusal
	}
	d := derivation{from: from, to: to, past: past, limits: limits, state: past.initial, open: map[string]bool{}}
	if err := d.run(ctx, q); err != nil {
		return Projection{}, err
	}
	if refusal := checkOpenRequests(from, to, run.Projection, d.state, d.open); refusal != nil {
		return Projection{}, refusal
	}
	if refusal := compareSlices(from, to, run.Projection, d.state); refusal != nil {
		return Projection{}, refusal
	}
	// The store's permissions are fixed, so a request without one could only
	// ever be denied.
	for _, pc := range residualOf(to, d.state.PC).order {
		in := to.Code[pc]
		if in.Op != "emit" || in.Effect.Kind != "adapter" {
			continue
		}
		request := Intent{Run: past.run, Target: in.Effect.Target.Literal.Text, Obligation: in.Effect.Obligation.Literal.Text}
		granted, err := adapterGrant(ctx, q, retainedIntent{Intent: request, revision: run.Revision})
		if err != nil {
			return Projection{}, err
		}
		if !granted {
			return Projection{}, refuseUpgrade(UpgradeNotGranted, "%s has no permission for effect %q with capability %q", past.run.Subject, request.Obligation, request.Target)
		}
	}
	return d.state, nil
}

// derivation executes the new version over the run's past.
type derivation struct {
	from, to Program
	past     *upgradePast
	limits   Limits
	state    Projection
	open     map[string]bool // adapter requests whose result is not consumed
	steps    int
}

var errPastRead = errors.New("past read")

func (d *derivation) run(ctx context.Context, q queryer) error {
	err := eachHistoryRow(ctx, q, d.past.run, func(h historyRow) error {
		if h.seq > d.past.after {
			return errPastRead
		}
		var intents []Intent
		if err := decode(h.intents, &intents); err != nil {
			return corrupt("history intents: %v", err)
		}
		if !h.selected.Valid && len(intents) == 0 {
			return nil // a local step, which each version takes in its own way
		}
		return d.event(ctx, h, intents)
	})
	if err != nil && !errors.Is(err, errPastRead) {
		return err
	}
	// The new version may still have local steps to take before it needs
	// something the past does not hold.
	if err = d.advance(ctx, d.past.after+1); err != nil {
		return err
	}
	if d.to.Code[d.state.PC].Op == "end" {
		return refuseUpgrade(UpgradeHistoryDiffers, "the new version would already have ended")
	}
	return nil
}

func (d *derivation) differs(seq int64, format string, args ...any) error {
	return refuseUpgrade(UpgradeHistoryDiffers, "at step %d of the run, %s", seq, fmt.Sprintf(format, args...))
}

// advance takes the new version's local steps up to one that waits, sends or
// ends.
func (d *derivation) advance(ctx context.Context, seq int64) error {
	for {
		switch d.to.Code[d.state.PC].Op {
		case "receive", "emit", "end":
			return nil
		}
		if d.steps++; d.steps%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		r, err := reduceInstruction(d.to, d.state, nil, d.past.run, seq, d.limits)
		if err != nil {
			return d.fault(seq, err)
		}
		d.state = r.Projection
	}
}

func (d *derivation) fault(seq int64, err error) error {
	if errors.Is(err, ErrLimit) {
		return refuseUpgrade(UpgradeLimit, "at step %d of the run, the new version fails: %v", seq, err)
	}
	return d.differs(seq, "the new version cannot take the step at %s: %v", placeOf(d.to, d.state.PC), err)
}

// event replays the one observation or request of a commit. A request is made
// at the recorded sequence, because its ID contains it (rule D1). Both kinds
// follow in the one recorded order (rule D2).
func (d *derivation) event(ctx context.Context, h historyRow, intents []Intent) error {
	if err := d.advance(ctx, h.seq); err != nil {
		return err
	}
	in := d.to.Code[d.state.PC]
	at := placeOf(d.to, d.state.PC)
	if !h.selected.Valid {
		if in.Op != "emit" {
			return d.differs(h.seq, "the run made a request where the new version reaches %s", at)
		}
		r, err := reduceInstruction(d.to, d.state, nil, d.past.run, h.seq, d.limits)
		if err != nil {
			return d.fault(h.seq, err)
		}
		if !sameJSON(h.intents, r.Intents) {
			return d.differs(h.seq, "the new version makes another request at %s", at)
		}
		for _, intent := range intents {
			if intent.Kind != "adapter" {
				continue
			}
			if !sameEffect(d.from, d.to, Text(intent.Obligation)) {
				return refuseUpgrade(UpgradeDeclarationChanged, "the run has already requested effect %q, which the new version declares differently", intent.Obligation)
			}
			d.open[intent.ID] = true
		}
		d.state = r.Projection
		return nil
	}
	var selected *pastObservation
	for i := range d.past.observations {
		if o := &d.past.observations[i]; o.ID == h.selected.String {
			selected = o
		}
	}
	if selected == nil {
		return corrupt("observation selection %s", h.selected.String)
	}
	if in.Op != "receive" {
		return d.differs(h.seq, "the run consumed %s from %s where the new version reaches %s", selected.Kind, selected.Source, at)
	}
	r, err := reduceInstruction(d.to, d.state, &selected.Observation, d.past.run, h.seq, d.limits)
	if err != nil {
		if errors.Is(err, ErrIneligible) {
			return d.differs(h.seq, "the new version does not take %s from %s at %s", selected.Kind, selected.Source, at)
		}
		return d.fault(h.seq, err)
	}
	// A receive takes the earliest observation it can.
	for _, o := range d.past.observations {
		if o.position >= selected.position {
			break
		}
		if o.pendingAt(h.seq) && !passedOver(d.to, d.state, o.Observation, d.past.run, h.seq, d.limits) {
			return d.differs(h.seq, "the new version would have taken an earlier %s from %s at %s", o.Kind, o.Source, at)
		}
	}
	if selected.Kind == "adapter" {
		delete(d.open, selected.Operation)
	}
	d.state = r.Projection
	return nil
}

// checkOpenRequests applies rule D3: the new version must still hold the name
// of every open request the running one may wait for.
func checkOpenRequests(from, to Program, at, next Projection, open map[string]bool) *UpgradeRefusal {
	if len(open) == 0 {
		return nil
	}
	had, has := residualOf(from, at.PC).live(), residualOf(to, next.PC).live()
	for _, id := range slices.Sorted(maps.Keys(open)) {
		held := false
		for name := range had {
			held = held || mentions(valueOf(at, name), id)
		}
		kept := false
		for name := range has {
			v, ok := next.Data[name]
			kept = kept || ok && v.Kind == "string" && v.Text == id
		}
		if held && !kept {
			return refuseUpgrade(UpgradeResultAbandoned, "the new version no longer keeps the open request %s", id)
		}
	}
	return nil
}

// mentions reports whether a variable or cursor holds text at any depth.
func mentions(v any, text string) bool {
	switch v := v.(type) {
	case Cursor:
		return mentions(v.Snapshot, text)
	case Value:
		if v.Kind == "string" {
			return v.Text == text
		}
		raw, err := json.Marshal(v)
		quoted, _ := json.Marshal(text)
		return err != nil || bytes.Contains(raw, quoted)
	}
	return false
}
