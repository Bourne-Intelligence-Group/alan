package author_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func errorDefinition(s ...author.Step) author.Definition {
	return author.Definition{Name: "errors", Steps: s,
		Inputs:      schema.Record{"mode": {Kind: "string", MaxBytes: 8, Enum: []string{"fast", "slow"}}, "long": textUpTo(100)},
		Values:      map[string]schema.Value{"count": schema.Int(0)},
		Effects:     map[string]author.Effect{"ask": {Capability: "model", Input: schema.Record{"q": textUpTo(16), "kind": {Kind: "string", MaxBytes: 8, Enum: []string{"fast", "eager"}}}, Output: schema.Record{"answer": textUpTo(16)}}},
		Collections: map[string]schema.Field{"rows": {Kind: "list", MaxItems: 2, MaxBytes: 64, Element: schema.Record{"text": textUpTo(8)}}},
		Ports:       map[string]author.Port{"out": {Peer: "peer", Obligation: "work", Send: schema.Record{"text": textUpTo(16)}}},
	}
}

var located = regexp.MustCompile(` \(step written at author/compile_errors_test\.go:\d+\)$`)

// Each error keeps its canonical position, names what is missing, says what to
// do, and ends with the line that wrote the step.
func TestCompileErrorsExplain(t *testing.T) {
	str := author.String
	ask := func(values exprs) author.Step { return author.Request("req", "ask", values, nil) }
	good := exprs{"q": str("?"), "kind": str("fast")}
	for _, tc := range []struct {
		name  string
		steps steps
		want  []string
	}{
		{"missing field", steps{ask(exprs{"q": str("?")}), author.Success()}, []string{`steps/0:request:askreq: payload fields differ`, `missing "kind"`, `the declared fields: "kind", "q"`}},
		{"unknown field", steps{ask(exprs{"q": str("?"), "knd": str("fast")}), author.Success()}, []string{`missing "kind"; not declared "knd"`}},
		{"wrong type", steps{ask(exprs{"q": v("count"), "kind": str("fast")}), author.Success()}, []string{`payload "q" expects string, and the value is int`}},
		{"too long", steps{ask(exprs{"q": v("long"), "kind": str("fast")}), author.Success()}, []string{`can have 100 bytes, and the field holds 16`, `MaxBytes`}},
		{"outside the enum", steps{ask(exprs{"q": str("?"), "kind": v("mode")}), author.Success()}, []string{`the value can be "slow", and the field allows only "eager", "fast"`}},
		{"unknown effect", steps{author.Request("req", "aks", good, nil), author.Success()}, []string{`unsupported effect "aks"; did you mean "ask"?`}},
		{"swapped request", steps{author.Request("ask", "req", good, nil), author.Success()}, []string{`Request("req", "ask", ...)`}},
		{"unknown port", steps{author.Send("ouut", nil), author.Success()}, []string{`unknown port "ouut"; did you mean "out"?`}},
		{"unknown collection", steps{author.Append("nothing", nil), author.Success()}, []string{`declared collection "nothing"; declared: "rows"`}},
		{"append field", steps{author.Append("rows", exprs{"txt": str("x")}), author.Success()}, []string{`missing "text"; not declared "txt"`}},
		{"never set", steps{author.Send("out", exprs{"text": v("modee")}), author.Success()}, []string{`value "modee" is not definitely available: no input or step sets it; did you mean "mode"?`}},
		{"set on one path", steps{author.IfEqual(v("mode"), str("fast"), steps{author.Set("x", str("a"))}, nil), author.Send("out", exprs{"text": v("x")}), author.Success()}, []string{`value "x" is not definitely available: some path reaches this step without setting it`}},
		{"binding", steps{ask(good), author.Await("ask", "req", names{"anwser": "a"}), author.Success()}, []string{`unknown binding field "anwser"; did you mean "answer"?`}},
		{"not a request", steps{author.Await("ask", "count", nil), author.Success()}, []string{`await requires request for effect "ask": "count" has type int, not request identity`}},
		{"type change", steps{author.Set("count", str("one")), author.Success()}, []string{`value "count" type changes from int to string. A variable keeps one type`}},
		{"deadline on an unknown effect", steps{ask(good), author.AwaitWithin("aks", "req", author.For(time.Second), nil, nil, nil), author.Success()}, []string{`unsupported effect "aks"; did you mean "ask"?`}},
		{"no end", steps{author.Set("x", str("a"))}, []string{`steps/0:set`, `End every path with one of them`}},
		{"label", steps{author.Goto("end"), author.Success()}, []string{`missing label "end"`}},
		{"nested", steps{author.IfEqual(v("mode"), str("fast"), steps{author.Send("out", nil)}, nil), author.Success()}, []string{`steps/0:if/then/0:send:out`, `missing "text"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := author.Compile(errorDefinition(tc.steps...))
			if err == nil {
				t.Fatal("accepted")
			}
			for _, text := range tc.want {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("%v\nlacks %q", err, text)
				}
			}
			if !located.MatchString(err.Error()) || strings.Count(err.Error(), "step written at") != 1 {
				t.Errorf("%v\ndoes not end with one source line", err)
			}
			if strings.Contains(err.Error(), "request:ask\"") {
				t.Errorf("%v\nshows an internal type name", err)
			}
		})
	}
}

// The line in the error is the line of the step, not of Compile or of the list
// around it.
func TestCompileErrorNamesTheLine(t *testing.T) {
	line := func(s ...author.Step) string {
		_, err := author.Compile(errorDefinition(s...))
		if err == nil {
			t.Fatal("accepted")
		}
		return located.FindString(err.Error())
	}
	first := line(
		author.Send("none", nil),
		author.Success())
	second := line(
		author.Set("x", author.String("a")),
		author.Send("none", nil),
		author.Success())
	if first == "" || second == "" || first == second {
		t.Fatalf("%q and %q", first, second)
	}
}

// Where a step is written is not part of a program.
func TestStepSourceIsNotIdentity(t *testing.T) {
	one := author.Success()

	two := author.Success()
	compile := func(s author.Step) author.Artifact {
		a, err := author.Compile(errorDefinition(author.Set("x", author.String("a")), s))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a, b := compile(one), compile(two)
	if a.ID() != b.ID() {
		t.Fatalf("%s and %s", a.ID(), b.ID())
	}
	if strings.Contains(string(a.Bytes()), "_test.go") {
		t.Fatal("the artifact holds a source location")
	}
}

// Steps that a helper of this package builds are reported at its caller.
func TestCompileErrorSkipsBuilders(t *testing.T) {
	_, err := author.Compile(errorDefinition(author.Repeat(2, author.Set("count", author.String("x"))), author.Success()))
	if err == nil || !strings.HasPrefix(err.Error(), "steps/0:repeat/0/0:set") || !located.MatchString(err.Error()) {
		t.Fatal(err)
	}
	_, err = author.Compile(errorDefinition(author.SpawnProposed(author.ProposedSpawn{Prefix: "p_", Effect: "propose"})...))
	if err == nil || !strings.Contains(err.Error(), `"propose"`) || !located.MatchString(err.Error()) {
		t.Fatal(err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("the source hides the cause")
	}
}
