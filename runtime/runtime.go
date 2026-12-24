package runtime

import (
	"context"
	"github.com/Bourne-Intelligence-Group/alan/observe"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Asset is a retained UTF-8 document that a Provision supplies to adapters. It is
// effects.Asset; build one with effects.NewAsset or effects.Snapshot. AssetScopes
// in Provision decides which capabilities can receive it. See docs/asset-scopes.md.
type Asset = effects.Asset

// AdapterAttempt is the retained record of one authorized or refused adapter
// request: the committed Intent, the authorization that admitted or refused it,
// the request the adapter prepared, and EffectAuthority when request-bound
// authority applies. It is read from ExecutionEffect.AdapterAttempt and is never
// constructed by callers. See docs/inspection.md.
type AdapterAttempt = executor.AdapterAttempt

// AdapterResult is the original result recorded for an adapter attempt: the
// adapter's candidate, its normalized Values and Disposition, and its digest.
// It is read from
// ExecutionEffect.AdapterResult and is never constructed by callers.
type AdapterResult = executor.AdapterResult

// Store is the exclusive execution owner of a single local SQLite database.
// Obtain an initialized Store from Create or Open. Share its pointer between
// goroutines. At most one Run or RunProgress may be active on it. Call Close
// to release ownership before reopening the database in another process.
type Store struct{ owner *executor.Store }

// Limits bounds encoded program, projection, observation, and reduction output
// sizes in bytes. Use DefaultLimits for ordinary stores. Zero does not select
// defaults. A nonpositive bound cannot accommodate a value of that kind, so
// Create and Open accept one without complaint and the refusal arrives at the
// first value it cannot admit. Limits belong to the Create, Open, Inspect or
// Replay call and are never retained, so reopening with different bounds is
// supported and a store is never permanently narrowed by them. They do not
// apply to a protocol store (Provision.Protocol), which has the fixed limits of
// its protocol version.
type Limits struct{ MaxProgramBytes, MaxDataBytes, MaxObservationBytes, MaxOutputBytes int }

// Artifact is a compiled program retained in a store: its ID, the semantics
// version that interprets it, and its bytes. author.Compile produces artifacts
// for Provision.Programs. Raw artifacts for lower-level semantics are supported
// only for their documented profiles (technical-guide.md section 3.2).
type Artifact = executor.Artifact

// Provision holds the original programs, subjects, runs, permissions and retained
// assets. Obtain it from author.Application.Provision and review its permissions
// before Create. The zero value creates an empty store with no runnable agents.
// Omitted permissions grant no authority. Nil Composition and Reconciliation
// select ordinary execution.
type Provision struct {
	Reconciliation *ReconciliationProfile `json:",omitempty"`
	Composition    *CompositionProvision  `json:",omitempty"`
	// AssetScopes maps capability names to the exact IDs in Assets that their
	// adapters can receive. Omitted capabilities receive no assets in new stores.
	AssetScopes map[string][]string `json:",omitempty"`
	Assets      []Asset
	Programs    []Artifact
	Subjects    []Subject
	Runs        []InitialRun
	Permissions []Permission
	// UnknownRelease creates a release store (formats 146 and 148): the ordinary
	// line plus operator release of a settled unknown adapter await with
	// Store.ReleaseUnknown. It cannot be combined with Composition or
	// Reconciliation, which return ErrVersion.
	UnknownRelease bool `json:",omitempty"`
	// PeerSettlement creates a peer settlement store (formats 150 and 152):
	// the ordinary line plus Store.AdoptStatement, which records a peer's
	// statement about an unknown send as that send's result, if it is about
	// exactly that send. PeerRoutes says which peer may settle which
	// capability. It has the restrictions of UnknownRelease and does not
	// enable it; set both for a store that can do both (154 and 156).
	//
	// With WithoutAdmissionLog or WithoutListSegments it creates the line of
	// v0.3 and v0.4 instead (51 and 53), which implies UnknownRelease, has no
	// routes and adopts with Store.AdoptPeerAnswer.
	PeerSettlement bool `json:",omitempty"`
	// PeerRoutes names, for each capability whose adapter delivers to another
	// ALAN store, the only peer whose statement can settle its calls. It needs
	// PeerSettlement and is fixed when the store is created, so create the
	// receiving store first and take its Namespace. A call of a capability
	// without a route cannot be adopted. A store with a route to a peer never
	// answers for that peer's own calls (ErrFenceRefused): settlement between
	// two stores runs in one direction. An invalid route, or a route to the
	// store itself, matches fs.ErrInvalid.
	PeerRoutes map[string]PeerRoute `json:",omitempty"`
	// TemplateAdmission creates a template-admission store (formats 57 and
	// 59): an alan/composition/v2 Composition in which a run whose program
	// declares Admissions may admit a template at run time and any run
	// under the same root may spawn it (Phase 4F). Every spawn that the
	// provisioned catalogue did not approve is checked against the
	// spawning run's authority. It needs Composition without dispatch
	// admissions, continuations or request authority, and cannot be
	// combined with Reconciliation or UnknownRelease (ErrVersion). Programs
	// that declare Admissions or DynamicInvocations need it.
	TemplateAdmission bool `json:",omitempty"`
	// WithoutAdmissionLog creates the store without an admission log. By
	// default, a new ordinary store (format 136, or 142 with asset scopes),
	// a new alan/composition/v2 composition (137, or 144 with asset scopes)
	// or reconciliation (138), and a new store with UnknownRelease or
	// PeerSettlement (146-157) keep a hash-chained admission log, so
	// Replay detects an out-of-band edit of a stored observation, a run's
	// program binding or initial projection, or a history row. Set it to
	// create the format without a log (3, 17, 31, 35 or 32, or 47-54 with
	// UnknownRelease or PeerSettlement), for example to keep a store readable
	// by alan v0.2 or earlier. Stores of every other line have no log form
	// and are unaffected. See docs/admission-log.md.
	WithoutAdmissionLog bool `json:",omitempty"`
	// ListSegments requires the list-segment form (formats 136-173) of the
	// admission-log store. Since v0.5, Create makes that form by default
	// wherever it makes an admission-log store, so set this only to make
	// Create fail with ErrVersion when the form is unavailable: with
	// WithoutAdmissionLog, with WithoutListSegments, or on a line without a
	// log form. Each list value in history rows and in intent and attempt
	// records is stored once, in append-only hash-chained segments, so a run
	// whose lists grow every step, such as an author.ToolLoop transcript,
	// grows linearly in storage instead of quadratically. Every row reads
	// back byte for byte as the admission-log format stores it, and Replay
	// checks the chains. These stores also consume pending observations in
	// admission order (docs/admission-log.md#admission-order). alan v0.4 and
	// earlier cannot open them. See docs/list-segments.md.
	ListSegments bool `json:",omitempty"`
	// WithoutListSegments keeps the admission-log format (110-119) instead of
	// the list-segment form Create picks by default. alan v0.3 and v0.4 open
	// 110-119 and not the default form. A store in 110-119 consumes the
	// eligible pending observation whose ID sorts first, not the one
	// admitted first.
	WithoutListSegments bool `json:",omitempty"`
	// Protocol creates a protocol store (formats 158 to 161), which follows
	// that version of alan-protocol; ProtocolVersion is the only one. Its
	// Programs come from ProtocolProgram, it uses the protocol's identities
	// and object limits instead of Limits, and an Input needs an Operation. It
	// combines with UnknownRelease and PeerSettlement. Composition,
	// Reconciliation, TemplateAdmission, assets, WithoutAdmissionLog and
	// WithoutListSegments return ErrVersion.
	Protocol string `json:",omitempty"`
	// Upgrades creates a store whose open runs can move to another version of
	// their program with Store.UpgradeRun (formats 166 and 168). An existing
	// store cannot be converted. It is a form of the default ordinary store:
	// Composition, Reconciliation, UnknownRelease, PeerSettlement, Protocol,
	// WithoutAdmissionLog, WithoutListSegments and programs with timed waits
	// return ErrVersion. alan v0.4 and earlier cannot open these stores. See
	// docs/agent-upgrades.md.
	Upgrades bool `json:",omitempty"`
}

// Subject is a retained agent identity. Generation, Owner and Revision identify
// the current logical generation and its lifecycle authority. Retired and
// RetryCancelled record lifecycle decisions. author.Application.Provision fills
// Provision.Subjects; Snapshot and InspectExecution report the current state.
type Subject = executor.Subject

// InitialRun provisions one logical run: its RunID, the ID of a program in
// Provision.Programs, and its initial Projection.
type InitialRun = executor.InitialRun

// Permission is one retained authority row: its Kind, Source and
// Target, the Operation name, the Revision it applies to and its Obligation. An
// omitted permission grants nothing. Review a Provision's permissions before
// Create.
type Permission = executor.Permission

// RunID names one logical generation of a subject. Generation starts at one and
// a retry creates the next generation.
type RunID = executor.RunID

// Projection is the serializable state of a run: program counter PC, typed Data,
// Status and, for iteration, the retained cursors. Read it through RunState or
// ExecutionRun; do not construct one except as an InitialRun's initial state.
type Projection = executor.Projection

// RunState is the current state and activation authority of one logical
// generation, as returned by Store.Snapshot. Its Authority method returns the
// Authority that Store.Commit requires.
type RunState = executor.RunState

// Authority is the activation authority for one reduction: the run, its owner
// activation Epoch, its Sequence and the subject Revision. Obtain it from
// RunState.Authority. A stale value makes Commit return ErrStale.
type Authority = executor.Authority

// DispatchAuthority identifies one retained source generation in a Store, for
// Store.AwaitDispatchQuiescence. With OwningScope set it selects the source's
// immediate scope and its descendants. See docs/dispatch-admissions.md.
type DispatchAuthority = executor.DispatchAuthority

// Input is a local application event. Its zero value is invalid. Supply
// nonempty TransportID, LogicalID, and Target, the port's Obligation, and a
// non-nil Payload (an empty map for an empty record).
type Input struct {
	TransportID, LogicalID, Target string
	// Generation zero binds to the target's current generation at first admission.
	Generation            int64
	Obligation, Operation string
	Payload               map[string]Value
	// Attempt identifies the delivery when the input is another store's
	// adapter call: pass effects.Attempt(ctx) of the call, with the
	// request's Key as TransportID. The store records it, reports it in
	// FenceStatement, and treats the same key with another attempt as
	// ErrConflict. Zero means none. A store in a format before 136 cannot
	// record an attempt and refuses a nonzero one with ErrVersion.
	Attempt int64
}

// AdmissionResult records a durable admission decision. Check Accepted and
// Reason even when AdmitInput succeeds. "schema_invalid" is a known refusal.
type AdmissionResult = executor.AdmissionResult

// RunOptions bounds one call to Run or RunProgress. The zero value returns
// ErrLimit. Supply positive MaxSteps and MaxDispatch even for a computation
// that only performs local work.
type RunOptions struct {
	// Adapters maps retained capability names to trusted implementations for
	// this call. Nil registers none. Use the committed capability's exact name.
	Adapters map[string]effects.Adapter
	// RequireAdapters makes Run check, before its first external call, that
	// Adapters serves every effect that the open runs can still request. If
	// one is missing, Run sends nothing and returns a *MissingAdaptersError.
	// Without it, a run finds out when it reaches the missing adapter, with
	// its earlier effects already sent. Local work that needs no adapter is
	// done either way, and Run checks again after an upgrade or an admitted
	// template.
	//
	// A declared effect counts only when a step that requests it can still be
	// reached, whichever way later comparisons go. Leave this false in a
	// process that serves only some of the adapters on purpose. The check
	// calls no adapter: for an effects.Func adapter it also finds effects
	// without a function, and any other adapter counts as serving every
	// effect of its capability.
	RequireAdapters bool
	// MaxSteps caps committed reductions. MaxDispatch caps charged work,
	// including deliveries and settlements as well as external dispatch.
	MaxSteps, MaxDispatch int
	// MaxInFlight bounds concurrent calls within one Run. Zero selects two.
	// An adapter call abandoned after ignoring cancellation (ErrAdapterAbandoned)
	// no longer counts against it, so a caller that keeps calling Run against
	// such an adapter can have more calls running than MaxInFlight.
	MaxInFlight int
	// ExternalTimeout bounds each external call. Zero selects two seconds.
	// A negative timeout or concurrency bound returns ErrLimit. Two seconds
	// suits a local adapter, not a model provider: a call cancelled by this
	// bound yields disposition "unknown", which leaves a possibly-charged
	// operation unresolved across restart. Set it from the capability's own
	// latency. The bundled model and forecast examples use 30 to 60 seconds.
	// It is also how long Run can wait for admitted calls after a budget is
	// exhausted, since those calls are allowed to finish.
	ExternalTimeout time.Duration
	// Observer, when set, receives live events: run start and end, each
	// committed step, each local delivery and each adapter or external
	// call's start and accounted outcome (package observe). Events are
	// emitted after the decision they describe commits; the runner ignores
	// the observer's behaviour, including panics, so it cannot change what
	// is recorded. Replay and recovery emit nothing.
	Observer observe.Observer
}

// RunReport combines counts for this call with retained state at its final cut.
// Quiescent means no eligible work remained and accounting succeeded. Check
// OpenRuns and UnknownAdapters or UnknownExternal for unresolved work.
type RunReport struct {
	Steps, Dispatches int
	Quiescent         bool
	// NextDeadline is the earliest deadline a run waits for
	// (author.ReceiveWithin, author.Sleep), in UTC, or zero. Timers fire only
	// during a Run, at the first turn at or after the deadline, so call Run
	// again then. A store that waits only for a deadline is quiescent.
	NextDeadline       time.Time
	OpenRuns           []RunID
	UnresolvedIntents  []Intent
	PendingDeliveries  []string
	UnknownExternal    []string
	UnknownAdapters    []string
	Roots              []RootCompletion
	RejectedAdmissions int
}

// RunProgress contains the per-call execution counts and quiescence flag.
type RunProgress struct {
	Steps, Dispatches int
	Quiescent         bool
	// NextDeadline is RunReport.NextDeadline.
	NextDeadline time.Time
}

// Inspection is a detached raw table snapshot; Tables maps table names to rows.
type Inspection = executor.Inspection

// ReplayReport gives reconstructed Runs, Roots, HistoryCount, and IntentCount
// together with the store namespace, SQLite identity, and any conflicting receipts.
type ReplayReport = executor.ReplayReport

// AdmissionLogReport describes the verified admission log of a store in an
// admission-log format, as ReplayReport.AdmissionLog. See docs/admission-log.md.
type AdmissionLogReport = executor.AdmissionLogReport

// ReceiptEvidence summarizes an original effect that has at least one additional
// retained receipt, as listed in ReplayReport. State "known" names its one
// validated receipt; "conflict" means two or more. The first result remains the
// source of any settlement and observation.
type ReceiptEvidence = executor.ReceiptEvidence

// ReleaseBasis identifies one gated adapter operation whose outcome is unknown:
// its run, operation, prepared request digest and the epoch of the owner that
// gated it. Read it with Store.UnknownBasis or Store.UnknownBases and submit it
// unchanged to Store.ReleaseUnknown, which rechecks every field.
type ReleaseBasis = executor.ReleaseBasis

// UnknownRelease is a retained operator release of one unknown adapter await.
// The program's Await receives a result with valid=false and disposition
// released_unknown. The release says nothing about whether the call happened.
type UnknownRelease = executor.UnknownRelease

// ReleaseStatus reports one retained release in Inspection.Releases, including
// whether a result arrived after it.
type ReleaseStatus = executor.ReleaseStatus

// PeerEvidence is a peer's answer for one key, submitted to
// Store.AdoptPeerAnswer: the key it answers for, PeerAdmitted, PeerRefused or
// PeerFenced, the output payload for an admitted send, and an optional opaque
// receipt.
type PeerEvidence = executor.PeerEvidence

// PeerAdoption is a retained adoption of a peer's answer as the result of one
// unknown adapter send. Applied reports whether it claims the send applied.
type PeerAdoption = executor.PeerAdoption

// PeerAdoptionStatus reports one adoption in Inspection.PeerAdoptions, with
// any later answers that contradicted it and whether a result arrived after
// it. Neither is ever consumed.
type PeerAdoptionStatus = executor.PeerAdoptionStatus

// InputFence is what a store holds under one input key: PeerAdmitted,
// PeerRefused or PeerFenced, as Store.FenceInput and Inspection.InputFences
// report it.
type InputFence = executor.InputFence

// PeerRoute is the authority scope of one capability's calls: the namespace of
// the store its adapter delivers to, and the subject and obligation it
// delivers to there. Only that store's statement about that subject and
// obligation can settle a call. See Provision.PeerRoutes.
type PeerRoute = executor.PeerRoute

// PeerStatement is a store's complete answer for one input key, as
// Store.FenceStatement gives it: the store's namespace, the key, the answer,
// and for an admission or refusal the target it names. An admitted answer also
// has the payload and the attempt the input carried. It survives a JSON round
// trip, so a process can send it to the store whose call it is about.
type PeerStatement = executor.PeerStatement

// The answers a peer gives for a key. A peer never answers "absent": absence
// is not stable, because a send still in flight can arrive later.
const (
	// PeerAdmitted: the peer admitted a message under the key.
	PeerAdmitted = executor.PeerAdmitted
	// PeerRefused: the peer refused a message under the key.
	PeerRefused = executor.PeerRefused
	// PeerFenced: the peer had nothing under the key and has now fenced it,
	// so no message under the key can ever be admitted.
	PeerFenced = executor.PeerFenced
)

// InputFenceTarget is the reserved subject every input fence names. Create
// refuses a subject with this ID.
const InputFenceTarget = executor.InputFenceTarget

// TemplateBundle is the payload of a template admission: a template
// descriptor and its member programs' artifacts (Phase 4F). author.Admit
// sends one encoded by author.AdmissionBundle.
type TemplateBundle = executor.TemplateBundle

// TemplateAdmission is one retained admission decision, listed in
// Inspection.TemplateAdmissions. An accepted admission names the template
// by the digest of its bytes and records what it charged to the root.
type TemplateAdmission = executor.TemplateAdmission

// Value is a typed scalar or bounded record list; it is schema.Value. Use the
// schema package to build values and Equal to compare them.
type Value = schema.Value

// ErrAdapterOutput identifies an invalid response from an application adapter.
// The paid operation may already have taken effect. Inspect its original ID.
var ErrAdapterOutput = executor.ErrAdapterOutput

// ErrAdapterPanic identifies a panic inside an adapter. In Prepare nothing was
// reserved and the request stays available. In Execute that one operation
// stays unknown and is not dispatched again.
var ErrAdapterPanic = executor.ErrAdapterPanic

// ErrAdapterAbandoned identifies an Execute that ignored the end of its
// context. The runner stopped waiting after a fixed grace, and the operation
// stays unknown. If the call later returns a result while the Store is still
// open, the Store records it, and the next Run settles it without sending
// again. A result returned after Close is lost to the process, and the
// operation stays unknown.
var ErrAdapterAbandoned = executor.ErrAdapterAbandoned

// ErrCapabilityUnavailable means a committed request needs an adapter absent
// from the current registry. Register it on a subsequent Run to continue.
var ErrCapabilityUnavailable = executor.ErrCapabilityUnavailable

// MissingAdaptersError lists the adapters that RunOptions.RequireAdapters found
// missing. It matches ErrCapabilityUnavailable.
type MissingAdaptersError = executor.MissingAdaptersError

// MissingAdapter is one effect that an open run can still request and that no
// registered adapter serves.
type MissingAdapter = executor.MissingAdapter

// ErrIneligible means the selected observation or continuation prerequisite
// is currently ineligible.
var ErrIneligible = executor.ErrIneligible

// ErrClosed means the addressed run or scope has closed.
var ErrClosed = executor.ErrClosed

// ErrSourceDenied means source authorization for an explicit lifecycle decision failed.
var ErrSourceDenied = executor.ErrSourceDenied

// ErrLimit identifies a resource bound, including an invalid or exhausted run budget.
var ErrLimit = executor.ErrLimit

// ErrVersion identifies an unsupported format, semantics, or optional protocol.
var ErrVersion = executor.ErrVersion

// ErrCorrupt indicates an integrity violation in retained evidence, including
// a row that the store refers to and no longer has.
var ErrCorrupt = executor.ErrCorrupt

// ErrConflict indicates that a supplied identity or decision conflicts with existing evidence.
var ErrConflict = executor.ErrConflict

// ErrStale means the authority or evidence supplied by the caller is out of date.
var ErrStale = executor.ErrStale

// ErrLocked means another executor holds ownership of this database.
var ErrLocked = executor.ErrLocked

// ErrOwnershipLost means this store's owner lock file was unlinked or replaced
// while held, so another executor may also own the database. The Store refuses
// every later write and dispatch; close it.
var ErrOwnershipLost = executor.ErrOwnershipLost

// ErrRunActive means a runner is already active on this Store.
var ErrRunActive = executor.ErrRunActive

// ErrDispatchMode means this store requires Run to dispatch an external effect.
var ErrDispatchMode = executor.ErrDispatchMode

// ErrDispatchAuthorityOpen means a dispatch drain was requested for authority that remains open.
var ErrDispatchAuthorityOpen = executor.ErrDispatchAuthorityOpen

// ErrReleaseRefused means a release's preconditions do not hold. The message
// names the reason, such as gate_owner_current or not_awaiting. A basis that no
// longer matches retained evidence is ErrStale instead.
var ErrReleaseRefused = executor.ErrReleaseRefused

// ErrAdoptionRefused means an adoption's preconditions do not hold. The
// message names the reason, for example key_mismatch or not_awaiting. From
// Store.AdoptStatement it also matches fs.ErrInvalid when the statement itself
// is at fault, so that no later attempt with the same statement can succeed.
var ErrAdoptionRefused = executor.ErrAdoptionRefused

// ErrAdoptionConflict means a peer answer differs from the one already
// adopted for the same send. The answer was retained as a conflict and the
// adoption is unchanged. It matches ErrConflict.
var ErrAdoptionConflict = executor.ErrAdoptionConflict

// ErrFenceRefused means a store was asked to answer for the call of a peer it
// has a route to (Provision.PeerRoutes). Nothing was recorded.
var ErrFenceRefused = executor.ErrFenceRefused

// ErrInputFenced means an input's key holds a fence, so nothing was admitted.
// It matches ErrConflict.
var ErrInputFenced = executor.ErrInputFenced

// ProtocolVersion is the alan-protocol version Provision.Protocol accepts.
const ProtocolVersion = executor.ProtocolVersion

// ProtocolProgram returns the artifact of an alan-protocol program document,
// for the Programs of a protocol store. It accepts only the canonical bytes of
// a well-formed program within the protocol's limits. Any other document
// matches fs.ErrInvalid.
func ProtocolProgram(canonical []byte) (Artifact, error) {
	return executor.ProtocolProgram(canonical)
}

// DefaultLimits allows one MiB each for encoded program, data, observation, and output.
func DefaultLimits() Limits {
	l := executor.DefaultLimits()
	return Limits{l.MaxProgramBytes, l.MaxDataBytes, l.MaxObservationBytes, l.MaxOutputBytes}
}

func (l Limits) bounds() executor.Limits {
	return executor.Limits{MaxProgramBytes: l.MaxProgramBytes, MaxDataBytes: l.MaxDataBytes, MaxObservationBytes: l.MaxObservationBytes, MaxOutputBytes: l.MaxOutputBytes}
}

// OversizedResult is a declared effect whose largest allowed result might not
// fit Limits.MaxObservationBytes. See OversizedResults.
type OversizedResult = executor.OversizedResult

// OversizedResults lists the effects in p whose declared output allows a
// result too large to retain under l. A result over the bound leaves its call
// unresolved although it was made, so check this before Create, declare smaller
// fields, or raise MaxObservationBytes for every call that opens or reads the
// store. It is advice: Create accepts such a program, because its real results
// may be small. It reads p and changes nothing.
func OversizedResults(p Provision, l Limits) ([]OversizedResult, error) {
	return executor.OversizedResults(executor.Provision(p), l.bounds())
}

// Create provisions a new database at path and returns its exclusive owner.
// Supply a local filesystem path, a validated deployment, and explicit limits.
// Deterministic provision validation precedes path creation. Invalid provisioning
// data can match fs.ErrInvalid, ErrLimit or ErrVersion. A pre-existing database
// is preserved. An interruption or storage failure after exclusive reservation
// can leave a database at path. Preserve its files and use Open to recover a
// committed ledger. Always close a successful Store.
func Create(ctx context.Context, path string, p Provision, l Limits) (*Store, error) {
	owner, err := executor.Create(ctx, path, executor.Provision(p), l.bounds())
	if err != nil {
		return nil, err
	}
	return &Store{owner: owner}, nil
}

// Open acquires exclusive ownership of an existing store, validates its ledger,
// and renews open run epochs. Registered adapters belong to each Run call.
func Open(ctx context.Context, path string, l Limits) (*Store, error) {
	owner, err := executor.Open(ctx, path, l.bounds())
	if err != nil {
		return nil, err
	}
	return &Store{owner: owner}, nil
}

// Inspect reads a coherent raw table snapshot without taking ownership.
// Use InspectExecution for typed execution, effect, and pending-work views.
//
// Inspect is a diagnostic. Its Tables field exposes raw SQLite table and
// column names, which are implementation details outside the compatibility
// contract and can change in any release. Do not build application logic on
// them.
func Inspect(ctx context.Context, path string, l Limits) (Inspection, error) {
	return executor.Inspect(ctx, path, l.bounds())
}

// Replay verifies retained decisions and reconstructs execution in a read-only
// transaction. It uses the recorded evidence and makes no adapter calls.
func Replay(ctx context.Context, path string, l Limits) (ReplayReport, error) {
	return executor.Replay(ctx, path, l.bounds())
}

// MigrateAdmissionLog adds an admission log to an existing store, in one
// transaction, so that Replay detects later out-of-band edits. It applies to
// the formats that have a log form: 3, 6, 17, 20, 31, 32, 33, 34, 35 and 37;
// any other format returns ErrVersion, and a store that already has a log
// returns ErrAlreadyMigrated. It first replays the store and refuses one that
// fails. It needs exclusive ownership (ErrLocked while another process has the
// store open), never dispatches, and does not happen on Open. Back up the
// database first: an alan release before v0.3 cannot open the migrated store.
// Rows that existed before migration are bound as they were then, so the
// log protects them only from later edits; Replay reports that prefix as
// AdmissionLogReport.MigrationBoundary.
func MigrateAdmissionLog(ctx context.Context, path string, l Limits) error {
	return executor.MigrateAdmissionLog(ctx, path, l.bounds())
}

// ErrAlreadyMigrated means MigrateAdmissionLog found a store that already has
// an admission log. The store is unchanged.
var ErrAlreadyMigrated = executor.ErrAlreadyMigrated

// BlockedRuns reports the open runs that cannot progress without operator or
// host input, each with the chain of runs it waits on (Phase 4G). It is
// read-only and sound: a reported run has no path on which it steps, so the
// report is a diagnosis, not a remedy. It is complete for straight-line
// programs only: a run whose loop could still serve it is not reported.
// Composition stores return ErrVersion.
func BlockedRuns(ctx context.Context, path string, l Limits) (BlockedReport, error) {
	return executor.BlockedRuns(ctx, path, l.bounds())
}

// BlockedReport lists the blocked runs at one consistent snapshot.
type BlockedReport = executor.BlockedReport

// BlockedRun is one blocked run: the receive it waits at and the chain of
// runs it waits on.
type BlockedRun = executor.BlockedRun

// ChainLink is one run in a BlockedRun's chain, with its status and whether
// it is itself blocked.
type ChainLink = executor.ChainLink

// CompositionProvision configures the bounded composition protocol. A nil pointer
// in Provision selects the ordinary store profile. For a composition, supply
// its resource root, member bindings and limits as required by that deployment.
type CompositionProvision = executor.CompositionProvision

// ResourceRoot is a retained composition root: its ID and protocol version, the
// root run and members, the template and capability catalogues, and the
// ResourceLimits it was provisioned with. It is part of CompositionProvision.
type ResourceRoot = executor.ResourceRoot

// ResourceLimits bounds a finite composition root. MaxInFlight must be positive.
// Zero MaxInvocations, MaxCreatedRuns, MaxDepth or MaxEffects grants no capacity
// in that dimension. Negative limits are invalid.
type ResourceLimits = executor.ResourceLimits

// InvocationAdmission is the retained admission decision for a template
// invocation: the invocation descriptor, whether creation was Accepted and why,
// and the member runs it created. Store.AdmitInvocation returns it and
// InvocationView.Admission reports it. A refused admission can still publish an
// outcome to its caller.
type InvocationAdmission = executor.InvocationAdmission

// InvocationDescriptor identifies one template invocation: its admission and
// operation IDs, template, root, parent invocation, caller, source position,
// depth and inputs. It is checked against ordered source evidence and carries no
// caller-supplied authority.
type InvocationDescriptor = executor.InvocationDescriptor

// InvocationOutcome is the published outcome of an invocation or root: Status,
// Reason and the response payload when ResponsePresent. A non-success outcome
// does not erase the evidence behind it.
type InvocationOutcome = executor.InvocationOutcome

// InvocationFreeze records the terminal boundary of an invocation member: the
// run and position at which it froze, its status, and the reply, invocation and
// external intents it had emitted by then.
type InvocationFreeze = executor.InvocationFreeze

// InvocationPreparation reports whether an invocation or root outcome can be
// published. It is not a committed outcome. Ready means the known outcome can be
// published; otherwise Pending names the unfinished join. Returned by
// Store.PrepareInvocation, Store.PrepareRoot and Store.SettleRoot.
type InvocationPreparation = executor.InvocationPreparation

// RootCompletion reports a composition root's logical completion separately
// from local run status and retained external uncertainty: its limits, charges,
// outcome, and the invocations and external operations still pending or unknown.
// RunReport.Roots and ExecutionSnapshot.Root return it.
type RootCompletion = executor.RootCompletion

// InvocationHandoff fixes the two endpoints of a target identity exchange.
type InvocationHandoff = executor.InvocationHandoff

// HandoffPeer is the reserved peer name of the invoked entry in an
// InvocationHandoff exchange.
const HandoffPeer = executor.HandoffPeer

// ReconciliationProfile enables the controlled receipt-query protocol for a
// composition store. Each ReceiptGrant authorizes one resolver to query one
// original operation. A nil profile in Provision selects no reconciliation.
type ReconciliationProfile = executor.ReconciliationProfile

// ReceiptGrant authorizes one resolver to query one original operation on one
// ledger endpoint, and states whether a found receipt may be adopted. Invocation
// and Member identify a dynamic origin; Original a static one.
type ReceiptGrant = executor.ReceiptGrant

// RequestAuthorityVersion selects the bounded request-bound authority protocol.
const RequestAuthorityVersion = executor.RequestAuthorityVersion

// RequestAuthorityBindingVersion opts into exact historical request selection.
const RequestAuthorityBindingVersion = executor.RequestAuthorityBindingVersion

// AuthorityRoot names one original holder, its scope and the complete permission
// row for request-bound authority (RequestAuthorityVersion).
type AuthorityRoot = executor.AuthorityRoot

// DelegationClaim is the payload of a DelegateAuthority lifecycle request under
// request-bound authority: the delegated AuthorityRoot, the recipient and its
// root and revision, and the original request and service operation it binds to.
// Programs emit it; callers read it from retained evidence.
type DelegationClaim = executor.DelegationClaim

// RevocationClaim is the payload of a RevokeAuthority lifecycle request under
// request-bound authority. It names the AuthorityRoot being revoked.
type RevocationClaim = executor.RevocationClaim

// AuthorityUse records which authority an intent relied on under request-bound
// authority: Path "own" or "delegated", the AuthorityRoot, and the grant for a
// delegated use. It appears on Intent.Authority.
type AuthorityUse = executor.AuthorityUse

// AuthorityDecision records the authority context of an accepted lifecycle
// decision under request-bound authority. It appears on
// LifecycleResult.Authority.
type AuthorityDecision = executor.AuthorityDecision

// EffectAuthority records the request-bound authority decision for an effect:
// the AuthorityUse it relied on, the serving root, whether it was Allowed and
// why, and the original request and grant positions it was checked against. It
// appears on AdapterAttempt and ExternalAttempt.
type EffectAuthority = executor.EffectAuthority

// AuthorityAdmission records one local opportunity to dispatch under
// request-bound authority, with its decision. It is not proof that the endpoint
// was contacted.
type AuthorityAdmission = executor.AuthorityAdmission
