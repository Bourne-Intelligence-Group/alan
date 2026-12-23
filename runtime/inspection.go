package runtime

import (
	"context"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
)

// InspectExecution reads one coherent cut of the retained computation without
// taking ownership, executing the reducer or contacting external services.
func InspectExecution(ctx context.Context, path string, limits Limits) (*ExecutionSnapshot, error) {
	cut, err := executor.InspectExecution(ctx, path, limits.bounds())
	return (*ExecutionSnapshot)(cut), err
}

// ExecutionSnapshot contains detached facts and indexed accessors for one retained cut.
// Runs, Effects, Invocations, Continuations and Pending enumerate current evidence.
// Namespace and StorageVersion identify the store and its format. Obtain a cut
// from InspectExecution. Treat it as immutable when sharing it between readers.
type ExecutionSnapshot executor.ExecutionSnapshot

// Run looks up a logical generation, its current projection and receive wait.
func (s *ExecutionSnapshot) Run(id RunID) (*ExecutionRun, bool) {
	return (*executor.ExecutionSnapshot)(s).Run(id)
}

// Invocation looks up a child invocation by the original handle returned to the caller.
func (s *ExecutionSnapshot) Invocation(operationID string) (*InvocationView, bool) {
	return (*executor.ExecutionSnapshot)(s).Invocation(operationID)
}

// InvocationByID looks up a child by its namespace-bound admission identity.
func (s *ExecutionSnapshot) InvocationByID(id string) (*InvocationView, bool) {
	return (*executor.ExecutionSnapshot)(s).InvocationByID(id)
}

// Effect looks up the authority, reservation, original result and settlement of an effect.
func (s *ExecutionSnapshot) Effect(operationID string) (*ExecutionEffect, bool) {
	return (*executor.ExecutionSnapshot)(s).Effect(operationID)
}

// Observation looks up an admitted logical observation and its selection, if any.
func (s *ExecutionSnapshot) Observation(id string) (*ObservationView, bool) {
	return (*executor.ExecutionSnapshot)(s).Observation(id)
}

// Asset returns a retained document with its content-bound version.
func (s *ExecutionSnapshot) Asset(id string) (*Asset, bool) {
	return (*executor.ExecutionSnapshot)(s).Asset(id)
}

// Operation looks up an original operation emitted by a committed reduction.
func (s *ExecutionSnapshot) Operation(id string) (*Intent, bool) {
	return (*executor.ExecutionSnapshot)(s).Operation(id)
}

// Reduction looks up a committed step by logical generation and sequence.
func (s *ExecutionSnapshot) Reduction(ref ReductionRef) (*ExecutionStep, bool) {
	return (*executor.ExecutionSnapshot)(s).Reduction(ref)
}

// Admission looks up a single delivery attempt by its admission identity.
func (s *ExecutionSnapshot) Admission(id string) (*AdmissionView, bool) {
	return (*executor.ExecutionSnapshot)(s).Admission(id)
}

// Root looks up the structured publication and resource accounting of a composition root.
func (s *ExecutionSnapshot) Root(id string) (*RootCompletion, bool) {
	return (*executor.ExecutionSnapshot)(s).Root(id)
}

// LifecycleDecision returns the original lifecycle decision at its recorded boundary.
func (s *ExecutionSnapshot) LifecycleDecision(operationID string) (LifecycleResult, bool) {
	return (*executor.ExecutionSnapshot)(s).LifecycleDecision(operationID)
}

// Continuation finds a committed approval for the target generation.
func (s *ExecutionSnapshot) Continuation(target RunID) (*ContinuationView, bool) {
	return (*executor.ExecutionSnapshot)(s).Continuation(target)
}

// ContinuationBasis returns the predecessor's paid evidence at this cut, or the historical
// basis of an existing approval. ErrIneligible means there is no eligible basis.
func (s *ExecutionSnapshot) ContinuationBasis(target RunID) (ContinuationBasis, error) {
	return (*executor.ExecutionSnapshot)(s).ContinuationBasis(target)
}

// History returns up to limit committed steps in append order. Start at offset zero
// and advance by HistoryPage.Next while More is true. Limit must be between one and MaxHistoryPage inclusive.
func (s *ExecutionSnapshot) History(offset, limit int) (HistoryPage, error) {
	return (*executor.ExecutionSnapshot)(s).History(offset, limit)
}

// InspectionFeatures identifies the optional protocols present in this format.
type InspectionFeatures = executor.InspectionFeatures

// ExecutionDeployment records original static subjects, runs and grants.
type ExecutionDeployment = executor.ExecutionDeployment

// ExecutionRun describes a logical generation at one cut: its current state and
// subject authority, local work state, initial projection, parentage (origin,
// root, owning invocation, predecessor), the current instruction and receive
// Wait, and the operations, invocations and effects it emitted.
// ExecutionSnapshot.Run returns it. See docs/inspection.md.
type ExecutionRun = executor.ExecutionRun

// ExecutionStep records one committed reduction: positions before and after,
// the instruction, the selected observation and the operations emitted. Epoch
// is the owner activation at commit, which can differ from the run's current
// activation after recovery.
type ExecutionStep = executor.ExecutionStep

// RunUpgrade is one change of a run's version (Store.UpgradeRun). It took
// effect after the commit at sequence After, zero for one before the first
// commit. ExecutionRun.Upgrades lists them in order.
type RunUpgrade = executor.RunUpgrade

// ReductionRef identifies one committed reduction within a logical run.
type ReductionRef = executor.ReductionRef

// HistoryPage is a window of committed steps in a snapshot's append order. Pass
// Next as the offset of the following call while More is true. Total counts all
// steps in the snapshot.
type HistoryPage = executor.HistoryPage

// ReceiveWait identifies the exact receive contract at a run's current
// instruction and the admitted observations that match it. Resolved is false
// when a dynamic operand cannot be read from the retained data.
// SourceGeneration is zero when the receive matches any generation of Source,
// as in a program compiled with author's FollowGenerations.
type ReceiveWait = executor.ReceiveWait

// PendingObligation is a retained dependency or outstanding local delivery at a
// cut. DependsOn is an original operation or observation identity, when
// applicable.
type PendingObligation = executor.PendingObligation

// InvocationView follows one committed invocation operation through its
// original admission, members, publication and the parent reduction that
// selected it. State is an InvocationStage. ExecutionSnapshot.Invocation and
// InvocationByID return it.
type InvocationView = executor.InvocationView

// InvocationClosure retains the lifecycle decision that closed an invocation
// scope. It is separate from a member's own terminal freeze.
type InvocationClosure = executor.InvocationClosure

// InvocationReply is an entry member's retained reply to its caller and the
// authorization that admitted or refused it.
type InvocationReply = executor.InvocationReply

// ObservationView describes an admitted observation, its producer when one is
// provable, its delivery attempts and the reduction that selected it, if any.
// ExecutionSnapshot.Observation returns it.
type ObservationView = executor.ObservationView

// Observation is an admitted logical event retained for a run: its kind,
// provenance, source, obligation, correlating operation and typed payload. A
// reduction may select it at most once.
type Observation = executor.Observation

// AdmissionView describes one transport attempt and its admission result. A
// refused transport has no observation. ExecutionSnapshot.Admission returns it.
type AdmissionView = executor.AdmissionView

// Intent is an original operation emitted by a committed reduction: a message,
// effect request, invocation or lifecycle request, with its target, obligation
// and payload. Authority is set when request-bound authority applies.
// ExecutionSnapshot.Operation returns it.
type Intent = executor.Intent

// ExecutionEffect ties a committed effect to its historical authority,
// reservation, original result and any later evidence. State is an EffectStage
// and Consequence an ExternalConsequence. A retained receipt is an assertion by
// the adapter or ledger, not independent remote finality. ExecutionSnapshot.Effect
// returns it. See docs/inspection.md.
type ExecutionEffect = executor.ExecutionEffect

// EffectDispatch bounds the local transport calls made before a cut. A nil
// Maximum denotes uncounted retries of an idempotent external request. These
// bounds do not measure remote outstanding work.
type EffectDispatch = executor.EffectDispatch

// DispatchAdmission records a scoped adapter passing its owner's final local
// gate after the identified composition fact. The transport may never have run.
// See docs/dispatch-admissions.md.
type DispatchAdmission = executor.DispatchAdmission

// ContinuationSlot reserves one protected approval route for one adapter
// operation on Target. Its action must match a paid operation on Predecessor.
// See docs/continuations.md.
type ContinuationSlot = executor.ContinuationSlot

// ContinuationBasis names the exact predecessor evidence an operator reviews
// before Store.ApproveContinuation. An empty ResultDigest means the original has
// no retained adapter response. See docs/continuations.md.
type ContinuationBasis = executor.ContinuationBasis

// ContinuationApproval is the immutable basis, declared reason, prepared action
// scope and target authority recorded at an approval decision.
type ContinuationApproval = executor.ContinuationApproval

// ContinuationView links one operator approval to the input it selected and the
// adapter request it unlocked. Either link can still be pending.
// ExecutionSnapshot.Continuation returns it.
type ContinuationView = executor.ContinuationView

// EffectSettlement records the settlement of an effect: its ID and the
// observation that delivered the result to the requesting run.
type EffectSettlement = executor.EffectSettlement

// EffectRead is a spent receipt-query opportunity for an original effect under
// a ReconciliationProfile. Snapshot and Adoption are present only when a response
// and decision were recorded. The original can remain unresolved even when a read
// found a receipt.
type EffectRead = executor.EffectRead

// EffectReceipt is an additional validated receipt offered for the same original
// effect. Its protocol determines which member is present. Exact duplicates
// coalesce, and no later offer replaces the original result.
type EffectReceipt = executor.EffectReceipt

// ExternalRequest is the retained wire request of the built-in external
// counter profile (Store.DispatchExternal), defined in internal/externalwire.
type ExternalRequest = executor.ExternalRequest

// ExternalReceipt is the retained wire receipt of the built-in external counter
// profile, defined in internal/externalwire.
type ExternalReceipt = executor.ExternalReceipt

// ExternalAttempt is the retained record of one authorized or refused request
// under the built-in external profile: the Intent, its authorization and the wire
// request.
type ExternalAttempt = executor.ExternalAttempt

// Authorization records the source decision for a committed intent: whether it
// was Allowed, the Reason, and the source authority it was checked against.
// Store.AuthorizeIntent returns it.
type Authorization = executor.Authorization

// LifecycleResult records the decision on a lifecycle request: whether it was
// Accepted and why, the successor generation it created, and the target state
// before and after. Store.DecideLifecycle returns it. See
// docs/lifecycle-recovery.md.
type LifecycleResult = executor.LifecycleResult

// LifecycleRequest is a committed lifecycle operation (for example Retry,
// CancelRun or RetireSubject) and the source and expected target revisions it was
// issued under. Store.LoadLifecycleRequest returns it.
type LifecycleRequest = executor.LifecycleRequest

// TargetState is a run's retained lifecycle state at a decision boundary.
type TargetState = executor.TargetState

// MaxHistoryPage is the largest limit ExecutionSnapshot.History accepts.
const MaxHistoryPage = executor.MaxHistoryPage

// InvocationStage records the latest retained stage of a call and its delivery.
type InvocationStage = executor.InvocationStage

const (
	// InvocationCommitted means the source reduction emitted the invocation.
	InvocationCommitted = executor.InvocationCommitted
	// InvocationAuthorized means the source decision allowed it.
	InvocationAuthorized = executor.InvocationAuthorized
	// InvocationSourceRefused means the source decision refused it.
	InvocationSourceRefused = executor.InvocationSourceRefused
	// InvocationAdmitted means its members were created.
	InvocationAdmitted = executor.InvocationAdmitted
	// InvocationRefused means creation was refused. An outcome can still be
	// published to the caller.
	InvocationRefused = executor.InvocationRefused
	// InvocationFrozen means a member reached its terminal boundary and the
	// freeze was recorded.
	InvocationFrozen = executor.InvocationFrozen
	// InvocationClosed means a lifecycle decision closed its scope.
	InvocationClosed = executor.InvocationClosed
	// InvocationPublished means its outcome is published to the caller.
	InvocationPublished = executor.InvocationPublished
	// InvocationConsumed means the caller selected the published outcome.
	InvocationConsumed = executor.InvocationConsumed
)

// EffectStage records the latest retained stage of a local effect.
type EffectStage = executor.EffectStage

const (
	// EffectCommitted means the request is committed and not yet authorized.
	EffectCommitted = executor.EffectCommitted
	// EffectAuthorized means the source decision allowed it.
	EffectAuthorized = executor.EffectAuthorized
	// EffectAuthorizationRefused means the source decision refused it.
	EffectAuthorizationRefused = executor.EffectAuthorizationRefused
	// EffectReservationRefused means the reservation was refused, for example
	// because the scope had closed or its effect limit was spent.
	EffectReservationRefused = executor.EffectReservationRefused
	// EffectReservedUnknown means a dispatch opportunity was reserved and no
	// result is retained. Dispatch and Consequence say whether a call can have
	// happened. An ordinary effect in this stage is never dispatched again.
	EffectReservedUnknown = executor.EffectReservedUnknown
	// EffectResultUnsettled means a result is retained and not yet delivered to the run.
	EffectResultUnsettled = executor.EffectResultUnsettled
	// EffectSettled means the result was delivered to the run.
	EffectSettled = executor.EffectSettled
	// EffectWithdrawn means the deadline of the run's wait for the call passed
	// before the call was sent. It is never sent, and the run is told so.
	EffectWithdrawn = executor.EffectWithdrawn
)

// ExternalConsequence summarizes retained evidence concerning the original external operation.
type ExternalConsequence = executor.ExternalConsequence

const (
	// ConsequenceNoDispatch means no transport call can have happened at this cut.
	ConsequenceNoDispatch = executor.ConsequenceNoDispatch
	// ConsequenceUnresolved means a call may have happened and no receipt resolves it.
	ConsequenceUnresolved = executor.ConsequenceUnresolved
	// ConsequenceReceiptRetained means one receipt is retained.
	ConsequenceReceiptRetained = executor.ConsequenceReceiptRetained
	// ConsequenceConflictingReceipts means two or more different receipts are retained.
	ConsequenceConflictingReceipts = executor.ConsequenceConflictingReceipts
	// ConsequenceReadOnly means the operation is a controlled receipt lookup.
	ConsequenceReadOnly = executor.ConsequenceReadOnly
	// ConsequencePeerAdopted means no receipt is retained, and a peer's
	// stable answer for the call's key was adopted as its result
	// (Store.AdoptPeerAnswer, Inspection.PeerAdoptions). The local stage
	// stays reserved_unknown: the transport's own outcome is still unknown.
	ConsequencePeerAdopted = executor.ConsequencePeerAdopted
)

// RunLocalState describes the outstanding local work for a run.
type RunLocalState = executor.RunLocalState

const (
	// RunOpen means the run is not terminal.
	RunOpen = executor.RunOpen
	// RunTerminalWithObligations means the run is terminal and still has pending
	// local deliveries or settlements.
	RunTerminalWithObligations = executor.RunTerminalWithObligations
	// RunTerminalWithUntrackedOperations means the run is terminal and emitted an
	// operation of a kind whose local obligations inspection does not classify.
	RunTerminalWithUntrackedOperations = executor.RunTerminalWithUntrackedOperations
	// RunTerminalSettled means the run is terminal with no pending local obligation.
	RunTerminalSettled = executor.RunTerminalSettled
)
