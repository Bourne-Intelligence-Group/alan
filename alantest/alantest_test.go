package alantest_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var agentRun = runtime.RunID{Subject: "agent", Generation: 1}

func text(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

func provision(t testing.TB, turns int) runtime.Provision {
	t.Helper()
	d, err := author.ToolLoop(author.ToolLoopOptions{
		Name: "lookup-agent", Turns: turns, Instructions: "Look the word up, then finish.",
		ModelCapability: "model", TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{
			"define": {Capability: "dictionary", Input: schema.Record{"word": text(32)}, Output: schema.Record{"text": text(128)}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("define durable")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func dictionary() effects.Adapter {
	return effects.Func("alantest-test/dictionary/v1", map[string]effects.ToolFunc{
		"define": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			if r.Payload["word"].Text != "durable" {
				return nil, effects.Known("no_entry")
			}
			return map[string]schema.Value{"text": schema.Text("able to last")}, nil
		},
	})
}

func script() []alantest.Proposal {
	return []alantest.Proposal{
		alantest.Call("define", map[string]schema.Value{"word": schema.Text("durabel")}),
		alantest.Call("define", map[string]schema.Value{"word": schema.Text("durable")}),
		alantest.Finish("durable: able to last"),
	}
}

func agent(t testing.TB, model *alantest.ScriptedModel) alantest.Agent {
	return alantest.Agent{
		Provision: provision(t, 4),
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{"model": model, "dictionary": dictionary()}
		},
	}
}

func TestRunWithScriptedModel(t *testing.T) {
	model := alantest.Model(script()...)
	snap := alantest.Run(t, agent(t, model))
	r, ok := snap.Run(agentRun)
	if !ok || r.Projection.Status != "succeeded" || r.Projection.Data["answer"].Text != "durable: able to last" {
		t.Fatalf("run %+v", r)
	}
	rows, _ := r.Projection.Data["transcript"].Records()
	var results []string
	for _, row := range rows {
		if row["kind"].Text == "result" {
			results = append(results, row["text"].Text)
		}
	}
	if strings.Join(results, "|") != "no_entry|able to last" {
		t.Fatalf("results %q", results)
	}
	if n := len(model.Requests()); n != 3 {
		t.Fatalf("model saw %d requests", n)
	}
}

func TestCheckRestartsAcceptsAToolLoop(t *testing.T) {
	model := alantest.Model(script()...)
	snap := alantest.CheckRestarts(t, agent(t, model))
	if r, _ := snap.Run(agentRun); r == nil || r.Projection.Status != "succeeded" {
		t.Fatalf("restarted run %+v", r)
	}
	// Two stores, three turns each: the script answers by transcript, so the
	// restarted store gets the same answers.
	if n := len(model.Requests()); n != 6 {
		t.Fatalf("model saw %d requests over two stores", n)
	}
}

func TestExhaustedScriptFailsTheRun(t *testing.T) {
	snap := alantest.Run(t, agent(t, alantest.Model(script()[:1]...)))
	r, _ := snap.Run(agentRun)
	if r == nil || r.Projection.Status != "failed" {
		t.Fatalf("run %+v", r)
	}
}

// recorder is a testing.TB that records failures instead of stopping.
type recorder struct {
	testing.TB
	failed atomic.Bool
	logs   []string
}

func (r *recorder) Error(args ...any) {
	r.failed.Store(true)
	r.logs = append(r.logs, fmt.Sprint(args...))
}
func (r *recorder) Errorf(format string, args ...any) { r.Error(fmt.Sprintf(format, args...)) }
func (r *recorder) Fatal(args ...any)                 { r.Error(args...); panic(r) }
func (r *recorder) Fatalf(format string, args ...any) { r.Errorf(format, args...); panic(r) }

func check(t *testing.T, a alantest.Agent) *recorder {
	r := &recorder{TB: t}
	func() {
		defer func() {
			if p := recover(); p != nil && p != r {
				panic(p)
			}
		}()
		alantest.CheckRestarts(r, a)
	}()
	return r
}

func TestCheckRestartsReportsADifferentEnding(t *testing.T) {
	var stores atomic.Int32
	a := agent(t, alantest.Model(script()...))
	a.Adapters = func() map[string]effects.Adapter {
		// The second store's dictionary knows no words, so its run ends
		// with a different transcript.
		second := stores.Add(1) == 2
		dict := effects.Func("alantest-test/dictionary/v1", map[string]effects.ToolFunc{
			"define": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
				if second || r.Payload["word"].Text != "durable" {
					return nil, effects.Known("no_entry")
				}
				return map[string]schema.Value{"text": schema.Text("able to last")}, nil
			},
		})
		return map[string]effects.Adapter{"model": alantest.Model(script()...), "dictionary": dict}
	}
	r := check(t, a)
	if !r.failed.Load() || !strings.Contains(strings.Join(r.logs, "\n"), "differs after restarts") {
		t.Fatalf("difference not reported: %q", r.logs)
	}
}

func TestCheckRestartsAdmitsInputs(t *testing.T) {
	d := author.Definition{
		Name:    "echo",
		Outputs: schema.Record{"word": text(16)},
		Ports:   map[string]author.Port{"in": {Peer: "local", Local: true, Obligation: "word", Receive: schema.Record{"word": text(16)}}},
		Steps: []author.Step{
			author.Receive("in", map[string]string{"word": "word"}),
			author.Success(),
		},
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"echo": {Artifact: artifact}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Inputs:    []runtime.Input{{TransportID: "t-1", LogicalID: "word-1", Target: "echo", Generation: 1, Obligation: "word", Payload: map[string]schema.Value{"word": schema.Text("hello")}}},
	})
	r, _ := snap.Run(runtime.RunID{Subject: "echo", Generation: 1})
	if r == nil || r.Projection.Status != "succeeded" || r.Projection.Data["word"].Text != "hello" {
		t.Fatalf("run %+v", r)
	}
}

// sellTwice asks for one seat twice, one after the other, and keeps both
// answers.
func sellTwice(t *testing.T) runtime.Provision {
	t.Helper()
	sell := func(id, sold string) []author.Step {
		return []author.Step{
			author.Request(id, "sell", map[string]author.Expr{}, nil),
			author.Await("sell", id, map[string]string{schema.ResultValid: sold}),
		}
	}
	artifact, err := author.Compile(author.Definition{
		Name:    "seller",
		Outputs: schema.Record{"first": {Kind: "bool"}, "second": {Kind: "bool"}},
		Effects: map[string]author.Effect{"sell": {Capability: "seats", Input: schema.Record{}, Output: schema.Record{}}},
		Steps:   append(append(sell("one", "first"), sell("two", "second")...), author.Success()),
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// seats sells while *left is positive.
func seats(left *int) map[string]effects.Adapter {
	return map[string]effects.Adapter{"seats": effects.Func("alantest-test/seats/v1", map[string]effects.ToolFunc{
		"sell": func(context.Context, effects.Request) (map[string]schema.Value, error) {
			if *left == 0 {
				return nil, effects.Known("sold_out")
			}
			*left--
			return map[string]schema.Value{}, nil
		},
	})}
}

func TestAdaptersPerOwner(t *testing.T) {
	p := sellTwice(t)
	inMemory := func() map[string]effects.Adapter { left := 1; return seats(&left) }

	// A tool that counts its seats in memory sells one of them again after a
	// real restart. With Adapters the check does not notice.
	if r := check(t, alantest.Agent{Provision: p, Adapters: inMemory}); len(r.logs) != 0 {
		t.Errorf("Adapters: behavior changed: %v", r.logs)
	}
	stores, owners := 0, 0
	r := check(t, alantest.Agent{Provision: p, AdaptersPerOwner: func() func() map[string]effects.Adapter {
		stores++
		return func() map[string]effects.Adapter { owners++; return inMemory() }
	}})
	if len(r.logs) == 0 || !strings.Contains(r.logs[0], "differs after restarts") {
		t.Errorf("the in-memory count was not reported: %v", r.logs)
	}
	if stores != 2 || owners < 4 {
		t.Errorf("%d stores, %d owners", stores, owners)
	}

	// A count outside the process survives, and the check passes.
	r = check(t, alantest.Agent{Provision: p, AdaptersPerOwner: func() func() map[string]effects.Adapter {
		left := 1
		return func() map[string]effects.Adapter { return seats(&left) }
	}})
	if len(r.logs) != 0 {
		t.Errorf("count kept outside the owner: %v", r.logs)
	}

	r = check(t, alantest.Agent{Provision: p, Adapters: inMemory, AdaptersPerOwner: func() func() map[string]effects.Adapter { return inMemory }})
	if len(r.logs) == 0 || !strings.Contains(r.logs[0], "not both") {
		t.Errorf("both fields set: %v", r.logs)
	}
}
