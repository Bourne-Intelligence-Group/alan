package alantest_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func echo() effects.Adapter {
	return effects.Func("test/echo/v1", map[string]effects.ToolFunc{"echo": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"text": r.Payload["text"]}, nil
	}})
}

func echoEffect() map[string]author.Effect {
	return map[string]author.Effect{"echo": {Capability: "echo", Input: schema.Record{"text": str}, Output: schema.Record{"text": str}}}
}

func boundResult() map[string]string {
	return map[string]string{schema.ResultValid: "valid", schema.ResultDisposition: "result"}
}

func TestCallDeadline(t *testing.T) {
	say := map[string]author.Expr{"text": author.String("hello")}
	first := []author.Step{
		author.Request("call", "echo", say, nil),
		author.AwaitWithin("echo", "call", author.For(time.Minute), map[string]string{schema.ResultValid: "valid", "text": "result"},
			[]author.Step{author.Success()},
			[]author.Step{author.IfEqual(author.Var("sent"), author.Boolean(true),
				[]author.Step{author.Set("result", author.String("sent"))},
				[]author.Step{author.Set("result", author.String("not sent"))})}).Sent("sent"),
	}
	again := []author.Step{
		author.Request("second", "echo", say, nil),
		author.Await("echo", "second", boundResult()),
	}
	waitAgain := []author.Step{author.Await("echo", "call", boundResult())}
	for name, c := range map[string]struct {
		more   []author.Step
		silent bool
		unsent []string
		want   string
	}{
		"answered":                          {nil, false, nil, "hello"},
		"sent":                              {nil, true, nil, "sent"},
		"not sent":                          {nil, false, []string{"echo"}, "not sent"},
		"identical repeat of a sent call":   {again, true, nil, "unresolved_duplicate"},
		"waiting again for an unsent call":  {waitAgain, false, []string{"echo"}, "withdrawn"},
		"answered before the deadline ends": {again, false, nil, "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			steps := append(slices.Clone(first), c.more...)
			d := author.Definition{Effects: echoEffect(), Outputs: schema.Record{"result": {Kind: "string", MaxBytes: schema.MaxDispositionBytes}}, Steps: append(steps, author.Success())}
			snap := alantest.CheckRestarts(t, alantest.Agent{Provision: timedProvision(t, d, nil), Unsent: c.unsent, Adapters: func() map[string]effects.Adapter {
				if c.silent {
					return map[string]effects.Adapter{"echo": alantest.NoAnswer(echo())}
				}
				return map[string]effects.Adapter{"echo": echo()}
			}})
			if got := result(t, snap, "result"); got != c.want {
				t.Fatalf("result %q, want %q", got, c.want)
			}
			e := snap.Effects[0]
			for _, x := range snap.Effects {
				if x.Sequence < e.Sequence {
					e = x
				}
			}
			wantState, wantTimedOut := runtime.EffectSettled, false
			if c.unsent != nil {
				wantState = runtime.EffectWithdrawn
			} else if c.silent {
				wantState, wantTimedOut = runtime.EffectReservedUnknown, true
			}
			if e.State != wantState || e.TimedOut != wantTimedOut {
				t.Fatalf("effect state %s, timed out %v; want %s, %v", e.State, e.TimedOut, wantState, wantTimedOut)
			}
		})
	}
}

func loopOptions() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Turns: 3, Instructions: "Answer.", ModelCapability: "model", TaskBytes: 64, AnswerBytes: 64, TextBytes: 64,
		Tools: map[string]author.Tool{"echo": {Capability: "echo", Input: schema.Record{"text_in": str}, Output: schema.Record{"text": str}}},
	}
}

func toolLoopAgent(t *testing.T, o author.ToolLoopOptions, model *alantest.ScriptedModel, tool effects.Adapter) alantest.Agent {
	t.Helper()
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	return alantest.Agent{Provision: timedProvision(t, d, map[string]schema.Value{"task": schema.Text("work")}), Adapters: func() map[string]effects.Adapter {
		return map[string]effects.Adapter{"model": model, "echo": tool}
	}}
}

func loopEcho() effects.Adapter {
	return effects.Func("test/echo/v1", map[string]effects.ToolFunc{"echo": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"text": r.Payload["text_in"]}, nil
	}})
}

// rows returns the texts of the transcript's result rows.
func resultRows(t *testing.T, s *runtime.ExecutionSnapshot) string {
	t.Helper()
	r, _ := s.Run(agentRun)
	rows, err := r.Projection.Data["transcript"].Records()
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, row := range rows {
		if row["kind"].Text == "result" {
			texts = append(texts, row["text"].Text)
		}
	}
	return strings.Join(texts, " ")
}

func TestToolLoopTimeouts(t *testing.T) {
	call := alantest.Call("echo", map[string]schema.Value{"text_in": schema.Text("hi")})
	slow := call
	slow.Unanswered = 1
	for name, c := range map[string]struct {
		change func(*author.ToolLoopOptions)
		script []alantest.Proposal
		silent bool
		unsent []string
		decide func(author.ToolCall) (bool, string)
		rows   string
		status string
	}{
		"tool is sent, and proposed again": {
			change: func(o *author.ToolLoopOptions) { setTool(o, func(x *author.Tool) { x.Timeout = time.Minute }) },
			script: []alantest.Proposal{call, call, alantest.Finish("done")}, silent: true,
			rows: "timed_out unresolved_duplicate", status: "succeeded",
		},
		"tool is not sent": {
			change: func(o *author.ToolLoopOptions) { setTool(o, func(x *author.Tool) { x.Timeout = time.Minute }) },
			script: []alantest.Proposal{call, call, alantest.Finish("done")}, unsent: []string{"echo"},
			rows: "withdrawn withdrawn", status: "succeeded",
		},
		"tool answers in time": {
			change: func(o *author.ToolLoopOptions) { setTool(o, func(x *author.Tool) { x.Timeout = time.Minute }) },
			script: []alantest.Proposal{call, call, alantest.Finish("done")},
			rows:   "hi hi", status: "succeeded",
		},
		"model answers the second attempt": {
			change: func(o *author.ToolLoopOptions) { o.ModelTimeout, o.ModelAttempts = time.Minute, 2 },
			script: []alantest.Proposal{slow, alantest.Finish("done")},
			rows:   "hi", status: "succeeded",
		},
		"model uses up its attempts": {
			change: func(o *author.ToolLoopOptions) { o.ModelTimeout = time.Minute },
			script: []alantest.Proposal{slow},
			status: "failed",
		},
		"nobody approves": {
			change: func(o *author.ToolLoopOptions) {
				setTool(o, func(x *author.Tool) { x.Approval, x.ApprovalTimeout = true, time.Hour })
			},
			script: []alantest.Proposal{call, alantest.Finish("done")},
			rows:   "approval_timed_out", status: "succeeded",
		},
		"operator approves in time": {
			change: func(o *author.ToolLoopOptions) {
				setTool(o, func(x *author.Tool) { x.Approval, x.ApprovalTimeout, x.Timeout = true, time.Hour, time.Minute })
			},
			script: []alantest.Proposal{call, alantest.Finish("done")},
			decide: func(author.ToolCall) (bool, string) { return true, "" },
			rows:   "hi", status: "succeeded",
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := loopOptions()
			c.change(&o)
			tool := loopEcho()
			if c.silent {
				tool = alantest.NoAnswer(tool)
			}
			a := toolLoopAgent(t, o, alantest.Model(c.script...), tool)
			a.Unsent, a.Decide = c.unsent, c.decide
			snap := alantest.CheckRestarts(t, a)
			r, _ := snap.Run(agentRun)
			if r.Projection.Status != c.status || resultRows(t, snap) != c.rows {
				t.Fatalf("%s %q, want %s %q", r.Projection.Status, resultRows(t, snap), c.status, c.rows)
			}
		})
	}
}

func setTool(o *author.ToolLoopOptions, change func(*author.Tool)) {
	x := o.Tools["echo"]
	change(&x)
	o.Tools["echo"] = x
}

// Inspection used to call a store corrupt once a repeat of a released call had
// been refused.
func TestInspectionAfterARefusedRepeat(t *testing.T) {
	say := map[string]author.Expr{"text": author.String("hello")}
	p := timedProvision(t, author.Definition{Effects: echoEffect(), Steps: []author.Step{
		author.Request("first", "echo", say, nil),
		author.Await("echo", "first", nil),
		author.Request("second", "echo", say, nil),
		author.Await("echo", "second", boundResult()),
		author.Success(),
	}}, nil)
	p.UnknownRelease = true
	ctx, path, limits := t.Context(), filepath.Join(t.TempDir(), "release.sqlite"), runtime.DefaultLimits()
	options := runtime.RunOptions{MaxSteps: 20, MaxDispatch: 20, Adapters: map[string]effects.Adapter{"echo": alantest.NoAnswer(echo())}}
	s, err := runtime.Create(ctx, path, p, limits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Run(ctx, options); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = runtime.Open(ctx, path, limits); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	bases, err := s.UnknownBases(ctx)
	if err != nil || len(bases) != 1 {
		t.Fatalf("%+v, %v", bases, err)
	}
	if _, err = s.ReleaseUnknown(ctx, bases[0], "test"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Run(ctx, options); err != nil {
		t.Fatal(err)
	}
	snap, err := runtime.InspectExecution(ctx, path, limits)
	if err != nil {
		t.Fatal(err)
	}
	if got := result(t, snap, "result"); got != "unresolved_duplicate" {
		t.Fatalf("result %q", got)
	}
}
