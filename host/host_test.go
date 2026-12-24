package host_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var job = schema.Record{"n": {Kind: "int"}}
var answer = schema.Record{"text": {Kind: "string", MaxBytes: 64}}

type doubler struct {
	calls       atomic.Int32
	disposition string
}

func (*doubler) Prepare(r effects.Request) (effects.Prepared, error) {
	if err := job.Validate(r.Payload); err != nil {
		return effects.Prepared{}, err
	}
	return effects.Prepared{Request: effects.Copy(r), Protocol: "doubler/v1", MaxResponseBytes: 128}, nil
}

func (d *doubler) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	d.calls.Add(1)
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: d.disposition}
	if d.disposition == "validated" {
		c.Payload = map[string]schema.Value{"text": schema.Text("ok")}
	}
	return c
}

func testApp(t *testing.T, d *doubler) host.App {
	t.Helper()
	return host.App{
		Name: "test",
		Provision: func(args []string) (runtime.Provision, error) {
			if len(args) != 0 {
				return runtime.Provision{}, host.ErrUsage
			}
			a, err := author.Compile(author.Definition{
				Name: "job", Outputs: answer,
				Ports:   map[string]author.Port{"jobs": {Peer: "local", Local: true, Obligation: "job", Receive: job}},
				Effects: map[string]author.Effect{"work": {Capability: "worker", Input: job, Output: answer}},
				Steps: []author.Step{
					author.Receive("jobs", map[string]string{"n": "n"}),
					author.Request("call", "work", map[string]author.Expr{"n": author.Var("n")}, nil),
					author.Await("work", "call", map[string]string{"text": "text", schema.ResultValid: "ok"}),
					author.IfEqual(author.Var("ok"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
				},
			})
			if err != nil {
				return runtime.Provision{}, err
			}
			return author.Application{"worker": {Artifact: a}}.Provision()
		},
		Input: func(args []string) (runtime.Input, error) {
			if len(args) != 1 {
				return runtime.Input{}, host.ErrUsage
			}
			return runtime.Input{TransportID: "t-" + args[0], LogicalID: "job-" + args[0], Target: "worker", Generation: 1,
				Obligation: "job", Payload: map[string]schema.Value{"n": schema.Int(int64(len(args[0])))}}, nil
		},
		Adapters: func(_ string, args []string) (map[string]effects.Adapter, error) {
			if len(args) == 1 && args[0] == "--offline" {
				return nil, nil
			}
			return map[string]effects.Adapter{"worker": d}, nil
		},
	}
}

func execute(t *testing.T, a host.App, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := a.Execute(t.Context(), args, &out); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func TestCommandsRunAJobAcrossInvocations(t *testing.T) {
	d := &doubler{disposition: "validated"}
	a := testApp(t, d)
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	if out := execute(t, a, "status", store); out != "worker/1 open waiting for input job\n" {
		t.Fatalf("status before input: %q", out)
	}
	execute(t, a, "admit", store, "x")
	if out := execute(t, a, "run", store, "--offline"); !strings.Contains(out, "waiting for an adapter") || d.calls.Load() != 0 {
		t.Fatalf("offline run: %q calls=%d", out, d.calls.Load())
	}
	if out := execute(t, a, "status", store); !strings.Contains(out, "worker work: requested, not yet sent") {
		t.Fatalf("status with retained request: %q", out)
	}
	if out := execute(t, a, "run", store); !strings.Contains(out, "open=0") || d.calls.Load() != 1 {
		t.Fatalf("run: %q calls=%d", out, d.calls.Load())
	}
	// Redelivery of the same input does not start a second job.
	execute(t, a, "admit", store, "x")
	execute(t, a, "run", store)
	if d.calls.Load() != 1 {
		t.Fatalf("redelivered input caused %d calls", d.calls.Load())
	}
	if out := execute(t, a, "status", store); out != "worker/1 succeeded\n" {
		t.Fatalf("status after run: %q", out)
	}
	if out := execute(t, a, "replay", store); out != "replay: commits=5 requests=1 succeeded=1; no calls made\n" {
		t.Fatalf("replay: %q", out)
	}
}

func TestUnknownOutcomeIsReportedAndNotResent(t *testing.T) {
	d := &doubler{disposition: "unknown"}
	a := testApp(t, d)
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	execute(t, a, "admit", store, "x")
	if out := execute(t, a, "run", store); !strings.Contains(out, "open=1 unresolved=1") {
		t.Fatalf("run: %q", out)
	}
	execute(t, a, "run", store)
	if d.calls.Load() != 1 {
		t.Fatalf("unknown outcome was resent: %d calls", d.calls.Load())
	}
	if out := execute(t, a, "status", store); !strings.Contains(out, "worker work: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again") {
		t.Fatalf("status: %q", out)
	}
}

func TestUsageAndRejection(t *testing.T) {
	d := &doubler{disposition: "validated"}
	a := testApp(t, d)
	store := filepath.Join(t.TempDir(), "s.sqlite")
	for _, args := range [][]string{nil, {"init"}, {"bogus", store}, {"status", store, "extra"}, {"replay", store, "extra"}, {"init", store, "extra"}} {
		if err := a.Execute(t.Context(), args, new(bytes.Buffer)); !errors.Is(err, host.ErrUsage) {
			t.Fatalf("%v: want ErrUsage, got %v", args, err)
		}
	}
	noInput := a
	noInput.Input = nil
	if err := noInput.Execute(t.Context(), []string{"admit", store, "x"}, new(bytes.Buffer)); !errors.Is(err, host.ErrUsage) {
		t.Fatalf("admit without Input hook: %v", err)
	}
	if strings.Contains(noInput.Usage(), "admit") || !strings.Contains(a.Usage(), "test admit STORE") {
		t.Fatalf("usage text:\n%s\n%s", a.Usage(), noInput.Usage())
	}
	execute(t, a, "init", store)
	if err := a.Execute(t.Context(), []string{"init", store}, new(bytes.Buffer)); err == nil {
		t.Fatal("init over an existing store succeeded")
	}
	// A wrong generation is refused by the runtime and reported as ErrRejected.
	bad := a
	bad.Input = func(args []string) (runtime.Input, error) {
		in, err := a.Input(args)
		in.Generation = 2
		return in, err
	}
	if err := bad.Execute(t.Context(), []string{"admit", store, "x"}, new(bytes.Buffer)); !errors.Is(err, host.ErrRejected) {
		t.Fatalf("want ErrRejected, got %v", err)
	}
}

func TestCustomStatusReplacesSummary(t *testing.T) {
	a := testApp(t, &doubler{disposition: "validated"})
	a.Status = func(s *runtime.ExecutionSnapshot, out io.Writer) error {
		_, err := fmt.Fprintf(out, "runs=%d\n", len(s.Runs))
		return err
	}
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	if out := execute(t, a, "status", store); out != "runs=1\n" {
		t.Fatalf("status: %q", out)
	}
}

// twoCalls books and then emails, through two capabilities. With branch, it
// emails only if the booking failed. The adapters are the ones named, and
// "misnamed" is an email adapter whose function has another name.
func twoCalls(t *testing.T, calls *[]string, branch bool, options runtime.RunOptions, registered ...string) host.App {
	t.Helper()
	call := func(name string) []author.Step {
		return []author.Step{author.Request(name+"_req", name, nil, nil), author.Await(name, name+"_req", map[string]string{schema.ResultValid: name + "_ok"})}
	}
	steps := append(call("book"), call("email")...)
	if branch {
		steps = append(call("book"), author.IfEqual(author.Var("book_ok"), author.Boolean(false), call("email"), nil))
	}
	program, err := author.Compile(author.Definition{Name: "two", Effects: map[string]author.Effect{"book": {Capability: "book"}, "email": {Capability: "email"}},
		Steps: append(steps, author.Success())})
	if err != nil {
		t.Fatal(err)
	}
	return host.App{
		Name: "two",
		Provision: func([]string) (runtime.Provision, error) {
			return author.Application{"agent": {Artifact: program}}.Provision()
		},
		Adapters: func(string, []string) (map[string]effects.Adapter, error) {
			out := map[string]effects.Adapter{}
			for _, name := range registered {
				capability, function := name, name
				if name == "misnamed" {
					capability, function = "email", "mail"
				}
				out[capability] = effects.Func("test/"+capability, map[string]effects.ToolFunc{function: func(context.Context, effects.Request) (map[string]schema.Value, error) {
					*calls = append(*calls, capability)
					return map[string]schema.Value{}, nil
				}})
			}
			return out, nil
		},
		Options: options,
	}
}

// Without RunOptions.RequireAdapters, the run command does what it did in
// v0.4: the output, errors and calls under "off" were recorded there. With it,
// nothing is sent. An error is exit status 1.
func TestRunWithAMissingAdapter(t *testing.T) {
	const waiting = "; waiting for an adapter this process did not register (adapter capability unavailable: "
	type result struct {
		out, err string
		calls    int
	}
	for name, c := range map[string]struct {
		branch      bool
		maxDispatch int
		adapters    []string
		off, on     result
	}{
		"missing": {adapters: []string{"book"},
			off: result{out: "run: steps=3 dispatched=2" + waiting + "\"email\")\n", calls: 1},
			on:  result{out: "run: steps=1 dispatched=0" + waiting + "no adapter \"email\" for effect \"email\")\n"}},
		"function missing": {adapters: []string{"book", "misnamed"},
			off: result{err: `adapter configuration/preparation rejected for capability "email" effect "email"`, calls: 1},
			on:  result{err: `adapter capability unavailable: adapter "email" has no function for effect "email"`}},
		"missing on a branch not taken": {branch: true, adapters: []string{"book"},
			off: result{out: "run: steps=4 dispatched=1 open=0\n", calls: 1},
			on:  result{out: "run: steps=1 dispatched=0" + waiting + "no adapter \"email\" for effect \"email\")\n"}},
		"missing after the budget ends": {maxDispatch: 1, adapters: []string{"book"},
			off: result{err: "dispatch budget exhausted: resource limit", calls: 1},
			on:  result{out: "run: steps=1 dispatched=0" + waiting + "no adapter \"email\" for effect \"email\")\n"}},
		"none registered": {
			off: result{out: "run: steps=1 dispatched=1" + waiting + "\"book\")\n"},
			on:  result{out: "run: steps=1 dispatched=0" + waiting + "no adapter \"book\" for effect \"book\"; no adapter \"email\" for effect \"email\")\n"}},
		"none missing": {adapters: []string{"book", "email"},
			off: result{out: "run: steps=5 dispatched=2 open=0\n", calls: 2},
			on:  result{out: "run: steps=5 dispatched=2 open=0\n", calls: 2}},
	} {
		for _, require := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", name, require), func(t *testing.T) {
				var calls []string
				app := twoCalls(t, &calls, c.branch, runtime.RunOptions{MaxDispatch: c.maxDispatch, RequireAdapters: require}, c.adapters...)
				store := filepath.Join(t.TempDir(), "s.sqlite")
				execute(t, app, "init", store)
				var out strings.Builder
				err := app.Execute(t.Context(), []string{"run", store}, &out)
				got, want := result{out: out.String(), calls: len(calls)}, c.off
				if require {
					want = c.on
				}
				if err != nil {
					got.err = err.Error()
				}
				if got != want {
					t.Fatalf("got  %+v\nwant %+v", got, want)
				}
			})
		}
	}
}

// A run that has passed a call needs no adapter for it.
func TestRunRequiresOnlyRemainingAdapters(t *testing.T) {
	var calls []string
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, twoCalls(t, &calls, false, runtime.RunOptions{}), "init", store)
	execute(t, twoCalls(t, &calls, false, runtime.RunOptions{}, "book"), "run", store)
	if out := execute(t, twoCalls(t, &calls, false, runtime.RunOptions{RequireAdapters: true}, "email"), "run", store); !strings.Contains(out, "open=0") || len(calls) != 2 {
		t.Fatalf("%q, calls %v", out, calls)
	}
}
