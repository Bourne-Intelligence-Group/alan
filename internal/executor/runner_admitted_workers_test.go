//go:build integration

package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// admittedWorkerStore commits one awaiting adapter request and leaves `peers`
// single-step runs ready, so a small MaxSteps is exhausted while the adapter
// call is still in flight.
func admittedWorkerStore(t *testing.T, agents []string, peers ...string) (*Store, string) {
	t.Helper()
	p := Provision{}
	for _, agent := range agents {
		addAdapterProgram(t, &p, agent, true)
	}
	for _, peer := range peers {
		addProgram(t, &p, peer, []Instruction{{Op: "end", Outcome: "succeeded"}}, map[string]Value{})
	}
	s, path := messageStore(t, p)
	for _, agent := range agents {
		if _, err := s.Commit(t.Context(), current(t, s, agent).Authority(), ""); err != nil {
			t.Fatal(err)
		}
	}
	return s, path
}

// A local budget exit must not cancel a call the gate already admitted: the
// provider may have charged it, and the attempt is never dispatched again.
func TestBudgetExitLetsAdmittedAdapterCallFinish(t *testing.T) {
	s, path := admittedWorkerStore(t, []string{"agent"}, "peer-a", "peer-b")
	var contacts, cancelled atomic.Int64
	adapter := callbackAdapter{execute: func(ctx context.Context, p effects.Prepared) effects.Candidate {
		contacts.Add(1)
		select {
		case <-ctx.Done():
			cancelled.Add(1)
			return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
		case <-time.After(200 * time.Millisecond):
		}
		return callbackAdapter{}.Execute(ctx, p)
	}}
	options := RunOptions{MaxSteps: 1, MaxDispatch: 20, ExternalTimeout: 10 * time.Second, Adapters: map[string]effects.Adapter{"model": adapter}}
	report, err := s.Run(t.Context(), options)
	if !errors.Is(err, ErrLimit) || report.Steps != 1 || report.Dispatches != 1 {
		t.Fatalf("expected a step budget exit with the call in flight: report=%+v err=%v", report, err)
	}
	if cancelled.Load() != 0 {
		t.Fatal("budget exit cancelled an admitted adapter call")
	}
	if len(report.UnknownAdapters) != 0 || count(t, s, "adapter_results") != 1 || count(t, s, "settlements") != 1 {
		t.Fatalf("admitted call outcome lost: unknown=%v results=%d settlements=%d", report.UnknownAdapters, count(t, s, "adapter_results"), count(t, s, "settlements"))
	}
	if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	options.MaxSteps = 20
	report, err = s.Run(t.Context(), options)
	if err != nil || !report.Quiescent || contacts.Load() != 1 || current(t, s, "agent").Projection.Status != "succeeded" {
		t.Fatalf("next slice did not consume the retained result: report=%+v err=%v contacts=%d", report, err, contacts.Load())
	}
}

// Caller cancellation still reaches admitted calls; only local exits detach.
func TestCallerCancellationStillReachesAdmittedAdapterCall(t *testing.T) {
	s, _ := admittedWorkerStore(t, []string{"agent"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var cancelled atomic.Int64
	adapter := callbackAdapter{execute: func(call context.Context, p effects.Prepared) effects.Candidate {
		cancel()
		select {
		case <-call.Done():
			cancelled.Add(1)
		case <-time.After(5 * time.Second):
		}
		return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	}}
	report, err := s.Run(ctx, RunOptions{MaxSteps: 20, MaxDispatch: 20, ExternalTimeout: 10 * time.Second, Adapters: map[string]effects.Adapter{"model": adapter}})
	if !errors.Is(err, context.Canceled) || cancelled.Load() != 1 || len(report.UnknownAdapters) != 1 {
		t.Fatalf("caller cancellation not delivered: report=%+v err=%v cancelled=%d", report, err, cancelled.Load())
	}
}

// A panicking Execute is a per-operation unknown. It must not kill the process
// or discard a peer's known outcome.
func TestAdapterPanicIsUnknownForThatOperationOnly(t *testing.T) {
	s, path := admittedWorkerStore(t, []string{"agent-a", "agent-b"})
	var contacts atomic.Int64
	peerStarted := make(chan struct{})
	panicking := make(chan struct{})
	// The peer's call stays in flight until the first call is unwinding its
	// panic, so the two always overlap. A deferred close runs during unwinding,
	// before the runner's recover returns.
	adapter := callbackAdapter{execute: func(ctx context.Context, p effects.Prepared) effects.Candidate {
		if contacts.Add(1) == 1 {
			select {
			case <-peerStarted:
			case <-time.After(5 * time.Second):
				t.Error("peer call never started; the panic would not overlap it")
			}
			defer close(panicking)
			panic("adapter bug")
		}
		close(peerStarted)
		select {
		case <-panicking:
		case <-time.After(5 * time.Second):
			t.Error("panic never began while the peer call was in flight")
		}
		return callbackAdapter{}.Execute(ctx, p)
	}}
	options := RunOptions{MaxSteps: 20, MaxDispatch: 20, MaxInFlight: 2, ExternalTimeout: 10 * time.Second, Adapters: map[string]effects.Adapter{"model": adapter}}
	report, err := s.Run(t.Context(), options)
	if !errors.Is(err, ErrAdapterPanic) {
		t.Fatalf("expected ErrAdapterPanic, got report=%+v err=%v", report, err)
	}
	if len(report.UnknownAdapters) != 1 || count(t, s, "adapter_attempts") != 2 || count(t, s, "adapter_results") != 1 {
		t.Fatalf("panic was not isolated: unknown=%v attempts=%d results=%d", report.UnknownAdapters, count(t, s, "adapter_attempts"), count(t, s, "adapter_results"))
	}
	if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	report, err = s.Run(t.Context(), options)
	if err != nil || contacts.Load() != 2 || len(report.UnknownAdapters) != 1 {
		t.Fatalf("panicked operation was dispatched again or peer lost: report=%+v err=%v contacts=%d", report, err, contacts.Load())
	}
}

// A panicking Prepare happens before any reservation: nothing was sent, so it
// is an ordinary error and the request stays available.
func TestAdapterPreparePanicIsAnErrorBeforeReservation(t *testing.T) {
	s, _ := admittedWorkerStore(t, []string{"agent"})
	adapter := callbackAdapter{prepare: func(effects.Request) (effects.Prepared, error) { panic("prepare bug") }}
	_, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, Adapters: map[string]effects.Adapter{"model": adapter}})
	if !errors.Is(err, ErrAdapterPanic) || count(t, s, "adapter_attempts") != 0 {
		t.Fatalf("prepare panic: err=%v attempts=%d", err, count(t, s, "adapter_attempts"))
	}
	report, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, Adapters: map[string]effects.Adapter{"model": callbackAdapter{}}})
	if err != nil || current(t, s, "agent").Projection.Status != "succeeded" {
		t.Fatalf("request not available after prepare panic: report=%+v err=%v", report, err)
	}
}

// An Execute that ignores its context is abandoned after a bounded grace. Run
// and Close return, and the operation stays unknown.
func TestContextIgnoringAdapterCannotHangRunOrClose(t *testing.T) {
	previous := adapterAbandonGrace
	adapterAbandonGrace = 100 * time.Millisecond
	t.Cleanup(func() { adapterAbandonGrace = previous })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stuck := callbackAdapter{execute: func(_ context.Context, p effects.Prepared) effects.Candidate {
		<-release
		return callbackAdapter{}.Execute(context.Background(), p)
	}}
	finished := func(t *testing.T, what string, f func() error) error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- f() }()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatalf("%s hung on a context-ignoring adapter", what)
			return nil
		}
	}
	t.Run("timeout", func(t *testing.T) {
		s, _ := admittedWorkerStore(t, []string{"agent"})
		var report RunReport
		err := finished(t, "Run", func() (err error) {
			report, err = s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, ExternalTimeout: 50 * time.Millisecond, Adapters: map[string]effects.Adapter{"model": stuck}})
			return err
		})
		if !errors.Is(err, ErrAdapterAbandoned) || len(report.UnknownAdapters) != 1 || count(t, s, "adapter_results") != 0 {
			t.Fatalf("abandoned call: report=%+v err=%v", report, err)
		}
	})
	t.Run("close", func(t *testing.T) {
		s, _ := admittedWorkerStore(t, []string{"agent"})
		started := make(chan struct{})
		adapter := callbackAdapter{execute: func(ctx context.Context, p effects.Prepared) effects.Candidate {
			close(started)
			return stuck.Execute(ctx, p)
		}}
		ran := make(chan error, 1)
		go func() {
			_, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, ExternalTimeout: time.Hour, Adapters: map[string]effects.Adapter{"model": adapter}})
			ran <- err
		}()
		<-started
		if err := finished(t, "Close", s.Close); err != nil {
			t.Fatal(err)
		}
		if err := <-ran; !errors.Is(err, ErrAdapterAbandoned) {
			t.Fatalf("Run after Close: %v", err)
		}
	})
}
