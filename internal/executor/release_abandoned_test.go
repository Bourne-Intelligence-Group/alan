//go:build integration

package executor

// FR-20261212-1 (failure-recovery audit 2026-12-12, alan 1158a9c): an Execute
// that ignores cancellation is abandoned by Run and Close, but its goroutine
// can still send. Phase 4E R1 lets a later owner release the operation, and a
// later owner existed as soon as the store could be reopened. The fence is the
// store lock: the owner that abandoned a live call keeps it until the call
// returns or the process exits, so no later owner, and therefore no release,
// exists while a send of the operation can still start.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

func TestAbandonedCallBlocksLaterOwnerUntilItReturns(t *testing.T) {
	previous := adapterAbandonGrace
	adapterAbandonGrace = 50 * time.Millisecond
	t.Cleanup(func() { adapterAbandonGrace = previous })

	path, id := releaseFixture(t, false)
	unblock := make(chan struct{})
	var unblocked atomic.Bool
	t.Cleanup(func() {
		if !unblocked.Load() {
			close(unblock)
		}
	})
	var sends atomic.Int64
	sent := make(chan struct{})
	stuck := callbackAdapter{execute: func(_ context.Context, p effects.Prepared) effects.Candidate {
		<-unblock // ignores ctx
		sends.Add(1)
		close(sent)
		return releaseAdapter{"validated"}.Execute(context.Background(), p)
	}}

	s := openRelease(t, path) // epoch 2: gates and abandons the call
	_, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, ExternalTimeout: 20 * time.Millisecond, Adapters: map[string]effects.Adapter{"model": stuck}})
	if !errors.Is(err, ErrAdapterAbandoned) {
		t.Fatalf("first Run: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The abandoned call can still send, so no later owner may exist.
	later, err := Open(t.Context(), path, DefaultLimits())
	if err == nil {
		basis, berr := later.UnknownBasis(t.Context(), id)
		var rerr error
		if berr == nil {
			_, rerr = later.ReleaseUnknown(t.Context(), basis, "operator")
		}
		later.Close()
		t.Fatalf("a later owner opened while the abandoned call could still send (basis err=%v, release err=%v): Phase 4E R1 / M4 dispatch after release", berr, rerr)
	}
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("Open while abandoned call live: %v", err)
	}
	if _, err = Inspect(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("Inspect must still read the store: %v", err)
	}

	// Once the call has returned (here, after its one send), the lock is
	// dropped and the next owner may release the still-unknown operation.
	unblocked.Store(true)
	close(unblock)
	<-sent
	deadline := time.Now().Add(10 * time.Second)
	for {
		later, err = Open(t.Context(), path, DefaultLimits())
		if err == nil {
			break
		}
		if !errors.Is(err, ErrLocked) || time.Now().After(deadline) {
			t.Fatalf("Open after the abandoned call returned: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer later.Close()
	basis, err := later.UnknownBasis(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = later.ReleaseUnknown(t.Context(), basis, "operator"); err != nil {
		t.Fatalf("release after the call ended: %v", err)
	}
	if n := sends.Load(); n != 1 {
		t.Fatalf("sends=%d, want exactly the one send that preceded the release", n)
	}
}
