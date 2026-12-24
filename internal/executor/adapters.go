package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	publicschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

var ErrAdapterOutput = errors.New("invalid adapter output")
var ErrCapabilityUnavailable = errors.New("adapter capability unavailable")

// ErrAdapterPanic reports a panic inside trusted adapter code. A panic in
// Prepare precedes any reservation, so the request stays available. A panic in
// Execute leaves that one operation unknown: the effect may have been applied.
var ErrAdapterPanic = errors.New("adapter panicked")

// ErrAdapterAbandoned reports an Execute that had not returned within the
// abandon grace after its context ended. The runner stops waiting and the
// operation stays unknown. If the call later returns a result while its
// owner's store is still open, that result is recorded as the operation's
// result (recordAbandonedResult); after Close it is lost to this process. The
// abandoned goroutine keeps running and no longer counts against MaxInFlight,
// which bounds one Run's own calls (CX-20261208-1).
var ErrAdapterAbandoned = errors.New("adapter call abandoned after ignoring cancellation")

// adapterAbandonGrace bounds how long a worker waits for Execute to return
// after its context has ended. It is a variable only so tests can shorten it.
var adapterAbandonGrace = runnerCleanupTimeout

type AdapterAttempt struct {
	Authority       *EffectAuthority `json:",omitempty"`
	Intent          Intent
	AuthorizationID string
	Prepared        effects.Prepared
	Allowed         bool
	Reason          string
}
type AdapterResult struct {
	RefusalWitness string                 `json:",omitempty"`
	Read           *receiptReadDecision   `json:",omitempty"`
	Reconciled     *receiptReconstruction `json:",omitempty"`
	Digest         string
	Candidate      effects.Candidate
	Values         map[string]Value
	Disposition    string
}

type adapterWork struct {
	read    *receiptReadOrdinal
	refusal string
	attempt AdapterAttempt
	epoch   int64 // the gate's owner epoch, passed with effects.WithAttempt
	adapter effects.Adapter
	timeout time.Duration
	event   boundary.Event
	// hold, when set, keeps the owner's store lock while the adapter call
	// runs; the returned function drops the hold once the call returns.
	hold func() func()
	// late, when set, receives the candidate of an Execute that returned
	// after callAdapter abandoned it. It runs before the hold is dropped.
	late func(AdapterAttempt, effects.Candidate)
}
type adapterCompletion struct {
	read      *receiptReadOrdinal
	attempt   AdapterAttempt
	candidate effects.Candidate
	event     boundary.Event
	err       error
}

func readAsset(ctx context.Context, q queryer, id string) (effects.Asset, error) {
	var b []byte
	if err := q.QueryRowContext(ctx, "SELECT descriptor FROM corpus_assets WHERE id=?", id).Scan(&b); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return effects.Asset{}, corrupt("missing corpus asset")
		}
		return effects.Asset{}, err
	}
	var a effects.Asset
	if decode(b, &a) != nil || !sameJSON(b, a) || a.ID != id || a.Check() != nil {
		return effects.Asset{}, corrupt("corpus asset")
	}
	return a, nil
}
func readAssets(ctx context.Context, q queryer) ([]effects.Asset, error) {
	ids, e := stringList(ctx, q, "SELECT id FROM corpus_assets ORDER BY id")
	if e != nil {
		return nil, e
	}
	assets := []effects.Asset{}
	for _, id := range ids {
		a, err := readAsset(ctx, q, id)
		if err != nil {
			return nil, err
		}
		assets = append(assets, a)
	}
	if e = effects.CheckAssets(assets); e != nil {
		return nil, corrupt("corpus bounds")
	}
	return assets, nil
}
func adapterRequest(ctx context.Context, q queryer, id, namespace string, l Limits) (effects.Request, retainedIntent, error) {
	i, e := loadIntent(ctx, q, id)
	if e != nil {
		return effects.Request{}, i, e
	}
	if i.Kind != "adapter" || i.Generation != 1 {
		return effects.Request{}, i, fmt.Errorf("invalid adapter intent")
	}
	run, e := loadRun(ctx, q, i.Run)
	if e != nil {
		return effects.Request{}, i, e
	}
	p, e := loadProgram(ctx, q, run.ProgramID, l)
	if e != nil {
		return effects.Request{}, i, e
	}
	if p.Author == nil {
		return effects.Request{}, i, fmt.Errorf("adapter requires retained author contract")
	}
	effect, ok := p.Author.Effects[i.Obligation]
	if !ok || effect.Capability != i.Target {
		return effects.Request{}, i, fmt.Errorf("undeclared adapter capability")
	}
	if e = effect.Input.Record.Validate(i.Payload); e != nil {
		return effects.Request{}, i, fmt.Errorf("adapter input schema: %w", e)
	}
	assets, e := scopedAssets(ctx, q, i.Target)
	return effects.Request{ID: id, Key: l.protocol.externalKey(namespace, id), Capability: i.Target, Effect: i.Obligation, Input: effect.Input, Output: effect.Output, Payload: i.Payload, Assets: assets}, i, e
}
func loadAdapterAttempt(ctx context.Context, q queryer, id string) (AdapterAttempt, error) {
	var a AdapterAttempt
	var b []byte
	e := q.QueryRowContext(ctx, "SELECT descriptor FROM adapter_attempts WHERE intent_id=?", id).Scan(&b)
	if e == nil {
		b, e = loadDocument(ctx, q, adapterAttemptDoc(id), b)
	}
	if e != nil {
		return a, e
	}
	if decode(b, &a) != nil || !sameJSON(b, a) || a.Intent.ID != id {
		return a, corrupt("adapter attempt encoding")
	}
	return a, nil
}
func loadAdapterResult(ctx context.Context, q queryer, id string) (AdapterResult, error) {
	var r AdapterResult
	var b []byte
	e := q.QueryRowContext(ctx, "SELECT descriptor FROM adapter_results WHERE intent_id=?", id).Scan(&b)
	if e != nil {
		return r, e
	}
	if decode(b, &r) != nil || !sameJSON(b, r) || (r.Reconciled == nil && r.Candidate.ID != id || r.Reconciled != nil && r.Reconciled.Target != id) {
		return r, corrupt("adapter result encoding")
	}
	return r, nil
}
func adapterGrant(ctx context.Context, q queryer, i retainedIntent) (bool, error) {
	var n int
	e := q.QueryRowContext(ctx, "SELECT count(*) FROM permissions WHERE kind='adapter' AND source=? AND target=? AND operation=? AND revision=? AND obligation=?", i.Run.Subject, i.Target, i.Obligation, i.revision, i.Obligation).Scan(&n)
	return n == 1, e
}

// prepareAdapterWork runs trusted pure serialization outside the Store lock.
// It checks a retained attempt first: recovery never needs an adapter for results
// already known, nor can registration cause uncertain attempts to be repeated.
func (s *Store) prepareAdapterWork(ctx context.Context, id string, registry map[string]effects.Adapter, timeout time.Duration) (*adapterWork, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, sql.ErrConnDone
	}
	// A re-read of a lost receipt-read result dispatches without a new commit.
	if err := s.checkOwnership(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	old, e := loadAdapterAttempt(ctx, s.conn, id)
	if e == nil {
		s.mu.Unlock()
		record := recordedDispatch{id: id, kind: "adapter", source: old.Intent.Run}
		if present, err := s.settleRecordedDispatch(ctx, record); err != nil || present {
			return nil, err
		}
		if old.Allowed {
			if !s.reconciliation || old.Intent.Target != receiptReadCapability {
				return nil, nil
			}
			reader, ok := controlledReader(registry[old.Intent.Target])
			if !ok || reader.Endpoint != old.Prepared.Endpoint {
				return nil, fmt.Errorf("bound receipt reader unavailable")
			}
			event := boundary.Event{Boundary: "adapter.authorized", Phase: "pre-transport", Subject: old.Intent.Run.Subject, Generation: old.Intent.Run.Generation, Sequence: old.Intent.Sequence, Intent: id, Attempt: old.AuthorizationID}
			return &adapterWork{attempt: old, adapter: reader, event: event, timeout: timeout, hold: s.holdLock}, nil // a lost read result can be read again
		}
		disposition := deniedDisposition(old)
		result, err := s.recordAdapterResult(ctx, old, effects.Candidate{ID: id, Key: old.Prepared.Request.Key, Disposition: disposition})
		if err != nil {
			return nil, err
		}
		return nil, s.settleAdapter(ctx, old, result)
	}
	if !errors.Is(e, sql.ErrNoRows) {
		s.mu.Unlock()
		return nil, e
	}
	request, intent, e := adapterRequest(ctx, s.conn, id, s.namespace, s.limits)
	var withheld *effects.Prepared
	if e == nil {
		withheld, e = s.withheldAssetPreparation(ctx, intent, request)
	}
	s.mu.Unlock()
	if e != nil {
		return nil, e
	}
	adapter := registry[intent.Target]
	if adapter == nil {
		return nil, fmt.Errorf("%w: %q", ErrCapabilityUnavailable, intent.Target)
	}
	if s.reconciliation {
		if intent.Target == receiptReadCapability {
			if _, ok := controlledReader(adapter); !ok {
				return nil, fmt.Errorf("untrusted receipt reader")
			}
		}
		if intent.Target == receiptCounterCapability && !controlledCounter(adapter) {
			return nil, fmt.Errorf("untrusted controlled counter")
		}
	}
	// No locks, I/O or durable authority are exposed to Prepare. Implementations are
	// trusted to follow the documented pure/bounded contract.
	var p effects.Prepared
	if withheld == nil {
		p, e = prepareAdapter(adapter, effects.Copy(request))
	} else if s.reconciliation && (intent.Target == receiptReadCapability || intent.Target == receiptCounterCapability) {
		// Controlled receipt protocols require their canonical endpoint and wire
		// even on refusal. Both concrete serializers were checked above and
		// their protocol fields are independent of the retained assets.
		bare := request
		bare.Assets = nil
		p, e = prepareAdapter(adapter, effects.Copy(bare))
		p.Request.Assets = request.Assets
	} else {
		p = *withheld
	}
	if errors.Is(e, ErrAdapterPanic) {
		return nil, fmt.Errorf("capability %q effect %q: %w", intent.Target, intent.Obligation, e)
	}
	if e != nil {
		return nil, fmt.Errorf("adapter configuration/preparation rejected for capability %q effect %q", intent.Target, intent.Obligation)
	}
	p = effects.Freeze(p)
	if !reflect.DeepEqual(p.Request, request) || effects.CheckPrepared(p) != nil || p.MaxResponseBytes > s.limits.MaxObservationBytes/8 {
		return nil, fmt.Errorf("prepared adapter request or bounds invalid for capability %q effect %q (maximum response bytes %d)", intent.Target, intent.Obligation, min(effects.MaxWireBytes, s.limits.MaxObservationBytes/8))
	}
	auth, e := s.AuthorizeIntent(ctx, id)
	if e != nil {
		return nil, e
	}
	a, epoch, e := s.reserveAdapterAttempt(ctx, id, intent, request, p, withheld, auth)
	if errors.Is(e, errCallWithdrawn) {
		return nil, nil // its deadline passed before it could be sent
	}
	if e != nil {
		return nil, e
	}
	event := boundary.Event{Boundary: "adapter.authorized", Phase: "pre-transport", Subject: intent.Run.Subject, Generation: intent.Run.Generation, Epoch: auth.Source.Epoch, Sequence: intent.Sequence, Intent: id, Attempt: auth.ID}
	if !a.Allowed {
		c := effects.Candidate{ID: id, Key: request.Key, Disposition: deniedDisposition(a)}
		r, e := s.recordAdapterResult(ctx, a, c)
		if e != nil {
			return nil, e
		}
		return nil, s.settleAdapter(ctx, a, r)
	}
	return &adapterWork{attempt: effects.Copy(a), epoch: epoch, adapter: adapter, timeout: timeout, event: event, hold: s.holdLock, late: s.recordAbandonedResult}, nil
}

// reserveAdapterAttempt records the single durable attempt for one adapter
// intent, and returns it with the epoch of the owner that gated it (zero when
// the attempt is not allowed). It owns mu for the whole transaction, including rollback: the pinned
// connection rejects a second BEGIN, so releasing mu before the deferred
// rollback would fail a concurrent caller's transaction.
func (s *Store) reserveAdapterAttempt(ctx context.Context, id string, intent retainedIntent, request effects.Request, p effects.Prepared, withheld *effects.Prepared, auth Authorization) (AdapterAttempt, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return AdapterAttempt{}, 0, sql.ErrConnDone
	}
	tx, e := s.beginOwnedTx(ctx)
	if e != nil {
		return AdapterAttempt{}, 0, e
	}
	defer tx.Rollback()
	current, _, e := adapterRequest(ctx, tx, id, s.namespace, s.limits)
	if e != nil {
		return AdapterAttempt{}, 0, e
	}
	if !reflect.DeepEqual(current, request) {
		return AdapterAttempt{}, 0, ErrConflict
	}
	if slot, guarded := s.continuationSlot(intent.Run); guarded {
		if e = checkContinuationPreparation(ctx, tx, slot, intent, p); e != nil {
			return AdapterAttempt{}, 0, e
		}
	}
	var reading *int64
	if s.callTimers {
		// This transaction is the point of no return: a call is not sent at or
		// after the deadline of the wait for it. A refusal below is judged at
		// the same moment.
		ctx = storeclock.Hold(ctx)
		var withdrawn bool
		if withdrawn, reading, e = cutOffDispatch(ctx, tx, intent, s.limits); e != nil {
			return AdapterAttempt{}, 0, e
		}
		if withdrawn {
			if e = s.commitOwnedTx(ctx, tx); e == nil {
				e = errCallWithdrawn
			}
			return AdapterAttempt{}, 0, e
		}
	}
	grant, e := adapterGrant(ctx, tx, intent)
	if e != nil {
		return AdapterAttempt{}, 0, e
	}
	a := AdapterAttempt{Intent: intent.Intent, AuthorizationID: auth.ID, Prepared: p, Allowed: auth.Allowed && grant, Reason: auth.Reason}
	if auth.Allowed && !grant {
		a.Reason = "grant_denied"
	}
	enabled, e := requestAuthorityEnabled(ctx, tx)
	if e != nil {
		return AdapterAttempt{}, 0, e
	}
	if enabled {
		a.Authority, e = evaluateEffectAuthority(ctx, tx, intent, authorityCurrentPrefix)
		if e != nil {
			return AdapterAttempt{}, 0, e
		}
		a.Allowed = auth.Allowed && a.Authority.Allowed
		a.Reason = auth.Reason
		if auth.Allowed && !a.Authority.Allowed {
			a.Reason = a.Authority.Reason
		}
	}
	if a.Allowed && s.release {
		// R4: the fence decides before any reservation or send.
		duplicate, err := fencedDuplicate(ctx, tx, intent.Intent)
		if err != nil {
			return AdapterAttempt{}, 0, err
		}
		if duplicate {
			a.Allowed, a.Reason = false, duplicateDisposition
		}
	}
	a.Allowed, a.Reason, e = compositionReservationDecision(ctx, tx, intent.Intent, a.Allowed, a.Reason)
	if e != nil {
		return AdapterAttempt{}, 0, e
	}
	if withheld != nil && a.Allowed {
		// A previously authorized source can close before preparation. Its
		// original reservation remains subject to the final source gate. If
		// the earlier denial has instead cleared, retry real preparation.
		reason, err := s.dispatchSourceReason(ctx, intent.Run, intent.revision)
		if err != nil {
			return AdapterAttempt{}, 0, err
		}
		if reason == "" {
			return AdapterAttempt{}, 0, ErrStale
		}
	}
	b, e := json.Marshal(a)
	if e == nil && s.segments != nil {
		b, e = storeDocument(ctx, tx, s.segments, intent.Run, adapterAttemptDoc(id), b)
	}
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO adapter_attempts VALUES(?,?)", id, b)
	}
	var epoch int64
	if e == nil && a.Allowed {
		// The authorization's epoch is not this epoch: an authorization can
		// survive a crash and be reused by the next owner, which then gates
		// and sends.
		e = tx.QueryRowContext(ctx, "SELECT epoch FROM runs WHERE subject=? AND generation=?", intent.Run.Subject, intent.Run.Generation).Scan(&epoch)
	}
	if e == nil && a.Allowed && s.release {
		e = recordDispatchGate(ctx, tx, id, epoch, reading)
	}
	if e == nil {
		e = recordCompositionReservation(ctx, tx, intent.Intent, a.Allowed, a.Reason, a)
	}
	if e == nil && !a.Allowed && s.callTimers {
		// A refusal and its observation are this one commit, so the log shows
		// whether it preceded a timeout.
		e = s.retainRefusal(ctx, tx, a)
	}
	if e == nil {
		e = s.commitOwnedTx(ctx, tx, executionDelta{run: intent.Run})
	}
	if e != nil {
		return AdapterAttempt{}, 0, e
	}
	return a, epoch, nil
}

// prepareAdapter converts a panic in trusted Prepare code into an error. No
// attempt has been reserved yet, so nothing can have been sent.
func prepareAdapter(adapter effects.Adapter, request effects.Request) (p effects.Prepared, err error) {
	defer func() {
		if v := recover(); v != nil {
			p, err = effects.Prepared{}, fmt.Errorf("%w in Prepare: %v", ErrAdapterPanic, v)
		}
	}()
	return adapter.Prepare(request)
}

// callAdapter runs one admitted call and always returns. A panic, or a call
// still running adapterAbandonGrace after ctx ended, yields an explicit unknown
// candidate with an error: the effect may have been applied, so nothing here
// may claim a result or permit another dispatch.
//
// hold, when set, is taken before the call starts and dropped only when the
// call itself returns, not when callAdapter stops waiting. An abandoned call
// can still send, so its owner must not end while it runs: otherwise a later
// owner could release the operation (Phase 4E R1) and the send would follow
// the release (FR-20261212-1).
//
// late, when set, receives what an abandoned call eventually returns, before
// the hold is dropped. Every return value goes either to the waiting caller or
// to late, never to neither.
func callAdapter(ctx context.Context, a AdapterAttempt, hold func() func(), late func(AdapterAttempt, effects.Candidate), call func() effects.Candidate) (effects.Candidate, error) {
	unknown := effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: "unknown"}
	type outcome struct {
		candidate effects.Candidate
		err       error
	}
	drop := func() {}
	if hold != nil {
		drop = hold()
	}
	// One buffered slot: a call that returns while abandonment is being
	// decided never blocks. abandoned is guarded by mu, so a return value is
	// handed either to done (and read below) or to late.
	done := make(chan outcome, 1)
	var mu sync.Mutex
	abandoned := false
	go func() {
		defer drop()
		o := func() (o outcome) {
			defer func() {
				if v := recover(); v != nil {
					o = outcome{unknown, fmt.Errorf("%w in Execute for capability %q: %v", ErrAdapterPanic, a.Intent.Target, v)}
				}
			}()
			return outcome{candidate: call()}
		}()
		mu.Lock()
		if !abandoned {
			done <- o
			mu.Unlock()
			return
		}
		mu.Unlock()
		if late != nil && o.err == nil {
			late(a, o.candidate)
		}
	}()
	select {
	case o := <-done:
		return o.candidate, o.err
	case <-ctx.Done():
	}
	grace := time.NewTimer(adapterAbandonGrace)
	defer grace.Stop()
	select {
	case o := <-done:
		return o.candidate, o.err
	case <-grace.C:
	}
	mu.Lock()
	defer mu.Unlock()
	select {
	case o := <-done:
		return o.candidate, o.err
	default:
	}
	abandoned = true
	return unknown, fmt.Errorf("%w: capability %q", ErrAdapterAbandoned, a.Intent.Target)
}

// recordAbandonedResult keeps what an abandoned Execute returned, if its owner
// is still open. It is the same transaction as an ordinary result, with the
// same correlation, authority and metadata checks, and it does not settle:
// the result is then in the window between record and settlement that every
// later Run already completes (prepareAdapterWork). A candidate that reports
// no result ("unknown" or empty) records nothing. After Close, or if the
// record fails, nothing is kept and the operation stays unknown: the runtime
// never invents a receipt and never sends again. The caller still holds the
// owner's lock, so no later owner can have released the operation.
func (s *Store) recordAbandonedResult(a AdapterAttempt, c effects.Candidate) {
	if c.Disposition == "unknown" || c.Disposition == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runnerCleanupTimeout)
	defer cancel()
	_, _ = s.recordAdapterResult(ctx, a, c) // no caller is left to report to
}

func transportAdapter(ctx context.Context, w adapterWork) adapterCompletion {
	r := adapterCompletion{attempt: w.attempt, event: w.event, read: w.read}
	if w.refusal != "" {
		r.candidate = effects.Candidate{ID: w.attempt.Intent.ID, Key: w.attempt.Prepared.Request.Key, Disposition: w.refusal}
		return r
	}
	if e := boundary.Reached(ctx, w.event); e != nil {
		r.err = e
		return r
	}
	limited, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	if err := dispatchEvent(ctx, w.event, "dispatch.admitted", "pre-call"); err != nil {
		r.err = err
		return r
	}
	var callErr error
	if w.read != nil {
		reader, _ := controlledReader(w.adapter)
		r.candidate, callErr = callAdapter(limited, w.attempt, w.hold, nil, func() effects.Candidate {
			return reader.ExecuteRead(limited, effects.Copy(w.attempt.Prepared), w.read.Query)
		})
	} else {
		r.candidate, callErr = callAdapter(limited, w.attempt, w.hold, w.late, func() effects.Candidate {
			return w.adapter.Execute(effects.WithAttempt(limited, w.epoch), effects.Copy(w.attempt.Prepared))
		})
	}
	r.event.Boundary = "adapter.response"
	r.event.Phase = "pre-record"
	r.err = errors.Join(callErr, boundary.Reached(ctx, r.event))
	finished := w.event
	finished.Boundary = "adapter.finished"
	finished.Phase = "transport-ended"
	r.err = errors.Join(r.err, boundary.Reached(ctx, finished))
	return r
}
func (s *Store) accountAdapter(ctx context.Context, c adapterCompletion) error {
	if c.candidate.Disposition == "unknown" || c.candidate.Disposition == "" {
		e := c.event
		e.Boundary = "adapter.unknown"
		e.Phase = "unresolved"
		return errors.Join(c.err, boundary.Reached(ctx, e))
	}
	var r AdapterResult
	var e error
	if c.read != nil {
		r, e = s.recordReadResult(ctx, c.attempt, *c.read, c.candidate)
	} else {
		r, e = s.recordAdapterResult(ctx, c.attempt, c.candidate)
	}
	if e != nil {
		return errors.Join(c.err, e)
	}
	event := c.event
	event.Boundary = "adapter.result-recorded"
	event.Phase = "pre-settlement"
	if e = boundary.Reached(ctx, event); e != nil {
		return errors.Join(c.err, e)
	}
	if r.Read != nil {
		_, e = s.settleRecordedDispatch(ctx, recordedDispatch{id: c.attempt.Intent.ID, kind: "adapter", source: c.attempt.Intent.Run})
	} else {
		e = s.settleAdapter(ctx, c.attempt, r)
	}
	if e != nil {
		return errors.Join(c.err, e)
	}
	event.Boundary = "adapter.settled"
	event.Phase = "pre-consumption"
	return errors.Join(c.err, boundary.Reached(ctx, event))
}

// checkCandidateMetadata validates what a live adapter supplied. Historical
// receipts retain the metadata rules under which they were originally recorded.
func checkCandidateMetadata(c effects.Candidate) error {
	if c.HTTPStatus != 0 && (c.HTTPStatus < 100 || c.HTTPStatus > 599) {
		return fmt.Errorf("%w: invalid HTTP status", ErrAdapterOutput)
	}
	if !utf8.ValidString(c.Disposition) || !utf8.ValidString(c.RequestID) || !utf8.ValidString(c.ResponseID) || !utf8.ValidString(c.ReturnedModel) || !utf8.ValidString(c.Response) {
		return fmt.Errorf("%w: invalid UTF-8 response metadata", ErrAdapterOutput)
	}
	if c.Usage != nil {
		if !utf8.Valid(c.Usage.Details) {
			return fmt.Errorf("%w: invalid UTF-8 usage details", ErrAdapterOutput)
		}
		for _, n := range []*int64{c.Usage.InputTokens, c.Usage.OutputTokens, c.Usage.TotalTokens} {
			if n != nil && *n < 0 {
				return fmt.Errorf("%w: negative usage counter", ErrAdapterOutput)
			}
		}
	}
	return nil
}

// runtimeDisposition reports a disposition that only the runtime assigns: a
// denied grant, a refused duplicate, a release or a peer settlement. An adapter
// that answers with one would make its result look like a decision this store
// made, so the answer is recorded as "protocol_invalid" (alan-protocol 0.1.0
// EFF-5, EFF-8). The retained candidate carries the replaced disposition too,
// which is a result every version of the format can already hold and replay.
// Results recorded before this check keep the disposition they have.
//
// The other reserved names stay an adapter's to use: "validated" is checked
// against the output schema, and "schema_invalid" and "protocol_invalid" are
// how an adapter reports output it could not accept.
//
// A store with deadlines on calls also reserves "withdrawn". In any other store
// that word is an adapter's to use, as it always was.
func runtimeDisposition(d string) bool {
	switch d {
	case "grant_denied", duplicateDisposition, releasedDisposition, peerNotAppliedDisposition:
		return true
	}
	return false
}

// jsonSafe reports whether every field name and value in a payload is a value
// of the protocol, which JSON retains unchanged. Text that is not UTF-8 is not.
func jsonSafe(payload map[string]Value) bool {
	for name, v := range payload {
		if !utf8.ValidString(name) || !v.Valid() {
			return false
		}
	}
	return true
}

func (s *Store) recordAdapterResult(ctx context.Context, a AdapterAttempt, c effects.Candidate) (AdapterResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := AdapterResult{}
	if s.closed {
		return r, sql.ErrConnDone
	}
	tx, e := s.beginOwnedTx(ctx)
	if e != nil {
		return r, e
	}
	defer tx.Rollback()
	retained, e := loadAdapterAttempt(ctx, tx, a.Intent.ID)
	if e != nil {
		return r, e
	}
	if !reflect.DeepEqual(retained, a) {
		return r, ErrConflict
	}
	if c.ID != a.Intent.ID || c.Key != a.Prepared.Request.Key {
		return r, fmt.Errorf("%w: response correlation: %w", ErrAdapterOutput, ErrConflict)
	}
	if e = validateAdapterAttempt(ctx, tx, a, s.namespace, s.limits); e != nil {
		return r, e
	}
	if s.reconciliation && a.Intent.Target == receiptReadCapability && a.Allowed {
		// Only the actual gate may create a local refusal, and only the
		// ordinal-bound recorder may create a transport result.
		old, err := loadAdapterResult(ctx, tx, a.Intent.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return r, ErrConflict
		}
		if err != nil {
			return r, err
		}
		if old.Read != nil || !reflect.DeepEqual(old.Candidate, c) {
			return r, ErrConflict
		}
		return old, nil
	}
	if c.Disposition == "unknown" || c.Disposition == "" {
		return r, fmt.Errorf("unknown outcome has no result")
	}
	if a.Allowed {
		if err := requireAuthorityExposure(ctx, tx, a.Intent.ID, authorityCurrentPrefix); err != nil {
			return AdapterResult{}, err
		}
	}
	if !a.Allowed && c.Disposition != deniedDisposition(a) {
		return r, ErrConflict
	}
	if e = checkCandidateMetadata(c); e != nil {
		return r, e
	}
	r, b, e := s.newAdapterResult(a, c)
	if e != nil {
		return r, e
	}
	var prior []byte
	e = tx.QueryRowContext(ctx, "SELECT descriptor FROM adapter_results WHERE intent_id=?", a.Intent.ID).Scan(&prior)
	if e == nil {
		if bytes.Equal(prior, b) {
			return r, s.commitOwnedTx(ctx, tx, executionDelta{run: a.Intent.Run})
		}
		if !a.Allowed || a.Intent.Target == receiptReadCapability || r.Disposition != "validated" {
			return r, ErrConflict
		}
		var winner AdapterResult
		if decode(prior, &winner) != nil || !sameJSON(prior, winner) {
			return r, corrupt("invalid first adapter result")
		}
		if e = validateAdapterResult(a, winner, s.limits); e != nil {
			return r, e
		}
		if winner.Read != nil || winner.Reconciled != nil || winner.RefusalWitness != "" {
			return r, ErrConflict
		}
		// A failed first interaction stays selectable. A later successful
		// receipt can still establish application for this allowed original.
		return r, s.commitReceiptConflict(ctx, tx, a.Intent.ID, prior, b)
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return r, e
	}
	if e = s.retainAdapterResult(ctx, tx, a, r, b); e != nil {
		return r, e
	}
	if e = s.recordCompositionSource(ctx, tx, compositionExternalResultFact, a.Intent.ID); e != nil {
		return r, e
	}
	return r, s.commitOwnedTx(ctx, tx, executionDelta{run: a.Intent.Run})
}

// newAdapterResult builds and checks the result of a from what its adapter
// returned, with its encoding.
func (s *Store) newAdapterResult(a AdapterAttempt, c effects.Candidate) (AdapterResult, []byte, error) {
	limits := s.limits
	if a.Allowed && (runtimeDisposition(c.Disposition) || s.callTimers && c.Disposition == withdrawnDisposition) {
		c.Disposition = "protocol_invalid"
	}
	c = limits.protocol.boundCandidate(c)
	if c.Disposition == "validated" && !jsonSafe(c.Payload) {
		// JSON would replace the invalid bytes, and the altered payload could
		// then pass the schema that the original fails.
		c.Disposition, c.Payload = "schema_invalid", nil
	}
	values, d := effects.Result(a.Prepared.Request.Output.Record, c)
	// Build the retained copy using the same JSON representation as historical
	// results. Invalid RawMessage or other unencodable response data must surface
	// at the adapter boundary, before a receipt or its digest can be retained.
	candidateBytes, e := json.Marshal(c)
	if e != nil {
		return AdapterResult{}, nil, fmt.Errorf("%w: encode candidate: %v", ErrAdapterOutput, e)
	}
	r := AdapterResult{Values: values, Disposition: d}
	if e = json.Unmarshal(candidateBytes, &r.Candidate); e != nil {
		return r, nil, fmt.Errorf("%w: decode candidate: %v", ErrAdapterOutput, e)
	}
	r.Digest = adapterResultDigest(r)
	if e = checkAdapterResult(a, r, limits, ErrAdapterOutput); e != nil {
		return r, nil, e
	}
	b, e := json.Marshal(r)
	return r, b, e
}

// retainAdapterResult writes a's first result. In a store with deadlines on
// calls it also admits the result's observation, in the same transaction.
// Otherwise a result recorded in time could lose to its deadline when the
// process ends before settleAdapter.
func (s *Store) retainAdapterResult(ctx context.Context, tx *sql.Tx, a AdapterAttempt, r AdapterResult, b []byte) error {
	if _, e := tx.ExecContext(ctx, "INSERT INTO adapter_results VALUES(?,?)", a.Intent.ID, b); e != nil {
		return e
	}
	if s.callTimers {
		if _, e := s.admitAdapterResult(ctx, tx, a, r); e != nil {
			return e
		}
	}
	return recordLateResult(ctx, tx, a.Intent.ID)
}

// retainRefusal writes the known result of an attempt that was not allowed.
func (s *Store) retainRefusal(ctx context.Context, tx *sql.Tx, a AdapterAttempt) error {
	r, b, e := s.newAdapterResult(a, effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: deniedDisposition(a)})
	if e != nil {
		return e
	}
	return s.retainAdapterResult(ctx, tx, a, r, b)
}
func adapterDescriptor(a AdapterAttempt, r AdapterResult) AdmissionDescriptor {
	i := a.Intent
	return AdmissionDescriptor{TransportID: identity("adapter-delivery", i.ID), Kind: "adapter", LogicalID: i.ID, Source: RunID{i.Target, 1}, Target: i.Run.Subject, Generation: i.Run.Generation, Obligation: i.Obligation, Operation: i.ID, Payload: r.Values, IntentID: i.ID}
}
func (s *Store) settleAdapter(ctx context.Context, a AdapterAttempt, r AdapterResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settleAdapterLocked(ctx, a, r)
}

func (s *Store) settleAdapterLocked(ctx context.Context, a AdapterAttempt, r AdapterResult) error {
	if s.closed {
		return sql.ErrConnDone
	}
	tx, e := s.beginOwnedTx(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	retained, e := loadAdapterResult(ctx, tx, a.Intent.ID)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(retained, r) {
		return ErrConflict
	}
	old, e := loadAdapterAttempt(ctx, tx, a.Intent.ID)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(old, a) {
		return ErrConflict
	}
	d := adapterDescriptor(a, r)
	prior, _, e := loadAdmission(ctx, tx, "adapter", d.TransportID)
	if e == nil {
		if !reflect.DeepEqual(prior, d) {
			return ErrConflict
		}
		return s.commitOwnedTx(ctx, tx)
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	id, e := s.admitAdapterResult(ctx, tx, a, r)
	if e != nil {
		return e
	}
	return s.commitOwnedTx(ctx, tx, executionDelta{run: a.Intent.Run, observations: []string{id}, settled: a.Intent.ID})
}

// admitAdapterResult writes the observation, admission and settlement of a's
// result, and returns the observation's ID.
func (s *Store) admitAdapterResult(ctx context.Context, tx *sql.Tx, a AdapterAttempt, r AdapterResult) (string, error) {
	d := adapterDescriptor(a, r)
	bound := a.Intent.Run
	o := s.limits.protocol.observationFor(d, bound)
	if e := insertObservation(ctx, tx, o, s.limits); e != nil {
		return "", e
	}
	result := AdmissionResult{TransportID: d.TransportID, Accepted: true, Reason: "settled", Bound: &bound, ObservationID: o.ID}
	// An unencodable descriptor, admission or result must surface here. Writing
	// a nil blob would instead fail the NOT NULL column with an opaque error.
	raw, e := json.Marshal(d)
	if e != nil {
		return "", e
	}
	rr, e := json.Marshal(result)
	if e != nil {
		return "", e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO admissions VALUES(?,?,?,?,?,?)", admissionKey("adapter", d.TransportID), "adapter", d.TransportID, raw, rr, o.ID); e != nil {
		return "", e
	}
	raw, e = json.Marshal(r)
	if e != nil {
		return "", e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO settlements VALUES(?,?,?,?)", identity("adapter-outcome", a.Intent.ID), a.Intent.ID, raw, o.ID); e != nil {
		return "", e
	}
	return o.ID, nil
}
func validateAdapterAttempt(ctx context.Context, q queryer, a AdapterAttempt, namespace string, l Limits) error {
	r, i, e := adapterRequest(ctx, q, a.Intent.ID, namespace, l)
	if e != nil {
		return e
	}
	auth, e := loadAuthorization(ctx, q, a.Intent.ID)
	if e != nil {
		return e
	}
	grant, e := adapterGrant(ctx, q, i)
	if e != nil {
		return e
	}
	reason := auth.Reason
	if auth.Allowed && !grant {
		reason = "grant_denied"
	}
	w, e := retainedEffectAuthority(ctx, q, i, a.Authority)
	if e != nil {
		return e
	}
	if w != nil {
		grant = w.Allowed
		reason = auth.Reason
		if auth.Allowed && !grant {
			reason = w.Reason
		}
	}
	allowed := auth.Allowed && grant
	if release, err := releaseFormatIn(ctx, q); err != nil {
		return err
	} else if allowed && release {
		duplicate, err := fencedDuplicate(ctx, q, i.Intent)
		if err != nil {
			return err
		}
		if duplicate {
			allowed, reason = false, duplicateDisposition
		}
	}
	allowed, reason, e = retainedCompositionReservation(ctx, q, i.Intent, allowed, reason)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(r, a.Prepared.Request) || !reflect.DeepEqual(i.Intent, a.Intent) || a.AuthorizationID != auth.ID || a.Allowed != allowed || a.Reason != reason || a.Prepared.Digest == "" || effects.CheckPrepared(a.Prepared) != nil {
		return corrupt("adapter attempt binding")
	}
	if a.Prepared.MaxResponseBytes > l.MaxObservationBytes/8 {
		return ErrLimit
	}
	return nil
}
func validateAdapterResult(a AdapterAttempt, r AdapterResult, l Limits) error {
	return checkAdapterResult(a, r, l, ErrCorrupt)
}

// class identifies whether this envelope was supplied live or read from storage.
// Both paths apply exactly the same correlation, bounds and normalization checks.
func checkAdapterResult(a AdapterAttempt, r AdapterResult, l Limits, class error) error {
	if r.RefusalWitness != "" && (a.Intent.Target != receiptReadCapability || r.Read != nil || r.Reconciled != nil || (r.Disposition != "original_busy" && r.Disposition != "original_unsettled")) {
		return fmt.Errorf("%w: misplaced read refusal witness", class)
	}
	if r.Digest == "" || r.Digest != adapterResultDigest(r) {
		return fmt.Errorf("%w: adapter result digest", class)
	}
	if r.Reconciled != nil {
		if r.Read != nil || !a.Allowed || !reflect.DeepEqual(r.Candidate, effects.Candidate{}) || r.Reconciled.Target != a.Intent.ID || r.Disposition != "validated" || publicschema.ValidateResult(a.Prepared.Request.Output.Record, r.Values) != nil {
			return fmt.Errorf("%w: reconciled result envelope", class)
		}
		return checkSize(r, l.MaxObservationBytes)
	}
	c := r.Candidate
	if c.ID != a.Intent.ID || c.Key != a.Prepared.Request.Key || c.Disposition == "" || c.Disposition == "unknown" {
		return fmt.Errorf("%w: adapter result correlation", class)
	}
	if len(c.Response) > a.Prepared.MaxResponseBytes || len(c.RequestID) > 512 || len(c.ResponseID) > 512 || len(c.ReturnedModel) > 512 {
		return fmt.Errorf("%w: adapter response bounds", class)
	}
	if !a.Allowed {
		expected := deniedDisposition(a)
		// No adapter ran. Only the synthetic denial made by the runtime can
		// explain this result; even an HTTP status would claim a contact.
		want := effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: expected}
		if !reflect.DeepEqual(c, want) || r.Read != nil || r.RefusalWitness != "" {
			return fmt.Errorf("%w: denied adapter result", class)
		}
	}
	values, d := effects.Result(a.Prepared.Request.Output.Record, c)
	if r.Read != nil && d == "validated" {
		values["adoption"] = Text(r.Read.Adoption)
		values["adopted"] = publicschema.Bool(r.Read.Adoption == "adopted")
	}
	if d != r.Disposition || !reflect.DeepEqual(values, r.Values) || !reflect.DeepEqual(l.protocol.boundCandidate(c), c) || l.protocol.validateResult(a.Prepared.Request.Output.Record, r.Values) != nil {
		return fmt.Errorf("%w: adapter result validation", class)
	}
	if err := checkSize(r, l.MaxObservationBytes); err != nil {
		if class == ErrAdapterOutput {
			return resultSizeError(a, r, l.MaxObservationBytes, err)
		}
		return err
	}
	return nil
}
func validateAdapters(ctx context.Context, q queryer, l Limits) error {
	assets, e := readAssets(ctx, q)
	if e != nil {
		return e
	}
	v, e := storedSchemaNumber(ctx, q)
	if e != nil {
		return e
	}
	if hasAssetScopeFormat(v) {
		m, e := readAssetScopes(ctx, q)
		if e != nil {
			return e
		}
		if e = m.verify(assets); e != nil {
			return e
		}
	}
	namespace, e := readNamespace(ctx, q)
	if e != nil {
		return e
	}
	ids, e := stringList(ctx, q, "SELECT intent_id FROM adapter_attempts ORDER BY intent_id")
	if e != nil {
		return e
	}
	for _, id := range ids {
		a, e := loadAdapterAttempt(ctx, q, id)
		if e != nil {
			return e
		}
		if e = validateAdapterAttempt(ctx, q, a, namespace, l); e != nil {
			return e
		}
		r, e := loadAdapterResult(ctx, q, id)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return e
		}
		if e = validateAdapterResult(a, r, l); e != nil {
			return e
		}
		if r.Read != nil || r.Reconciled != nil {
			version, err := schemaNumber(ctx, q)
			if err != nil {
				return err
			}
			if version != reconciliationSchemaVersion {
				return corrupt("receipt proof in legacy schema")
			}
		}
	}
	if e = validateReceiptLedger(ctx, q, namespace, ids); e != nil {
		return e
	}
	return validateAdapterEdges(ctx, q, l)
}

func validateAdapterEdges(ctx context.Context, q queryer, l Limits) error {
	verifiedObservations := map[string]int{}
	for _, query := range []string{
		"SELECT count(*) FROM adapter_results r LEFT JOIN adapter_attempts a ON a.intent_id=r.intent_id WHERE a.intent_id IS NULL",
		"SELECT count(*) FROM adapter_attempts a LEFT JOIN intents i ON i.id=a.intent_id WHERE i.id IS NULL",
	} {
		var n int
		if e := q.QueryRowContext(ctx, query).Scan(&n); e != nil {
			return e
		}
		if n != 0 {
			return corrupt("orphan adapter record")
		}
	}
	ids, e := stringList(ctx, q, "SELECT id FROM admissions WHERE domain='adapter' ORDER BY id")
	if e != nil {
		return e
	}
	for _, id := range ids {
		var raw, resultRaw []byte
		var transport, observation string
		if e = q.QueryRowContext(ctx, "SELECT transport_id,descriptor,result,observation_id FROM admissions WHERE id=?", id).Scan(&transport, &raw, &resultRaw, &observation); e != nil {
			return e
		}
		var d AdmissionDescriptor
		var admitted AdmissionResult
		if decode(raw, &d) != nil || decode(resultRaw, &admitted) != nil {
			return corrupt("adapter admission encoding")
		}
		a, e := loadAdapterAttempt(ctx, q, d.IntentID)
		if e != nil {
			return e
		}
		r, e := loadAdapterResult(ctx, q, d.IntentID)
		if e != nil {
			return e
		}
		expected := adapterDescriptor(a, r)
		bound := a.Intent.Run
		o := l.protocol.observationFor(expected, bound)
		expectedAdmission := AdmissionResult{TransportID: expected.TransportID, Accepted: true, Reason: "settled", Bound: &bound, ObservationID: o.ID}
		if id != admissionKey("adapter", expected.TransportID) || transport != expected.TransportID || observation != o.ID || !sameJSON(raw, expected) || !sameJSON(resultRaw, expectedAdmission) {
			return corrupt("adapter admission identity")
		}
		var retained []byte
		if e = q.QueryRowContext(ctx, "SELECT descriptor FROM observations WHERE id=?", o.ID).Scan(&retained); e != nil {
			return e
		}
		if !sameJSON(retained, o) {
			return corrupt("adapter observation binding")
		}
		var settled []byte
		var linked string
		if e = q.QueryRowContext(ctx, "SELECT descriptor,observation_id FROM settlements WHERE id=? AND intent_id=?", identity("adapter-outcome", d.IntentID), d.IntentID).Scan(&settled, &linked); e != nil {
			return e
		}
		if linked != o.ID || !sameJSON(settled, r) {
			return corrupt("adapter settlement binding")
		}
		verifiedObservations[o.ID]++
	}
	ids, e = stringList(ctx, q, "SELECT id FROM settlements ORDER BY id")
	if e != nil {
		return e
	}
	for _, id := range ids {
		var intent, observation string
		if e = q.QueryRowContext(ctx, "SELECT intent_id,observation_id FROM settlements WHERE id=?", id).Scan(&intent, &observation); e != nil {
			return e
		}
		i, e := loadIntent(ctx, q, intent)
		if e != nil {
			return e
		}
		if i.Kind != "adapter" {
			continue
		}
		if id != identity("adapter-outcome", intent) {
			return corrupt("adapter settlement identity")
		}
		var n int
		if e = q.QueryRowContext(ctx, "SELECT count(*) FROM admissions WHERE domain='adapter' AND observation_id=?", observation).Scan(&n); e != nil {
			return e
		}
		if n != 1 {
			return corrupt("adapter settlement without admission")
		}
	}
	// Forward links alone cannot explain an observation after both ledger edges
	// have been deleted. Reading descriptors is reducer-free and preserves the
	// valid known-result/no-observation state before settlement.
	observations, e := readObservations(ctx, q, l)
	if e != nil {
		return e
	}
	released, e := releasedOperations(ctx, q)
	if e != nil {
		return e
	}
	for _, id := range released {
		verifiedObservations[id]++
	}
	withdrawn, e := withdrawnCalls(ctx, q)
	if e != nil {
		return e
	}
	for _, w := range withdrawn {
		verifiedObservations[w.observation]++
	}
	for id, observation := range observations {
		if observation.Provenance == "runtime-adapter" && verifiedObservations[id] != 1 {
			return corrupt("unexplained authenticated adapter observation")
		}
	}
	return nil
}

func adapterResultDigest(r AdapterResult) string {
	r.Digest = ""
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
