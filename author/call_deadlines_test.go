package author

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func callDefinition(steps ...Step) Definition {
	text := schema.Record{"text": {Kind: "string", MaxBytes: 16}}
	return Definition{
		Effects: map[string]Effect{"search": {Capability: "corpus", Input: text, Output: text}},
		Steps:   append([]Step{Request("call", "search", map[string]Expr{"text": String("hours")}, nil)}, steps...),
	}
}

func TestCompileCallDeadlines(t *testing.T) {
	wait := func(onResult, onTimeout []Step) Step {
		return AwaitWithin("search", "call", For(time.Minute), map[string]string{"text": "found", schema.ResultValid: "valid"}, onResult, onTimeout)
	}
	useSent := IfEqual(Var("sent"), Boolean(true), []Step{Failure()}, nil)
	for name, c := range map[string]struct {
		d    Definition
		want string // "" for a program that compiles
	}{
		"timeout learns whether it was sent": {callDefinition(wait(nil, []Step{useSent}).Sent("sent"), Success()), ""},
		"waits again after a timeout":        {callDefinition(wait(nil, []Step{Await("search", "call", nil)}), Success()), ""},
		"inside a loop":                      {callDefinition(Repeat(2, wait(nil, nil)), Success()), ""},
		"computed duration":                  {callDefinition(Set("ms", Integer(5)), AwaitWithin("search", "call", Offset("ms", 1), nil, nil, nil), Success()), ""},
		"sent after a result":                {callDefinition(wait([]Step{useSent}, nil).Sent("sent"), Success()), `"sent" is not definitely available`},
		"sent after both branches":           {callDefinition(wait(nil, nil).Sent("sent"), useSent, Success()), `"sent" is not definitely available`},
		"result after a timeout":             {callDefinition(wait(nil, []Step{Set("x", Var("found"))}), Success()), `"found" is not definitely available`},
		"sent has another type":              {callDefinition(Set("sent", Integer(1)), wait(nil, nil).Sent("sent"), Success()), "type changes"},
		"sent without a name":                {callDefinition(wait(nil, nil).Sent(""), Success()), "identifier"},
		"Sent on another step":               {callDefinition(Await("search", "call", nil).Sent("sent"), Success()), "only AwaitWithin can use Sent"},
		"Matching on a call":                 {callDefinition(wait(nil, nil).Matching(nil), Success()), "can use Matching"},
		"unknown request":                    {callDefinition(AwaitWithin("search", "other", For(time.Minute), nil, nil, nil), Success()), `"other" is not definitely available`},
		"undeclared effect":                  {callDefinition(AwaitWithin("find", "call", For(time.Minute), nil, nil, nil), Success()), `unsupported effect "find"`},
		"negative duration":                  {callDefinition(AwaitWithin("search", "call", For(-time.Minute), nil, nil, nil), Success()), "outside 0 to 3650 days"},
		"fraction of a millisecond":          {callDefinition(AwaitWithin("search", "call", For(time.Microsecond), nil, nil, nil), Success()), "whole number of milliseconds"},
	} {
		a, err := Compile(c.d)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want == "":
			if p := a.Program(); p.Semantics != CallTimerSemanticVersion {
				t.Errorf("%s: semantics %q", name, p.Semantics)
			}
		case err == nil || !strings.Contains(err.Error(), c.want):
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A program without the new step keeps its semantics.
	for want, step := range map[string]Step{SemanticVersion: Await("search", "call", nil), TimedSemanticVersion: Sleep(For(time.Minute))} {
		a, err := Compile(callDefinition(step, Success()))
		if err != nil || a.Program().Semantics != want {
			t.Errorf("semantics %q, want %q: %v", a.Program().Semantics, want, err)
		}
	}
}

// Check follows both ends of a wait with a deadline.
func TestCheckCallDeadlines(t *testing.T) {
	bind := map[string]string{"text": "found", schema.ResultValid: "valid"}
	wait := func(onResult, onTimeout []Step) Step {
		return AwaitWithin("search", "call", For(time.Minute), bind, onResult, onTimeout).Sent("sent")
	}
	checkedUse := IfEqual(Var("valid"), Boolean(true), []Step{Set("answer", Var("found"))}, nil)
	again := Request("call", "search", map[string]Expr{"text": String("more")}, nil)
	for name, c := range map[string]struct {
		steps []Step
		want  []string
	}{
		"handled":                        {[]Step{wait([]Step{checkedUse}, []Step{IfEqual(Var("sent"), Boolean(true), []Step{Failure()}, nil)}), Success()}, nil},
		"asks again after the timeout":   {[]Step{wait([]Step{checkedUse}, []Step{again, Await("search", "call", bind), checkedUse}), Success()}, nil},
		"result used without a check":    {[]Step{wait([]Step{Set("answer", Var("found"))}, nil), Success()}, []string{CheckUncheckedResult}},
		"second request never awaited":   {[]Step{wait([]Step{checkedUse}, []Step{again}), Success()}, []string{CheckUnawaitedRequest}},
		"Sent replaces an older request": {[]Step{Request("other", "search", map[string]Expr{"text": String("more")}, nil), wait([]Step{checkedUse}, nil), Success()}, []string{CheckUnawaitedRequest}},
	} {
		d := callDefinition(c.steps...)
		d.Values = map[string]schema.Value{"answer": schema.Text("")}
		d.Outputs = schema.Record{"answer": {Kind: "string", MaxBytes: 16}}
		a, err := Compile(d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		found, err := Check(a)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, d := range found {
			ids = append(ids, d.ID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("%s: %v, want %v", name, found, c.want)
		}
	}
}

// Timeouts add no report to a tool loop.
func TestCheckToolLoopTimeouts(t *testing.T) {
	o := ToolLoopOptions{Turns: 2, Instructions: "x", ModelCapability: "model", TaskBytes: 16, AnswerBytes: 16, TextBytes: 32,
		Tools: map[string]Tool{"search": {Capability: "corpus", Input: schema.Record{"query": {Kind: "string", MaxBytes: 16}}, Output: schema.Record{"text": {Kind: "string", MaxBytes: 16}}, Approval: true}}}
	ids := func() []string {
		d, err := ToolLoop(o)
		if err != nil {
			t.Fatal(err)
		}
		a, err := Compile(d)
		if err != nil {
			t.Fatal(err)
		}
		found, err := Check(a)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range found {
			t.Log(d)
			out = append(out, d.ID)
		}
		return out
	}
	before := ids()
	o.ModelTimeout, o.ModelAttempts = time.Minute, 2
	x := o.Tools["search"]
	x.Timeout, x.ApprovalTimeout = time.Minute, time.Hour
	o.Tools["search"] = x
	if after := ids(); !slices.Equal(before, after) {
		t.Errorf("reports %v, and %v without timeouts", after, before)
	}
}

func TestToolLoopTimeoutOptions(t *testing.T) {
	text := schema.Record{"text": {Kind: "string", MaxBytes: 16}}
	options := func() ToolLoopOptions {
		return ToolLoopOptions{Turns: 2, Instructions: "x", ModelCapability: "model", TaskBytes: 16, AnswerBytes: 16, TextBytes: 32,
			Tools: map[string]Tool{"search": {Capability: "corpus", Input: schema.Record{"query": {Kind: "string", MaxBytes: 16}}, Output: text}}}
	}
	tool := func(change func(*Tool)) func(*ToolLoopOptions) {
		return func(o *ToolLoopOptions) {
			x := o.Tools["search"]
			change(&x)
			o.Tools["search"] = x
		}
	}
	child, err := ToolLoopAgent(options())
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		change func(*ToolLoopOptions)
		want   string
	}{
		"all of them": {func(o *ToolLoopOptions) {
			o.ModelTimeout, o.ModelAttempts = time.Minute, 3
			tool(func(x *Tool) { x.Approval, x.ApprovalTimeout, x.Timeout = true, time.Hour, time.Minute })(o)
		}, ""},
		"one gated tool of two has a timeout": {func(o *ToolLoopOptions) {
			tool(func(x *Tool) { x.Approval, x.ApprovalTimeout = true, time.Hour })(o)
			other := o.Tools["search"]
			other.ApprovalTimeout = 0
			o.Tools["other"] = other
		}, ""},
		"attempts without a timeout": {func(o *ToolLoopOptions) { o.ModelAttempts = 2 }, "needs ModelTimeout"},
		"negative model timeout":     {func(o *ToolLoopOptions) { o.ModelTimeout = -1 }, "ModelTimeout must be"},
		"fraction":                   {tool(func(x *Tool) { x.Timeout = time.Microsecond }), "whole number of milliseconds"},
		"approval timeout alone":     {tool(func(x *Tool) { x.ApprovalTimeout = time.Hour }), "needs Approval"},
		"with an agent tool": {func(o *ToolLoopOptions) {
			o.ModelTimeout = time.Minute
			o.Tools["agent"] = Tool{Agent: child}
		}, "cannot have timeouts"},
	} {
		o := options()
		c.change(&o)
		d, err := ToolLoop(o)
		if err == nil {
			_, err = Compile(d)
		}
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	o := options()
	o.ModelTimeout = time.Minute
	if _, err = ToolLoopAgent(o); err == nil || !strings.Contains(err.Error(), "timeouts are not available") {
		t.Errorf("tool loop agent with a timeout: %v", err)
	}
}
