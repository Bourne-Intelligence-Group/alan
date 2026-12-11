package executor

// Executable witnesses for the Phase 4G blocked-run query (ALN-65). The model
// rows D1-D5 are in research/supervisedwait/detect_test.go.

import (
	"errors"
	"testing"
)

func qSend(to, obligation string) Instruction {
	return Instruction{Op: "emit", Effect: &Effect{Kind: "message", Target: Lit(Text(to)), Generation: Lit(Int(1)), Obligation: Lit(Text(obligation)), Payload: map[string]Operand{}}}
}
func qRecv(from, obligation string) Instruction {
	return Instruction{Op: "receive", Match: &Match{Kind: "message", Provenance: "ordinary-message", Source: Lit(Text(from)), Generation: Lit(Int(1)), Obligation: Lit(Text(obligation)), Operation: Lit(Text(""))}}
}
func qEnd(outcome string) Instruction { return Instruction{Op: "end", Outcome: outcome} }
func qRetry(target string) Instruction {
	return Instruction{Op: "emit", Effect: &Effect{Kind: "lifecycle", Target: Lit(Text(target)), Generation: Lit(Int(1)), Obligation: Lit(Text("supervise")), Payload: map[string]Operand{"operation": Lit(Text("Retry")), "revision": Lit(Int(1))}}}
}
func qAwaitTerminal(of string) Instruction {
	return Instruction{Op: "receive", Match: &Match{Kind: "terminal", Provenance: "runtime-terminal", Source: Lit(Text(of)), Generation: Lit(Int(1)), Obligation: Lit(Text("done")), Operation: Lit(Text(""))}}
}

type qProgram struct {
	subject string
	code    []Instruction
}

func blockedStore(t *testing.T, programs []qProgram, sends ...[3]string) (*Store, string) {
	t.Helper()
	p := Provision{}
	for _, q := range programs {
		addProgram(t, &p, q.subject, q.code, map[string]Value{})
	}
	for _, s := range sends {
		p.Permissions = append(p.Permissions, Permission{Kind: "message", Source: s[0], Target: s[1], Operation: "message", Revision: 1, Obligation: s[2]})
	}
	return messageStore(t, p)
}

func blockedRuns(t *testing.T, path string) map[string]BlockedRun {
	t.Helper()
	r, err := BlockedRuns(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]BlockedRun{}
	for _, b := range r.Blocked {
		out[b.Run.Subject] = b
	}
	return out
}

func runAll(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 100, MaxDispatch: 100}); err != nil {
		t.Fatal(err)
	}
}

// The reciprocal serial wait (alan TestReciprocalSerialWaitStaysOpen): each
// peer sends a question and waits for an answer without serving the other's
// question. Both are reported, each with a chain that returns to itself.
func TestBlockedRunsReportsReciprocalSerialWait(t *testing.T) {
	s, path := blockedStore(t, []qProgram{
		{"A", []Instruction{qSend("B", "q"), qRecv("B", "a"), qEnd("succeeded")}},
		{"B", []Instruction{qSend("A", "q"), qRecv("A", "a"), qEnd("succeeded")}},
	}, [3]string{"A", "B", "q"}, [3]string{"B", "A", "q"}, [3]string{"A", "B", "a"}, [3]string{"B", "A", "a"})
	if got := blockedRuns(t, path); len(got) != 0 {
		t.Fatalf("fresh store reported %+v", got)
	}
	runAll(t, s)
	got := blockedRuns(t, path)
	if len(got) != 2 {
		t.Fatalf("blocked %+v", got)
	}
	a := got["A"]
	if a.Wait != "message" || a.Source != "B" || a.Obligation != "a" || a.PC != 1 || len(a.Chain) != 1 || a.Chain[0].Run != (RunID{"B", 1}) || !a.Chain[0].Blocked {
		t.Fatalf("A %+v", a)
	}
}

// A server that answers is never reported, at any point of the run.
func TestBlockedRunsDoesNotReportServedRequest(t *testing.T) {
	s, path := blockedStore(t, []qProgram{
		{"A", []Instruction{qSend("B", "q"), qRecv("B", "a"), qEnd("succeeded")}},
		{"B", []Instruction{qRecv("A", "q"), qSend("A", "a"), qEnd("succeeded")}},
	}, [3]string{"A", "B", "q"}, [3]string{"B", "A", "a"})
	for step := 0; step < 4; step++ {
		if got := blockedRuns(t, path); len(got) != 0 {
			t.Fatalf("step %d reported %+v", step, got)
		}
		if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 1, MaxDispatch: 100}); err != nil && !errors.Is(err, ErrLimit) {
			t.Fatal(err)
		}
	}
}

// Model row D3: B sends one q and fails, and A waits for a second q. While a
// supervisor may still retry B, whose new generation sends A another q, A is
// not reported. Without the supervisor A is reported, with B in its chain.
func TestBlockedRunsRevivalByRetryIsNotReported(t *testing.T) {
	for _, supervised := range []bool{true, false} {
		programs := []qProgram{
			{"A", []Instruction{qRecv("B", "q"), qRecv("B", "q"), qEnd("succeeded")}},
			{"B", []Instruction{qSend("A", "q"), qEnd("failed")}},
		}
		if supervised {
			programs = append(programs, qProgram{"S", []Instruction{qRetry("B"), qEnd("succeeded")}})
		}
		s, path := blockedStore(t, programs, [3]string{"B", "A", "q"})
		send, err := s.Commit(t.Context(), current(t, s, "B").Authority(), "")
		if err != nil {
			t.Fatal(err)
		}
		_ = send
		if _, err = s.AuthorizeIntent(t.Context(), `["B",1,1,0]`); err != nil {
			t.Fatal(err)
		}
		r, err := s.DeliverMessage(t.Context(), `["B",1,1,0]`, "t1")
		if err != nil || !r.Accepted {
			t.Fatalf("delivery %+v %v", r, err)
		}
		if _, err = s.Commit(t.Context(), current(t, s, "A").Authority(), r.ObservationID); err != nil {
			t.Fatal(err)
		}
		if b, err := s.Commit(t.Context(), current(t, s, "B").Authority(), ""); err != nil || b.Projection.Status != "failed" {
			t.Fatalf("B %+v %v", b.Projection, err)
		}
		got := blockedRuns(t, path)
		if supervised && len(got) != 0 {
			t.Fatalf("revivable peer's waiter reported: %+v", got)
		}
		if !supervised {
			a, ok := got["A"]
			if len(got) != 1 || !ok || len(a.Chain) != 1 || a.Chain[0].Status != "failed" || a.Chain[0].Blocked {
				t.Fatalf("unsupervised %+v", got)
			}
		}
	}
}

// Model row D4: a send behind a terminal step does not count. Position and
// count both matter: one q cannot satisfy two receives.
func TestBlockedRunsCountsPositionAndNumber(t *testing.T) {
	_, path := blockedStore(t, []qProgram{
		{"A", []Instruction{qRecv("B", "q"), qEnd("succeeded")}},
		{"B", []Instruction{qEnd("failed"), qSend("A", "q")}},
	}, [3]string{"B", "A", "q"})
	if got := blockedRuns(t, path); len(got) != 1 || got["A"].Source != "B" {
		t.Fatalf("send behind fail counted: %+v", got)
	}
	s, path := blockedStore(t, []qProgram{
		{"A", []Instruction{qRecv("B", "q"), qRecv("B", "q"), qEnd("succeeded")}},
		{"B", []Instruction{qSend("A", "q"), qEnd("succeeded")}},
	}, [3]string{"B", "A", "q"})
	if got := blockedRuns(t, path); len(got) != 0 {
		t.Fatalf("A can still take one step: %+v", got)
	}
	runAll(t, s)
	if got := blockedRuns(t, path); len(got) != 1 || got["A"].PC != 1 {
		t.Fatalf("second receive: %+v", got)
	}
}

// A message permission is required: a send that would be refused does not
// make its receiver live.
func TestBlockedRunsIgnoresUnpermittedSends(t *testing.T) {
	_, path := blockedStore(t, []qProgram{
		{"A", []Instruction{qRecv("B", "q"), qEnd("succeeded")}},
		{"B", []Instruction{qSend("A", "q"), qEnd("succeeded")}},
	})
	if got := blockedRuns(t, path); len(got) != 1 {
		t.Fatalf("unpermitted send counted: %+v", got)
	}
}

// A supervisor that awaits a worker's terminal outcome while the worker waits
// for the supervisor's message: both are reported.
func TestBlockedRunsReportsSupervisorWorkerWait(t *testing.T) {
	_, path := blockedStore(t, []qProgram{
		{"S", []Instruction{qAwaitTerminal("W"), qSend("W", "go"), qEnd("succeeded")}},
		{"W", []Instruction{qRecv("S", "go"), qEnd("succeeded")}},
	}, [3]string{"S", "W", "go"})
	got := blockedRuns(t, path)
	if len(got) != 2 || got["S"].Wait != "terminal" || got["W"].Wait != "message" {
		t.Fatalf("blocked %+v", got)
	}
}

// Effects, local input and a peer that can still step keep a run live.
func TestBlockedRunsOpenInputsAreLive(t *testing.T) {
	_, path := blockedStore(t, []qProgram{
		{"A", inputProgram()},
		{"B", []Instruction{qRecv("C", "q"), qEnd("succeeded")}},
		{"C", []Instruction{{Op: "receive", Match: &Match{Kind: "adapter", Provenance: "runtime-adapter", Source: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Operation: Lit(Text("x"))}}, qSend("B", "q"), qEnd("succeeded")}},
	}, [3]string{"C", "B", "q"})
	if got := blockedRuns(t, path); len(got) != 0 {
		t.Fatalf("reported %+v", got)
	}
}

// Every pair of straight-line scripts of at most two instructions drawn from
// send(q), send(a), recv(q), recv(a) and fail, run on the executor one step
// at a time. Soundness: a run reported at any cut never steps again.
// Completeness (B3, straight-line, no supervisor, no effects): once the
// runner is quiescent, every open run is reported.
func TestBlockedRunsStraightLineFamily(t *testing.T) {
	if testing.Short() {
		t.Skip("exhaustive family")
	}
	ops := []func(peer string) Instruction{
		func(p string) Instruction { return qSend(p, "q") },
		func(p string) Instruction { return qSend(p, "a") },
		func(p string) Instruction { return qRecv(p, "q") },
		func(p string) Instruction { return qRecv(p, "a") },
		func(string) Instruction { return qEnd("failed") },
	}
	var scripts [][]int
	scripts = append(scripts, nil)
	for i := range ops {
		scripts = append(scripts, []int{i})
		for j := range ops {
			scripts = append(scripts, []int{i, j})
		}
	}
	build := func(script []int, peer string) []Instruction {
		var code []Instruction
		for _, i := range script {
			code = append(code, ops[i](peer))
		}
		return append(code, qEnd("succeeded"))
	}
	perms := [][3]string{{"A", "B", "q"}, {"A", "B", "a"}, {"B", "A", "q"}, {"B", "A", "a"}}
	scenarios, reports := 0, 0
	for _, a := range scripts {
		for _, b := range scripts {
			scenarios++
			s, path := blockedStore(t, []qProgram{{"A", build(a, "B")}, {"B", build(b, "A")}}, perms...)
			reported := map[RunID]int{}
			for step := 0; step < 12; step++ {
				for _, r := range blockedRuns(t, path) {
					reported[r.Run] = r.PC
				}
				report, err := s.Run(t.Context(), RunOptions{MaxSteps: 1, MaxDispatch: 100})
				if err != nil && !errors.Is(err, ErrLimit) {
					t.Fatal(err)
				}
				if err == nil && report.Quiescent {
					break
				}
			}
			final := blockedRuns(t, path)
			for _, subject := range []string{"A", "B"} {
				run := current(t, s, subject)
				_, blocked := final[subject]
				if run.Projection.Status == "open" != blocked {
					t.Fatalf("A=%v B=%v: %s open=%v reported=%v", a, b, subject, run.Projection.Status == "open", blocked)
				}
				if pc, ok := reported[run.ID]; ok && (run.Projection.Status != "open" || run.Projection.PC != pc) {
					t.Fatalf("A=%v B=%v: %s reported at pc %d but later reached %s pc %d", a, b, subject, pc, run.Projection.Status, run.Projection.PC)
				}
			}
			reports += len(reported)
		}
	}
	t.Logf("%d scenarios, %d runs reported at some cut, no false report, no miss at quiescence", scenarios, reports)
}
