package executor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
	"github.com/Bourne-Intelligence-Group/alan/internal/callhold"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	"github.com/Bourne-Intelligence-Group/alan/observe"
	"sort"
	"sync"
	"time"
)

const DefaultMaxInFlight = 2
const DefaultExternalTimeout = 2 * time.Second
const runnerCleanupTimeout = 5 * time.Second

var ErrRunActive = errors.New("runner already active")

type RunOptions struct {
	Adapters              map[string]effects.Adapter
	RequireAdapters       bool
	MaxSteps, MaxDispatch int
	MaxInFlight           int
	ExternalTimeout       time.Duration
	Observer              observe.Observer
}

// RunProgress describes one call to Store.RunProgress.
type RunProgress struct {
	// Steps counts committed reductions. Dispatches counts work charged
	// against MaxDispatch, which includes local delivery and settlement.
	// Use retained effect evidence for dispatch admissions and effect debits.
	Steps, Dispatches int
	// Quiescent records that no supported eligible work remained at the
	// observed boundary and accounting succeeded. Open runs and unresolved
	// effects can remain.
	Quiescent bool
	// NextDeadline is the earliest deadline a run waits for, in UTC, or zero.
	// A timer fires at the first Run after its deadline, so a store that is
	// quiescent with a deadline needs another Run then.
	NextDeadline time.Time
}

type RunReport struct {
	Steps, Dispatches int
	Quiescent         bool
	// NextDeadline is RunProgress.NextDeadline.
	NextDeadline       time.Time
	OpenRuns           []RunID
	UnresolvedIntents  []Intent
	PendingDeliveries  []string
	UnknownExternal    []string
	UnknownAdapters    []string
	Roots              []RootCompletion
	RejectedAdmissions int
}
type readyRun struct {
	authority   Authority
	observation string
	transitions int // Store.transitions when the run was selected
}
type pendingDelivery struct {
	key, intent string
	kind        string
	source      RunID
	destination TerminalDestination
}

// Run automatically schedules finite ordinary commits and committed deliveries.
// A run-local reduction fault leaves the run open and is reported after other
// eligible work drains. Quiescence describes current work eligibility.
func (s *Store) Run(ctx context.Context, options RunOptions) (RunReport, error) {
	return s.run(ctx, options, true)
}

// RunProgress advances execution and returns per-call counts and quiescence.
// It skips Run's final report and its historical diagnostics. Returned errors
// reflect entry, execution and cleanup. Use InspectExecution for retained state
// and Replay for history validation. Quiescence gives no assurance of
// computation completion or remote finality.
func (s *Store) RunProgress(ctx context.Context, options RunOptions) (RunProgress, error) {
	report, err := s.run(ctx, options, false)
	return RunProgress{Steps: report.Steps, Dispatches: report.Dispatches, Quiescent: report.Quiescent, NextDeadline: report.NextDeadline}, err
}

func (s *Store) run(ctx context.Context, options RunOptions, fullReport bool) (report RunReport, runErr error) {
	if options.MaxInFlight == 0 {
		options.MaxInFlight = DefaultMaxInFlight
	}
	if options.ExternalTimeout == 0 {
		options.ExternalTimeout = DefaultExternalTimeout
	}
	if options.MaxSteps <= 0 || options.MaxDispatch <= 0 || options.MaxInFlight < 0 || options.ExternalTimeout < 0 {
		return report, fmt.Errorf("runner limits must be positive: %w", ErrLimit)
	}
	s.ownerMu.Lock()
	if s.closing {
		s.ownerMu.Unlock()
		return report, sql.ErrConnDone
	}
	if s.runDone != nil {
		s.ownerMu.Unlock()
		return report, ErrRunActive
	}
	// The scheduler and its admitted calls end separately. A call the gate has
	// admitted may already be charged and is never dispatched again, so a local
	// exit (budget, error) must let it finish and be accounted. Only the caller
	// or Close cancels calls; ExternalTimeout bounds each one either way.
	calls, stopCalls := context.WithCancel(ctx)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	s.runWake = wake
	s.runDone = done
	s.runCancel = func() {
		cancel()
		stopCalls()
	}
	s.ownerMu.Unlock()
	completions := make(chan externalCompletion, options.MaxInFlight)
	obs := options.Observer
	started := map[string]time.Time{}
	emit(ctx, obs, observe.Event{Kind: observe.RunStarted})
	var workers sync.WaitGroup
	active := 0
	activeRoots := map[string]int{}
	activeOperations := map[string]string{}
	releaseSlot := func(result externalCompletion) {
		id := result.work.attempt.Intent.ID
		if result.adapter != nil {
			id = result.adapter.attempt.Intent.ID
		}
		if root := activeOperations[id]; root != "" {
			activeRoots[root]--
			delete(activeOperations, id)
		}
	}
	quiescent := false
	defer func() {
		cancel()
		// Admitted calls keep their own context here. Each worker returns within
		// ExternalTimeout plus the abandon grace, even if its adapter ignores
		// cancellation; the abandoned call's own goroutine keeps running outside
		// MaxInFlight. Each claimed slot has exactly one buffered result; sends
		// cannot block join.
		workers.Wait()
		stopCalls()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), runnerCleanupTimeout)
		defer stop()
		for active > 0 {
			result := <-completions
			active--
			releaseSlot(result)
			runErr = errors.Join(runErr, s.accountExternal(cleanup, result))
			s.observeCall(cleanup, obs, result, started)
		}
		var deadlineErr error
		report.NextDeadline, deadlineErr = s.nextDeadline(cleanup)
		runErr = errors.Join(runErr, deadlineErr)
		report.Quiescent = quiescent && runErr == nil
		if fullReport {
			report, runErr = s.finishRun(cleanup, report, report.Quiescent, runErr)
		}
		s.ownerMu.Lock()
		s.runDone = nil
		s.runWake = nil
		s.runCancel = nil
		close(done)
		s.ownerMu.Unlock()
		finished := observe.Event{Kind: observe.RunFinished, Steps: report.Steps, Dispatches: report.Dispatches, Quiescent: report.Quiescent}
		if runErr != nil {
			finished.Err = runErr.Error()
		}
		emit(cleanup, obs, finished)
	}()
	var last *RunID
	attempted := map[string]bool{}
	// The state the adapters were last checked against. An upgrade or an
	// admitted template can add effects to it. Everything else only uses them up.
	checked := -1
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		// A due timer fires before anything else in the turn. Firing is
		// bookkeeping, not a step or a dispatch: consuming it is the step.
		fired, deadline, err := s.fireDue(ctx)
		for _, id := range fired {
			emit(ctx, obs, observe.Event{Kind: observe.TimerFired, Subject: id.Subject, Generation: id.Generation})
		}
		if err != nil {
			return report, err
		}
		progressed := false
		// One opportunity per category on every turn prevents delivery starvation.
		select {
		case result := <-completions:
			active--
			releaseSlot(result)
			if err := s.accountReceived(ctx, result); err != nil {
				return report, err
			}
			s.observeCall(ctx, obs, result, started)
			progressed = true
		default:
		}
		pending, err := s.pendingDeliveries(ctx)
		if err != nil {
			return report, err
		}
		var internal, external *pendingDelivery
		for i := range pending {
			d := &pending[i]
			if d.kind == "external" || d.kind == "adapter" {
				if external == nil && !attempted[d.intent] {
					if held, e := s.heldCall(ctx, d.intent); e != nil {
						return report, e
					} else if held {
						continue
					}
					root, limit, e := s.deliveryRoot(ctx, d.intent)
					if e != nil {
						return report, e
					}
					if root == "" || int64(activeRoots[root]) < limit {
						external = d
					}
				}
			} else if internal == nil {
				internal = d
			}
		}
		if internal != nil {
			if report.Dispatches >= options.MaxDispatch {
				return report, fmt.Errorf("dispatch budget exhausted: %w", ErrLimit)
			}
			report.Dispatches++
			if err = s.deliverOrdinary(ctx, *internal); err != nil {
				return report, err
			}
			emit(ctx, obs, deliveryEvent(*internal))
			if internal.kind == "admission" {
				checked = -1
			}
			progressed = true
		}
		if external != nil && active < options.MaxInFlight {
			eligible, err := s.retryEligibleWork(ctx, *external)
			if err != nil {
				return report, err
			}
			if !eligible {
				attempted[external.intent] = true
				external = nil
				progressed = true
			}
		}
		if options.RequireAdapters && external != nil && active < options.MaxInFlight {
			if transitions := s.transitionCount(); transitions != checked {
				done, err := s.preflight(ctx, options.Adapters, *external, pending)
				if err != nil {
					return report, err
				}
				if done {
					checked = transitions
				}
			}
		}
		if external != nil && active < options.MaxInFlight {
			if report.Dispatches >= options.MaxDispatch {
				return report, fmt.Errorf("dispatch budget exhausted: %w", ErrLimit)
			}
			report.Dispatches++
			attempted[external.intent] = true
			var event boundary.Event
			var transport func(*dispatchOpportunity) externalCompletion
			var callIntent Intent
			if external.kind == "adapter" {
				work, err := s.prepareAdapterWork(ctx, external.intent, options.Adapters, options.ExternalTimeout)
				if err != nil {
					return report, err
				}
				if work != nil {
					event = work.event
					callIntent = work.attempt.Intent
					transport = func(op *dispatchOpportunity) externalCompletion {
						if op.authority != nil {
							work.event.AuthorityAdmissionOrdinal = op.authority.Ordinal
							work.event.Epoch = op.authority.Source.Epoch
							work.event.Sequence = op.authority.Source.Sequence
						}
						work.read, work.refusal = op.read, op.readRefusal
						if op.read != nil {
							work.event.Epoch = op.read.Resolver.Epoch
						}
						result := transportAdapter(calls, *work)
						return externalCompletion{adapter: &result}
					}
				}
			} else {
				work, err := s.prepareExternalWork(ctx, external.intent, options.ExternalTimeout)
				if err != nil {
					return report, err
				}
				if work != nil {
					event = work.event
					callIntent = work.attempt.Intent
					transport = func(op *dispatchOpportunity) externalCompletion {
						if op.authority != nil {
							work.event.AuthorityAdmissionOrdinal = op.authority.Ordinal
							work.event.Epoch = op.authority.Source.Epoch
							work.event.Sequence = op.authority.Source.Sequence
						}
						return transportExternal(calls, *work)
					}
				}
			}
			if transport != nil {
				root, _, err := s.deliveryRoot(ctx, external.intent)
				if err != nil {
					return report, err
				}
				op, err := s.admitDispatch(ctx, event)
				if err != nil {
					return report, err
				}
				if op != nil {
					activeOperations[external.intent] = root
					if root != "" {
						activeRoots[root]++
					}
					active++
					started[external.intent] = time.Now()
					emit(ctx, obs, callStarted(callIntent, external.kind))
					workers.Add(1)
					go func() {
						defer workers.Done()
						result := transport(op)
						result.opportunity = op
						completions <- result
					}()
				}
			}
			progressed = true
		}
		ready, readyErr := s.selectReady(ctx, last)
		if readyErr != nil {
			if _, local := readyErr.(*runReductionFaults); !local {
				return report, readyErr
			}
		}
		if ready != nil {
			if report.Steps >= options.MaxSteps {
				return report, fmt.Errorf("execution budget exhausted: %w", ErrLimit)
			}
			next, err := s.Commit(ctx, ready.authority, ready.observation)
			if next.ID.Subject != "" {
				report.Steps++
			}
			if err != nil && next.ID.Subject == "" && s.upgradedSince(ready.transitions) {
				continue // selected before an upgrade: select again
			}
			if err != nil {
				return report, err
			}
			id := next.ID
			last = &id
			emit(ctx, obs, observe.Event{Kind: observe.StepCommitted, Subject: id.Subject, Generation: id.Generation, Sequence: next.Sequence, Status: next.Projection.Status})
			progressed = true
		}
		rootProgress, err := s.settleRoots(ctx)
		if err != nil {
			return report, err
		}
		if progressed || rootProgress {
			continue
		}
		if active == 0 {
			quiescent = readyErr == nil
			return report, readyErr
		}
		if err := boundary.Reached(ctx, boundary.Event{Boundary: "runner.waiting", Phase: "in-flight"}); err != nil {
			return report, err
		}
		// Another run's timer must not wait for a slow call.
		var due <-chan time.Time
		if deadline != 0 {
			due = time.After(time.Duration(deadline-storeclock.Read(ctx)) * time.Millisecond)
		}
		select {
		case <-due: // the next turn reads the clock again
		case <-wake:
		case <-ctx.Done():
			return report, ctx.Err()
		case result := <-completions:
			active--
			releaseSlot(result)
			if err = s.accountReceived(ctx, result); err != nil {
				return report, err
			}
			s.observeCall(ctx, obs, result, started)
		}
	}
}

// heldCall reports whether a test keeps the call from being sent.
func (s *Store) heldCall(ctx context.Context, id string) (bool, error) {
	held := callhold.From(ctx)
	if held == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := loadIntent(ctx, s.conn, id)
	return err == nil && held(i.Target), err
}
func (s *Store) deliverOrdinary(ctx context.Context, delivery pendingDelivery) (err error) {
	if delivery.kind == "admission" {
		_, err = s.AdmitTemplate(ctx, delivery.intent)
	} else if delivery.kind == "invocation" {
		if _, err = s.AdmitInvocation(ctx, delivery.intent); err == nil {
			_, err = s.SettleInvocation(ctx, delivery.intent)
		}
	} else if delivery.kind == "lifecycle" {
		var auth Authorization
		auth, err = s.AuthorizeIntent(ctx, delivery.intent)
		if err == nil && auth.Allowed {
			var request LifecycleRequest
			request, err = s.LoadLifecycleRequest(ctx, delivery.intent)
			if err == nil {
				_, err = s.DecideLifecycle(ctx, request)
			}
		}
		if err == nil {
			_, err = s.SettleLifecycle(ctx, delivery.intent, delivery.key)
		}
	} else if delivery.intent != "" {
		if _, err = s.DeliverMessage(ctx, delivery.intent, delivery.key); err == nil {
			err = s.AcknowledgeMessage(ctx, delivery.intent, delivery.key)
		}
	} else {
		if _, err = s.DeliverTerminal(ctx, delivery.source, delivery.destination, delivery.key); err == nil {
			err = s.AcknowledgeTerminal(ctx, delivery.source, delivery.destination, delivery.key)
		}
	}
	return err
}
func (s *Store) selectReady(ctx context.Context, last *RunID) (*readyRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, sql.ErrConnDone
	}
	if s.guardExecution(ctx) {
		return s.selectExecutionReady(ctx, last)
	}
	ready, err := s.selectReadyBaselineLocked(ctx, last)
	if ready != nil {
		ready.transitions = s.transitions
	}
	return ready, err
}
func (s *Store) selectReadyBaselineLocked(ctx context.Context, last *RunID) (*readyRun, error) {
	ids, err := readRunIDs(ctx, s.conn)
	if err != nil {
		return nil, err
	}
	start := 0
	if last != nil {
		for i, id := range ids {
			if id == *last {
				start = i + 1
				break
			}
		}
	}
	observations, err := readObservations(ctx, s.conn, s.limits)
	if err != nil {
		return nil, err
	}
	observationIDs := make([]string, 0, len(observations))
	released, err := releasedOperations(ctx, s.conn)
	if err != nil {
		return nil, err
	}
	for id, observation := range observations {
		// A released operation's Await accepts only the release (R5).
		if supersededByRelease(released, observation.Observation) {
			continue
		}
		if s.admissionOrder && observation.consumed.Valid {
			continue // never a candidate, so its position is not needed
		}
		observationIDs = append(observationIDs, id)
	}
	if s.admissionOrder {
		if err = sortByAdmission(ctx, s.conn, observationIDs); err != nil {
			return nil, err
		}
	} else {
		sort.Strings(observationIDs)
	}
	loadObservation := func(id string) (retainedObservation, error) {
		return observations[id], nil
	}
	// Retained programs and validation context are fixed under the supported
	// Store ownership model during this call. Keep only unbound programs here;
	// handoff binding mutates nested program data and must retain its own load.
	var programs map[string]Program
	var faults []error
	for i := 0; i < len(ids); i++ {
		id := ids[(start+i)%len(ids)]
		run, err := loadRun(ctx, s.conn, id)
		if err != nil {
			return nil, err
		}
		var generation int64
		var retired bool
		if err = s.conn.QueryRowContext(ctx, "SELECT generation,retired FROM subjects WHERE id=?", id.Subject).Scan(&generation, &retired); err != nil {
			return nil, err
		}
		if run.Projection.Status != "open" || retired || generation != id.Generation {
			continue
		}
		p, ok := programs[run.ProgramID]
		if !ok {
			p, err = loadProgram(ctx, s.conn, run.ProgramID, s.limits)
			if err != nil {
				return nil, err
			}
			if !hasHandoffPeerPort(p) {
				if programs == nil {
					programs = make(map[string]Program)
				}
				programs[run.ProgramID] = p
			}
		}
		p, err = boundCompositionProgram(ctx, s.conn, p, id, s.limits)
		if err != nil {
			return nil, err
		}
		ready, fault, err := probeReadyRun(p, run, s.limits, observationIDs, loadObservation)
		if err != nil || ready != nil {
			return ready, err
		}
		if fault != nil {
			faults = append(faults, fault)
		}
	}
	return nil, joinRunReductionFaults(faults)
}

// runReductionFaults marks an exhausted ready scan with local faults. Loading,
// retained-input validation and Store failures bypass this classification.
type runReductionFaults struct{ error }

func (e *runReductionFaults) Unwrap() error { return e.error }

func joinRunReductionFaults(faults []error) error {
	if len(faults) == 0 {
		return nil
	}
	return &runReductionFaults{errors.Join(faults...)}
}

// probeReadyRun separates retained-input and loading errors from faults in the
// next instruction. Both selectors supply observation IDs in selection order.
func probeReadyRun(p Program, run RunState, limits Limits, observationIDs []string, loadObservation func(string) (retainedObservation, error)) (ready *readyRun, fault, err error) {
	id, projection, seq := run.ID, run.Projection, run.Sequence+1
	if err := validateReductionInput(p, projection, id, seq, limits); err != nil {
		return nil, nil, err
	}
	var reductionErr error
	if p.Code[projection.PC].Op != "receive" {
		if _, reductionErr = reduceInstruction(p, projection, nil, id, seq, limits); reductionErr == nil {
			return &readyRun{authority: run.Authority()}, nil, nil
		}
	} else {
		for _, observationID := range observationIDs {
			o, err := loadObservation(observationID)
			if err != nil {
				return nil, nil, err
			}
			if o.Run != id || o.consumed.Valid {
				continue
			}
			_, err = reduceInstruction(p, projection, &o.Observation, id, seq, limits)
			if err == nil {
				return &readyRun{authority: run.Authority(), observation: observationID}, nil, nil
			}
			if errors.Is(err, ErrCorrupt) || !errors.Is(err, ErrIneligible) {
				reductionErr = err
				break
			}
			// A plain nonmatch is expected. Report the first malformed candidate
			// if no candidate can advance this receive.
			if err != ErrIneligible && reductionErr == nil {
				reductionErr = fmt.Errorf("observation %q: %w", observationID, err)
			}
		}
	}
	if reductionErr == nil {
		return nil, nil, nil
	}
	fault = fmt.Errorf("run %s/%d at pc %d: %w", id.Subject, id.Generation, projection.PC, reductionErr)
	if errors.Is(reductionErr, ErrCorrupt) {
		return nil, nil, fault
	}
	return nil, fault, nil
}

func hasHandoffPeerPort(p Program) bool {
	if p.Author != nil {
		for _, port := range p.Author.Ports {
			if port.Peer == HandoffPeer {
				return true
			}
		}
	}
	return false
}
func (s *Store) pendingDeliveries(ctx context.Context) ([]pendingDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, sql.ErrConnDone
	}
	if s.guardExecution(ctx) {
		return s.pendingExecutionDeliveries(), nil
	}
	if s.intentKinds == nil {
		s.intentKinds = &intentKindCache{}
	}
	kinds, err := s.intentKinds.read(ctx, s.conn)
	if err != nil {
		return nil, err
	}
	return pendingDeliveriesOf(ctx, s.conn, kinds)
}
func pendingDeliveries(ctx context.Context, q queryer) ([]pendingDelivery, error) {
	intents, err := readIntents(ctx, q)
	if err != nil {
		return nil, err
	}
	kinds := make(map[string]string, len(intents))
	for id, intent := range intents {
		kinds[id] = intent.Kind
	}
	return pendingDeliveriesOf(ctx, q, kinds)
}
func pendingDeliveriesOf(ctx context.Context, q queryer, kinds map[string]string) ([]pendingDelivery, error) {
	pending := []pendingDelivery{}
	withdrawn, err := withdrawnCalls(ctx, q)
	if err != nil {
		return nil, err
	}
	for id, kind := range kinds {
		if kind == "admission" {
			var n int
			if err = q.QueryRowContext(ctx, "SELECT count(*) FROM template_admissions WHERE operation_id=?", id).Scan(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				pending = append(pending, pendingDelivery{key: identity("admission-delivery", id), intent: id, kind: "admission"})
			}
			continue
		}
		if kind == "invocation" {
			var n int
			if err = q.QueryRowContext(ctx, "SELECT count(*) FROM composition_outcome_deliveries WHERE operation_id=?", id).Scan(&n); err != nil {
				return nil, err
			}
			if n == 0 {
				prepared, e := prepareInvocation(ctx, q, id)
				if e != nil && !errors.Is(e, sql.ErrNoRows) {
					return nil, e
				}
				if errors.Is(e, sql.ErrNoRows) || prepared.Ready {
					pending = append(pending, pendingDelivery{key: identity("invocation-delivery", id), intent: id, kind: "invocation"})
				}
			}
			continue
		}
		if kind == "adapter" {
			if _, ok := withdrawn[id]; ok {
				continue // never sent, and its outcome is known
			}
			var count int
			if err = q.QueryRowContext(ctx, "SELECT count(*) FROM settlements WHERE id=?", identity("adapter-outcome", id)).Scan(&count); err != nil {
				return nil, err
			}
			if count == 0 {
				pending = append(pending, pendingDelivery{key: identity("adapter-delivery", id), intent: id, kind: "adapter"})
			}
			continue
		}
		if kind == "external" {
			var count int
			if err = q.QueryRowContext(ctx, "SELECT count(*) FROM settlements WHERE id=?", identity("external-outcome", id)).Scan(&count); err != nil {
				return nil, err
			}
			if count == 0 {
				pending = append(pending, pendingDelivery{key: identity("external-delivery", id), intent: id, kind: "external"})
			}
			continue
		}
		if kind == "lifecycle" {
			var count int
			if err = q.QueryRowContext(ctx, "SELECT count(*) FROM settlements WHERE id=?", identity("lifecycle-outcome", id)).Scan(&count); err != nil {
				return nil, err
			}
			if count == 0 {
				pending = append(pending, pendingDelivery{key: identity("lifecycle-delivery", id), intent: id, kind: "lifecycle"})
			}
			continue
		}
		if kind != "message" {
			continue
		}
		var count int
		if err = q.QueryRowContext(ctx, "SELECT count(*) FROM message_acknowledgments WHERE intent_id=?", id).Scan(&count); err != nil {
			return nil, err
		}
		if count == 0 {
			pending = append(pending, pendingDelivery{key: identity("message-delivery", id), intent: id})
		}
	}
	rows, err := q.QueryContext(ctx, "SELECT subject,generation,sequence,destinations,delivery_status FROM terminal_obligations ORDER BY subject,generation")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var source RunID
		var sequence int64
		var raw, status []byte
		if err = rows.Scan(&source.Subject, &source.Generation, &sequence, &raw, &status); err != nil {
			return nil, err
		}
		var destinations []TerminalDestination
		var delivered map[string]bool
		if err = decode(raw, &destinations); err != nil {
			return nil, err
		}
		if err = decode(status, &delivered); err != nil {
			return nil, err
		}
		for _, destination := range destinations {
			if !delivered[destination.key()] {
				pending = append(pending, pendingDelivery{key: identity("terminal-delivery", source.Subject, source.Generation, sequence, destination.Target, destination.Obligation), source: source, destination: destination})
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].key < pending[j].key })
	return pending, nil
}
func (s *Store) finishRun(ctx context.Context, report RunReport, quiescent bool, runErr error) (RunReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	report.Quiescent = quiescent
	report.OpenRuns = []RunID{}
	report.UnresolvedIntents = []Intent{}
	report.PendingDeliveries = []string{}
	report.UnknownExternal = []string{}
	report.UnknownAdapters = []string{}
	if s.closed {
		return report, errors.Join(runErr, sql.ErrConnDone)
	}
	reader := reportReader{q: s.conn}
	roots, err := readRootCompletionsWithReader(ctx, &reader)
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	report.Roots = roots
	ids, err := readRunIDs(ctx, s.conn)
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	for _, id := range ids {
		run, err := reader.run(ctx, id)
		if err != nil {
			return report, errors.Join(runErr, err)
		}
		if run.Projection.Status == "open" {
			report.OpenRuns = append(report.OpenRuns, id)
		}
	}
	intents, err := readIntents(ctx, s.conn)
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	withdrawn, err := withdrawnCalls(ctx, s.conn)
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	for id, intent := range intents {
		if _, ok := withdrawn[id]; ok {
			continue
		}
		var count int
		if err = s.conn.QueryRowContext(ctx, "SELECT count(*) FROM message_acknowledgments WHERE intent_id=?", id).Scan(&count); err != nil {
			return report, errors.Join(runErr, err)
		}
		if count == 0 && intent.Kind == "invocation" {
			if err = s.conn.QueryRowContext(ctx, "SELECT count(*) FROM composition_outcome_deliveries WHERE operation_id=?", id).Scan(&count); err != nil {
				return report, errors.Join(runErr, err)
			}
		}
		if count == 0 && intent.Kind == "admission" {
			if err = s.conn.QueryRowContext(ctx, "SELECT count(*) FROM template_admissions WHERE operation_id=?", id).Scan(&count); err != nil {
				return report, errors.Join(runErr, err)
			}
		}
		if count == 0 && intent.Kind == "lifecycle" {
			if err = s.conn.QueryRowContext(ctx, "SELECT count(*) FROM settlements WHERE id=?", identity("lifecycle-outcome", id)).Scan(&count); err != nil {
				return report, errors.Join(runErr, err)
			}
		}
		if count == 0 && intent.Kind == "external" {
			if err = s.conn.QueryRowContext(ctx, "SELECT count(*) FROM settlements WHERE id=?", identity("external-outcome", id)).Scan(&count); err != nil {
				return report, errors.Join(runErr, err)
			}
		}
		if count == 0 && intent.Kind == "external" {
			a, e := loadExternalAttempt(ctx, s.conn, id)
			if e == nil && a.Allowed {
				// A retained receipt makes the physical result known even if its
				// separate local settlement has not committed yet.
				_, outcomeErr := externalOutcome(ctx, s.conn, id)
				if errors.Is(outcomeErr, sql.ErrNoRows) {
					report.UnknownExternal = append(report.UnknownExternal, id)
				} else if outcomeErr != nil {
					return report, errors.Join(runErr, outcomeErr)
				}
			} else if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return report, errors.Join(runErr, e)
			}
		}
		if count == 0 && intent.Kind == "adapter" {
			if err = s.conn.QueryRowContext(ctx, "SELECT count(*) FROM settlements WHERE id=?", identity("adapter-outcome", id)).Scan(&count); err != nil {
				return report, errors.Join(runErr, err)
			}
			if count == 0 {
				a, e := loadAdapterAttempt(ctx, s.conn, id)
				if e == nil && a.Allowed {
					_, e = loadAdapterResult(ctx, s.conn, id)
					if errors.Is(e, sql.ErrNoRows) {
						report.UnknownAdapters = append(report.UnknownAdapters, id)
					} else if e != nil {
						return report, errors.Join(runErr, e)
					}
				} else if e != nil && !errors.Is(e, sql.ErrNoRows) {
					return report, errors.Join(runErr, e)
				}
			}
		}
		if count == 0 {
			report.UnresolvedIntents = append(report.UnresolvedIntents, intent.Intent)
		}
	}
	sort.Slice(report.UnresolvedIntents, func(i, j int) bool { return report.UnresolvedIntents[i].ID < report.UnresolvedIntents[j].ID })
	sort.Strings(report.UnknownExternal)
	sort.Strings(report.UnknownAdapters)
	pending, err := pendingDeliveries(ctx, s.conn)
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	for _, d := range pending {
		report.PendingDeliveries = append(report.PendingDeliveries, d.key)
	}
	rows, err := s.conn.QueryContext(ctx, "SELECT result FROM admissions")
	if err != nil {
		return report, errors.Join(runErr, err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return report, errors.Join(runErr, err)
		}
		var result AdmissionResult
		if err = decode(raw, &result); err != nil {
			return report, errors.Join(runErr, err)
		}
		if !result.Accepted {
			report.RejectedAdmissions++
		}
	}
	return report, errors.Join(runErr, rows.Err())
}

func (s *Store) retryEligibleWork(ctx context.Context, d pendingDelivery) (bool, error) {
	if d.kind != "adapter" {
		return s.retryEligible(ctx, d.intent)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, sql.ErrConnDone
	}
	a, e := loadAdapterAttempt(ctx, s.conn, d.intent)
	if errors.Is(e, sql.ErrNoRows) {
		return true, nil
	}
	if e != nil {
		return false, e
	}
	_, e = loadAdapterResult(ctx, s.conn, d.intent)
	if errors.Is(e, sql.ErrNoRows) {
		if a.Allowed && s.reconciliation && a.Intent.Target == receiptReadCapability {
			var lastEpoch int64
			if err := s.conn.QueryRowContext(ctx, "SELECT coalesce(max(json_extract(descriptor,'$.Resolver.Epoch')),0) FROM receipt_read_ordinals WHERE intent_id=?", a.Intent.ID).Scan(&lastEpoch); err != nil {
				return false, err
			}
			state, err := loadRun(ctx, s.conn, a.Intent.Run)
			return state.Epoch > lastEpoch, err
		}
		return !a.Allowed, nil
	}
	return e == nil, e
}

// accountReceived owns a result already removed from the completion queue.
// Caller cancellation must not discard it or interrupt receipt/settlement writes.
// Only accounting uses the bounded detached context; scheduling retains ctx.
func (s *Store) accountReceived(ctx context.Context, result externalCompletion) error {
	event := result.work.event
	if result.adapter != nil {
		event = result.adapter.event
	}
	event.Boundary = "runner.received"
	event.Phase = "pre-account"
	observed := boundary.Reached(ctx, event)
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), runnerCleanupTimeout)
	defer stop()
	return errors.Join(observed, s.accountExternal(cleanup, result), ctx.Err())
}

func (s *Store) deliveryRoot(ctx context.Context, operation string) (string, int64, error) {
	if !s.invocationEnabled() {
		return "", 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := loadIntent(ctx, s.conn, operation)
	if err != nil {
		return "", 0, err
	}
	id, err := compositionMembershipRoot(ctx, s.conn, i.Run)
	if err != nil || id == "" {
		return id, 0, err
	}
	root, err := compositionRootFor(ctx, s.conn, i.Run)
	return id, root.Limits.MaxInFlight, err
}
