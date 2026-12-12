package executor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Two-owner witness for audit finding FR-20261205-2 (ALN-34). A child process
// owns the store, captures the worker's Authority, and is then frozen with
// SIGSTOP. While it is frozen the parent tries to become a second owner. The
// child is resumed and asked to commit, first with the Authority it captured
// before the stall ("held") and then with one reloaded from the store
// ("fresh").
//
// stalled-owner: the documented assumption holds (working flock, lock file in
// place). The parent's Open is refused with ErrLocked, the epoch cannot
// advance, and the resumed owner is not stale: its held Authority commits.
//
// unlinked-lock: the assumption is violated by unlinking the lock file while
// it is held. This is a retained counterexample, not a desired property. The
// parent opens a second owner and renews the epoch. The epoch fence rejects
// the child's held Authority value, but the child reloads the new epoch and
// its fresh commit lands, so two live owners have both committed. The ledger
// stays internally consistent (Replay passes) because SQLite serializes the
// writes; what is lost is the single-owner premise that dispatch quiescence
// and operator release (Phase 4E R1) rely on. technical-guide.md section 2.2
// states this limit. If ownership loss is ever detected, this case must
// change from "fresh commit lands" to a refusal.

const staleOwnerRun = "worker"

func staleOwnerProvision(t *testing.T) Provision {
	t.Helper()
	var code []Instruction
	for i := range 6 {
		code = append(code, Instruction{Op: "set", Dst: "step", A: Lit(Int(int64(i + 1)))})
	}
	code = append(code, Instruction{Op: "end", Outcome: "succeeded"})
	b, id, err := EncodeProgram(Program{Semantics: SemanticVersion, Code: code})
	if err != nil {
		t.Fatal(err)
	}
	return Provision{Programs: []Artifact{{ID: id, Semantics: SemanticVersion, Bytes: b}}, Subjects: []Subject{{ID: staleOwnerRun, Generation: 1, Owner: "owner", Revision: 1}}, Runs: []InitialRun{{ID: RunID{staleOwnerRun, 1}, ProgramID: id, Projection: Projection{Status: "open", Data: map[string]Value{"step": Int(0)}}}}}
}

func staleOwnerCommitResult(state RunState, err error) string {
	switch {
	case errors.Is(err, ErrStale):
		return "stale"
	case err != nil:
		return "error " + strings.ReplaceAll(err.Error(), "\n", " ")
	}
	return fmt.Sprintf("ok seq=%d epoch=%d", state.Sequence, state.Epoch)
}

// staleOwnerChild is the first owner. It answers one line per command.
func staleOwnerChild(path string) {
	ctx := context.Background()
	s, err := Open(ctx, path, DefaultLimits())
	if err != nil {
		fmt.Println("open-error", err)
		os.Exit(2)
	}
	run := RunID{staleOwnerRun, 1}
	held, err := s.Snapshot(ctx, run)
	if err != nil {
		fmt.Println("snapshot-error", err)
		os.Exit(2)
	}
	fmt.Printf("owner epoch=%d seq=%d\n", held.Epoch, held.Sequence)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch in.Text() {
		case "commit-held":
			fmt.Println(staleOwnerCommitResult(s.Commit(ctx, held.Authority(), "")))
		case "commit-fresh":
			fresh, err := s.Snapshot(ctx, run)
			if err != nil {
				fmt.Println("error", err)
				continue
			}
			fmt.Println(staleOwnerCommitResult(s.Commit(ctx, fresh.Authority(), "")))
		case "exit":
			if err := s.Close(); err != nil {
				fmt.Println("close-error", err)
				os.Exit(2)
			}
			fmt.Println("closed")
			os.Exit(0)
		}
	}
	os.Exit(3)
}

type staleOwnerProcess struct {
	t    *testing.T
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Scanner
	done bool
}

func startStaleOwner(t *testing.T, path string) *staleOwnerProcess {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStaleOwnerWitness$")
	cmd.Env = append(os.Environ(), "ALAN_STALE_OWNER_CHILD="+path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &staleOwnerProcess{t: t, cmd: cmd, in: in, out: bufio.NewScanner(out)}
	t.Cleanup(func() {
		if !p.done {
			_ = cmd.Process.Signal(syscall.SIGCONT)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if got := p.line(); got != "owner epoch=2 seq=0" {
		t.Fatalf("child did not become owner: %q", got)
	}
	return p
}

func (p *staleOwnerProcess) line() string {
	p.t.Helper()
	if !p.out.Scan() {
		p.t.Fatalf("child output ended: %v", p.out.Err())
	}
	return p.out.Text()
}

func (p *staleOwnerProcess) ask(command string) string {
	p.t.Helper()
	if _, err := fmt.Fprintln(p.in, command); err != nil {
		p.t.Fatal(err)
	}
	return p.line()
}

func (p *staleOwnerProcess) signal(sig syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatal(err)
	}
}

func (p *staleOwnerProcess) exit() {
	p.t.Helper()
	if got := p.ask("exit"); got != "closed" {
		p.t.Fatalf("child close: %q", got)
	}
	if err := p.cmd.Wait(); err != nil {
		p.t.Fatal(err)
	}
	p.done = true
}

func staleOwnerEpoch(t *testing.T, path string) (epoch, sequence int64) {
	t.Helper()
	report, err := Replay(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(report.Runs) != 1 {
		t.Fatalf("runs: %+v", report.Runs)
	}
	return report.Runs[0].Epoch, report.Runs[0].Sequence
}

func TestStaleOwnerWitness(t *testing.T) {
	if path := os.Getenv("ALAN_STALE_OWNER_CHILD"); path != "" {
		staleOwnerChild(path)
		return
	}
	setup := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "owners.sqlite")
		s, err := Create(t.Context(), path, staleOwnerProvision(t), DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("stalled-owner", func(t *testing.T) {
		path := setup(t)
		child := startStaleOwner(t, path)
		child.signal(syscall.SIGSTOP)
		// The frozen owner still holds its flock. However long it stays
		// frozen, no second owner can renew the epoch.
		for range 3 {
			if s, err := Open(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrLocked) {
				if s != nil {
					_ = s.Close()
				}
				t.Fatalf("second owner while the first is frozen: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if epoch, seq := staleOwnerEpoch(t, path); epoch != 2 || seq != 0 {
			t.Fatalf("epoch/sequence moved while the owner was frozen: %d/%d", epoch, seq)
		}
		child.signal(syscall.SIGCONT)
		// A stall alone does not make an owner stale.
		if got := child.ask("commit-held"); got != "ok seq=1 epoch=2" {
			t.Fatalf("resumed owner's held authority: %q", got)
		}
		child.exit()
		next, err := Open(t.Context(), path, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		defer next.Close()
		state, err := next.Snapshot(t.Context(), RunID{staleOwnerRun, 1})
		if err != nil || state.Epoch != 3 || state.Sequence != 1 {
			t.Fatalf("successor after a clean handover: %+v %v", state, err)
		}
	})

	t.Run("unlinked-lock", func(t *testing.T) {
		path := setup(t)
		child := startStaleOwner(t, path)
		child.signal(syscall.SIGSTOP)
		if err := os.Remove(path + ".lock"); err != nil {
			t.Fatal(err)
		}
		second, err := Open(t.Context(), path, DefaultLimits())
		if err != nil {
			t.Fatalf("expected the counterexample's second owner to open: %v", err)
		}
		defer second.Close()
		mine, err := second.Snapshot(t.Context(), RunID{staleOwnerRun, 1})
		if err != nil || mine.Epoch != 3 {
			t.Fatalf("second owner did not renew the epoch: %+v %v", mine, err)
		}
		if got, err := second.Commit(t.Context(), mine.Authority(), ""); err != nil || got.Sequence != 1 {
			t.Fatalf("second owner commit: %+v %v", got, err)
		}
		child.signal(syscall.SIGCONT)
		// The fence on the Authority value holds.
		if got := child.ask("commit-held"); got != "stale" {
			t.Fatalf("stale owner's held authority: %q", got)
		}
		// Counterexample: the live stale owner reloads the renewed epoch and commits.
		if got := child.ask("commit-fresh"); got != "ok seq=2 epoch=3" {
			t.Fatalf("FR-20261205-2 witness changed (stale owner's reloaded commit): %q; if ownership loss is now detected, update this case and the guide", got)
		}
		if got, err := second.Commit(t.Context(), mine.Authority(), ""); !errors.Is(err, ErrStale) {
			t.Fatalf("second owner's earlier authority after the interleaved commit: %+v %v", got, err)
		}
		child.exit()
		if epoch, seq := staleOwnerEpoch(t, path); epoch != 3 || seq != 2 {
			t.Fatalf("after two owners: epoch/sequence %d/%d", epoch, seq)
		}
	})
}
