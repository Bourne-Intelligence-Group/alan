package executor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// The child drops RLIMIT_FSIZE to zero so the kernel refuses every write that
// would extend a regular file. Unlike a RAISE(ABORT) trigger this fails
// SQLite's own WAL write, the physical path behind "partial SQLite writes".
// The child then exits without Close, as a process that hit a full disk would.
func physicalWriteFaultChild(path, mode string) {
	signal.Ignore(syscall.SIGXFSZ)
	starve := func() {
		var limit syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			fmt.Println("getrlimit:", err)
			os.Exit(2)
		}
		limit.Cur = 0
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			fmt.Println("setrlimit:", err)
			os.Exit(2)
		}
	}
	ctx := context.Background()
	if mode == "open" {
		starve()
	}
	s, err := Open(ctx, path, DefaultLimits())
	if mode == "open" {
		if err == nil {
			fmt.Println("FAULT-MISSED: Open renewed epochs without being able to write")
			os.Exit(1)
		}
		fmt.Println("FAULTED:", err)
		os.Exit(0)
	}
	if err != nil {
		fmt.Println("open:", err)
		os.Exit(2)
	}
	run, err := s.Snapshot(ctx, RunID{"worker", 42})
	if err != nil {
		fmt.Println("snapshot:", err)
		os.Exit(2)
	}
	starve()
	if _, err = s.Commit(ctx, run.Authority(), ""); err == nil {
		fmt.Println("FAULT-MISSED: Commit acknowledged a write the kernel refused")
		os.Exit(1)
	}
	fmt.Println("FAULTED:", err)
	os.Exit(0)
}

// A physical write failure at the commit boundary, or at the epoch renewal in
// Open, must leave the committed prefix and epochs intact for the next owner.
func TestPhysicalWriteFailurePreservesCommittedPrefix(t *testing.T) {
	if path := os.Getenv("ALAN_FSIZE_CHILD"); path != "" {
		physicalWriteFaultChild(path, os.Getenv("ALAN_FSIZE_MODE"))
		return
	}
	for _, mode := range []string{"commit", "open"} {
		t.Run(mode, func(t *testing.T) {
			s, path := newStore(t, false)
			if _, err := s.Commit(t.Context(), state(t, s).Authority(), ""); err != nil {
				t.Fatal(err)
			}
			before := state(t, s)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			child := exec.Command(os.Args[0], "-test.run=^TestPhysicalWriteFailurePreservesCommittedPrefix$")
			child.Env = append(os.Environ(), "ALAN_FSIZE_CHILD="+path, "ALAN_FSIZE_MODE="+mode)
			out, err := child.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "FAULTED:") {
				t.Fatalf("child did not hit the physical write fault: %s %v", out, err)
			}
			t.Logf("child: %s", strings.TrimSpace(string(out)))
			report, err := Replay(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatalf("replay after physical write failure: %v", err)
			}
			if report.HistoryCount != 1 || len(report.Runs) != 1 || report.Runs[0].Sequence != before.Sequence {
				t.Fatalf("committed prefix changed: %+v", report)
			}
			// commit mode: the child's successful Open renewed once before the
			// fault. open mode: the failed renewal must not have advanced it.
			wantEpoch := before.Epoch
			if mode == "commit" {
				wantEpoch++
			}
			if report.Runs[0].Epoch != wantEpoch {
				t.Fatalf("epoch after fault: got %d want %d", report.Runs[0].Epoch, wantEpoch)
			}
			reopened, err := Open(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatalf("recovery after physical write failure: %v", err)
			}
			defer reopened.Close()
			after := state(t, reopened)
			if after.Sequence != before.Sequence || after.Epoch != wantEpoch+1 || !reflect.DeepEqual(before.Projection, after.Projection) {
				t.Fatalf("recovered state: before=%+v after=%+v", before, after)
			}
			if next, err := reopened.Commit(t.Context(), after.Authority(), ""); err != nil || next.Sequence != before.Sequence+1 {
				t.Fatalf("commit after recovery: %+v %v", next, err)
			}
		})
	}
}
