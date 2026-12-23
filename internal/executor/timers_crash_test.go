package executor

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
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
			killChildAt(t, tc.phase, path)

			f := &timedFixture{T: t, clock: &testClock{now: 1400}, path: path}
			f.ctx = f.clock.context(t.Context())
			err := f.replay()
			if err != nil {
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

// killChildAt runs the calling test in a child process, which stops when it
// reaches phase, and kills it there.
func killChildAt(t *testing.T, phase, path string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()[:strings.Index(t.Name(), "/")]+"$")
	cmd.Env = append(os.Environ(), "ALAN_TIMER_PHASE="+phase, "ALAN_TIMER_STORE="+path)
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
	if err != nil || strings.TrimSpace(line) != phase {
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
}

// childPauses reports that the child has reached phase and waits to be killed.
func childPauses(phase string) int {
	os.Stdout.WriteString(phase + "\n")
	for {
		time.Sleep(time.Hour)
	}
}

// pauseOn makes the child pause inside the transaction that inserts into table.
func (f *timedFixture) pauseOn(table, phase string) {
	f.Helper()
	pause := func() int { return childPauses(phase) }
	if err := f.s.conn.Raw(func(c any) error { return c.(*sqlite3.SQLiteConn).RegisterFunc("pause", pause, false) }); err != nil {
		f.Fatal(err)
	}
	execAny(f.T, f.s, "CREATE TEMP TRIGGER pause_here AFTER INSERT ON "+table+" BEGIN SELECT pause(); END")
}

func killTimerChild(t *testing.T, phase, path string) {
	var p Provision
	addTimed(t, &p, "r", oneQuestion(500))
	p.Permissions = []Permission{{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: "work"}}
	f := &timedFixture{T: t, clock: &testClock{now: 1000}, path: path}
	f.ctx = f.clock.context(t.Context())
	var err error
	if f.s, err = Create(f.ctx, path, p, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if phase == "wait staged" {
		f.pauseOn("timed_waits", phase)
	}
	f.run(RunOptions{})
	if phase == "wait committed" {
		childPauses(phase)
	}
	f.clock.now = 1500
	if phase == "firing staged" {
		f.pauseOn("observation_readings", phase)
	}
	f.answer("late", 1)
	childPauses(phase)
}

// SIGKILL at each step of a call with a deadline (03-call-deadlines-design
// §4.6). The parent reopens the store and says what the run is told, and
// whether the call can still be sent.
func TestSIGKILLCallDeadline(t *testing.T) {
	if phase := os.Getenv("ALAN_TIMER_PHASE"); phase != "" {
		killCallChild(t, phase, os.Getenv("ALAN_TIMER_STORE"))
		return
	}
	answered, sent, unsent := "answered", "sent", "not sent"
	for _, tc := range []struct {
		phase string
		now   int64 // when the store is opened again
		want  string
		calls int // that the new process makes
	}{
		{"waiting", 1400, answered, 1},
		{"waiting", 1500, unsent, 0},
		{"gate staged", 1400, answered, 1},
		{"gate committed", 1400, sent, 0},
		{"result staged", 1400, sent, 0},
		{"result committed", 1400, answered, 0},
		{"result committed", 1600, answered, 0},
		{"withdrawal staged", 1400, answered, 1},
		{"withdrawal committed", 1400, unsent, 0},
		{"timeout of a sent call committed", 1400, sent, 0},
	} {
		t.Run(fmt.Sprintf("%s then %d", tc.phase, tc.now), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "calls.sqlite")
			killChildAt(t, tc.phase, path)
			f := &timedFixture{T: t, clock: &testClock{now: tc.now}, path: path}
			f.ctx = f.clock.context(t.Context())
			f.valid()
			var err error
			if f.s, err = Open(f.ctx, path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
			defer func() { f.s.Close() }()
			calls := &countingAdapter{releaseAdapter: releaseAdapter{"validated"}}
			options := RunOptions{MaxSteps: 50, MaxDispatch: 50, Adapters: map[string]effects.Adapter{"model": calls}}
			if r := f.run(options); !r.NextDeadline.IsZero() {
				f.clock.now = r.NextDeadline.UnixMilli()
				f.run(options)
			}
			p := current(t, f.s, "r").Projection
			got := answered
			if told, ok := p.Data["sent.a"]; ok && told.Flag {
				got = sent
			} else if ok {
				got = unsent
			}
			if p.Status != "succeeded" || got != tc.want || int(calls.n.Load()) != tc.calls {
				t.Fatalf("%s, %s, %d calls; want %s, %d", p.Status, got, calls.n.Load(), tc.want, tc.calls)
			}
			f.valid()
		})
	}
}

type countingAdapter struct {
	releaseAdapter
	n atomic.Int32
}

func (a *countingAdapter) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	a.n.Add(1)
	return a.releaseAdapter.Execute(ctx, p)
}

func killCallChild(t *testing.T, phase, path string) {
	f := &timedFixture{T: t, clock: &testClock{now: 1000}, path: path}
	f.ctx = f.clock.context(t.Context())
	var err error
	if f.s, err = Create(f.ctx, path, callProvision(t, oneCall()), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	f.commit(2)
	send := func() adapterCompletion { return gateWith(t, f.ctx, f.s, callID, "validated") }
	switch phase {
	case "gate staged":
		f.pauseOn("gate_readings", phase)
		send()
	case "gate committed":
		send()
	case "result staged", "result committed":
		c := send()
		if phase == "result staged" {
			f.pauseOn("adapter_results", phase)
		}
		// Only the commit that records the result: settling is another call.
		if _, err = f.s.recordAdapterResult(f.ctx, c.attempt, c.candidate); err != nil {
			t.Fatal(err)
		}
	case "withdrawal staged", "withdrawal committed":
		f.clock.now = 1500
		if phase == "withdrawal staged" {
			f.pauseOn("withdrawn_calls", phase)
		}
		f.refusedToSend(releaseAdapter{"validated"})
	case "timeout of a sent call committed":
		send()
		f.clock.now = 1500
		if _, _, err = f.s.fireDue(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	childPauses(phase)
}
