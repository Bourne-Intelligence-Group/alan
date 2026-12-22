package alantest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

const day = 24 * time.Hour

var str = schema.Field{Kind: "string", MaxBytes: 64}

func approvalPort() map[string]author.Port {
	return map[string]author.Port{"approval": {Peer: "local", Obligation: "approval", Local: true, Receive: schema.Record{"decision": str}}}
}

func timedProvision(t *testing.T, d author.Definition, inputs map[string]schema.Value) runtime.Provision {
	t.Helper()
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: inputs}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func approval(id, decision string) runtime.Input {
	return runtime.Input{TransportID: id, LogicalID: id, Target: "agent", Obligation: "approval", Payload: map[string]schema.Value{"decision": schema.Text(decision)}}
}

func result(t *testing.T, s *runtime.ExecutionSnapshot, name string) string {
	t.Helper()
	r, ok := s.Run(agentRun)
	if !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("run: %+v", r)
	}
	return r.Projection.Data[name].Text
}

func TestDeadlineIsACutoff(t *testing.T) {
	d := author.Definition{Ports: approvalPort(), Outputs: schema.Record{"result": str}, Steps: []author.Step{
		author.ReceiveWithin("approval", author.For(2*day), map[string]string{"decision": "result"},
			nil, []author.Step{author.Set("result", author.String("timed out"))}),
		author.Success(),
	}}
	for name, c := range map[string]struct {
		arrivals []alantest.Arrival
		want     string
	}{
		"nobody answers":     {nil, "timed out"},
		"in time":            {[]alantest.Arrival{{After: 2*day - time.Millisecond, Input: approval("a", "yes")}}, "yes"},
		"at the deadline":    {[]alantest.Arrival{{After: 2 * day, Input: approval("a", "yes")}}, "timed out"},
		"after the deadline": {[]alantest.Arrival{{After: 3 * day, Input: approval("a", "yes")}}, "timed out"},
	} {
		t.Run(name, func(t *testing.T) {
			snap := alantest.CheckRestarts(t, alantest.Agent{Provision: timedProvision(t, d, nil), Arrivals: c.arrivals})
			if got := result(t, snap, "result"); got != c.want {
				t.Fatalf("result %q, want %q", got, c.want)
			}
		})
	}
}

func TestSleepsInALoop(t *testing.T) {
	d := author.Definition{Inputs: schema.Record{"wait": {Kind: "int"}}, Values: map[string]schema.Value{"n": schema.Int(0)}, Steps: []author.Step{
		author.Repeat(3, author.Sleep(author.Var("wait")), author.Add("n", author.Var("n"), author.Integer(1))),
		author.Success(),
	}}
	snap := alantest.CheckRestarts(t, alantest.Agent{Provision: timedProvision(t, d, map[string]schema.Value{"wait": schema.Int(1000)})})
	r, _ := snap.Run(agentRun)
	if r.Projection.Data["n"].Number != 3 {
		t.Fatalf("%+v", r.Projection)
	}
	fired := map[time.Time]bool{}
	for _, o := range snap.Observations {
		if o.Origin == "timer" {
			fired[o.Reading] = true
		}
	}
	for i := 1; i <= 3; i++ {
		if !fired[alantest.Start.Add(time.Duration(i)*time.Second)] {
			t.Fatalf("firings at %v", fired)
		}
	}
}

func TestCompileRefusals(t *testing.T) {
	within := func(d author.Expr) author.Step { return author.ReceiveWithin("approval", d, nil, nil, nil) }
	for want, steps := range map[string][]author.Step{
		"received on more than once":      {within(author.For(day)), within(author.For(day))},
		"whole number of milliseconds":    {author.Sleep(author.For(time.Microsecond))},
		"outside 0 to 3650 days":          {author.Sleep(author.For(-day))},
		"must be an integer":              {author.Sleep(author.String("x"))},
		"unknown field":                   {author.Receive("approval", nil).Matching(map[string]author.Expr{"other": author.String("x")})},
		"expects string":                  {author.Receive("approval", nil).Matching(map[string]author.Expr{"decision": author.Integer(1)})},
		"only Receive and ReceiveWithin":  {author.Sleep(author.For(day)).Matching(map[string]author.Expr{"decision": author.String("x")})},
		"not definitely available":        {author.ReceiveWithin("approval", author.For(day), map[string]string{"decision": "got"}, nil, nil), author.Set("x", author.Var("got"))},
		"control requires later terminal": {within(author.For(day))},
	} {
		d := author.Definition{Ports: approvalPort(), Steps: steps}
		if want != "control requires later terminal" {
			d.Steps = append(d.Steps, author.Success())
		}
		if _, err := author.Compile(d); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

// Each round asks with its own token. The answer to the first round arrives in
// the second one, stays out of it, and the second answer still counts.
func TestTokenTiesAnAnswerToItsQuestion(t *testing.T) {
	d := author.Definition{
		Ports: map[string]author.Port{"approval": {Peer: "local", Obligation: "approval", Local: true, Receive: schema.Record{"question": {Kind: "string", MaxBytes: author.TokenBytes}, "decision": str}}},
	}
	for _, n := range []string{"1", "2"} {
		d.Steps = append(d.Steps,
			author.Token("question"+n),
			author.ReceiveWithin("approval", author.For(day), map[string]string{"decision": "answer" + n}, nil, []author.Step{author.Set("late"+n, author.Boolean(true))}).
				Matching(map[string]author.Expr{"question": author.Var("question" + n)}))
	}
	d.Steps = append(d.Steps, author.Success())
	agent := alantest.Agent{Provision: timedProvision(t, d, nil)}
	unanswered, _ := alantest.CheckRestarts(t, agent).Run(agentRun)
	q1, q2 := unanswered.Projection.Data["question1"], unanswered.Projection.Data["question2"]
	if len(q1.Text) != author.TokenBytes || q1 == q2 {
		t.Fatalf("tokens %q %q", q1.Text, q2.Text)
	}
	reply := func(id string, question schema.Value) runtime.Input {
		in := approval(id, id)
		in.Payload["question"] = question
		return in
	}
	agent.Arrivals = []alantest.Arrival{{After: day + time.Hour, Input: reply("first", q1)}, {After: day + 2*time.Hour, Input: reply("second", q2)}}
	answered, _ := alantest.CheckRestarts(t, agent).Run(agentRun)
	data := answered.Projection.Data
	if _, ok := data["answer1"]; ok || !data["late1"].Flag || data["answer2"].Text != "second" {
		t.Fatalf("%+v", data)
	}
}
