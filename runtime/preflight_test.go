package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// desk is a store whose adapters record every use. An adapter that is only
// checked for must not be used at all, so Prepare counts too.
type desk struct {
	t    *testing.T
	path string
	used []string
	// during runs inside the named adapter's Execute.
	during map[string]func(*runtime.Store)
	store  *runtime.Store
}

type deskAdapter struct {
	d    *desk
	name string
}

func (a deskAdapter) Prepare(r effects.Request) (effects.Prepared, error) {
	a.d.used = append(a.d.used, "prepare "+a.name)
	return effects.Prepared{Request: r, Protocol: "test/desk", MaxResponseBytes: 1024}, nil
}

func (a deskAdapter) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	a.d.used = append(a.d.used, "execute "+a.name)
	if f := a.d.during[a.name]; f != nil {
		f(a.d.store)
	}
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: map[string]schema.Value{}}
}

func newDesk(t *testing.T, app author.Application, edit func(*runtime.Provision)) *desk {
	t.Helper()
	p, err := app.Provision()
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&p)
	}
	d := &desk{t: t, path: filepath.Join(t.TempDir(), "desk.sqlite"), during: map[string]func(*runtime.Store){}}
	s, err := runtime.Create(t.Context(), d.path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	return d
}

// run reopens the store and runs it with the named adapters.
func (d *desk) run(o runtime.RunOptions, names ...string) (runtime.RunReport, error) {
	d.t.Helper()
	s, err := runtime.Open(d.t.Context(), d.path, runtime.DefaultLimits())
	if err != nil {
		d.t.Fatal(err)
	}
	defer s.Close()
	d.store, d.used = s, nil
	o.Adapters = map[string]effects.Adapter{}
	for _, name := range names {
		o.Adapters[name] = deskAdapter{d, name}
	}
	if o.MaxSteps == 0 {
		o.MaxSteps = 200
	}
	if o.MaxDispatch == 0 {
		o.MaxDispatch = 50
	}
	return s.Run(d.t.Context(), o)
}

// refused checks that a run reports exactly the missing adapters, given as
// "capability/effect subject", and that it used none of the others.
func (d *desk) refused(err error, want ...string) {
	d.t.Helper()
	var missing *runtime.MissingAdaptersError
	if !errors.As(err, &missing) || !errors.Is(err, runtime.ErrCapabilityUnavailable) {
		d.t.Fatalf("got %v, want missing %v", err, want)
	}
	var got []string
	for _, m := range missing.Missing {
		got = append(got, fmt.Sprintf("%s/%s %s", m.Capability, m.Effect, m.Run.Subject))
	}
	if !slices.Equal(got, want) {
		d.t.Fatalf("missing %v, want %v", got, want)
	}
}

func (d *desk) usedOnly(want ...string) {
	d.t.Helper()
	var all []string
	for _, name := range want {
		all = append(all, "prepare "+name, "execute "+name)
	}
	if !slices.Equal(d.used, all) {
		d.t.Fatalf("used %v, want %v", d.used, all)
	}
}

func callAndWait(name string) []author.Step {
	return []author.Step{author.Request(name+"_req", name, nil, nil), author.Await(name, name+"_req", map[string]string{schema.ResultValid: name + "_ok"})}
}

// deskProgram declares an effect of the same name for every capability.
func deskProgram(t *testing.T, capabilities []string, steps ...[]author.Step) author.Artifact {
	t.Helper()
	d := author.Definition{Name: "desk", Effects: map[string]author.Effect{}, Steps: slices.Concat(append(steps, []author.Step{author.Success()})...),
		Ports: map[string]author.Port{"go": {Peer: "local", Local: true, Obligation: "go", Receive: schema.Record{"far": {Kind: "bool"}}}}}
	for _, name := range capabilities {
		d.Effects[name] = author.Effect{Capability: name}
	}
	a, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func one(a author.Artifact) author.Application { return author.Application{"agent": {Artifact: a}} }

var required = runtime.RunOptions{RequireAdapters: true}

func TestRequireAdaptersFirstRun(t *testing.T) {
	program := deskProgram(t, []string{"book", "email", "log"}, callAndWait("book"), callAndWait("email"), callAndWait("log"))
	d := newDesk(t, one(program), nil)
	_, err := d.run(required, "book")
	d.refused(err, "email/email agent", "log/log agent")
	d.usedOnly()
	if want := `adapter capability unavailable: no adapter "email" for effect "email"; no adapter "log" for effect "log"`; err.Error() != want {
		t.Errorf("%q, want %q", err, want)
	}
	inspection, err := runtime.Inspect(t.Context(), d.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(inspection.Tables["adapter_attempts"]); n != 0 {
		t.Fatalf("%d attempts reserved", n)
	}
	// The refusal costs nothing: the same store goes on with all of them.
	if report, err := d.run(required, "book", "email", "log", "extra"); err != nil || len(report.OpenRuns) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	d.usedOnly("book", "email", "log")
	if _, err = runtime.Replay(t.Context(), d.path, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
}

// Without the option nothing changes: a run sends what it can first.
func TestAdaptersNotRequiredByDefault(t *testing.T) {
	d := newDesk(t, one(deskProgram(t, []string{"book", "email"}, callAndWait("book"), callAndWait("email"))), nil)
	_, err := d.run(runtime.RunOptions{}, "book")
	var missing *runtime.MissingAdaptersError
	if !errors.Is(err, runtime.ErrCapabilityUnavailable) || errors.As(err, &missing) {
		t.Fatal(err)
	}
	d.usedOnly("book")
}

// A resumed run needs only what it can still request.
func TestRequireAdaptersResumedRun(t *testing.T) {
	program := deskProgram(t, []string{"book", "email", "log"}, callAndWait("book"), callAndWait("email"), callAndWait("log"))
	d := newDesk(t, one(program), nil)
	if _, err := d.run(runtime.RunOptions{}, "book"); !errors.Is(err, runtime.ErrCapabilityUnavailable) {
		t.Fatal(err)
	}
	_, err := d.run(required, "book", "email")
	d.refused(err, "log/log agent")
	d.usedOnly()
	if report, err := d.run(required, "email", "log"); err != nil || len(report.OpenRuns) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	d.usedOnly("email", "log")
}

// A declared effect counts only while a step that requests it can be reached.
func TestRequireAdaptersUnusedEffects(t *testing.T) {
	names := []string{"book", "far", "unused"}
	program := deskProgram(t, names, []author.Step{
		author.Receive("go", map[string]string{"far": "far"}),
		author.IfEqual(author.Var("far"), author.Boolean(true), callAndWait("far"), nil),
	}, callAndWait("book"))
	d := newDesk(t, one(program), nil)
	// Nothing is requested yet, so nothing is missing.
	if _, err := d.run(required); err != nil {
		t.Fatal(err)
	}
	admit := func(far bool) {
		s, err := runtime.Open(t.Context(), d.path, runtime.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err = s.AdmitInput(t.Context(), runtime.Input{TransportID: "go", LogicalID: "go", Target: "agent", Obligation: "go", Payload: map[string]schema.Value{"far": schema.Bool(far)}}); err != nil {
			t.Fatal(err)
		}
	}
	admit(false)
	// The run has passed the branch by the time it calls anything.
	if report, err := d.run(required, "book"); err != nil || len(report.OpenRuns) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	d.usedOnly("book")

	// A branch still ahead counts, whichever way it would go.
	ahead := deskProgram(t, names, callAndWait("book"), []author.Step{author.IfEqual(author.Var("book_ok"), author.Boolean(false), callAndWait("far"), nil)})
	d = newDesk(t, one(ahead), nil)
	_, err := d.run(required, "book")
	d.refused(err, "far/far agent")
	d.usedOnly()
}

// Every open run of the store counts, because a Run serves them all.
func TestRequireAdaptersAcrossRuns(t *testing.T) {
	d := newDesk(t, author.Application{
		"a": {Artifact: deskProgram(t, []string{"book"}, callAndWait("book"))},
		"b": {Artifact: deskProgram(t, []string{"email"}, callAndWait("email"))},
	}, nil)
	_, err := d.run(required, "book")
	d.refused(err, "email/email b")
	d.usedOnly()
}

func TestRequireAdaptersAfterUpgrade(t *testing.T) {
	names := []string{"book", "email", "sms"}
	before := deskProgram(t, names, callAndWait("book"), callAndWait("email"))
	after := deskProgram(t, names, callAndWait("book"), callAndWait("email"), callAndWait("sms"))
	run := runtime.RunID{Subject: "agent", Generation: 1}
	upgradable := func(p *runtime.Provision) { p.Upgrades = true }
	upgrade := func(s *runtime.Store) {
		if _, err := s.UpgradeRun(t.Context(), run, after.Program()); err != nil {
			t.Error(err)
		}
	}
	t.Run("between runs", func(t *testing.T) {
		d := newDesk(t, one(before), upgradable)
		if _, err := d.run(runtime.RunOptions{}, "book"); !errors.Is(err, runtime.ErrCapabilityUnavailable) {
			t.Fatal(err)
		}
		s, err := runtime.Open(t.Context(), d.path, runtime.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		upgrade(s)
		s.Close()
		_, err = d.run(required, "email")
		d.refused(err, "sms/sms agent")
		d.usedOnly()
	})
	// The upgrade commits while the first call is running. The second is
	// checked against the new version.
	t.Run("during a run", func(t *testing.T) {
		d := newDesk(t, one(before), upgradable)
		d.during["book"] = upgrade
		_, err := d.run(required, "book", "email")
		d.refused(err, "sms/sms agent")
		d.usedOnly("book")
		if report, err := d.run(required, "email", "sms"); err != nil || len(report.OpenRuns) != 0 {
			t.Fatalf("%+v %v", report, err)
		}
	})
}

// A Func adapter without the effect's function is as good as missing.
func TestRequireAdaptersFunctionNames(t *testing.T) {
	d := newDesk(t, one(deskProgram(t, []string{"book", "email"}, callAndWait("book"), callAndWait("email"))), nil)
	s, err := runtime.Open(t.Context(), d.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	nothing := func(context.Context, effects.Request) (map[string]schema.Value, error) {
		t.Error("called")
		return nil, nil
	}
	_, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: 50, MaxDispatch: 10, RequireAdapters: true, Adapters: map[string]effects.Adapter{
		"book":  effects.Func("test/book", map[string]effects.ToolFunc{"book": nothing}),
		"email": effects.Func("test/email", map[string]effects.ToolFunc{"mail": nothing}),
	}})
	d.refused(err, "email/email agent")
	var missing *runtime.MissingAdaptersError
	if errors.As(err, &missing); !missing.Missing[0].Registered {
		t.Fatal(err)
	}
	if want := `adapter capability unavailable: adapter "email" has no function for effect "email"`; err.Error() != want {
		t.Fatalf("%q, want %q", err, want)
	}
}

// The adapters of a sub-agent count from the start, under its caller.
func TestRequireAdaptersSubAgent(t *testing.T) {
	child, err := author.Compile(author.Definition{Name: "child", Effects: map[string]author.Effect{"search": {Capability: "search"}},
		Ports: map[string]author.Port{"public": {Peer: "caller", Obligation: "work", Receive: schema.Record{}, Send: schema.Record{"ok": {Kind: "bool"}}}},
		Steps: slices.Concat([]author.Step{author.Receive("public", nil)}, callAndWait("search"), []author.Step{author.Send("public", map[string]author.Expr{"ok": author.Var("search_ok")}), author.Success()})})
	if err != nil {
		t.Fatal(err)
	}
	template, err := author.NewTemplate(author.Application{"entry": {Artifact: child}}, "entry", "public")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := author.Compile(author.Definition{Name: "parent", Effects: map[string]author.Effect{"book": {Capability: "book"}}, Invocations: map[string]author.Template{"child": template},
		Steps: append(callAndWait("book"), author.Invoke("pending", "child", nil, nil),
			author.AwaitInvocation("child", "pending", author.InvocationOutcomeBindings{Status: "status", Reason: "reason", ResponsePresent: "present"}), author.Success())})
	if err != nil {
		t.Fatal(err)
	}
	d := newDesk(t, one(parent), func(p *runtime.Provision) {
		root := runtime.RunID{Subject: "agent", Generation: 1}
		p.Composition.Roots = []runtime.ResourceRoot{{Run: root, Members: []runtime.RunID{root}, Templates: []string{template.ID()}, Capabilities: []string{"book", "search"},
			Limits: runtime.ResourceLimits{MaxInvocations: 1, MaxCreatedRuns: 1, MaxDepth: 1, MaxEffects: 4, MaxInFlight: 1}}}
	})
	_, err = d.run(required, "book")
	d.refused(err, "search/search agent")
	d.usedOnly()
	if report, err := d.run(required, "book", "search"); err != nil || len(report.OpenRuns) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	d.usedOnly("book", "search")
}

// A worker that a supervisor can retry starts again from its first step.
func TestRequireAdaptersRetriedWorker(t *testing.T) {
	worker := author.Definition{Name: "worker", Effects: map[string]author.Effect{"book": {Capability: "book"}, "email": {Capability: "email"}},
		Steps: slices.Concat(callAndWait("book"), callAndWait("email"), []author.Step{author.Failure()})}
	supervisor := author.Definition{Name: "supervisor", Supervises: map[string]author.Supervision{"worker": {Worker: "W", Obligation: "done", Operations: []string{"Retry"}}},
		Steps: []author.Step{
			author.AwaitTerminal("worker", author.Integer(1), map[string]string{"outcome": "outcome"}),
			author.RequestLifecycle("retry", "worker", "Retry", author.Integer(1), nil),
			author.AwaitLifecycle("worker", "retry", author.Integer(1), map[string]string{"accepted": "accepted"}),
			author.Success()}}
	w, err := author.Compile(worker)
	if err != nil {
		t.Fatal(err)
	}
	s, err := author.Compile(supervisor)
	if err != nil {
		t.Fatal(err)
	}
	d := newDesk(t, author.Application{"S": {Artifact: s}, "W": {Artifact: w}}, nil)
	if _, err = d.run(runtime.RunOptions{}, "book"); !errors.Is(err, runtime.ErrCapabilityUnavailable) {
		t.Fatal(err)
	}
	// W itself needs only email from here. Its next generation books again.
	_, err = d.run(required, "email")
	d.refused(err, "book/book S")
	d.usedOnly()
}

// A call that was already attempted is never sent again, so a process without
// its adapter has nothing to refuse.
func TestRequireAdaptersIgnoresAttemptedCalls(t *testing.T) {
	d := newDesk(t, one(deskProgram(t, []string{"book", "email"}, callAndWait("book"), callAndWait("email"))), nil)
	s, err := runtime.Open(t.Context(), d.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.Run(t.Context(), runtime.RunOptions{MaxSteps: 50, MaxDispatch: 10, Adapters: map[string]effects.Adapter{
		"book": effects.Func("test/book", map[string]effects.ToolFunc{"book": func(context.Context, effects.Request) (map[string]schema.Value, error) {
			return nil, errors.New("connection lost")
		}})}})
	if err != nil || len(report.UnknownAdapters) != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	s.Close()
	if report, err = d.run(required); err != nil || len(report.UnknownAdapters) != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	d.usedOnly()
}
