package executor_test

import (
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// TestUpgradeSliceProperty checks the comparison behind UpgradeRun against the
// reducer. Two versions of a random program run until they wait after the same
// events. Whenever the comparison admits the pair there, both go on in the same
// environments, and what b hears and the outcome must agree as far as both
// get. The oracle uses nothing of the slice analysis.
func TestUpgradeSliceProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(151, 1))
	admitted, midway, told, stopped := 0, 0, 0, 0
	for range 8000 {
		steps := randomSteps(rng, 7, 2)
		a, errA := author.Compile(randomAgent(steps))
		b, errB := author.Compile(randomAgent(mutate(rng, steps)))
		if errA != nil || errB != nil || a.ID() == b.ID() {
			continue
		}
		x, y := newExecution(decoded(t, a)), newExecution(decoded(t, b))
		past := rng.IntN(4)
		env := rng.IntN(4) // every effect answers in the past
		x.run(t, env, past)
		y.run(t, env, past)
		if !slices.Equal(x.events, y.events) || x.at.Status != "open" || y.at.Status != "open" {
			continue
		}
		if err := executor.CompareForTest(x.p, y.p, x.at, y.at); err != nil {
			if !errors.Is(err, executor.ErrUpgradeRefused) {
				t.Fatal(err)
			}
			continue
		}
		admitted++
		if past > 0 {
			midway++
		}
		for env := range 32 {
			x, y := x.fork(), y.fork()
			x.run(t, env, -1)
			y.run(t, env, -1)
			endX, endY := x.at.Status != "open", y.at.Status != "open"
			n := min(len(x.seen), len(y.seen))
			if !slices.Equal(x.seen[:n], y.seen[:n]) || endX && len(y.seen) > n || endY && len(x.seen) > n {
				t.Fatalf("environment %d after %q: one shows %q, the other %q\n%s\n%s", env, x.events, x.seen, y.seen, a.Bytes(), b.Bytes())
			}
			if n > 1 {
				told++
			}
			if endX != endY {
				stopped++
			}
		}
	}
	t.Logf("%d pairs admitted, %d of them midway; in %d executions b heard something, in %d one version stopped first", admitted, midway, told, stopped)
	if admitted < 300 || midway < 100 || told < 1000 || stopped < 300 {
		t.Fatal("the generator no longer exercises the comparison")
	}
}

func randomAgent(steps []step) author.Definition {
	d := agent(slices.Concat([]author.Step{let("p", "A"), let("q", "B"), let("r", "A"), let("he", ""), let("hf", "")}, built(steps))...)
	d.Collections = map[string]schema.Field{"rows": {Kind: "list", MaxItems: 9, MaxBytes: 1024, Element: schema.Record{"n": {Kind: "string", MaxBytes: 40}}}}
	return d
}

// step is one step of a random program: value is A, B or a variable.
type step struct {
	kind, name, value, effect string
	yes, no                   []step
}

func built(steps []step) []author.Step {
	var out []author.Step
	for _, s := range steps {
		value := author.Var(s.value)
		if s.value == "A" || s.value == "B" {
			value = author.String(s.value)
		}
		request := author.Request("h"+s.effect, s.effect, map[string]author.Expr{"text": value}, nil)
		switch s.kind {
		case "set":
			out = append(out, author.Set(s.name, value))
		case "hear":
			out = append(out, hear(s.name))
		case "tell":
			out = append(out, tell(value))
		case "request":
			out = append(out, request)
		case "await":
			out = append(out, await(s.effect, "h"+s.effect, s.name))
		case "call":
			out = append(out, request, await(s.effect, "h"+s.effect, s.name))
		case "append":
			out = append(out, author.Append("rows", map[string]author.Expr{"n": value}))
		case "each":
			out = append(out, author.ForEach(author.Var("rows"), map[string]string{"n": s.name}, built(s.yes)...))
		case "if":
			out = append(out, author.IfEqual(value, author.String("A"), built(s.yes), built(s.no)))
		case "fail":
			out = append(out, author.IfEqual(value, author.String("B"), []author.Step{author.Failure()}, nil))
		}
	}
	return out
}

func randomSteps(rng *rand.Rand, length, depth int) []step {
	kinds := []string{"set", "set", "hear", "tell", "tell", "request", "await", "call", "call", "append", "fail", "each", "if", "if"}
	if depth == 0 {
		kinds = kinds[:len(kinds)-3]
	}
	pick := func(from ...string) string { return from[rng.IntN(len(from))] }
	var out []step
	for range 1 + rng.IntN(length) {
		s := step{kind: pick(kinds...), name: pick("p", "q", "r"), value: pick("A", "B", "p", "q", "r", "p", "q", "r"), effect: pick("e", "f")}
		if depth > 0 {
			s.yes, s.no = randomSteps(rng, 2, depth-1), randomSteps(rng, 2, depth-1)
		}
		out = append(out, s)
	}
	return out
}

// mutate returns steps with up to two of them, at any depth, removed, changed
// or joined by a new one.
func mutate(rng *rand.Rand, steps []step) []step {
	out := steps
	for range 1 + rng.IntN(2) {
		out = mutateOnce(rng, out)
	}
	return out
}

func mutateOnce(rng *rand.Rand, steps []step) []step {
	out := slices.Clone(steps)
	if len(out) == 0 {
		return randomSteps(rng, 1, 0)
	}
	at := rng.IntN(len(out))
	s := &out[at]
	if nested := s.kind == "if" || s.kind == "each"; nested && rng.IntN(2) == 0 {
		if s.kind == "if" && rng.IntN(2) == 0 {
			s.no = mutateOnce(rng, s.no)
		} else {
			s.yes = mutateOnce(rng, s.yes)
		}
		return out
	}
	fresh := randomSteps(rng, 1, 1)
	switch rng.IntN(5) {
	case 0:
		return slices.Delete(out, at, at+1)
	case 1:
		s.name = fresh[0].name
	case 2:
		s.value = fresh[0].value
	default:
		return slices.Insert(out, at, fresh...)
	}
	return out
}

func decoded(t *testing.T, a author.Artifact) (p executor.Program) {
	t.Helper()
	if err := json.Unmarshal(a.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// execution is a program running in an environment that answers from the bits
// of env: the user's messages, whether each effect ever answers, and how. An
// answer depends on the request alone. Requests are numbered by event, so that
// two versions name the same request alike, as an upgrade does.
type execution struct {
	p            executor.Program
	at           executor.Projection
	open         map[string][]executor.Intent
	events, seen []string // seen is what others see: messages and the outcome
	inputs       int
}

func newExecution(p executor.Program) *execution {
	return &execution{p: p, at: executor.Projection{Status: "open", Data: map[string]schema.Value{}}, open: map[string][]executor.Intent{}}
}

func (x *execution) fork() *execution {
	y := *x
	y.open, y.events, y.seen = maps.Clone(x.open), slices.Clone(x.events), slices.Clone(x.seen)
	return &y
}

// run goes on until the program ends or waits for an answer that never comes,
// or, unless limit is negative, at its first wait after limit events.
func (x *execution) run(t *testing.T, env, limit int) {
	t.Helper()
	self := executor.RunID{Subject: "a", Generation: 1}
	for x.at.Status == "open" {
		in := x.p.Code[x.at.PC]
		var o *executor.Observation
		if in.Op == "receive" {
			if limit >= 0 && len(x.events) >= limit {
				return
			}
			o = &executor.Observation{ID: "o", Run: self, Kind: in.Match.Kind, Provenance: in.Match.Provenance, Source: in.Match.Source.Literal.Text, SourceGeneration: in.Match.Generation.Literal.Number, Obligation: in.Match.Obligation.Literal.Text}
			if in.Match.Kind == "input" {
				x.inputs++
				o.Payload = map[string]schema.Value{"text": executor.Text(string(rune('A' + (env>>(x.inputs%2))&1)))}
			} else {
				waiting := x.open[o.Obligation]
				if len(waiting) == 0 || o.Obligation == "e" && env&4 != 0 || o.Obligation == "f" && env&8 != 0 {
					return
				}
				call := waiting[len(waiting)-1]
				x.open[o.Obligation] = nil
				answer := call.Payload["text"].Text
				if env&16 != 0 {
					answer = map[string]string{"A": "B", "B": "A"}[answer]
				}
				o.Operation = call.ID
				o.Payload = map[string]schema.Value{"text": executor.Text(answer), schema.ResultValid: schema.Bool(true), schema.ResultDisposition: executor.Text("validated")}
			}
			x.events = append(x.events, o.Obligation+"?"+o.Payload["text"].Text)
		}
		r, err := executor.ReduceForTest(x.p, x.at, o, self, int64(len(x.events)+1), executor.DefaultLimits())
		if err != nil {
			t.Fatalf("at %d (%s): %v", x.at.PC, in.Op, err)
		}
		for _, i := range r.Intents {
			x.events = append(x.events, i.Obligation+"!"+i.Payload["text"].Text)
			if i.Kind == "message" {
				x.seen = append(x.seen, i.Payload["text"].Text)
			} else {
				x.open[i.Obligation] = append(slices.Clone(x.open[i.Obligation]), i)
			}
		}
		x.at = r.Projection
	}
	x.seen = append(x.seen, x.at.Status)
}
