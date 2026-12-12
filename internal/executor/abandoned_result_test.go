//go:build integration

package executor

// ALN-76 (follow-up to FR-20261212-1): callAdapter used to hand the result of
// an abandoned Execute to a buffered channel nobody read, so a result that
// arrived after the runner stopped waiting was lost even though its owner was
// still open. The owner now records it, unsettled, before dropping the lock.
// The next Run settles it without sending again. After Close nothing can be
// recorded, and the operation stays unknown.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// lateAdapter ignores cancellation: Execute returns only after unblock, with
// the given disposition.
func lateAdapter(unblock <-chan struct{}, sends *atomic.Int64, disposition string) callbackAdapter {
	return callbackAdapter{execute: func(_ context.Context, p effects.Prepared) effects.Candidate {
		<-unblock
		sends.Add(1)
		return releaseAdapter{disposition}.Execute(context.Background(), p)
	}}
}

func abandonFirstRun(t *testing.T, adapter effects.Adapter) (string, string, *Store) {
	t.Helper()
	previous := adapterAbandonGrace
	adapterAbandonGrace = 20 * time.Millisecond
	t.Cleanup(func() { adapterAbandonGrace = previous })
	path, id := releaseFixture(t, false)
	s := openRelease(t, path)
	_, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, ExternalTimeout: 20 * time.Millisecond, Adapters: map[string]effects.Adapter{"model": adapter}})
	if !errors.Is(err, ErrAdapterAbandoned) {
		t.Fatalf("first Run: %v", err)
	}
	if n := count(t, s, "adapter_results"); n != 0 {
		t.Fatalf("adapter_results=%d before the abandoned call returned", n)
	}
	return path, id, s
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAbandonedCallResultIsRecordedWhileOwnerIsOpen(t *testing.T) {
	unblock := make(chan struct{})
	var sends atomic.Int64
	path, _, s := abandonFirstRun(t, lateAdapter(unblock, &sends, "validated"))
	defer s.Close()

	close(unblock)
	waitFor(t, "the late result to be recorded", func() bool { return count(t, s, "adapter_results") == 1 })

	// The next Run settles the recorded result. It must not call any adapter.
	var resends atomic.Int64
	resend := callbackAdapter{execute: func(_ context.Context, p effects.Prepared) effects.Candidate {
		resends.Add(1)
		return releaseAdapter{"validated"}.Execute(context.Background(), p)
	}}
	if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, Adapters: map[string]effects.Adapter{"model": resend}}); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	run := current(t, s, "agent")
	if run.Projection.Status != "succeeded" || !run.Projection.Data["valid"].Flag || run.Projection.Data["answer"].Text != "ok" {
		t.Fatalf("projection=%+v", run.Projection)
	}
	if sends.Load() != 1 || resends.Load() != 0 {
		t.Fatalf("sends=%d resends=%d, want exactly the one abandoned send", sends.Load(), resends.Load())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mustReplay(t, path)
	if _, err := Inspect(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("Inspect: %v", err)
	}
}

func TestAbandonedCallUnknownResultRecordsNothing(t *testing.T) {
	unblock := make(chan struct{})
	var sends atomic.Int64
	path, id, s := abandonFirstRun(t, lateAdapter(unblock, &sends, "unknown"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	close(unblock)
	later := reopenWhenUnlocked(t, path)
	defer later.Close()
	assertStillUnknown(t, later, id, &sends)
}

func TestAbandonedCallResultAfterCloseStaysUnknown(t *testing.T) {
	unblock := make(chan struct{})
	var sends atomic.Int64
	path, id, s := abandonFirstRun(t, lateAdapter(unblock, &sends, "validated"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// The call returns a result after Close. Nothing may write the closed
	// store, so the result is lost to this process, and no receipt is invented.
	close(unblock)
	later := reopenWhenUnlocked(t, path)
	defer later.Close()
	assertStillUnknown(t, later, id, &sends)
}

func reopenWhenUnlocked(t *testing.T, path string) *Store {
	t.Helper()
	var later *Store
	waitFor(t, "the lock to be dropped", func() bool {
		var err error
		later, err = Open(t.Context(), path, DefaultLimits())
		if err != nil && !errors.Is(err, ErrLocked) {
			t.Fatalf("Open: %v", err)
		}
		return err == nil
	})
	return later
}

func assertStillUnknown(t *testing.T, s *Store, id string, sends *atomic.Int64) {
	t.Helper()
	if n := count(t, s, "adapter_results"); n != 0 {
		t.Fatalf("adapter_results=%d, want 0", n)
	}
	bases, err := s.UnknownBases(t.Context())
	if err != nil || len(bases) != 1 || bases[0].Operation != id {
		t.Fatalf("operation is no longer unknown: bases=%+v err=%v", bases, err)
	}
	if sends.Load() != 1 {
		t.Fatalf("sends=%d, want 1", sends.Load())
	}
}
