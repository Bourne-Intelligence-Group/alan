package executor

// ALN-77 (fix for FR-20261205-2): an owner whose lock file was unlinked or
// replaced while held refuses every later write with ErrOwnershipLost. The
// two-process case is the unlinked-lock witness in stale_owner_test.go.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func ownershipStore(t *testing.T) (string, *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "owner.sqlite")
	s, err := Create(t.Context(), path, staleOwnerProvision(t), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return path, s
}

func TestOwnershipLossRefusesCommit(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, lock string){
		"unlinked": func(t *testing.T, lock string) {
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
		},
		"replaced": func(t *testing.T, lock string) {
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(lock, nil, 0600); err != nil {
				t.Fatal(err)
			}
		},
		"renamed-over": func(t *testing.T, lock string) {
			other := lock + ".other"
			if err := os.WriteFile(other, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(other, lock); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, s := ownershipStore(t)
			run := RunID{staleOwnerRun, 1}
			state, err := s.Snapshot(t.Context(), run)
			if err != nil {
				t.Fatal(err)
			}
			if state, err = s.Commit(t.Context(), state.Authority(), ""); err != nil || state.Sequence != 1 {
				t.Fatalf("commit while the lock is in place: %+v %v", state, err)
			}
			lose(t, path+".lock")
			if _, err = s.Commit(t.Context(), state.Authority(), ""); !errors.Is(err, ErrOwnershipLost) {
				t.Fatalf("commit after the lock file changed: %v", err)
			}
			// Sticky: a later write is refused too, and nothing landed.
			if _, err = s.Commit(t.Context(), state.Authority(), ""); !errors.Is(err, ErrOwnershipLost) {
				t.Fatalf("second commit after loss: %v", err)
			}
			if _, err = s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 1, MaxInFlight: 1}); !errors.Is(err, ErrOwnershipLost) {
				t.Fatalf("Run after loss: %v", err)
			}
			if got, err := s.Snapshot(t.Context(), run); err != nil || got.Sequence != 1 {
				t.Fatalf("state after refused commits: %+v %v", got, err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			if _, seq := staleOwnerEpoch(t, path); seq != 1 {
				t.Fatalf("retained sequence %d, want 1", seq)
			}
		})
	}
}

// A lock that stays in place is not reported lost, across many commits.
func TestOwnershipCheckKeepsIntactLock(t *testing.T) {
	_, s := ownershipStore(t)
	report, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 1, MaxInFlight: 1})
	if err != nil {
		t.Fatalf("Run with the lock in place: %+v %v", report, err)
	}
	if got, err := s.Snapshot(t.Context(), RunID{staleOwnerRun, 1}); err != nil || got.Sequence != 7 {
		t.Fatalf("run did not finish: %+v %v", got, err)
	}
}
