package executor

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

// SIGKILL around the two commits that carry a timer (R1 and R2): the deadline
// and the firing are each absent or final, never half there, and a late answer
// shares the fate of the firing it brings.
func TestSIGKILLTimerCommits(t *testing.T) {
	if phase := os.Getenv("ALAN_TIMER_PHASE"); phase != "" {
		killTimerChild(t, phase, os.Getenv("ALAN_TIMER_STORE"))
		return
	}
	for _, tc := range []struct {
		phase             string
		deadlines         []int64
		firings, admitted int
	}{
		{"wait staged", nil, 0, 0},
		{"wait committed", []int64{1500}, 0, 0},
		{"firing staged", []int64{1500}, 0, 0},
		{"firing committed", []int64{1500}, 1, 1},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "timed.sqlite")
			cmd := exec.Command(os.Args[0], "-test.run=^TestSIGKILLTimerCommits$")
			cmd.Env = append(os.Environ(), "ALAN_TIMER_PHASE="+tc.phase, "ALAN_TIMER_STORE="+path)
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			watchdog := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
			line, err := bufio.NewReader(pipe).ReadString('\n')
			watchdog.Stop()
			if err != nil || strings.TrimSpace(line) != tc.phase {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("child said %q: %v", line, err)
			}
			if err = cmd.Process.Signal(syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if err = cmd.Wait(); err == nil {
				t.Fatal("child exited normally")
			}

			f := &timedFixture{T: t, clock: &testClock{now: 1400}, path: path}
			f.ctx = f.clock.context(t.Context())
			if err = f.replay(); err != nil {
				t.Fatal(err)
			}
			if f.s, err = Open(f.ctx, path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
			defer func() { f.s.Close() }()
			if got := f.deadlines(); !slices.Equal(got, tc.deadlines) || f.firings() != tc.firings || count(t, f.s, "admissions") != tc.admitted {
				t.Fatalf("deadlines %v, %d firings, %d admissions", got, f.firings(), count(t, f.s, "admissions"))
			}
			// The clock was set back below the deadline. Only a retained
			// firing may end the wait now.
			f.run(RunOptions{})
			if open := current(t, f.s, "r").Projection.Status == "open"; open == (tc.firings == 1) {
				t.Fatalf("open=%v with %d firings", open, tc.firings)
			}
			f.valid()
		})
	}
}

func killTimerChild(t *testing.T, phase, path string) {
	pause := func() int {
		os.Stdout.WriteString(phase + "\n")
		for {
			time.Sleep(time.Hour)
		}
	}
	var p Provision
	addTimed(t, &p, "r", oneQuestion(500))
	p.Permissions = []Permission{{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: "work"}}
	f := &timedFixture{T: t, clock: &testClock{now: 1000}, path: path}
	f.ctx = f.clock.context(t.Context())
	var err error
	if f.s, err = Create(f.ctx, path, p, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	pauseOn := func(event string) {
		if err := f.s.conn.Raw(func(c any) error { return c.(*sqlite3.SQLiteConn).RegisterFunc("pause", pause, false) }); err != nil {
			t.Fatal(err)
		}
		execAny(t, f.s, "CREATE TEMP TRIGGER pause_here AFTER INSERT ON "+event+" BEGIN SELECT pause(); END")
	}
	if phase == "wait staged" {
		pauseOn("timed_waits")
	}
	f.run(RunOptions{})
	if phase == "wait committed" {
		pause()
	}
	f.clock.now = 1500
	if phase == "firing staged" {
		pauseOn("observation_readings")
	}
	f.answer("late", 1)
	pause()
}
