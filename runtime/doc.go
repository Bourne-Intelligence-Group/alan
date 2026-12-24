// Package runtime owns execution, persistence, recovery, inspection, and
// replay for a single-host ALAN application on a local Unix filesystem.
//
// # Running an agent
//
// Compile a definition with author.Compile, bind its named instances using
// author.Application.Provision, and pass the resulting deployment and
// DefaultLimits() to Create. Each database has one execution owner. Open it
// with Open after a process restart. Both operations validate retained state.
// Close the owner when finished. Independent readers use InspectExecution,
// Inspect and Replay by path and may coexist with the owner.
//
// Run takes positive MaxSteps and MaxDispatch budgets and an optional map from
// capability name to effects.Adapter. It returns when execution is quiescent,
// a budget is exhausted, the context is cancelled, or an error occurs.
// RunProgress skips the full report. Both methods may have committed steps
// before returning an error. An adapter call that was already admitted when a
// budget ran out or an error occurred is not cancelled: Run waits for it, up to
// ExternalTimeout, and records its result before returning, so slicing work
// into budgeted Run calls creates no unknown outcomes. Cancelling the context
// or closing the Store does cancel in-flight calls. Quiescent executions can still wait for local input,
// protected continuation approval, or a missing receipt. Use AdmitInput for an
// application request. For protected continuation slots, read ContinuationBasis,
// make the application's approval decision, then call ApproveContinuation.
//
// InspectExecution returns a detached view of a single durable cut. For example,
// cut.Run(RunID{Subject: "reader", Generation: 1}) returns the run and a found
// flag. Inspect its Projection.Status, Projection.Data, Wait, and EffectIDs.
// cut.Effect(id) returns the committed request's stage, reservation, result and
// settlement. Replay verifies recorded decisions offline with no adapter registry.
//
// # Handling outcomes
//
// Use errors.Is for wrapped errors. A malformed local input envelope matches
// fs.ErrInvalid. A well-formed input that violates the declared port schema
// produces an AdmissionResult with Accepted=false and Reason="schema_invalid".
// Program compilation and provisioning also have their own validation errors.
//
// ErrCapabilityUnavailable leaves the committed request available. Supply the
// capability on a later Run. With RunOptions.RequireAdapters, Run looks for
// missing adapters before its first external call, sends nothing if it finds
// any, and names them in a *MissingAdaptersError. ErrLimit covers exhausted budgets and configured
// size limits. An ineligible continuation basis matches ErrIneligible. ErrStale
// identifies a changed basis and ErrClosed identifies a closed target.
//
// An adapter's known rejection is returned to the program through Await, with
// valid=false, its disposition and typed default payload fields. A success
// candidate with a schema mismatch settles as "schema_invalid". The program
// should branch on valid before consuming application output.
//
// ErrAdapterOutput means the adapter supplied response evidence that could not
// be recorded, for example invalid usage JSON or the wrong correlation key.
// An allowed ordinary attempt without a recorded result remains unknown across
// reopen, including an explicit "unknown" candidate. RunReport.UnknownAdapters
// and InspectExecution identify these operations. The runner will not dispatch
// that ordinary effect again. External application remains uncertain.
//
// ErrAdapterPanic and ErrAdapterAbandoned report a faulty adapter. A panic in
// Execute, or an Execute that keeps running after its context ended, leaves
// only that operation unknown. Other in-flight calls are still joined and
// recorded. A panic in Prepare happens before reservation and leaves the
// request available. An abandoned Execute may still send, so the store lock
// stays held, after Close too, until it returns or the process exits; Open
// returns ErrLocked until then. This keeps a later owner from releasing an
// operation that can still be sent (ReleaseUnknown). A result the abandoned
// call returns before Close is recorded, and the next Run settles it. A result
// returned after Close is not kept, so the operation stays unknown. An
// abandoned call does not count against a later Run's MaxInFlight: each Run
// that abandons calls can leave up to MaxInFlight more of them running, so stop
// calling Run, or fix the adapter, after ErrAdapterAbandoned.
//
// ErrOwnershipLost means the store's .lock file was unlinked or replaced while
// this Store held it, so a second owner may have opened the database. The
// Store refuses every later write and dispatch; close it. The check runs
// before each commit and before Run prepares an external call, so a loss in
// between is seen only at the next check.
//
// ErrCorrupt indicates a persistent integrity violation. ErrVersion indicates
// an unsupported format or protocol. Filesystem, database and cancellation
// errors retain their underlying error identities where supplied by the OS,
// database driver or context. Inspect the returned error, the operation and
// the retained state before deciding whether to continue.
//
// # Compatibility scope
//
// For v0.1.x the contract is the documented calls, error identities and
// configuration meanings described in docs/releases/compatibility.md. Use keyed
// struct literals and errors.Is. A later v0 minor release may change the API,
// and its notes must name the callers affected.
//
// Most data types here are aliases of types defined in internal packages, so go
// doc shows the comment written in this package but not the type's fields. The
// fields and methods a caller can reach through each exported type are listed
// in runtime/testdata/api-surface.golden, and TestPublicTypeSurface fails when
// they change. For v0.1.x the recorded fields and methods of the documented
// types belong to the contract above.
//
// Three groups of names carry narrower promises:
//
//   - Diagnostics. Inspect returns raw SQLite table and column names. They are
//     implementation details that can change in any release. Use
//     InspectExecution for typed views.
//   - Retained evidence. ExecutionSnapshot and the view types it returns, such
//     as ExecutionEffect, InvocationView and ObservationView, report what a
//     store retained. Callers read them and do not construct them. A nil
//     pointer or empty field means the evidence is absent at that cut, not that
//     a value is zero. Each stage and state constant documents its meaning.
//   - Bounded protocol profiles. Composition (CompositionProvision and the
//     Invocation types), request-bound authority (RequestAuthorityVersion and
//     the Authority and Claim types), receipt reconciliation
//     (ReconciliationProfile), the built-in external profile
//     (Store.DispatchExternal, ExternalRequest and ExternalReceipt) and the
//     single-step Store methods such as Commit, DeliverMessage and
//     DecideLifecycle are supported only within the profiles that
//     technical-guide.md and the docs pages describe. Most applications need
//     only Create, Open, AdmitInput, Run or RunProgress, continuation approval,
//     InspectExecution, Replay and Close.
//
// Executor implementation types, internal instruction layouts, error text and
// the internal packages themselves are outside the contract.
package runtime
