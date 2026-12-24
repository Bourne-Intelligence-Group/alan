package executor_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Programs of these tests: "a" is the agent that is upgraded. It hears its
// user on port go, tells "b" things on port tell, and may call the effects e
// and f.

func short(max int) schema.Record { return schema.Record{"text": {Kind: "string", MaxBytes: max}} }

func agent(steps ...author.Step) author.Definition {
	effect := func(capability string) author.Effect {
		return author.Effect{Capability: capability, Input: short(40), Output: short(40)}
	}
	return author.Definition{
		Name:    "agent",
		Effects: map[string]author.Effect{"e": effect("cap-e"), "f": effect("cap-f")},
		Ports: map[string]author.Port{
			"go":   {Local: true, Peer: "local", Obligation: "go", Receive: short(40)},
			"tell": {Peer: "b", Obligation: "tell", Send: short(40)},
		},
		Steps: append(steps, author.Success()),
	}
}

func hear(into string) author.Step { return author.Receive("go", map[string]string{"text": into}) }
func tell(what author.Expr) author.Step {
	return author.Send("tell", map[string]author.Expr{"text": what})
}
func call(handle, effect, text string) author.Step {
	return author.Request(handle, effect, map[string]author.Expr{"text": author.String(text)}, nil)
}
func await(effect, handle, into string) author.Step {
	return author.Await(effect, handle, map[string]string{"text": into})
}
func let(name, value string) author.Step { return author.Set(name, author.String(value)) }

func artifact(t *testing.T, d author.Definition) executor.Artifact {
	t.Helper()
	a, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	return a.Program()
}

// answers replies "<capability>: <text>" to each call, or leaves its outcome
// unknown.
type answers struct {
	unknown bool
	sent    []string
}

func (a *answers) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: r, Protocol: "test/upgrade", MaxResponseBytes: 1024}, nil
}

func (a *answers) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	a.sent = append(a.sent, p.Request.ID)
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	if !a.unknown {
		c.Disposition = "validated"
		c.Payload = map[string]schema.Value{"text": executor.Text("re: " + p.Request.Payload["text"].Text)}
	}
	return c
}

type upgraded struct {
	*testing.T
	ctx     context.Context
	path    string
	s       *executor.Store
	adapter *answers
	inputs  int
}

var subjectA = executor.RunID{Subject: "a", Generation: 1}

func startAgent(t *testing.T, d author.Definition, adjust ...func(author.Application, *executor.Provision)) *upgraded {
	t.Helper()
	a, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := author.Compile(author.Definition{
		Name:  "peer",
		Ports: map[string]author.Port{"tell": {Peer: "a", Obligation: "tell", Receive: short(40)}},
		Steps: []author.Step{author.Repeat(9, author.Receive("tell", map[string]string{"text": "heard"})), author.Success()},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := author.Application{"a": {Artifact: a}, "b": {Artifact: peer}}
	for _, f := range adjust {
		f(app, nil)
	}
	provision, err := app.Provision()
	if err != nil {
		t.Fatal(err)
	}
	p := executor.Provision(provision)
	p.Upgrades = true
	for _, f := range adjust {
		f(nil, &p)
	}
	f := &upgraded{T: t, ctx: executor.ProductionFormatsForUpgrades(t.Context()), path: filepath.Join(t.TempDir(), "agents.sqlite"), adapter: &answers{}}
	if f.s, err = executor.Create(f.ctx, f.path, p, executor.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.s.Close() })
	return f
}

func (f *upgraded) run() {
	f.Helper()
	if _, err := f.s.Run(f.ctx, executor.RunOptions{MaxSteps: 500, MaxDispatch: 100, Adapters: map[string]effects.Adapter{"cap-e": f.adapter, "cap-f": f.adapter}}); err != nil {
		f.Fatal(err)
	}
}

// step commits steps of the agent that need no observation, and sends nothing.
func (f *upgraded) step(n int) {
	f.Helper()
	for range n {
		if _, err := f.s.Commit(f.ctx, f.state().Authority(), ""); err != nil {
			f.Fatal(err)
		}
	}
}

func (f *upgraded) state() executor.RunState {
	f.Helper()
	r, err := f.s.Snapshot(f.ctx, subjectA)
	if err != nil {
		f.Fatal(err)
	}
	return r
}

func (f *upgraded) say(text string) executor.AdmissionResult {
	f.Helper()
	f.inputs++
	id := "input-" + string(rune('0'+f.inputs))
	r, err := f.s.AdmitInput(f.ctx, executor.Input{TransportID: id, LogicalID: id, Target: "a", Obligation: "go", Payload: map[string]schema.Value{"text": executor.Text(text)}})
	if err != nil {
		f.Fatal(err)
	}
	return r
}

func (f *upgraded) upgrade(d author.Definition) executor.RunState {
	f.Helper()
	r, err := f.s.UpgradeRun(f.ctx, subjectA, artifact(f.T, d))
	if err != nil {
		f.Fatal(err)
	}
	if now := f.state(); now.ProgramID != r.ProgramID || now.Projection.PC != r.Projection.PC || now.ProgramID != artifact(f.T, d).ID {
		f.Fatalf("returned %+v, state is %+v", r, now)
	}
	return r
}

// heard lists what the agent told b, in order.
func (f *upgraded) heard() []string {
	f.Helper()
	snap := f.inspect()
	out := []string{}
	for _, o := range snap.Operations {
		if o.Kind == "message" && o.Run.Subject == "a" {
			out = append(out, o.Payload["text"].Text)
		}
	}
	return out
}

func (f *upgraded) inspect() *executor.ExecutionSnapshot {
	f.Helper()
	snap, err := executor.InspectExecution(f.ctx, f.path, executor.DefaultLimits())
	if err != nil {
		f.Fatal(err)
	}
	return snap
}

func (f *upgraded) replay() error {
	_, err := executor.Replay(f.ctx, f.path, executor.DefaultLimits())
	return err
}

// valid checks the store with replay and inspection, and after a reopening.
func (f *upgraded) valid() {
	f.Helper()
	if err := f.replay(); err != nil {
		f.Fatal(err)
	}
	f.inspect()
	if err := f.s.Close(); err != nil {
		f.Fatal(err)
	}
	var err error
	if f.s, err = executor.Open(f.ctx, f.path, executor.DefaultLimits()); err != nil {
		f.Fatal(err)
	}
}

func (f *upgraded) count(table string) (n int) {
	f.Helper()
	f.s.QueryForTest(f.T, &n, "SELECT count(*) FROM "+table)
	return n
}

// ledger counts the rows of every table.
func (f *upgraded) ledger() map[string]int {
	f.Helper()
	var tables string
	f.s.QueryForTest(f.T, &tables, "SELECT group_concat(name) FROM sqlite_master WHERE type='table'")
	out := map[string]int{}
	for _, table := range strings.Split(tables, ",") {
		out[table] = f.count(table)
	}
	return out
}

// Each case drives the old version to a point, upgrades, and says what must
// happen. The names in parentheses are the counterexamples of alan-research
// phase5a/06-proofs.md.
func TestUpgradeRules(t *testing.T) {
	v := author.Var
	again := func(f *upgraded) { f.run() }
	said := func(texts ...string) func(*upgraded) {
		return func(f *upgraded) {
			for _, s := range texts {
				f.say(s)
			}
			f.run()
		}
	}
	steps := func(n int) func(*upgraded) { return func(f *upgraded) { f.step(n) } }
	unknown := func(f *upgraded) { f.adapter.unknown = true; f.run() }
	with := func(d author.Definition, change func(*author.Definition)) author.Definition {
		change(&d)
		return d
	}
	fault := author.Add("broken", author.Integer(1<<62), author.Integer(1<<62))
	loop := func(rows int, body ...author.Step) []author.Step {
		out := []author.Step{}
		for range rows {
			out = append(out, author.Append("rows", map[string]author.Expr{"n": author.String("row")}))
		}
		return append(out, author.ForEach(v("rows"), map[string]string{"n": "x"}, body...))
	}
	listed := func(steps ...author.Step) author.Definition {
		return with(agent(steps...), func(d *author.Definition) {
			d.Collections = map[string]schema.Field{"rows": {Kind: "list", MaxItems: 3, MaxBytes: 512, Element: schema.Record{"n": {Kind: "string", MaxBytes: 8}}}}
		})
	}

	for _, tc := range []struct {
		name     string
		from, to author.Definition
		drive    func(*upgraded)
		refused  string   // the reason, or "" for an upgrade that is made
		after    []string // what b hears in all, once the user said "more"
	}{
		{"another prompt after a message", agent(hear("x"), hear("y"), call("h", "e", "old"), await("e", "h", "r"), tell(author.String("done"))),
			agent(hear("x"), hear("y"), call("h", "e", "new"), await("e", "h", "r"), tell(author.String("done"))), said("one"), "", []string{"done"}},
		{"one more local step before a request (D1)", agent(call("h", "e", "q"), await("e", "h", "r"), hear("x")),
			agent(let("x", "1"), call("h", "e", "q"), await("e", "h", "r"), hear("x")), again, "", []string{}},
		{"one local step less before a request (D1)", agent(let("x", "1"), let("x", "2"), call("h", "e", "q"), await("e", "h", "r"), hear("x")),
			agent(let("x", "3"), call("h", "e", "q"), await("e", "h", "r"), hear("x")), again, "", []string{}},
		{"open request crosses the upgrade", agent(call("h", "e", "q"), await("e", "h", "r"), tell(author.String("done"))),
			agent(call("h", "e", "q"), await("e", "h", "s"), call("k", "f", "more"), await("f", "k", "r"), tell(author.String("done"))), steps(1), "", []string{"done"}},
		{"same events in another order (D2)", agent(tell(author.String("q")), hear("x"), hear("y")),
			agent(hear("x"), tell(author.String("q")), hear("y")), said("one"), executor.UpgradeHistoryDiffers, nil},
		{"handle forgotten (D3)", agent(call("h", "e", "q"), hear("x"), await("e", "h", "r")),
			agent(call("h", "e", "q"), let("h", ""), hear("x")), steps(1), executor.UpgradeResultAbandoned, nil},
		{"handle the old version had abandoned", agent(call("h", "e", "q"), hear("x")),
			agent(call("h", "e", "q"), let("h", ""), hear("x")), steps(1), "", []string{}},
		{"fails before its reply (R° allows less)", agent(hear("x"), tell(author.String("reply"))),
			agent(hear("x"), fault, tell(author.String("reply"))), again, "", nil},
		{"another outcome", agent(hear("x")),
			with(agent(hear("x")), func(d *author.Definition) { d.Steps[len(d.Steps)-1] = author.Failure() }), again, executor.UpgradeProtocolChanged, nil},
		{"waits for an effect before its reply (R° allows less)", agent(hear("x"), tell(author.String("reply"))),
			agent(hear("x"), call("h", "e", "q"), await("e", "h", "r"), tell(author.String("reply"))), again, "", []string{"reply"}},
		{"second await starves the reply (S4)", agent(call("h", "e", "q"), hear("x"), await("e", "h", "r"), tell(v("r"))),
			agent(call("h", "e", "q"), hear("x"), await("e", "h", "s"), await("e", "h", "r"), tell(v("r"))), steps(1), executor.UpgradeProtocolChanged, nil},
		{"port used only in the past changes (R3)", agent(hear("x"), call("h", "e", "q"), await("e", "h", "r"), tell(author.String("done"))),
			with(agent(hear("x"), call("h", "e", "q"), await("e", "h", "r"), tell(author.String("done"))), func(d *author.Definition) {
				port := d.Ports["go"]
				port.Receive = short(4)
				d.Ports["go"] = port
			}), func(f *upgraded) { f.adapter.unknown = true; f.say("one"); f.run() }, executor.UpgradePortsChanged, nil},
		{"binding an exhausted loop keeps (next's exits)", listed(append([]author.Step{let("x", "A"), hear("y")}, append(loop(0, let("z", "")), tell(v("x")))...)...),
			listed(append([]author.Step{let("x", "B"), hear("y")}, append(loop(0, let("z", "")), tell(v("x")))...)...), again, executor.UpgradeStateDiffers, nil},
		{"old version waits forever, the new one goes on (R° allows more)", agent(hear("x"), call("h", "e", "q"), await("e", "h", "r"), tell(author.String("reply"))),
			agent(hear("x"), tell(author.String("reply"))), again, "", []string{"reply"}},
		{"sent text changes", agent(hear("x"), tell(author.String("A"))),
			agent(hear("x"), tell(author.String("B"))), again, executor.UpgradeProtocolChanged, nil},
		{"remembered value differs (R2)", agent(let("x", "A"), hear("y"), tell(v("x"))),
			agent(let("x", "B"), hear("y"), tell(v("x"))), again, executor.UpgradeStateDiffers, nil},
		{"variables renamed", agent(let("x", "A"), hear("y"), tell(v("x")), tell(v("y"))),
			agent(let("p", "A"), hear("q"), tell(v("p")), tell(v("q"))), again, "", []string{"A", "more"}},
		{"two variables become one", agent(hear("x"), hear("y"), tell(v("x")), tell(v("y"))),
			agent(hear("x"), hear("x"), tell(v("x")), tell(v("x"))), again, executor.UpgradeProtocolChanged, nil},
		{"what an effect decides changes", agent(hear("x"), call("h", "e", "old"), await("e", "h", "r"), tell(v("r"))),
			agent(hear("x"), call("h", "e", "new"), await("e", "h", "r"), tell(v("r"))), again, executor.UpgradeProtocolChanged, nil},
		{"condition that decides a message changes (S2)", agent(hear("x"), author.IfEqual(v("x"), author.String("A"), nil, []author.Step{tell(author.String("extra"))}), tell(author.String("end"))),
			agent(hear("x"), author.IfEqual(v("x"), author.String("B"), nil, []author.Step{tell(author.String("extra"))}), tell(author.String("end"))), again, executor.UpgradeProtocolChanged, nil},
		{"past request differs", agent(call("h", "e", "old"), await("e", "h", "r"), hear("x")),
			agent(call("h", "e", "new"), await("e", "h", "r"), hear("x")), again, executor.UpgradeHistoryDiffers, nil},
		{"open effect declared differently", agent(call("h", "e", "q"), hear("x"), await("e", "h", "r")),
			with(agent(call("h", "e", "q"), hear("x"), await("e", "h", "r")), func(d *author.Definition) {
				e := d.Effects["e"]
				e.Output = short(9)
				d.Effects["e"] = e
			}), steps(1), executor.UpgradeDeclarationChanged, nil},
		{"new version would have ended", agent(hear("x"), hear("y")), agent(hear("x")), said("one"), executor.UpgradeHistoryDiffers, nil},
		{"upgrade in a loop", listed(loop(2, hear("y"), tell(v("x")))...),
			listed(loop(2, hear("y"), let("note", "new"), tell(v("x")))...), said("one"), "", []string{"row", "row"}},
		{"upgrade before the first commit", agent(hear("x"), tell(v("x"))), agent(hear("x"), let("note", ""), tell(v("x"))), func(*upgraded) {}, "", []string{"more"}},
		{"effect without a permission", agent(hear("x")),
			with(agent(hear("x"), call("h", "g", "q"), await("g", "h", "r")), func(d *author.Definition) { d.Effects["g"] = d.Effects["e"] }), again, executor.UpgradeNotGranted, nil},
		{"new required input", agent(hear("x")),
			with(agent(hear("x")), func(d *author.Definition) { d.Inputs = short(4) }), again, executor.UpgradeStartInvalid, nil},
		{"supervision", agent(hear("x")),
			with(agent(hear("x")), func(d *author.Definition) {
				d.Supervises = map[string]author.Supervision{"w": {Worker: "b", Obligation: "end", Operations: []string{"Retry"}}}
			}), again, executor.UpgradeUnsupportedProgram, nil},
		{"unanswered call, extra call later", agent(call("h", "e", "q"), await("e", "h", "r"), tell(author.String("done"))),
			agent(call("h", "e", "q"), await("e", "h", "r"), call("k", "f", "q"), await("f", "k", "r"), tell(author.String("done"))), unknown, "", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startAgent(t, tc.from)
			tc.drive(f)
			before, was, sent := f.ledger(), f.state(), len(f.adapter.sent)
			_, err := f.s.UpgradeRun(f.ctx, subjectA, artifact(t, tc.to))
			var refusal *executor.UpgradeRefusal
			if errors.As(err, &refusal); tc.refused != "" {
				if refusal == nil || refusal.Reason != tc.refused || !errors.Is(err, executor.ErrUpgradeRefused) {
					t.Fatalf("%v, want %s", err, tc.refused)
				}
				if now := f.state(); !maps.Equal(before, f.ledger()) || now.ProgramID != was.ProgramID {
					t.Fatalf("a refusal changed %v to %v", before, f.ledger())
				}
				f.valid()
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// Only the version, its record and its program are new.
			want := maps.Clone(before)
			want["run_transitions"]++
			want["admission_log"]++
			want["programs"]++
			if got := f.ledger(); !maps.Equal(got, want) || len(f.adapter.sent) != sent {
				t.Fatalf("the upgrade left %v, want %v", got, want)
			}
			f.valid()
			f.say("more")
			if tc.after == nil {
				return // the new version fails on its own step
			}
			f.run()
			if got := f.heard(); !slices.Equal(got, tc.after) {
				t.Fatalf("b heard %q, want %q", got, tc.after)
			}
			if ids := slices.Clone(f.adapter.sent); len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(f.adapter.sent) {
				t.Fatalf("a request was sent twice: %q", ids)
			}
			f.valid()
		})
	}
}

// Requests to upgrade something that cannot be.
func TestUpgradePreconditions(t *testing.T) {
	next := agent(hear("x"), let("y", ""))
	refused := func(f *upgraded, id executor.RunID, want string) {
		f.Helper()
		_, err := f.s.UpgradeRun(f.ctx, id, artifact(f.T, next))
		var r *executor.UpgradeRefusal
		if !errors.As(err, &r) || r.Reason != want {
			f.Fatalf("%v, want %s", err, want)
		}
	}
	f := startAgent(t, agent(hear("x")))
	refused(f, executor.RunID{Subject: "nobody", Generation: 1}, executor.UpgradeRunMissing)
	refused(f, executor.RunID{Subject: "a", Generation: 2}, executor.UpgradeRunMissing)
	if same, err := f.s.UpgradeRun(f.ctx, subjectA, artifact(t, agent(hear("x")))); err != nil || same.ProgramID != f.state().ProgramID || f.count("run_transitions") != 0 {
		t.Fatalf("upgrade to the same version: %+v, %v", same, err)
	}
	bad := artifact(t, next)
	bad.Bytes = append(bad.Bytes, ' ')
	if _, err := f.s.UpgradeRun(f.ctx, subjectA, bad); err == nil {
		t.Fatal("accepted a program under another program's ID")
	}
	f.say("end")
	f.run()
	refused(f, subjectA, executor.UpgradeRunNotCurrent)
	// Repeating a committed upgrade succeeds even once the run has ended.
	if _, err := f.s.UpgradeRun(f.ctx, subjectA, artifact(t, agent(hear("x")))); err != nil {
		t.Fatal(err)
	}

	plain := startAgent(t, agent(hear("x")), func(_ author.Application, p *executor.Provision) {
		if p != nil {
			p.Upgrades = false
		}
	})
	if _, err := plain.s.UpgradeRun(plain.ctx, subjectA, artifact(t, next)); !errors.Is(err, executor.ErrVersion) {
		t.Fatalf("store without upgrades: %v", err)
	}
}

// The model's answer decides how a tool loop ends, so its instructions are
// part of what others see (docs/agent-upgrades.md).
func TestUpgradeToolLoopInstructions(t *testing.T) {
	loop := func(instructions string) author.Definition {
		d, err := author.ToolLoop(author.ToolLoopOptions{Name: "loop", Turns: 2, Instructions: instructions, ModelCapability: "cap-e", TaskBytes: 40, AnswerBytes: 40, TextBytes: 40,
			Tools: map[string]author.Tool{"look": {Capability: "cap-f", Input: schema.Record{"word": {Kind: "string", MaxBytes: 40}}, Output: short(40)}}})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	f := startAgent(t, loop("old"), func(app author.Application, _ *executor.Provision) {
		if app != nil {
			delete(app, "b")
			app["a"] = author.Instance{Artifact: app["a"].Artifact, Inputs: map[string]schema.Value{"task": executor.Text("x")}}
		}
	})
	_, err := f.s.UpgradeRun(f.ctx, subjectA, artifact(t, loop("new")))
	var r *executor.UpgradeRefusal
	if !errors.As(err, &r) || r.Reason != executor.UpgradeProtocolChanged {
		t.Fatalf("%v", err)
	}
}

// A run can be upgraded many times, also twice at one place, and back.
func TestUpgradesInSequence(t *testing.T) {
	version := func(prompt string) author.Definition {
		return agent(hear("x"), let("note", prompt), hear("y"), call("h", "e", prompt), await("e", "h", "r"), tell(author.Var("y")))
	}
	f := startAgent(t, version("0"))
	f.upgrade(version("1"))
	f.upgrade(version("2"))
	f.upgrade(version("0"))
	f.say("one")
	f.run()
	f.valid()
	f.upgrade(version("3"))
	f.valid() // a new owner, so a later epoch
	f.upgrade(version("4"))
	pending := f.say("two").ObservationID // admitted under 4 and carried by the next one
	last := f.upgrade(version("5"))
	f.valid()
	run, ok := f.inspect().Run(subjectA)
	if !ok || len(run.Upgrades) != 6 || run.Upgrades[0].After != 0 || run.Upgrades[3].After == 0 || run.Upgrades[5].ToProgramID != last.ProgramID || run.ProgramID != last.ProgramID {
		t.Fatalf("upgrades %+v", run.Upgrades)
	}
	var carried string
	f.s.QueryForTest(t, &carried, "SELECT carried FROM run_transitions ORDER BY after DESC, ordinal DESC LIMIT 1")
	if want, _ := json.Marshal([]string{pending}); carried != string(want) {
		t.Fatalf("carried %s, want %s", carried, pending)
	}
	f.run()
	if got := f.state(); got.Projection.Status != "succeeded" || got.Projection.Data["r"].Text != "re: 5" || !slices.Equal(f.heard(), []string{"two"}) {
		t.Fatalf("ended as %+v, b heard %q", got, f.heard())
	}
	f.valid()
}

// A retry starts from the beginning, with the version that ran last. The
// decision keeps the version it saw.
func TestRetryAfterUpgrade(t *testing.T) {
	first, second := agent(hear("x"), hear("y"), tell(author.Var("y"))), agent(hear("x"), let("v", "2"), hear("y"), tell(author.Var("y")))
	for _, d := range []*author.Definition{&first, &second} {
		d.Steps[len(d.Steps)-1] = author.Failure()
	}
	third := second
	third.Steps = slices.Concat(second.Steps[:1], []author.Step{let("v", "3")}, second.Steps[2:])
	boss, err := author.Compile(author.Definition{
		Name:       "boss",
		Supervises: map[string]author.Supervision{"a": {Worker: "a", Obligation: "end", Operations: []string{"Retry"}}},
		Steps: []author.Step{author.Repeat(2,
			author.AwaitTerminal("a", author.Var("n"), nil),
			author.RequestLifecycle("retry", "a", "Retry", author.Var("n"), nil),
			author.AwaitLifecycle("a", "retry", author.Var("n"), nil),
			author.Add("n", author.Var("n"), author.Integer(1))), author.Success()},
		Values: map[string]schema.Value{"n": executor.Int(1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := startAgent(t, first, func(app author.Application, _ *executor.Provision) {
		if app != nil {
			app["boss"] = author.Instance{Artifact: boss}
		}
	})
	f.say("one")
	f.run()
	f.upgrade(second)
	f.say("two")
	f.run()
	retried := executor.RunID{Subject: "a", Generation: 2}
	run, err := f.s.Snapshot(f.ctx, retried)
	if err != nil || run.ProgramID != artifact(t, second).ID || run.Projection.PC != 0 {
		t.Fatalf("retry %+v, %v", run, err)
	}
	f.valid()
	if _, err = f.s.UpgradeRun(f.ctx, subjectA, artifact(t, third)); !errors.Is(err, executor.ErrUpgradeRefused) {
		t.Fatalf("upgraded a replaced generation: %v", err)
	}
	if _, err = f.s.UpgradeRun(f.ctx, retried, artifact(t, third)); err != nil {
		t.Fatal(err)
	}
	f.say("three")
	f.say("four")
	f.run()
	if run, err = f.s.Snapshot(f.ctx, executor.RunID{Subject: "a", Generation: 3}); err != nil || run.ProgramID != artifact(t, third).ID {
		t.Fatalf("second retry %+v, %v", run, err)
	}
	f.valid()
	// The retry must start with the version its decision names.
	f.s.EditForTest(t, "UPDATE runs SET program_id=? WHERE subject='a' AND generation=2", artifact(t, first).ID)
	f.s.EditForTest(t, "UPDATE run_transitions SET from_program=? WHERE subject='a' AND generation=2", artifact(t, first).ID)
	f.s.RedigestForTest(t)
	if err = f.replay(); !errors.Is(err, executor.ErrCorrupt) {
		t.Fatalf("replay: %v", err)
	}
	if _, err = executor.InspectExecution(f.ctx, f.path, executor.DefaultLimits()); !errors.Is(err, executor.ErrCorrupt) {
		t.Fatalf("inspection: %v", err)
	}
}

// An upgrade that commits after a runner picked the run's next step makes it
// pick again. It never runs a step of the old version from the new state.
func TestUpgradeWhileRunning(t *testing.T) {
	long := func(note string) author.Definition {
		return agent(author.Repeat(40, let("note", note)), hear("x"), tell(author.Var("x")))
	}
	f := startAgent(t, long("0"))
	versions := []author.Definition{long("1"), agent(hear("x"), tell(author.Var("x"))), long("2")}
	done := make(chan error, 1)
	started := make(chan struct{})
	seen := 0
	ctx := boundary.WithObserver(f.ctx, func(_ context.Context, e boundary.Event) error {
		if seen++; seen == 3 {
			close(started)
		}
		return nil
	})
	go func() {
		<-started
		for _, d := range versions {
			a, err := author.Compile(d)
			if err == nil {
				_, err = f.s.UpgradeRun(f.ctx, subjectA, a.Program())
			}
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for finished := false; !finished; {
		if _, err := f.s.Run(ctx, executor.RunOptions{MaxSteps: 500, MaxDispatch: 100}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			finished = true
		default:
		}
	}
	f.say("hello")
	f.run()
	if got := f.heard(); !slices.Equal(got, []string{"hello"}) || f.count("run_transitions") != 3 {
		t.Fatalf("b heard %q", got)
	}
	f.valid()
}

// Replay derives every upgrade again. Each edit below is made with all digests
// and the chain of the log recomputed, so that only that check can notice.
func TestUpgradeReplayChecks(t *testing.T) {
	v1 := agent(hear("x"), let("v", "1"), hear("y"), tell(author.Var("y")))
	v2 := agent(hear("x"), let("v", "2"), hear("y"), tell(author.Var("y")))
	v3 := agent(hear("x"), let("v", "3"), hear("y"), tell(author.Var("y")))
	other := agent(hear("x"), let("v", "2"), hear("y"), tell(author.String("other")))
	const at = " WHERE subject='a' AND ordinal=0"
	for _, tc := range []struct {
		name, want string
		edit       func(*upgraded)
	}{
		{"state altered", "from another state", func(f *upgraded) {
			f.s.EditForTest(f.T, `UPDATE run_transitions SET successor=CAST(replace(CAST(successor AS TEXT),'"Text":"2"','"Text":"9"') AS BLOB)`+at)
		}},
		{"version the rules refuse", "protocol_changed", func(f *upgraded) {
			a := artifact(f.T, other)
			f.s.EditForTest(f.T, "INSERT INTO programs(id,semantics,bytes) VALUES(?,?,?)", a.ID, a.Semantics, a.Bytes)
			f.s.EditForTest(f.T, "UPDATE run_transitions SET to_program=?"+at, a.ID)
			f.s.EditForTest(f.T, "UPDATE run_transitions SET from_program=? WHERE ordinal=1", a.ID)
		}},
		{"chain of versions broken", "does not follow", func(f *upgraded) {
			f.s.EditForTest(f.T, "UPDATE run_transitions SET from_program=to_program WHERE ordinal=1")
		}},
		{"unknown rules", "does not follow", func(f *upgraded) {
			f.s.EditForTest(f.T, "UPDATE run_transitions SET guard='alan/upgrade-guard/v0'"+at)
		}},
		{"carried message left out", "pending messages", func(f *upgraded) {
			f.s.EditForTest(f.T, "UPDATE run_transitions SET carried=CAST('[]' AS BLOB)"+at)
		}},
		{"owner from the future", "owner epoch", func(f *upgraded) {
			f.s.EditForTest(f.T, "UPDATE run_transitions SET epoch=99"+at)
		}},
		{"first upgrade removed", "does not follow", func(f *upgraded) {
			f.s.EditForTest(f.T, "DELETE FROM run_transitions"+at)
			f.s.DropRecordForTest(f.T, "upgrade", `["a",1,2,0]`)
		}},
		{"last upgrade removed", "", func(f *upgraded) {
			f.s.EditForTest(f.T, "DELETE FROM run_transitions WHERE ordinal=1")
			f.s.DropRecordForTest(f.T, "upgrade", `["a",1,2,1]`)
		}},
		{"moved before the last commit", "", func(f *upgraded) {
			f.s.EditForTest(f.T, "UPDATE run_transitions SET after=after-1")
			f.s.EditForTest(f.T, `UPDATE admission_log SET ref=replace(ref,'"a",1,2,','"a",1,1,') WHERE kind='upgrade'`)
		}},
		{"logged in another order", "out of its place", func(f *upgraded) {
			f.s.SwapRecordsForTest(f.T, "upgrade", `["a",1,2,0]`, "upgrade", `["a",1,2,1]`)
		}},
		{"message logged after the upgrade", "pending messages", func(f *upgraded) {
			var ref string
			f.s.QueryForTest(f.T, &ref, "SELECT carried FROM run_transitions LIMIT 1") // a list of one ID, as a log reference is
			f.s.SwapRecordsForTest(f.T, "observation", ref, "upgrade", `["a",1,2,1]`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startAgent(t, v1)
			f.say("one")
			f.run()
			// Two upgrades after commit 2, the second message pending at both.
			if got := f.state().Sequence; got != 2 {
				t.Fatalf("the run is at %d", got)
			}
			f.say("two")
			f.upgrade(v2)
			f.upgrade(v3)
			f.valid()
			tc.edit(f)
			f.s.RedigestForTest(t)
			err := f.replay()
			if !errors.Is(err, executor.ErrCorrupt) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("replay: %v, want ErrCorrupt naming %q", err, tc.want)
			}
			if s, err := executor.Open(f.ctx, f.path, executor.DefaultLimits()); err == nil {
				s.Close()
				t.Fatal("opened the edited store")
			}
		})
	}
	t.Run("log left alone", func(t *testing.T) {
		f := startAgent(t, v1)
		f.upgrade(v2)
		f.s.EditForTest(t, "UPDATE run_transitions SET epoch=epoch+0, guard='x'")
		if err := f.replay(); !errors.Is(err, executor.ErrCorrupt) || !strings.Contains(err.Error(), "upgrade") {
			t.Fatal(err)
		}
	})
}

// A failure around the commit leaves all of the upgrade or none of it.
func TestUpgradeCommitBoundaries(t *testing.T) {
	stop := errors.New("stopped")
	for point, made := range map[string]bool{"upgrade.staged": false, "upgrade.committed": true} {
		f := startAgent(t, agent(hear("x"), tell(author.Var("x"))))
		next := artifact(t, agent(hear("x"), let("v", ""), tell(author.Var("x"))))
		ctx := boundary.WithObserver(f.ctx, func(_ context.Context, e boundary.Event) error {
			if e.Boundary == point {
				return stop
			}
			return nil
		})
		if _, err := f.s.UpgradeRun(ctx, subjectA, next); !errors.Is(err, stop) {
			t.Fatalf("%s: %v", point, err)
		}
		if got := f.state().ProgramID == next.ID; got != made || f.count("run_transitions") != map[bool]int{true: 1}[made] {
			t.Fatalf("%s: upgraded %v", point, got)
		}
		f.valid()
		// Asking again is safe either way.
		if _, err := f.s.UpgradeRun(f.ctx, subjectA, next); err != nil || f.count("run_transitions") != 1 {
			t.Fatalf("%s: %v", point, err)
		}
		f.say("hi")
		f.run()
		if got := f.heard(); !slices.Equal(got, []string{"hi"}) {
			t.Fatalf("b heard %q", got)
		}
		f.valid()
	}
}

// Only the ordinary line has upgrade stores.
func TestUpgradeFormats(t *testing.T) {
	f := startAgent(t, agent(hear("x")))
	if schema, user := executor.SchemaPairForTest(t, f.path); schema != 166 || user != 166 {
		t.Fatalf("created %d/%d", schema, user)
	}
	provision, err := (author.Application{"a": {Artifact: must(author.Compile(author.Definition{Name: "n", Steps: []author.Step{author.Success()}}))}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	sleeper, err := (author.Application{"a": {Artifact: must(author.Compile(author.Definition{Name: "n", Steps: []author.Step{let("x", ""), author.Sleep(author.Integer(1)), author.Success()}}))}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	for name, adjust := range map[string]func(*executor.Provision){
		"release":          func(p *executor.Provision) { p.UnknownRelease = true },
		"peer settlement":  func(p *executor.Provision) { p.PeerSettlement = true },
		"no admission log": func(p *executor.Provision) { p.WithoutAdmissionLog = true },
		"no list segments": func(p *executor.Provision) { p.WithoutListSegments = true },
		"protocol":         func(p *executor.Provision) { p.Protocol = executor.ProtocolVersion },
		"timed waits":      func(p *executor.Provision) { *p = executor.Provision(sleeper) },
	} {
		p := executor.Provision(provision)
		adjust(&p)
		p.Upgrades = true
		if s, err := executor.Create(f.ctx, filepath.Join(t.TempDir(), "refused.sqlite"), p, executor.DefaultLimits()); !errors.Is(err, executor.ErrVersion) {
			if err == nil {
				s.Close()
			}
			t.Errorf("%s: %v, want ErrVersion", name, err)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
