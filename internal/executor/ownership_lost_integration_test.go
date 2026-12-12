//go:build integration

package executor

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// Dispatch admission: after the lock file is lost, Run refuses before it
// reserves an attempt, and the adapter is never called.
func TestOwnershipLossRefusesDispatch(t *testing.T) {
	path, _ := releaseFixture(t, false)
	s := openRelease(t, path)
	var sends atomic.Int64
	adapter := callbackAdapter{execute: func(ctx context.Context, p effects.Prepared) effects.Candidate {
		sends.Add(1)
		return releaseAdapter{"applied"}.Execute(ctx, p)
	}}
	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20, Adapters: map[string]effects.Adapter{"model": adapter}})
	if !errors.Is(err, ErrOwnershipLost) {
		t.Fatalf("Run after loss: %v", err)
	}
	if n := sends.Load(); n != 0 {
		t.Fatalf("adapter called %d times after ownership loss", n)
	}
	if n := count(t, s, "adapter_attempts"); n != 0 {
		t.Fatalf("adapter_attempts=%d after ownership loss", n)
	}
}
