package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	"github.com/Bourne-Intelligence-Group/alan/observe"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

// testClock is a wall clock that a test sets by hand.
type testClock struct{ now int64 }

func (c *testClock) context(ctx context.Context) context.Context {
	return storeclock.With(withAdmissionOrderForTest(ctx), func() int64 { return c.now })
}

// timedArtifact encodes code with the author metadata its receives need.
func timedArtifact(t *testing.T, code []Instruction) Artifact {
	t.Helper()
	p := timedProgram(t, code)
	b, id, err := EncodeProgram(p)
	if err != nil {
		t.Fatal(err)
	}
	return Artifact{ID: id, Semantics: TimedSemanticVersion, Bytes: b}
}

func timedProgram(t *testing.T, code []Instruction) Program {
	t.Helper()
	retain := func(r recordschema.Record) recordschema.Retained {
		out, err := r.Retain()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	empty := retain(recordschema.Record{})
	m := &ProgramMetadata{Compiler: TimedCompilerVersion, Inputs: empty, Outputs: empty, Positions: make([]string, len(code)), Receives: map[int]recordschema.Retained{}, Ports: map[string]PortDeclaration{}}
	for pc, in := range code {
		if in.Op != "receive" {
			continue
		}
		record := empty
		if in.Match.Kind != timerKind {
			record = retain(recordschema.Record{"question": {Kind: "int"}, "text": {Kind: "string", MaxBytes: 64}})
			m.Ports["port"] = PortDeclaration{Peer: in.Match.Source.Literal.Text, Obligation: in.Match.Obligation.Literal.Text, Local: in.Match.Kind == "input", Send: empty, Receive: record, ReceiveUsed: true}
		}
		m.Receives[pc] = record
	}
	return Program{Semantics: TimedSemanticVersion, Code: code, Author: m}
}

func addTimed(t *testing.T, p *Provision, subject string, code []Instruction) {
	t.Helper()
	a := timedArtifact(t, code)
	p.Programs = append(p.Programs, a)
	p.Subjects = append(p.Subjects, Subject{ID: subject, Generation: 1, Owner: "owner", Revision: 1})
	p.Runs = append(p.Runs, InitialRun{ID: RunID{subject, 1}, ProgramID: a.ID, Projection: Projection{Status: "open", Data: map[string]Value{}}})
}

func waitOf(ms int64) *Operand { o := Lit(Int(ms)); return &o }

// question receives the answer to question n into "answer<n>". The run
// continues at the next instruction whether or not the answer came.
func question(pc int, n int64, ms int64) Instruction {
	in := inputProgram()[0]
	in.Bind = map[string]string{"text": fmt.Sprintf("answer%d", n)}
	in.Where = map[string]Operand{"question": Lit(Int(n))}
	if ms >= 0 {
		in.Within, in.Otherwise = waitOf(ms), pc+1
	}
	return in
}

func sleepFor(pc int, ms int64) Instruction {
	return Instruction{Op: "receive", Match: &Match{Kind: timerKind, Provenance: timerProvenance}, Within: waitOf(ms), Otherwise: pc + 1}
}

func start() Instruction { return Instruction{Op: "jump", Target: 1} }
func end() Instruction   { return Instruction{Op: "end", Outcome: "succeeded"} }

type timedFixture struct {
	*testing.T
	clock *testClock
	ctx   context.Context
	s     *Store
	path  string
}

// newTimed creates a store with one run "r" of code, at clock 1000.
func newTimed(t *testing.T, code []Instruction, adjust ...func(*Provision)) *timedFixture {
	t.Helper()
	p := Provision{Permissions: []Permission{{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: "work"}}}
	addTimed(t, &p, "r", code)
	for _, f := range adjust {
		f(&p)
	}
	f := &timedFixture{T: t, clock: &testClock{now: 1000}, path: filepath.Join(t.TempDir(), "timed.sqlite")}
	f.ctx = f.clock.context(t.Context())
	var err error
	if f.s, err = Create(f.ctx, f.path, p, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.s.Close() })
	return f
}

// restart closes the store and opens it again.
func (f *timedFixture) restart() {
	f.Helper()
	if err := f.s.Close(); err != nil {
		f.Fatal(err)
	}
	var err error
	if f.s, err = Open(f.ctx, f.path, DefaultLimits()); err != nil {
		f.Fatal(err)
	}
}

func (f *timedFixture) run(options RunOptions) RunReport {
	f.Helper()
	if options.MaxSteps == 0 {
		options.MaxSteps, options.MaxDispatch = 100, 100
	}
	r, err := f.s.Run(f.ctx, options)
	if err != nil {
		f.Fatal(err)
	}
	return r
}

func (f *timedFixture) answer(id string, n int64) string {
	f.Helper()
	a, err := f.s.AdmitInput(f.ctx, Input{TransportID: id, LogicalID: id, Target: "r", Obligation: "work", Payload: map[string]Value{"question": Int(n), "text": Text(id)}})
	if err != nil || !a.Accepted {
		f.Fatalf("answer %s: %+v %v", id, a, err)
	}
	var observation string
	if err = f.s.conn.QueryRowContext(f.ctx, "SELECT observation_id FROM admissions WHERE domain='input' AND transport_id=?", id).Scan(&observation); err != nil {
		f.Fatal(err)
	}
	return observation
}

func (f *timedFixture) deadlines() []int64 {
	f.Helper()
	rows, err := f.s.conn.QueryContext(f.ctx, "SELECT deadline FROM timed_waits ORDER BY subject,sequence")
	if err != nil {
		f.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var d int64
		if err = rows.Scan(&d); err != nil {
			f.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func (f *timedFixture) firings() int {
	f.Helper()
	var n int
	if err := f.s.conn.QueryRowContext(f.ctx, `SELECT count(*) FROM observations WHERE json_extract(CAST(descriptor AS TEXT),'$.Kind')='timer'`).Scan(&n); err != nil {
		f.Fatal(err)
	}
	return n
}

func (f *timedFixture) data(name string) (string, bool) {
	f.Helper()
	v, ok := current(f.T, f.s, "r").Projection.Data[name]
	return v.Text, ok
}

func (f *timedFixture) replay() error {
	_, err := Replay(f.ctx, f.path, DefaultLimits())
	return err
}

func (f *timedFixture) valid() {
	f.Helper()
	if err := f.replay(); err != nil {
		f.Fatal(err)
	}
	if _, err := InspectExecution(f.ctx, f.path, DefaultLimits()); err != nil {
		f.Fatal(err)
	}
}

func oneQuestion(ms int64) []Instruction {
	return []Instruction{start(), question(1, 1, ms), end()}
}

// R1: the commit that reaches the wait fixes the deadline; neither reopening
// nor a changed clock moves it.
func TestTimerDeadlineIsRetained(t *testing.T) {
	f := newTimed(t, oneQuestion(500))
	if got := f.deadlines(); len(got) != 0 {
		t.Fatalf("deadlines before the wait: %v", got)
	}
	f.restart()
	r := f.run(RunOptions{})
	if !r.Quiescent || !r.NextDeadline.Equal(time.UnixMilli(1500)) || r.NextDeadline.Location() != time.UTC {
		t.Fatalf("report %+v", r)
	}
	for _, now := range []int64{1200, 200, 1499} {
		f.clock.now = now
		f.restart()
		if r = f.run(RunOptions{}); !r.Quiescent || r.Steps != 0 || !r.NextDeadline.Equal(time.UnixMilli(1500)) || f.firings() != 0 {
			t.Fatalf("at %d: %+v, %d firings", now, r, f.firings())
		}
	}
	if got := f.deadlines(); !slices.Equal(got, []int64{1500}) {
		t.Fatalf("deadlines %v", got)
	}
	f.valid()
	f.clock.now = 1500
	if r = f.run(RunOptions{}); r.Steps != 2 || !r.NextDeadline.IsZero() || len(r.OpenRuns) != 0 {
		t.Fatalf("after the deadline: %+v", r)
	}
	f.valid()
}

// R2 and R10: a firing is retained. Once it is, a clock set back changes nothing.
func TestTimerFiringSurvivesRestartAndClockChange(t *testing.T) {
	f := newTimed(t, oneQuestion(500))
	f.run(RunOptions{})
	f.clock.now = 1600
	if fired, _, err := f.s.fireDue(f.ctx); err != nil || len(fired) != 1 {
		t.Fatalf("fired %v: %v", fired, err)
	}
	f.clock.now = 10
	f.restart()
	f.answer("late", 1)
	f.valid()
	f.run(RunOptions{})
	if got, ok := f.data("answer1"); ok || f.firings() != 1 {
		t.Fatalf("answer %q, %d firings", got, f.firings())
	}
	f.valid()
}

// R10: a reading is used as it is. After a jump ahead and back, the next wait
// counts from the clock as it now stands.
func TestTimerClockIsNotClamped(t *testing.T) {
	f := newTimed(t, []Instruction{start(), sleepFor(1, 100), sleepFor(2, 100), end()})
	f.run(RunOptions{})
	f.clock.now = 9000
	if _, _, err := f.s.fireDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.clock.now = 1200
	f.run(RunOptions{})
	if got := f.deadlines(); !slices.Equal(got, []int64{1100, 1300}) {
		t.Fatalf("deadlines %v", got)
	}
	f.valid()
}

// R3: a firing ends only the wait it was made for, also when the same
// instruction waits again.
func TestTimerFiringBelongsToOneWait(t *testing.T) {
	loop := []Instruction{
		{Op: "set", Dst: "items", A: Lit(recordschema.List(map[string]Value{"k": Int(1)}, map[string]Value{"k": Int(2)}, map[string]Value{"k": Int(3)}))},
		{Op: "foreach", A: Ref("items"), Otherwise: 5, Collection: &recordschema.Field{Kind: "list", MaxItems: 3, MaxBytes: 1024, Element: recordschema.Record{"k": {Kind: "int"}}}},
		{Op: "next", Target: 1, Bind: map[string]string{"k": "k"}},
		sleepFor(3, 100),
		{Op: "loop", Target: 1},
		end(),
	}
	f := newTimed(t, loop)
	for i := range int64(3) {
		f.run(RunOptions{})
		if got := f.deadlines(); int64(len(got)) != i+1 || got[i] != 1100+100*i {
			t.Fatalf("round %d: deadlines %v", i, got)
		}
		if i > 0 { // the previous firing cannot end this wait
			r := current(t, f.s, "r")
			var old string
			if err := f.s.conn.QueryRowContext(f.ctx, "SELECT selected_observation FROM history WHERE subject='r' AND selected_observation IS NOT NULL ORDER BY sequence DESC LIMIT 1").Scan(&old); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.Commit(f.ctx, r.Authority(), old); err == nil {
				t.Fatal("an old firing ended a later wait")
			}
		}
		f.clock.now += 100
	}
	f.run(RunOptions{})
	if f.firings() != 3 || current(t, f.s, "r").Projection.Status != "succeeded" {
		t.Fatalf("%d firings, %+v", f.firings(), current(t, f.s, "r"))
	}
	f.valid()
	p := timedProgram(t, []Instruction{start(), sleepFor(1, 1), end()})
	at := Projection{PC: 1, Status: "open", Data: map[string]Value{}}
	for seq, want := range map[int64]bool{4: false, 5: true, 6: false} {
		o := firingFor(RunID{"r", 1}, 5)
		_, err := Reduce(p, at, &o, RunID{"r", 1}, seq+1, DefaultLimits())
		if (err == nil) != want {
			t.Errorf("firing of position 5 offered to the wait of position %d: %v", seq, err)
		}
	}
}

// R4 and R11: an answer admitted in time wins even when it is consumed long
// after the deadline, and no firing is added.
func TestTimerAnswerInTimeWins(t *testing.T) {
	for name, before := range map[string]bool{"admitted before the wait": true, "admitted during the wait": false} {
		t.Run(name, func(t *testing.T) {
			f := newTimed(t, oneQuestion(500))
			if before {
				f.answer("yes", 1)
			}
			if _, err := f.s.Commit(f.ctx, current(t, f.s, "r").Authority(), ""); err != nil {
				t.Fatal(err)
			}
			if !before {
				f.clock.now = 1499
				f.answer("yes", 1)
			}
			f.clock.now = 5000
			f.restart()
			f.run(RunOptions{})
			if got, _ := f.data("answer1"); got != "yes" || f.firings() != 0 {
				t.Fatalf("answer %q, %d firings", got, f.firings())
			}
			f.valid()
		})
	}
}

// R6: neither a late answer to the first question nor an unrelated message
// ends the second wait or moves its deadline.
func TestTimerLateAnswerStaysOut(t *testing.T) {
	f := newTimed(t, []Instruction{start(), question(1, 1, 100), question(2, 2, 100), end()})
	f.run(RunOptions{})
	f.clock.now = 1100
	f.run(RunOptions{})
	f.answer("late", 1)
	if r := f.run(RunOptions{}); r.Steps != 0 || !r.NextDeadline.Equal(time.UnixMilli(1200)) {
		t.Fatalf("%+v", r)
	}
	f.valid()
	f.answer("good", 2)
	f.run(RunOptions{})
	if _, ok := f.data("answer1"); ok {
		t.Fatal("the late answer was consumed")
	}
	if got, _ := f.data("answer2"); got != "good" {
		t.Fatalf("answer2 %q", got)
	}
	f.valid()
}

// R5: every way to admit an observation goes through the cutoff. The first
// part checks the only two writers in the source; the second checks the
// behavior for the sources that a run on this line can wait beside.
func TestTimerCutoffCoversEverySource(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var writers, callers []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(gotoken.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range parsed.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if strings.Contains(n.Value, "INTO observations") {
						writers = append(writers, fn.Name.Name)
					}
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "retainObservation" {
						callers = append(callers, fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	slices.Sort(callers)
	if !slices.Equal(writers, []string{"retainObservation"}) || !slices.Equal(callers, []string{"fire", "insertObservation"}) {
		t.Fatalf("observations are written by %v, called by %v", writers, callers)
	}

	for _, terminal := range []bool{false, true} {
		t.Run(map[bool]string{false: "message", true: "terminal notice"}[terminal], func(t *testing.T) {
			wait := sleepFor(1, 500)
			if !terminal {
				wait.Match = &Match{Kind: "message", Provenance: "ordinary-message", Source: Lit(Text("child")), Generation: Lit(Int(1)), Obligation: Lit(Text("work")), Operation: Lit(Text(""))}
			}
			f := newTimed(t, []Instruction{start(), wait, end()}, func(p *Provision) {
				addProgram(t, p, "child", []Instruction{
					{Op: "emit", Dst: "sent", Effect: &Effect{Kind: "message", Target: Lit(Text("r")), Generation: Lit(Int(1)), Obligation: Lit(Text("work")), Payload: map[string]Operand{"question": Lit(Int(1)), "text": Lit(Text("yes"))}}},
					end(),
				}, map[string]Value{})
				p.Permissions = append(p.Permissions,
					Permission{Kind: "message", Source: "child", Target: "r", Operation: "message", Revision: 1, Obligation: "work"},
					Permission{Kind: "observation", Source: "child", Target: "r", Operation: "terminal", Revision: 1, Obligation: "done"})
			})
			steps := []string{"r", "child"}
			if terminal {
				steps = append(steps, "child")
			}
			for _, subject := range steps {
				if _, err := f.s.Commit(f.ctx, current(t, f.s, subject).Authority(), ""); err != nil {
					t.Fatal(err)
				}
			}
			f.clock.now = 1500
			// Run would fire the timer itself. A direct delivery must do it too.
			var a AdmissionResult
			var err error
			if terminal {
				a, err = f.s.DeliverTerminal(f.ctx, RunID{"child", 1}, TerminalDestination{Target: "r", Obligation: "done"}, "notice")
			} else {
				a, err = f.s.DeliverMessage(f.ctx, current(t, f.s, "child").Projection.Data["sent"].Text, "message")
			}
			if err != nil || !a.Accepted || f.firings() != 1 {
				t.Fatalf("%+v %v, %d firings", a, err, f.firings())
			}
			f.valid()
			f.run(RunOptions{})
			if r := current(t, f.s, "r"); r.Projection.Status != "succeeded" {
				t.Fatalf("%+v", r)
			}
			f.valid()
		})
	}
}

// Seeded schedules of messages and sleeps, with a restart, a clock set back
// and forward, and answers at any time, against a reference written from the
// rules and not from the implementation.
func TestTimersAgainstReference(t *testing.T) {
	type wait struct {
		sleep bool
		ms    int64 // -1: no deadline
	}
	kinds := []wait{{false, -1}, {false, 20}, {true, 20}}
	timeouts, answers := 0, 0
	for seed := range int64(150) {
		rng := rand.New(rand.NewSource(seed))
		waits := make([]wait, 1+rng.Intn(4))
		code := []Instruction{start()}
		for i := range waits {
			waits[i] = kinds[rng.Intn(len(kinds))]
			if waits[i].sleep {
				code = append(code, sleepFor(i+1, waits[i].ms))
			} else {
				code = append(code, question(i+1, int64(i), waits[i].ms))
			}
		}
		f := newTimed(t, append(code, end()))

		// The reference: the wait the run is at (-1 before the first), its
		// deadline, and what is pending in admission order. fires says which
		// wait an entry times out, and answer which question it answers.
		type entry struct{ fires, answer int }
		at, deadline, fired := -1, int64(0), false
		var pending []entry
		answered := map[int]bool{}
		ends := func(e entry) bool { return e.fires == at || e.answer == at && !waits[at].sleep }
		waiting := func() bool { return at >= 0 && at < len(waits) }
		due := func() bool {
			return waiting() && waits[at].ms >= 0 && !fired && f.clock.now >= deadline && !slices.ContainsFunc(pending, ends)
		}
		step := func() {
			if waiting() {
				i := slices.IndexFunc(pending, ends)
				if i < 0 {
					return
				}
				want := pending[i].fires < 0
				pending = slices.Delete(pending, i, i+1)
				o := nextEligible(t, f)
				if _, err := f.s.Commit(f.ctx, current(t, f.s, "r").Authority(), o); err != nil {
					t.Fatalf("seed %d: wait %d: %v", seed, at, err)
				}
				if _, got := f.data(fmt.Sprintf("answer%d", at)); got != want {
					t.Fatalf("seed %d: wait %d answered=%v, the reference says %v", seed, at, got, want)
				}
				if want {
					answers++
				} else {
					timeouts++
				}
			} else if at < 0 {
				if _, err := f.s.Commit(f.ctx, current(t, f.s, "r").Authority(), ""); err != nil {
					t.Fatal(err)
				}
			}
			at, fired = at+1, false
			if waiting() && waits[at].ms >= 0 {
				deadline = f.clock.now + waits[at].ms
			}
		}
		for range 40 {
			if at == len(waits) {
				break
			}
			switch rng.Intn(6) {
			case 0:
				f.clock.now += int64(rng.Intn(15))
			case 1:
				if rng.Intn(4) == 0 {
					f.clock.now += int64(rng.Intn(60) - 30)
				}
			case 2:
				if rng.Intn(4) == 0 {
					f.restart()
				}
			case 3:
				n := rng.Intn(len(waits))
				if waits[n].sleep || answered[n] || at < 0 && rng.Intn(3) > 0 {
					continue
				}
				if due() {
					pending, fired = append(pending, entry{at, -1}), true
				}
				answered[n] = true
				f.answer(fmt.Sprint("a", n), int64(n))
				pending = append(pending, entry{-1, n})
			case 4:
				want := due()
				if want {
					pending, fired = append(pending, entry{at, -1}), true
				}
				got, _, err := f.s.fireDue(f.ctx)
				if err != nil || (len(got) == 1) != want {
					t.Fatalf("seed %d: fired %v %v, the reference says %v", seed, got, err, want)
				}
			case 5:
				step()
			}
		}
		f.valid()
		f.s.Close()
	}
	if timeouts < 50 || answers < 50 {
		t.Fatalf("the schedules reached only %d timeouts and %d answers", timeouts, answers)
	}
}

// nextEligible returns the observation Run would consume next for "r".
func nextEligible(t *testing.T, f *timedFixture) string {
	t.Helper()
	r := current(t, f.s, "r")
	p, err := loadProgram(f.ctx, f.s.conn, r.ProgramID, f.s.limits)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := pendingObservations(f.ctx, f.s.conn, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range pending {
		o, err := loadObservation(f.ctx, f.s.conn, id, f.s.limits)
		if err != nil {
			t.Fatal(err)
		}
		if !passedOver(p, r.Projection, o.Observation, r.ID, r.Sequence+1, f.s.limits) {
			return id
		}
	}
	t.Fatal("nothing is eligible, but the reference has an observation that ends the wait")
	return ""
}

// slowAdapter calls wait and then answers.
type slowAdapter struct{ wait func() }

func (slowAdapter) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: r, Protocol: "test/v1", MaxResponseBytes: 4096}, nil
}

func (a slowAdapter) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	a.wait()
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "received", Payload: map[string]Value{"answer": Text("yes")}}
}

// While a call is in flight, Run wakes for another run's deadline, by the
// real clock, and reports the timeout to the observer.
func TestTimerFiresWhileCallIsInFlight(t *testing.T) {
	ctx := withAdmissionOrderForTest(t.Context())
	path, _ := releaseFixtureIn(t, ctx, false, func(p *Provision) {
		p.UnknownRelease = false
		addTimed(t, p, "r", []Instruction{start(), sleepFor(1, 30), end()})
	})
	s, err := Open(ctx, path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fired := make(chan struct{})
	slow := slowAdapter{func() {
		select {
		case <-fired:
		case <-time.After(20 * time.Second):
			t.Error("the timer waited for the call")
		}
	}}
	report, err := s.Run(ctx, RunOptions{MaxSteps: 20, MaxDispatch: 20, MaxInFlight: 1, ExternalTimeout: time.Minute,
		Adapters: map[string]effects.Adapter{"model": slow},
		Observer: observe.Func(func(_ context.Context, e observe.Event) {
			if e.Kind == observe.TimerFired {
				if e.Subject != "r" || e.Generation != 1 {
					t.Errorf("event %+v", e)
				}
				close(fired)
			}
		})})
	if err != nil || !report.Quiescent {
		t.Fatalf("%+v %v", report, err)
	}
	replayOK(t, path)
}

// R11: a retry arms a wait of its own, and a cancelled run never times out.
func TestTimerStopsWithItsRun(t *testing.T) {
	failing := oneQuestion(500)
	failing[2].Outcome = "failed"
	f := newTimed(t, failing, func(p *Provision) {
		emit := func(operation string, generation int64) Instruction {
			return Instruction{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "lifecycle", Target: Lit(Text("r")), Generation: Lit(Int(generation)), Obligation: Lit(Text("obligation")), Payload: map[string]Operand{"operation": Lit(Text(operation)), "revision": Lit(Int(1))}}}
		}
		addProgram(t, p, "requester", []Instruction{emit("Retry", 1), emit("CancelRun", 2), end()}, map[string]Value{})
		for _, operation := range []string{"Retry", "CancelRun"} {
			p.Permissions = append(p.Permissions, Permission{Kind: "lifecycle", Source: "requester", Target: "r", Operation: operation, Revision: 1})
		}
	})
	step := func(id RunID, selected string) {
		t.Helper()
		r, err := f.s.Snapshot(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.s.Commit(f.ctx, r.Authority(), selected); err != nil {
			t.Fatal(err)
		}
	}
	step(RunID{"r", 1}, "")
	f.clock.now = 9000
	if fired, _, err := f.s.fireDue(f.ctx); err != nil || len(fired) != 1 {
		t.Fatalf("fired %v: %v", fired, err)
	}
	step(RunID{"r", 1}, firingFor(RunID{"r", 1}, 1).ID)
	step(RunID{"r", 1}, "")
	if d := authorizedDecision(t, f.s, committedRequest(t, f.s, "requester")); !d.Accepted || d.Successor != 2 {
		t.Fatalf("retry %+v", d)
	}
	step(RunID{"r", 2}, "")
	if next, err := f.s.nextDeadline(f.ctx); err != nil || !next.Equal(time.UnixMilli(9500)) {
		t.Fatalf("next deadline %v: %v", next, err)
	}
	f.valid()
	if d := authorizedDecision(t, f.s, committedRequest(t, f.s, "requester")); !d.Accepted {
		t.Fatalf("cancel %+v", d)
	}
	f.clock.now = 20000
	if fired, next, err := f.s.fireDue(f.ctx); err != nil || len(fired) != 0 || next != 0 {
		t.Fatalf("fired %v, next %d: %v", fired, next, err)
	}
	if next, err := f.s.nextDeadline(f.ctx); err != nil || !next.IsZero() {
		t.Fatalf("next deadline %v: %v", next, err)
	}
	f.valid()
}

// Only the ordinary line has timed stores, and a conflicting receipt promotes
// one within its block.
func TestTimedFormats(t *testing.T) {
	ctx := withAdmissionOrderForTest(t.Context())
	timed := func(p *Provision) { addTimed(t, p, "r", oneQuestion(500)) }
	for _, tc := range []struct{ body, created, promoted int }{{SchemaVersion, 162, 163}, {17, 164, 165}} {
		id, path := identity("client", 1, 1, 0), filepath.Join(t.TempDir(), "timed.sqlite")
		seedEffectWith(t, ctx, path, tc.body, id, timed)
		if schema, user := schemaPairAt(t, path); schema != tc.created || user != tc.created {
			t.Fatalf("created %d/%d, want %d", schema, user, tc.created)
		}
		replayOK(t, path)
		s, err := Open(ctx, path, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		a, err := loadExternalAttempt(ctx, s.conn, id)
		if err != nil {
			t.Fatal(err)
		}
		loser := receiptFor(a.Request)
		loser.Total = 10
		if err = s.recordExternalReceipt(ctx, a, loser); !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting receipt: %v", err)
		}
		if schema, user := schemaPairAt(t, path); schema != tc.promoted || user != tc.promoted {
			t.Fatalf("promoted to %d/%d, want %d", schema, user, tc.promoted)
		}
		if _, err = s.Run(ctx, RunOptions{MaxSteps: 5, MaxDispatch: 5}); err != nil {
			t.Fatal(err)
		}
		if got := replayOK(t, path); len(got.ReceiptEvidence) != 1 {
			t.Fatalf("%+v", got)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}

	run := RunID{"r", 1}
	for name, adjust := range map[string]func(*Provision){
		"composition": func(p *Provision) {
			p.Composition = &CompositionProvision{Version: compositionDrainProtocolVersion, Roots: []ResourceRoot{{Run: run, Members: []RunID{run}, Limits: ResourceLimits{MaxInvocations: 1, MaxCreatedRuns: 1, MaxDepth: 1, MaxEffects: 1, MaxInFlight: 1}}}}
		},
		"release":          func(p *Provision) { p.UnknownRelease = true },
		"peer settlement":  func(p *Provision) { p.PeerSettlement = true },
		"no admission log": func(p *Provision) { p.WithoutAdmissionLog = true },
		"no list segments": func(p *Provision) { p.WithoutListSegments = true },
		"protocol store":   func(p *Provision) { p.Protocol = ProtocolVersion },
	} {
		var p Provision
		timed(&p)
		adjust(&p)
		if s, err := Create(ctx, filepath.Join(t.TempDir(), "refused.sqlite"), p, DefaultLimits()); !errors.Is(err, ErrVersion) {
			s.Close()
			t.Errorf("%s: %v, want ErrVersion", name, err)
		}
	}
}

// The reducer refuses a duration it cannot keep, and an earlier semantics has
// none of the new instructions.
func TestTimedProgramsAreValidated(t *testing.T) {
	for name, code := range map[string][]Instruction{
		"starts at a wait":  {sleepFor(0, 1), end()},
		"timeout backwards": {start(), func() Instruction { in := sleepFor(1, 1); in.Otherwise = 1; return in }(), end()},
		"sleep binds":       {start(), func() Instruction { in := sleepFor(1, 1); in.Bind = map[string]string{"a": "b"}; return in }(), end()},
		"token waits":       {{Op: "token", Dst: "x", Within: waitOf(1), Otherwise: 1}, end()},
		"set waits":         {{Op: "set", Dst: "x", A: Lit(Int(1)), Within: waitOf(1), Otherwise: 1}, end()},
	} {
		if _, _, err := EncodeProgram(timedProgram(t, code)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, code := range map[string][]Instruction{
		"wait":  oneQuestion(1),
		"where": oneQuestion(-1),
		"token": {{Op: "token", Dst: "x"}, end()},
	} {
		if _, _, err := EncodeProgram(Program{Semantics: SemanticVersion, Code: code}); !errors.Is(err, ErrVersion) {
			t.Errorf("%s in %s: %v", name, SemanticVersion, err)
		}
	}
	for ms, ok := range map[int64]bool{-1: false, 0: true, MaxWait.Milliseconds(): true, MaxWait.Milliseconds() + 1: false} {
		p := timedProgram(t, []Instruction{start(), sleepFor(1, ms), end()})
		_, err := Reduce(p, Projection{Status: "open", Data: map[string]Value{}}, nil, RunID{"r", 1}, 1, DefaultLimits())
		if (err == nil) != ok || err != nil && !errors.Is(err, ErrLimit) {
			t.Errorf("%d ms: %v", ms, err)
		}
	}
}

// Each check of the timer ledger rejects a store that was edited to break it,
// with every digest and chain value of the log recomputed, so that only that
// check can notice.
func TestTimedReplayChecks(t *testing.T) {
	const run = "subject='r' AND generation=1"
	timedOut := func(f *timedFixture) { // the wait of commit 1 times out, a late answer follows
		f.run(RunOptions{})
		f.clock.now = 1600
		f.answer("late", 1)
	}
	inTime := func(f *timedFixture) {
		f.run(RunOptions{})
		f.clock.now = 1400
		f.answer("yes", 1)
		f.run(RunOptions{})
	}
	firing := firingFor(RunID{"r", 1}, 1).ID
	for _, tc := range []struct {
		name, want string
		seed       func(*timedFixture)
		edit       func(*timedFixture)
	}{
		{"deadline moved", "is not its reading plus", timedOut, func(f *timedFixture) {
			execOne(f.T, f.s, "UPDATE timed_waits SET deadline=deadline+1 WHERE "+run)
		}},
		{"deadline removed", "timed wait and retained deadline disagree", inTime, func(f *timedFixture) {
			execOne(f.T, f.s, "DELETE FROM timed_waits WHERE "+run)
			f.dropRecord("wait", refJSON(f.T, "r", 1, 1))
		}},
		{"deadline without a wait", "timed wait and retained deadline disagree", inTime, func(f *timedFixture) {
			execOne(f.T, f.s, "INSERT INTO timed_waits VALUES('r',1,2,1400,1500)")
			f.addRecord("wait", refJSON(f.T, "r", 1, 2))
		}},
		{"wait logged later", "was not logged with its commit", timedOut, func(f *timedFixture) {
			swapLogRecords(f.T, f.s, "wait", refJSON(f.T, "r", 1, 1), "observation", refJSON(f.T, firing))
		}},
		{"timeout too early", "no reading at or after its deadline", timedOut, func(f *timedFixture) {
			execOne(f.T, f.s, "UPDATE observation_readings SET reading=1499 WHERE observation_id=?", firing)
		}},
		{"timeout without a reading", "no reading at or after its deadline", timedOut, func(f *timedFixture) {
			execOne(f.T, f.s, "DELETE FROM observation_readings WHERE observation_id=?", firing)
		}},
		{"timeout altered", "is not the derived one", timedOut, func(f *timedFixture) {
			execOne(f.T, f.s, "UPDATE observations SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'\"Payload\":{}','\"Payload\":{\"x\":{\"Kind\":\"int\",\"Number\":1,\"Text\":\"\",\"Flag\":false}}') AS BLOB) WHERE id=?", firing)
		}},
		{"timeout of no wait", "belongs to no wait", inTime, func(f *timedFixture) {
			o := firingFor(RunID{"r", 1}, 7)
			raw, err := json.Marshal(o)
			if err != nil {
				f.Fatal(err)
			}
			execOne(f.T, f.s, "INSERT INTO observations(id,subject,generation,descriptor) VALUES(?,'r',1,?)", o.ID, raw)
			f.addRecord("observation", refJSON(f.T, o.ID))
		}},
		{"timeout after the answer", "had ended the wait", timedOut, func(f *timedFixture) {
			swapLogRecords(f.T, f.s, "observation", refJSON(f.T, firing), "observation", refJSON(f.T, f.observationOf("late")))
		}},
		{"answer after the deadline", "at or after its deadline", inTime, func(f *timedFixture) {
			execOne(f.T, f.s, "UPDATE observation_readings SET reading=1500 WHERE observation_id=?", f.observationOf("yes"))
		}},
		{"answer without its reading", "without a reading", inTime, func(f *timedFixture) {
			execOne(f.T, f.s, "DELETE FROM observation_readings WHERE observation_id=?", f.observationOf("yes"))
		}},
		{"reading that nothing needed", "was not waiting on time", timedOut, func(f *timedFixture) {
			execOne(f.T, f.s, "INSERT INTO observation_readings VALUES(?,1600)", f.observationOf("late"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimed(t, oneQuestion(500))
			tc.seed(f)
			f.valid()
			execAny(t, f.s, "PRAGMA foreign_keys=OFF")
			tc.edit(f)
			f.redigest()
			err := f.replay()
			if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("replay: %v, want ErrCorrupt naming %q", err, tc.want)
			}
		})
	}
	t.Run("log left alone", func(t *testing.T) {
		f := newTimed(t, oneQuestion(500))
		timedOut(f)
		execOne(t, f.s, "UPDATE timed_waits SET reading=reading+1, deadline=deadline+1 WHERE "+run)
		requireAdmissionFailure(t, f.path, "wait")
	})
	// What replay cannot see (phase5b/02-production-design §6): every reading
	// shifted alike, with the log rewritten.
	t.Run("all readings shifted", func(t *testing.T) {
		f := newTimed(t, oneQuestion(500))
		timedOut(f)
		execAny(t, f.s, "UPDATE timed_waits SET reading=reading+9, deadline=deadline+9")
		execAny(t, f.s, "UPDATE observation_readings SET reading=reading+9")
		f.redigest()
		f.valid()
	})
}

func execAny(t *testing.T, s *Store, query string) {
	t.Helper()
	if _, err := s.conn.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func (f *timedFixture) observationOf(transport string) string {
	f.Helper()
	var id string
	if err := f.s.conn.QueryRowContext(f.ctx, "SELECT observation_id FROM admissions WHERE domain='input' AND transport_id=?", transport).Scan(&id); err != nil {
		f.Fatal(err)
	}
	return id
}

func (f *timedFixture) dropRecord(kind, ref string) {
	f.Helper()
	deleteRecordAndCompact(f.T, f.s, positionOf(f.T, f.s.conn, kind, ref))
}

// addRecord appends a log record; redigest completes it.
func (f *timedFixture) addRecord(kind, ref string) {
	f.Helper()
	execOne(f.T, f.s, "INSERT INTO admission_log(position,kind,ref,digest,previous,chain,origin) SELECT max(position)+1,?,?,zeroblob(32),zeroblob(32),zeroblob(32),'admitted' FROM admission_log", kind, ref)
}

// redigest recomputes every record of a timed run's own rows and the chain.
func (f *timedFixture) redigest() {
	f.Helper()
	for _, r := range readLog(f.T, f.s.conn) {
		if r.Kind != "wait" && r.Kind != "observation" {
			continue
		}
		digest, err := admissionDigest(f.ctx, f.s.conn, admissionRecordTagV3, r.Kind, r.Ref, 0)
		if err != nil {
			f.Fatal(err)
		}
		execOne(f.T, f.s, "UPDATE admission_log SET digest=? WHERE position=?", digest, r.Position)
	}
	rechainFrom(f.T, f.s, 1)
}

// A timed receive always ends, so a run at one is never blocked, and neither
// is a peer that it will answer afterwards.
func TestBlockedRunsTimedReceiveEnds(t *testing.T) {
	for _, ms := range []int64{-1, 500} {
		wait := qRecv("b", "answer")
		if ms >= 0 {
			wait.Within, wait.Otherwise = waitOf(ms), 2
		}
		f := newTimed(t, []Instruction{start(), wait, qSend("b", "ask"), end()}, func(p *Provision) {
			if ms < 0 { // the control needs a timed program somewhere
				addTimed(t, p, "other", oneQuestion(500))
			}
			addProgram(t, p, "b", []Instruction{qRecv("r", "ask"), qSend("r", "answer"), end()}, map[string]Value{})
			p.Permissions = append(p.Permissions,
				Permission{Kind: "message", Source: "b", Target: "r", Operation: "message", Revision: 1, Obligation: "answer"},
				Permission{Kind: "message", Source: "r", Target: "b", Operation: "message", Revision: 1, Obligation: "ask"})
		})
		f.run(RunOptions{})
		got := blockedRuns(t, f.path)
		if want := map[bool]int{true: 0, false: 2}[ms >= 0]; len(got) != want {
			t.Errorf("duration %d: blocked %+v, want %d", ms, got, want)
		}
	}
	// Nobody else can end this wait: a peer that has already ended.
	wait := qRecv("b", "answer")
	wait.Within, wait.Otherwise = waitOf(500), 2
	f := newTimed(t, []Instruction{start(), wait, end()}, func(p *Provision) {
		addProgram(t, p, "b", []Instruction{end()}, map[string]Value{})
	})
	f.run(RunOptions{})
	if got := blockedRuns(t, f.path); len(got) != 0 {
		t.Errorf("blocked %+v", got)
	}
}

// Inspection shows the deadline of a wait, the kind of a sleep, and the
// reading and origin of a firing.
func TestTimedInspection(t *testing.T) {
	f := newTimed(t, []Instruction{start(), question(1, 1, 500), sleepFor(2, 700), end()})
	f.run(RunOptions{})
	view := func() *ExecutionRun {
		t.Helper()
		snap, err := InspectExecution(f.ctx, f.path, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range snap.Observations {
			if o.Origin == "timer" && !o.Reading.Equal(time.UnixMilli(1500)) {
				t.Fatalf("firing %+v", o)
			}
		}
		r, ok := snap.Run(RunID{"r", 1})
		if !ok || r.Wait == nil {
			t.Fatalf("run %+v", r)
		}
		return r
	}
	if r := view(); r.Wait.Kind != "input" || !r.Wait.Deadline.Equal(time.UnixMilli(1500)) {
		t.Fatalf("wait %+v", r.Wait)
	}
	unmatched := f.answer("other", 7)
	if r := view(); slices.Contains(r.Wait.MatchingObservationIDs, unmatched) {
		t.Fatalf("an answer to another question matches: %+v", r.Wait)
	}
	f.clock.now = 1500
	f.run(RunOptions{})
	if r := view(); r.Wait.Kind != "timer" || !r.Wait.Deadline.Equal(time.UnixMilli(2200)) {
		t.Fatalf("wait %+v", r.Wait)
	}
}
