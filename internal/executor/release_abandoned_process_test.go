//go:build integration

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// Cross-process witness for FR-20261212-1's fix (08ad51c), added by the
// 2026-12-13 synthesis check: TestAbandonedCallBlocksLaterOwnerUntilItReturns
// opens the later owner in the same process. Here a child process abandons a
// call that never returns and stays alive. Another process must not become an
// owner, so cannot release the operation, until the child exits; after
// SIGKILL it opens and releases.
func TestAbandonedCallHoldsLockAcrossProcesses(t *testing.T) {
	if os.Getenv("ALAN_ABANDON_CHILD_STORE") != "" {
		adapterAbandonGrace = 20 * time.Millisecond
		s := openRelease(t, os.Getenv("ALAN_ABANDON_CHILD_STORE"))
		stuck := callbackAdapter{execute: func(_ context.Context, p effects.Prepared) effects.Candidate {
			select {} // never returns, never sends
		}}
		_, err := s.Run(context.Background(), RunOptions{MaxSteps: 20, MaxDispatch: 20, ExternalTimeout: 10 * time.Millisecond, Adapters: map[string]effects.Adapter{"model": stuck}})
		cerr := s.Close()
		if werr := os.WriteFile(os.Getenv("ALAN_ABANDON_CHILD_STORE")+".ready", []byte(fmt.Sprintf("run=%v close=%v", err, cerr)), 0o644); werr != nil {
			t.Fatal(werr)
		}
		time.Sleep(time.Hour)
		return
	}
	path, id := releaseFixture(t, false)
	cmd := exec.Command(os.Args[0], "-test.run=^TestAbandonedCallHoldsLockAcrossProcesses$", "-test.count=1")
	cmd.Env = append(os.Environ(), "ALAN_ABANDON_CHILD_STORE="+path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	ready := path + ".ready"
	deadline := time.Now().Add(30 * time.Second)
	for {
		if b, err := os.ReadFile(ready); err == nil {
			t.Logf("child: %s", b)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never became ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, err := Open(t.Context(), path, DefaultLimits())
	t.Logf("parent Open while child's abandoned call is live: %v (ErrLocked=%v)", err, errors.Is(err, ErrLocked))
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("parent became an owner while the child's call could still send: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	later, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatalf("Open after child killed: %v", err)
	}
	defer later.Close()
	basis, err := later.UnknownBasis(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = later.ReleaseUnknown(t.Context(), basis, "operator")
	t.Logf("release after child killed: %v", err)
	if err != nil {
		t.Fatal(err)
	}
}
