package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

const callID = `["r",1,2,0]`

func ask(dst string) Instruction {
	return Instruction{Op: "emit", Dst: dst, Effect: &Effect{Kind: "adapter", Target: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Payload: map[string]Operand{"input": Lit(Text("question"))}}}
}

// await waits for the call in dst and binds its result to names that end in
// dst. With ms >= 0 the wait has a deadline, whose timeout goes to otherwise.
func await(dst string, ms int64, otherwise int) Instruction {
	in := Instruction{Op: "receive", Match: &Match{Kind: "adapter", Provenance: "runtime-adapter", Source: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Operation: Ref(dst)},
		Bind: map[string]string{"answer": "answer." + dst, "valid": "valid." + dst, "disposition": "disposition." + dst}}
	if ms >= 0 {
		in.Within, in.Otherwise, in.Sent = waitOf(ms), otherwise, "sent."+dst
	}
	return in
}

// oneCall reaches its wait at commit 2 and gives up 500 ms later. more runs
// after a timeout.
func oneCall(more ...Instruction) []Instruction {
	return append(append([]Instruction{start(), ask("a"), await("a", 500, 4), end()}, more...), end())
}

func callArtifact(t *testing.T, code []Instruction) Artifact {
	t.Helper()
	p := timedProgram(t, code) // the metadata of its messages
	retain := func(r recordschema.Record) recordschema.Retained {
		out, err := r.Retain()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	output := recordschema.Record{"answer": {Kind: "string", MaxBytes: 20}}
	result, err := recordschema.ResultRecord(output)
	if err != nil {
		t.Fatal(err)
	}
	p.Semantics, p.Author.Compiler = CallTimerSemanticVersion, CallTimerCompilerVersion
	p.Author.Effects = map[string]EffectDeclaration{"call": {Capability: "model", Input: retain(recordschema.Record{"input": {Kind: "string", MaxBytes: 10}}), Output: retain(output)}}
	for pc, in := range code {
		if in.Op == "receive" && in.Match.Kind == "adapter" {
			p.Author.Receives[pc] = retain(result)
		}
	}
	for name, port := range p.Author.Ports {
		if port.Obligation == "call" {
			delete(p.Author.Ports, name)
		}
	}
	b, id, err := EncodeProgram(p)
	if err != nil {
		t.Fatal(err)
	}
	return Artifact{ID: id, Semantics: CallTimerSemanticVersion, Bytes: b}
}

func callProvision(t *testing.T, code []Instruction) Provision {
	t.Helper()
	a := callArtifact(t, code)
	return Provision{
		Programs: []Artifact{a},
		Subjects: []Subject{{ID: "r", Generation: 1, Owner: "owner", Revision: 1}},
		Runs:     []InitialRun{{ID: RunID{"r", 1}, ProgramID: a.ID, Projection: Projection{Status: "open", Data: map[string]Value{}}}},
		Permissions: []Permission{
			{Kind: "adapter", Source: "r", Target: "model", Operation: "call", Revision: 1, Obligation: "call"},
			{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: "work"},
		},
	}
}

// newCall creates a store of code at clock 1000.
func newCall(t *testing.T, code []Instruction, adjust ...func(*Provision)) *timedFixture {
	t.Helper()
	f := &timedFixture{T: t, clock: &testClock{now: 1000}, path: filepath.Join(t.TempDir(), "calls.sqlite")}
	f.ctx = f.clock.context(t.Context())
	p := callProvision(t, code)
	for _, a := range adjust {
		a(&p)
	}
	var err error
	if f.s, err = Create(f.ctx, f.path, p, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.s.Close() })
	return f
}

// commit makes the next n commits of the run, without sending anything.
func (f *timedFixture) commit(n int) {
	f.Helper()
	for range n {
		if _, err := f.s.Commit(f.ctx, current(f.T, f.s, "r").Authority(), ""); err != nil {
			f.Fatal(err)
		}
	}
}

func (f *timedFixture) account(c adapterCompletion) {
	f.Helper()
	if err := f.s.accountAdapter(f.ctx, c); err != nil {
		f.Fatal(err)
	}
}

func (f *timedFixture) silent() RunOptions {
	return RunOptions{MaxSteps: 50, MaxDispatch: 50, Adapters: map[string]effects.Adapter{"model": releaseAdapter{"unknown"}}}
}

func (f *timedFixture) answering() RunOptions {
	o := f.silent()
	o.Adapters = map[string]effects.Adapter{"model": releaseAdapter{"validated"}}
	return o
}

func (f *timedFixture) ends(name string, want Value) {
	f.Helper()
	p := current(f.T, f.s, "r").Projection
	if got, ok := p.Data[name]; p.Status != "succeeded" || !ok || !got.Equal(want) {
		f.Fatalf("%s: %s is %+v, want %+v", p.Status, name, p.Data[name], want)
	}
}

func (f *timedFixture) effect(id string) *ExecutionEffect {
	f.Helper()
	snap, err := InspectExecution(f.ctx, f.path, DefaultLimits())
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range snap.Effects {
		if e.OperationID == id {
			return e
		}
	}
	f.Fatalf("no effect %s", id)
	return nil
}

// A result counts when it is retained before the deadline, and not at it.
func TestCallDeadlineIsACutoff(t *testing.T) {
	for at, inTime := range map[int64]bool{1499: true, 1500: false} {
		f := newCall(t, oneCall(await("a", -1, 0)))
		f.commit(2)
		sent := gateWith(t, f.ctx, f.s, callID, "validated")
		f.clock.now = at
		f.account(sent)
		if f.firings() != map[bool]int{true: 0, false: 1}[inTime] {
			t.Fatalf("at %d: %d timeouts", at, f.firings())
		}
		f.clock.now = 9000
		f.run(f.silent())
		f.ends("answer.a", Text("ok")) // read by the second wait after a timeout
		if _, timedOut := current(t, f.s, "r").Projection.Data["sent.a"]; timedOut == inTime {
			t.Fatalf("at %d: timed out %v", at, timedOut)
		}
		if e := f.effect(callID); e.TimedOut == inTime || e.State != EffectSettled {
			t.Fatalf("at %d: %+v", at, e)
		}
		f.valid()
	}
}

// A call is not sent at or after its deadline, and never once withdrawn. It
// makes no difference whether the timeout is retained by the attempt to send
// it, by a run, or by an input that arrives while the call is prepared.
func TestCallIsNotSentAfterItsDeadline(t *testing.T) {
	type work struct {
		run  func(*timedFixture)
		code []Instruction
	}
	waitForMessage := question(0, 1, -1)
	for name, c := range map[string]work{
		"attempt to send": {func(f *timedFixture) { f.refusedToSend(releaseAdapter{"validated"}) }, oneCall()},
		"run":             {func(f *timedFixture) { f.run(f.answering()) }, oneCall()},
		"input during preparation": {func(f *timedFixture) {
			f.refusedToSend(hookedAdapter{prepare: func() { f.answer("hello", 1) }})
		}, oneCall(waitForMessage)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCall(t, c.code)
			f.commit(2)
			f.clock.now = 1500
			c.run(f)
			if f.firings() != 1 || count(t, f.s, "withdrawn_calls") != 1 || count(t, f.s, "adapter_attempts") != 0 {
				t.Fatalf("%d timeouts, %d withdrawals, %d attempts", f.firings(), count(t, f.s, "withdrawn_calls"), count(t, f.s, "adapter_attempts"))
			}
			f.clock.now = 1000 // a clock set back does not revive it
			f.restart()
			f.run(f.answering())
			f.ends("sent.a", recordschema.Bool(false))
			if count(t, f.s, "adapter_attempts") != 0 {
				t.Fatal("a withdrawn call was sent")
			}
			if e := f.effect(callID); e.State != EffectWithdrawn || e.Consequence != ConsequenceNoDispatch || e.TimedOut {
				t.Fatalf("%+v", e)
			}
			f.valid()
		})
	}
	// One millisecond earlier it is sent, with the reading as evidence.
	f := newCall(t, oneCall())
	f.commit(2)
	f.clock.now = 1499
	f.account(gateWith(t, f.ctx, f.s, callID, "validated"))
	if count(t, f.s, "gate_readings") != 1 {
		t.Fatal("no reading for a call sent under a deadline")
	}
	f.valid()
}

type hookedAdapter struct{ prepare func() }

func (a hookedAdapter) Prepare(r effects.Request) (effects.Prepared, error) {
	a.prepare()
	return releaseAdapter{}.Prepare(r)
}
func (hookedAdapter) Execute(context.Context, effects.Prepared) effects.Candidate {
	panic("a withdrawn call was sent")
}

func (f *timedFixture) refusedToSend(a effects.Adapter) {
	f.Helper()
	w, err := f.s.prepareAdapterWork(f.ctx, callID, map[string]effects.Adapter{"model": a}, time.Second)
	if err != nil || w != nil {
		f.Fatalf("work %v, %v", w, err)
	}
}

// After a timeout of a sent call, the same request is refused until the run
// has read the first result. A result that arrived but was not read does not
// help, and neither does another wait that times out.
// The transaction that refuses a call asks for the time twice: to see whether
// the call may still be sent, and to admit the refusal. If the deadline fell
// between the two, the log had a timeout of a call that was neither sent nor
// withdrawn, and the store could not be opened again.
func TestRefusalAcrossTheDeadline(t *testing.T) {
	noGrant := func(p *Provision) { p.Permissions = p.Permissions[1:] }
	for name, c := range map[string]struct {
		code     []Instruction
		adjust   func(*Provision)
		reach    func(*timedFixture) string // to the wait of the call it returns
		deadline int64
		result   string
	}{
		"no grant": {oneCall(), noGrant, func(f *timedFixture) string {
			f.commit(2)
			return callID
		}, 1500, "grant_denied"},
		"identical repeat": {oneCall(ask("b"), await("b", 500, 6)), func(*Provision) {}, func(f *timedFixture) string {
			f.commit(2)
			gateWith(t, f.ctx, f.s, callID, "validated")
			f.clock.now = 1500
			if _, _, err := f.s.fireDue(f.ctx); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				r, err := f.s.selectReady(f.ctx, nil)
				if err != nil || r == nil {
					t.Fatal(r, err)
				}
				if _, err = f.s.Commit(f.ctx, r.authority, r.observation); err != nil {
					t.Fatal(err)
				}
			}
			return current(t, f.s, "r").Projection.Data["b"].Text
		}, 2000, duplicateDisposition},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCall(t, c.code, c.adjust)
			id := c.reach(f)
			now := c.deadline - 2
			ctx := storeclock.With(f.ctx, func() int64 { now++; return now })
			if _, err := f.s.prepareAdapterWork(ctx, id, map[string]effects.Adapter{"model": releaseAdapter{"validated"}}, time.Second); err != nil {
				t.Fatal(err)
			}
			f.valid()
			if got := f.effect(id).ResultDisposition; got != c.result {
				t.Fatalf("result %q, want %q", got, c.result)
			}
			f.s.Close()
			var err error
			if f.s, err = Open(f.ctx, f.path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTimedOutCallIsNotRepeated(t *testing.T) {
	repeat := []Instruction{ask("b"), await("b", -1, 0)}
	readFirst := append([]Instruction{await("a", -1, 0)}, repeat...)
	for name, c := range map[string]struct {
		more []Instruction
		late bool // the first result arrives after the timeout
		want string
	}{
		"no result":     {repeat, false, duplicateDisposition},
		"result unread": {repeat, true, duplicateDisposition},
		"result read":   {readFirst, true, "validated"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCall(t, oneCall(c.more...))
			f.commit(2)
			sent := gateWith(t, f.ctx, f.s, callID, "validated")
			f.clock.now = 1500
			if c.late {
				f.account(sent)
			}
			f.run(f.answering())
			f.ends("disposition.b", Text(c.want))
			f.valid()
		})
	}
}

// An operator can release a call before its deadline, but not once the wait
// has timed out or is due.
func TestReleaseOfACallWithADeadline(t *testing.T) {
	for at, allowed := range map[int64]bool{1499: true, 1500: false} {
		f := newCall(t, oneCall(await("a", -1, 0)))
		f.commit(2)
		gateWith(t, f.ctx, f.s, callID, "validated")
		f.restart()
		f.clock.now = at
		basis, err := f.s.UnknownBasis(f.ctx, callID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.ReleaseUnknown(f.ctx, basis, "test")
		if !allowed && (!errors.Is(err, ErrReleaseRefused) || !strings.Contains(err.Error(), "timed_out") || f.firings() != 0) || allowed && err != nil {
			t.Fatalf("at %d: %v, %d timeouts", at, err, f.firings())
		}
		f.valid()
		f.run(f.silent())
		if !allowed { // it waits again, without a deadline
			if _, err = f.s.ReleaseUnknown(f.ctx, basis, "test"); err != nil {
				t.Fatal(err)
			}
			f.run(f.silent())
		}
		f.ends("disposition.a", Text(releasedDisposition))
		f.valid()
	}
}

// The deadline of a call passes while the call is in flight: the run goes on
// without it, and its result is retained as late.
func TestCallTimesOutInFlight(t *testing.T) {
	// The clock stands still until the call is in flight, so a slow machine
	// cannot reach the deadline before the call is sent.
	var now atomic.Int64
	now.Store(1000)
	ctx := storeclock.With(withAdmissionOrderForTest(t.Context()), now.Load)
	f := &timedFixture{T: t, path: filepath.Join(t.TempDir(), "calls.sqlite"), ctx: ctx}
	code := oneCall()
	code[2].Within = waitOf(20)
	var err error
	if f.s, err = Create(f.ctx, f.path, callProvision(t, code), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	defer func() { f.s.Close() }()
	r := f.run(RunOptions{MaxSteps: 50, MaxDispatch: 50, ExternalTimeout: 10 * time.Second, Adapters: map[string]effects.Adapter{"model": untilFired{f.s, func() { now.Store(1020) }}}})
	f.ends("sent.a", recordschema.Bool(true))
	if !r.Quiescent {
		t.Fatalf("%+v", r)
	}
	if e := f.effect(callID); !e.TimedOut || e.ResultDisposition != "validated" {
		t.Fatalf("%+v", e)
	}
	f.valid()
}

// untilFired answers once the store holds a timeout. It calls sent first.
type untilFired struct {
	s    *Store
	sent func()
}

func (a untilFired) Prepare(r effects.Request) (effects.Prepared, error) {
	return releaseAdapter{}.Prepare(r)
}
func (a untilFired) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	a.sent()
	for ctx.Err() == nil {
		a.s.mu.Lock()
		fired, err := waitFired(ctx, a.s.conn, RunID{"r", 1}, 2)
		a.s.mu.Unlock()
		if err != nil {
			break
		}
		if fired {
			return releaseAdapter{"validated"}.Execute(ctx, p)
		}
		time.Sleep(time.Millisecond)
	}
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
}

// A server that applies the request and never answers sees one request, even
// though the run asks again.
func TestSilentServerSeesOneRequest(t *testing.T) {
	var seen atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		<-r.Context().Done()
	}))
	defer server.Close()
	adapter := effects.Func("test/post/v1", map[string]effects.ToolFunc{"call": func(ctx context.Context, _ effects.Request) (map[string]recordschema.Value, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
		if err != nil {
			return nil, err
		}
		response, err := server.Client().Do(request)
		if err != nil {
			return nil, err
		}
		return nil, errors.Join(errors.New("unexpected answer"), response.Body.Close())
	}})
	f := newCall(t, oneCall(ask("b"), await("b", 500, 6)))
	options := RunOptions{MaxSteps: 50, MaxDispatch: 50, ExternalTimeout: time.Second, Adapters: map[string]effects.Adapter{"model": adapter}}
	if r := f.run(options); !r.Quiescent || !r.NextDeadline.Equal(time.UnixMilli(1500)) {
		t.Fatalf("%+v", r)
	}
	f.clock.now = 1500
	f.restart()
	f.run(options)
	f.ends("disposition.b", Text(duplicateDisposition))
	if seen.Load() != 1 {
		t.Fatalf("the server saw %d requests", seen.Load())
	}
	f.valid()
}

// A program with a deadline on a call gets the timed form of the release
// line, which also allows releases without being asked to.
func TestCallTimerFormats(t *testing.T) {
	scoped := func(p *Provision) { p.AssetScopes = map[string][]string{} }
	for _, tc := range []struct {
		adjust  func(*Provision)
		created int
	}{{func(*Provision) {}, 170}, {func(p *Provision) { p.UnknownRelease = true }, 170}, {scoped, 172}} {
		f := newCall(t, oneCall(), tc.adjust)
		if schema, user := schemaPairAt(t, f.path); schema != tc.created || user != tc.created {
			t.Errorf("created %d/%d, want %d", schema, user, tc.created)
		}
		f.valid()
	}
	// A stage 1 program gets this line only together with UnknownRelease.
	f := newTimed(t, oneQuestion(500), func(p *Provision) { p.UnknownRelease = true })
	if schema, _ := schemaPairAt(t, f.path); schema != 170 {
		t.Errorf("timed store with releases has format %d", schema)
	}
	f.run(RunOptions{})
	f.valid()

	run := RunID{"r", 1}
	for name, adjust := range map[string]func(*Provision){
		"composition": func(p *Provision) {
			p.Composition = &CompositionProvision{Version: compositionDrainProtocolVersion, Roots: []ResourceRoot{{Run: run, Members: []RunID{run}, Limits: ResourceLimits{MaxInvocations: 1, MaxCreatedRuns: 1, MaxDepth: 1, MaxEffects: 1, MaxInFlight: 1}}}}
		},
		"peer settlement":  func(p *Provision) { p.PeerSettlement = true },
		"no admission log": func(p *Provision) { p.WithoutAdmissionLog = true },
		"no list segments": func(p *Provision) { p.WithoutListSegments = true },
		"protocol store":   func(p *Provision) { p.Protocol = ProtocolVersion },
	} {
		p := callProvision(t, oneCall())
		adjust(&p)
		s, err := Create(f.ctx, filepath.Join(t.TempDir(), "refused.sqlite"), p, DefaultLimits())
		if !errors.Is(err, ErrVersion) {
			t.Errorf("%s: %v, want ErrVersion", name, err)
		}
		if err == nil {
			s.Close()
		}
	}
}

// Each check of the call ledger rejects a store that was edited to break it,
// with every digest and chain value of the log recomputed.
func TestCallReplayChecks(t *testing.T) {
	sent := func(f *timedFixture) { // sent at 1000, timed out at 1500
		f.commit(2)
		gateWith(f.T, f.ctx, f.s, callID, "validated")
		f.clock.now = 1500
		f.run(f.silent())
	}
	unsent := func(f *timedFixture) {
		f.commit(2)
		f.clock.now = 1500
		f.run(f.silent())
	}
	late := func(f *timedFixture) {
		f.commit(2)
		c := gateWith(f.T, f.ctx, f.s, callID, "validated")
		f.clock.now = 1500
		f.account(c)
		f.run(f.silent())
	}
	firing := firingFor(RunID{"r", 1}, 2).ID
	withdrawal := withdrawalObservationID(callID)
	setSent := func(f *timedFixture, sent bool) {
		raw, err := json.Marshal(callFiring(RunID{"r", 1}, 2, sent))
		if err != nil {
			f.Fatal(err)
		}
		execOne(f.T, f.s, "UPDATE observations SET descriptor=? WHERE id=?", raw, firing)
	}
	for _, tc := range []struct {
		name, want string
		seed, edit func(*timedFixture)
	}{
		{"sent call reported as unsent", "is not the derived one", sent, func(f *timedFixture) { setSent(f, false) }},
		{"unsent call reported as sent", "is not the derived one", unsent, func(f *timedFixture) { setSent(f, true) }},
		{"withdrawal removed", "in place", unsent, func(f *timedFixture) {
			execOne(f.T, f.s, "DELETE FROM withdrawn_calls")
			execOne(f.T, f.s, "DELETE FROM observations WHERE id=?", withdrawal)
			f.dropRecord("withdraw", refJSON(f.T, callID))
			f.dropRecord("observation", refJSON(f.T, withdrawal))
		}},
		{"withdrawal altered", "is not the derived one", unsent, func(f *timedFixture) {
			execOne(f.T, f.s, "UPDATE observations SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'\"withdrawn\"','\"validated\"') AS BLOB) WHERE id=?", withdrawal)
		}},
		{"withdrawal logged apart from its timeout", "was not logged with its timeout", unsent, func(f *timedFixture) {
			swapLogRecords(f.T, f.s, "observation", refJSON(f.T, withdrawal), "withdraw", refJSON(f.T, callID))
		}},
		{"withdrawal of a sent call", "also attempted", sent, func(f *timedFixture) {
			raw, err := json.Marshal(withdrawalObservation(f.intent(callID), recordschema.Record{"answer": {Kind: "string", MaxBytes: 20}}))
			if err != nil {
				f.Fatal(err)
			}
			execOne(f.T, f.s, "INSERT INTO observations(id,subject,generation,descriptor) VALUES(?,'r',1,?)", withdrawal, raw)
			execOne(f.T, f.s, "INSERT INTO withdrawn_calls VALUES(?,'r',1,2,?)", callID, withdrawal)
			f.addRecord("observation", refJSON(f.T, withdrawal))
			f.addRecord("withdraw", refJSON(f.T, callID))
		}},
		{"gate at the deadline", "at or after its deadline", sent, func(f *timedFixture) {
			// Closed runs are exempt, so this one is left open.
			execOne(f.T, f.s, "UPDATE gate_readings SET reading=1500 WHERE intent_id=?", callID)
		}},
		{"gate without its reading", "disagree about a deadline", sent, func(f *timedFixture) {
			execOne(f.T, f.s, "DELETE FROM gate_readings")
		}},
		{"wait for another call", "and retained as for", sent, func(f *timedFixture) {
			execOne(f.T, f.s, "UPDATE call_waits SET call='other' WHERE sequence=2")
		}},
		{"wait without its call", "and retained as for", sent, func(f *timedFixture) {
			execOne(f.T, f.s, "DELETE FROM call_waits WHERE sequence=2")
		}},
		{"result moved before the timeout", "had ended the wait", late, func(f *timedFixture) {
			swapLogRecords(f.T, f.s, "observation", refJSON(f.T, firing), "observation", refJSON(f.T, f.resultOf(callID)))
		}},
		{"refusal without its observation", "was not retained with its observation", sent, func(f *timedFixture) {
			repeat := `["r",1,4,0]`
			o := f.resultOf(repeat)
			execOne(f.T, f.s, "DELETE FROM settlements WHERE intent_id=?", repeat)
			execOne(f.T, f.s, "DELETE FROM admissions WHERE observation_id=?", o)
			execOne(f.T, f.s, "DELETE FROM observations WHERE id=?", o)
			f.dropRecord("observation", refJSON(f.T, o))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			more := []Instruction{question(0, 1, -1)} // which keeps the run open
			if strings.HasPrefix(tc.name, "refusal") {
				more = append([]Instruction{ask("b")}, more...)
			}
			f := newCall(t, oneCall(more...))
			tc.seed(f)
			f.valid()
			execAny(t, f.s, "PRAGMA foreign_keys=OFF")
			tc.edit(f)
			f.redigestAll()
			err := f.replay()
			if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("replay: %v, want ErrCorrupt naming %q", err, tc.want)
			}
		})
	}
	t.Run("log left alone", func(t *testing.T) {
		f := newCall(t, oneCall(question(0, 1, -1)))
		sent(f)
		execOne(t, f.s, "UPDATE gate_readings SET reading=reading+1")
		requireAdmissionFailure(t, f.path, "gate")
	})
	// A fence decision that was edited together with its result.
	t.Run("repeat allowed", func(t *testing.T) {
		f := newCall(t, oneCall(ask("b"), question(0, 1, -1)))
		sent(f)
		execOne(t, f.s, "UPDATE adapter_attempts SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'\"Allowed\":false,\"Reason\":\"unresolved_duplicate\"','\"Allowed\":true,\"Reason\":\"committed\"') AS BLOB) WHERE intent_id=?", `["r",1,4,0]`)
		f.redigestAll()
		if err := f.replay(); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("replay: %v", err)
		}
	})
}

func (f *timedFixture) resultOf(id string) string {
	f.Helper()
	var observation string
	if err := f.s.conn.QueryRowContext(f.ctx, "SELECT observation_id FROM settlements WHERE intent_id=?", id).Scan(&observation); err != nil {
		f.Fatal(err)
	}
	return observation
}

func (f *timedFixture) intent(id string) Intent {
	f.Helper()
	i, err := loadIntent(f.ctx, f.s.conn, id)
	if err != nil {
		f.Fatal(err)
	}
	return i.Intent
}

// redigestAll recomputes the records of a store with deadlines on calls.
func (f *timedFixture) redigestAll() {
	f.Helper()
	for _, r := range readLog(f.T, f.s.conn) {
		if r.Kind == "store" || r.Kind == "run" || r.Kind == "commit" {
			continue
		}
		digest, err := admissionDigest(f.ctx, f.s.conn, admissionRecordTagV5, r.Kind, r.Ref, 0)
		if errors.Is(err, errAdmissionRowMissing) {
			continue
		}
		if err != nil {
			f.Fatal(err)
		}
		execOne(f.T, f.s, "UPDATE admission_log SET digest=? WHERE position=?", digest, r.Position)
	}
	rechainFrom(f.T, f.s, 1)
}

// Random schedules of sending, answering, restarting, releasing, admitting
// input and moving the clock, also backwards. The store must replay after them, no call may have been sent twice, and no request may have been sent
// while an identical one had timed out and its result was unread.
func TestCallDeadlineRandomSchedules(t *testing.T) {
	code := []Instruction{start(),
		ask("a"), await("a", 300, 3),
		ask("b"), await("b", 200, 5),
		await("a", 400, 6),
		ask("c"), await("c", 100, 8),
		await("b", 100, 9),
		ask("d"), await("d", 300, 11),
		end()}
	seeds := 60
	if testing.Short() {
		seeds = 10
	}
	var timeouts, withdrawals, duplicates, releases int
	for seed := range seeds {
		r := rand.New(rand.NewSource(int64(seed)))
		f := newCall(t, code)
		sent := map[string]int{}
		var open []adapterCompletion
		step := ""
		for n := 0; n < 40 && current(t, f.s, "r").Projection.Status == "open"; n++ {
			switch k := r.Intn(12); {
			case k < 3:
				step = "clock"
				f.clock.now += int64(r.Intn(200))
			case k == 3:
				step = "clock back"
				f.clock.now -= int64(r.Intn(150))
			case k == 4:
				step = "restart"
				f.restart()
			case k == 5 && len(open) > 0:
				step = "answer"
				i := r.Intn(len(open))
				f.account(open[i])
				open = append(open[:i], open[i+1:]...)
			case k == 6:
				step = "release"
				bases, err := f.s.UnknownBases(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, b := range bases {
					if _, err = f.s.ReleaseUnknown(f.ctx, b, "test"); err == nil {
						releases++
					} else if !errors.Is(err, ErrReleaseRefused) {
						t.Fatal(err)
					}
				}
			case k < 9:
				step = "send"
				pending, err := f.s.pendingDeliveries(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, d := range pending {
					w, err := f.s.prepareAdapterWork(f.ctx, d.intent, map[string]effects.Adapter{"model": releaseAdapter{"validated"}}, time.Second)
					if err != nil {
						t.Fatal(err)
					}
					if w != nil {
						sent[d.intent]++
						open = append(open, transportAdapter(f.ctx, *w))
					}
				}
			default:
				step = "commit"
				if _, _, err := f.s.fireDue(f.ctx); err != nil {
					t.Fatal(err)
				}
				ready, err := f.s.selectReady(f.ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if ready != nil {
					if _, err = f.s.Commit(f.ctx, ready.authority, ready.observation); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Checking every step of every schedule would take a minute.
			if seed%6 != 0 && current(t, f.s, "r").Projection.Status == "open" && n != 39 {
				continue
			}
			if err := f.replay(); err != nil {
				t.Fatalf("seed %d, step %d (%s): %v", seed, n, step, err)
			}
			if _, err := InspectExecution(f.ctx, f.path, DefaultLimits()); err != nil {
				t.Fatalf("seed %d, step %d (%s): inspect: %v", seed, n, step, err)
			}
		}
		for id, n := range sent {
			if n != 1 || count(t, f.s, "withdrawn_calls WHERE intent_id='"+id+"'") != 0 {
				t.Fatalf("seed %d: call %s was sent %d times or withdrawn", seed, id, n)
			}
			repeat, err := repeatsBySteps(f, id)
			if err != nil || repeat {
				t.Fatalf("seed %d: %s repeats a call whose outcome was unknown (%v)", seed, id, err)
			}
		}
		timeouts += f.firings()
		withdrawals += count(t, f.s, "withdrawn_calls")
		duplicates += count(t, f.s, "adapter_attempts WHERE CAST(descriptor AS TEXT) LIKE '%unresolved_duplicate%'")
		f.s.Close()
	}
	t.Logf("%d timeouts, %d withdrawals, %d refused repeats, %d releases", timeouts, withdrawals, duplicates, releases)
	if timeouts == 0 || withdrawals == 0 || duplicates == 0 || releases == 0 {
		t.Fatal("the schedules do not reach every case")
	}
}

// repeatsBySteps decides from the run's steps alone, without the runtime's
// rule, whether the run made the call id when it had been told that an earlier
// one was sent and timed out, or was released, and had not read its result.
// Every call in the program is the same request.
func repeatsBySteps(f *timedFixture, id string) (bool, error) {
	rows, err := f.s.conn.QueryContext(f.ctx, "SELECT successor FROM history ORDER BY sequence")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	unknown := map[string]bool{}
	for rows.Next() {
		var raw []byte
		var after Projection
		if err = rows.Scan(&raw); err == nil {
			err = json.Unmarshal(raw, &after)
		}
		if err != nil {
			return false, err
		}
		data := after.Data
		for _, name := range []string{"a", "b", "c", "d"} {
			call, ok := data[name]
			if !ok || call.Text == id {
				continue
			}
			if data["sent."+name].Flag {
				unknown[call.Text] = true
			}
			if d := data["disposition."+name].Text; d == releasedDisposition {
				unknown[call.Text] = true
			} else if d != "" {
				unknown[call.Text] = false
			}
		}
		for _, name := range []string{"a", "b", "c", "d"} {
			if data[name].Text == id {
				for _, u := range unknown {
					if u {
						return true, nil
					}
				}
				return false, nil
			}
		}
	}
	return false, errors.Join(rows.Err(), fmt.Errorf("no step made %s", id))
}

// Only the runtime says "withdrawn" in a store that can withdraw a call.
// Elsewhere an adapter may still use the word.
func TestWithdrawnIsReservedForDeadlines(t *testing.T) {
	f := newCall(t, oneCall())
	f.commit(2)
	f.account(gateWith(t, f.ctx, f.s, callID, withdrawnDisposition))
	f.run(f.silent())
	f.ends("disposition.a", Text("protocol_invalid"))
	f.valid()

	path, id := releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false)
	s := openRelease(t, path)
	defer s.Close()
	if err := s.accountAdapter(t.Context(), gateWith(t, t.Context(), s, id, withdrawnDisposition)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20}); err != nil {
		t.Fatal(err)
	}
	if got := current(t, s, "agent").Projection.Data["disposition"].Text; got != withdrawnDisposition {
		t.Fatalf("disposition %q", got)
	}
}
