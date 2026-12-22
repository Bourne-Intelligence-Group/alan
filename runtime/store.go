package runtime

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
)

// owned reports whether this Store came from Create or Open. A zero Store owns
// no database; every method refuses rather than dereferencing its absent owner.
func (s *Store) owned() error {
	if s == nil || s.owner == nil {
		return fmt.Errorf("runtime: Store was not initialized by Create or Open: %w", sql.ErrConnDone)
	}
	return nil
}

// Run advances eligible local work, dispatches registered capabilities, joins
// in-flight calls and returns a full report. Steps can commit before an error.
// A quiescent run may await input or a receipt. Use InspectExecution to examine
// the waiting operation, then call Run again after its prerequisite is available.
func (s *Store) Run(ctx context.Context, options RunOptions) (RunReport, error) {
	if err := s.owned(); err != nil {
		return RunReport{}, err
	}
	report, err := s.owner.Run(ctx, executor.RunOptions(options))
	return RunReport(report), err
}

// RunProgress advances under the same budgets as Run and returns per-call
// counts and quiescence. Retained state remains available via InspectExecution.
// Counts include work committed before an error.
func (s *Store) RunProgress(ctx context.Context, options RunOptions) (RunProgress, error) {
	if err := s.owned(); err != nil {
		return RunProgress{}, err
	}
	progress, err := s.owner.RunProgress(ctx, executor.RunOptions(options))
	return RunProgress(progress), err
}

// AdmitInput delivers an application event to a declared local input port.
// Reuse the same transport ID and content for redelivery. Check both the error
// and the returned admission decision. Call Run to consume an accepted event.
// When several pending events match one receive, a store in formats 136-157 and
// 162-165 (the default since v0.5) consumes the one admitted first; any other
// store consumes the one whose observation ID sorts first.
func (s *Store) AdmitInput(ctx context.Context, input Input) (AdmissionResult, error) {
	if err := s.owned(); err != nil {
		return AdmissionResult{}, err
	}
	return s.owner.AdmitInput(ctx, executor.Input(input))
}

// Snapshot reads the current state and authority of one logical generation.
func (s *Store) Snapshot(ctx context.Context, id RunID) (RunState, error) {
	if err := s.owned(); err != nil {
		return RunState{}, err
	}
	return s.owner.Snapshot(ctx, id)
}

// Namespace returns the persistent store identity. It is preserved on reopen.
func (s *Store) Namespace() string {
	if s.owned() != nil {
		return ""
	}
	return s.owner.Namespace()
}

// Close cancels an active runner, waits for local calls and their accounting,
// and releases the database and owner lock. Repeated calls are safe.
func (s *Store) Close() error {
	if s.owned() != nil {
		return nil
	}
	return s.owner.Close()
}

// ContinuationBasis reads the evidence needed to approve a protected
// successor. ErrIneligible means no eligible basis exists at this cut.
func (s *Store) ContinuationBasis(ctx context.Context, target RunID) (ContinuationBasis, error) {
	if err := s.owned(); err != nil {
		return ContinuationBasis{}, err
	}
	return s.owner.ContinuationBasis(ctx, target)
}

// ApproveContinuation admits one protected local input under the supplied
// predecessor basis. The operator chooses the reason. A stale basis requires
// inspection before another approval decision.
func (s *Store) ApproveContinuation(ctx context.Context, basis ContinuationBasis, reason string) (AdmissionResult, error) {
	if err := s.owned(); err != nil {
		return AdmissionResult{}, err
	}
	return s.owner.ApproveContinuation(ctx, basis, reason)
}

// UnknownBasis reads the release basis of one gated adapter operation. It does
// not check that a release would be accepted. Stores created without
// Provision.UnknownRelease return ErrVersion.
func (s *Store) UnknownBasis(ctx context.Context, operation string) (ReleaseBasis, error) {
	if err := s.owned(); err != nil {
		return ReleaseBasis{}, err
	}
	return s.owner.UnknownBasis(ctx, operation)
}

// UnknownBases lists the release basis of every gated adapter operation that
// has no retained result, no release and no adoption.
func (s *Store) UnknownBases(ctx context.Context) ([]ReleaseBasis, error) {
	if err := s.owned(); err != nil {
		return nil, err
	}
	return s.owner.UnknownBases(ctx)
}

// ReleaseUnknown lets a run continue past one adapter call whose outcome is
// unknown. The program's Await receives valid=false with disposition
// released_unknown; nothing is resent and no receipt is invented. Only an owner
// with a later epoch than the one that gated the call can release it, so a
// crash and reopen must separate the send from the release. After the release,
// the run refuses a byte-identical call with unresolved_duplicate. reason is
// retained verbatim. Repeating a committed release with the same basis and
// reason returns the original release.
func (s *Store) ReleaseUnknown(ctx context.Context, basis ReleaseBasis, reason string) (UnknownRelease, error) {
	if err := s.owned(); err != nil {
		return UnknownRelease{}, err
	}
	return s.owner.ReleaseUnknown(ctx, basis, reason)
}

// AdoptPeerAnswer records a peer's stable answer as the result of one adapter
// send whose outcome is unknown. basis comes from UnknownBasis or
// UnknownBases. The answer must be for the send's own key. PeerAdmitted binds
// a validated result whose fields are evidence.Payload, which must satisfy
// the effect's output schema; PeerFenced and PeerRefused bind a known
// not-applied result (valid=false, disposition peer_not_applied), after which
// a byte-identical retry is allowed. The rules of ReleaseUnknown apply: a
// later owner than the one that gated the call, an open run waiting at the
// call's Await, and no result or release yet. The first adopted answer wins:
// a different answer later is retained as a conflict and returns the original
// adoption with ErrAdoptionConflict. The Store does not contact the peer and
// cannot check that the answer is true. It works only in the peer
// settlement formats of v0.3 and v0.4 (51-54); every other store returns
// ErrVersion, and a store created with Provision.PeerSettlement since v0.5
// uses AdoptStatement.
func (s *Store) AdoptPeerAnswer(ctx context.Context, basis ReleaseBasis, evidence PeerEvidence) (PeerAdoption, error) {
	if err := s.owned(); err != nil {
		return PeerAdoption{}, err
	}
	return s.owner.AdoptPeerAnswer(ctx, basis, evidence)
}

// AdoptStatement records a peer's statement as the result of one adapter send
// whose outcome is unknown. basis comes from UnknownBasis or UnknownBases, and
// the statement from the peer's FenceStatement. It settles the call only if it
// is about exactly this call: the send's own key, the peer, subject and
// obligation of the capability's route (Provision.PeerRoutes), and for an
// admission the attempt this store made. PeerAdmitted then binds a validated
// result whose fields are the admitted input's payload, which must satisfy the
// effect's output schema; PeerFenced and PeerRefused bind a known not-applied
// result (valid=false, disposition peer_not_applied), after which a
// byte-identical retry is allowed. As for ReleaseUnknown, a later owner than
// the one that gated the call must adopt, while the run waits at the call's
// Await and the call has no result or release.
//
// A call that cannot be adopted returns ErrAdoptionRefused, or ErrStale when
// the basis changed or the call is settled. A statement that is inconsistent
// or about something else returns ErrAdoptionRefused that also matches
// fs.ErrInvalid. The first adoption wins: a different applicable statement
// later is retained (at most 16 per call), makes the call contested in
// Inspection.PeerAdoptions and ReplayReport.Contested, and returns the
// original adoption with ErrAdoptionConflict.
//
// The caller vouches that the statement came from the peer it names. The Store
// does not contact the peer and cannot check that the statement is true.
func (s *Store) AdoptStatement(ctx context.Context, basis ReleaseBasis, statement PeerStatement) (PeerAdoption, error) {
	if err := s.owned(); err != nil {
		return PeerAdoption{}, err
	}
	return s.owner.AdoptStatement(ctx, basis, statement)
}

// FenceInput is fence-if-absent for one input key, for a store that receives
// another store's sends. If the store holds an input admission under
// transportID, it reports it as PeerAdmitted or PeerRefused. Otherwise it
// retains a fence in the key's admission slot, in one transaction, and
// reports PeerFenced; a later AdmitInput under the key returns
// ErrInputFenced. The answer for a key never changes afterwards, so a sender
// can adopt it. A fence is exactly as durable as the store: restoring the
// store from a backup that predates the fence removes it. A store with a route
// to the peer whose call the key names returns ErrFenceRefused.
func (s *Store) FenceInput(ctx context.Context, transportID string) (InputFence, error) {
	if err := s.owned(); err != nil {
		return InputFence{}, err
	}
	return s.owner.FenceInput(ctx, transportID)
}

// FenceStatement is FenceInput with the store's full statement as its answer.
// A statement about an admission without an attempt has Attempt zero, which
// says that the store cannot tell which delivery it admitted.
func (s *Store) FenceStatement(ctx context.Context, transportID string) (PeerStatement, error) {
	if err := s.owned(); err != nil {
		return PeerStatement{}, err
	}
	return s.owner.FenceStatement(ctx, transportID)
}

// AwaitDispatchQuiescence waits for covered local dispatches and their
// accounting after revocation. Previously transmitted effects can remain unknown.
func (s *Store) AwaitDispatchQuiescence(ctx context.Context, target DispatchAuthority) error {
	if err := s.owned(); err != nil {
		return err
	}
	return s.owner.AwaitDispatchQuiescence(ctx, target)
}

// Commit performs one reduction under the supplied activation authority,
// selecting the observation ID when required. Run schedules these automatically.
// In formats 136-157 and 162-165 it returns ErrIneligible when an observation admitted
// earlier is still pending and eligible.
func (s *Store) Commit(ctx context.Context, authority Authority, selected string) (RunState, error) {
	if err := s.owned(); err != nil {
		return RunState{}, err
	}
	return s.owner.Commit(ctx, authority, selected)
}

// AuthorizeIntent records or returns the original committed intent's source decision.
func (s *Store) AuthorizeIntent(ctx context.Context, id string) (Authorization, error) {
	if err := s.owned(); err != nil {
		return Authorization{}, err
	}
	return s.owner.AuthorizeIntent(ctx, id)
}

// DeliverMessage attempts delivery of a committed message under the given transport ID.
func (s *Store) DeliverMessage(ctx context.Context, intentID, transportID string) (AdmissionResult, error) {
	if err := s.owned(); err != nil {
		return AdmissionResult{}, err
	}
	return s.owner.DeliverMessage(ctx, intentID, transportID)
}

// AcknowledgeMessage records the source acknowledgment for an admitted message delivery.
func (s *Store) AcknowledgeMessage(ctx context.Context, intentID, transportID string) error {
	if err := s.owned(); err != nil {
		return err
	}
	return s.owner.AcknowledgeMessage(ctx, intentID, transportID)
}

// TerminalDestination identifies a retained terminal delivery route.
type TerminalDestination = executor.TerminalDestination

// DeliverTerminal attempts delivery along a previously retained terminal route.
func (s *Store) DeliverTerminal(ctx context.Context, source RunID, destination TerminalDestination, transportID string) (AdmissionResult, error) {
	if err := s.owned(); err != nil {
		return AdmissionResult{}, err
	}
	return s.owner.DeliverTerminal(ctx, source, destination, transportID)
}

// AcknowledgeTerminal records the source acknowledgment for a terminal delivery.
func (s *Store) AcknowledgeTerminal(ctx context.Context, source RunID, destination TerminalDestination, transportID string) error {
	if err := s.owned(); err != nil {
		return err
	}
	return s.owner.AcknowledgeTerminal(ctx, source, destination, transportID)
}

// DispatchExternal services the legacy synchronous external protocol. Composition
// stores require Run and return ErrDispatchMode for direct dispatch.
func (s *Store) DispatchExternal(ctx context.Context, id string) (bool, error) {
	if err := s.owned(); err != nil {
		return false, err
	}
	return s.owner.DispatchExternal(ctx, id)
}

// LoadLifecycleRequest reads the original request for a committed lifecycle operation.
func (s *Store) LoadLifecycleRequest(ctx context.Context, id string) (LifecycleRequest, error) {
	if err := s.owned(); err != nil {
		return LifecycleRequest{}, err
	}
	return s.owner.LoadLifecycleRequest(ctx, id)
}

// DecideLifecycle records or returns the decision for an authorized lifecycle request.
func (s *Store) DecideLifecycle(ctx context.Context, request LifecycleRequest) (LifecycleResult, error) {
	if err := s.owned(); err != nil {
		return LifecycleResult{}, err
	}
	return s.owner.DecideLifecycle(ctx, request)
}

// SettleLifecycle delivers the lifecycle decision to its original execution.
func (s *Store) SettleLifecycle(ctx context.Context, id, transport string) (AdmissionResult, error) {
	if err := s.owned(); err != nil {
		return AdmissionResult{}, err
	}
	return s.owner.SettleLifecycle(ctx, id, transport)
}

// AdmitInvocation authorizes the committed source and records its original admission
// together with the child generations, bindings and resource charge.
func (s *Store) AdmitInvocation(ctx context.Context, operation string) (InvocationAdmission, error) {
	if err := s.owned(); err != nil {
		return InvocationAdmission{}, err
	}
	return s.owner.AdmitInvocation(ctx, operation)
}

// PrepareInvocation checks whether the original invocation is ready for publication.
func (s *Store) PrepareInvocation(ctx context.Context, operation string) (InvocationPreparation, error) {
	if err := s.owned(); err != nil {
		return InvocationPreparation{}, err
	}
	return s.owner.PrepareInvocation(ctx, operation)
}

// SettleInvocation settles an invocation's available original outcome.
func (s *Store) SettleInvocation(ctx context.Context, operation string) (AdmissionResult, error) {
	if err := s.owned(); err != nil {
		return AdmissionResult{}, err
	}
	return s.owner.SettleInvocation(ctx, operation)
}

// PrepareRoot reports the structured root outcome or its outstanding prerequisite.
func (s *Store) PrepareRoot(ctx context.Context, rootID string) (InvocationPreparation, error) {
	if err := s.owned(); err != nil {
		return InvocationPreparation{}, err
	}
	return s.owner.PrepareRoot(ctx, rootID)
}

// SettleRoot publishes the root outcome when its composition join is known.
func (s *Store) SettleRoot(ctx context.Context, rootID string) (InvocationPreparation, error) {
	if err := s.owned(); err != nil {
		return InvocationPreparation{}, err
	}
	return s.owner.SettleRoot(ctx, rootID)
}
