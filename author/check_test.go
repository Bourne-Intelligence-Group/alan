package author_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// checked compiles steps in a definition with effects a and b, a list, and a
// port, and returns the diagnostics as "ID@position".
func checked(t *testing.T, edit func(*author.Definition), s ...author.Step) []string {
	t.Helper()
	record := schema.Record{"text": textUpTo(32), "state": {Kind: "string", MaxBytes: 8, Enum: []string{"", "open", "shut"}},
		"rows": {Kind: "list", MaxItems: 4, MaxBytes: 512, Element: schema.Record{"row": textUpTo(8)}},
		"bad":  {Kind: "bool"}, "ms": {Kind: "int"}, "verdict": {Kind: "string", MaxBytes: 8, Enum: []string{"accept", "reject"}}}
	d := author.Definition{Name: "checked", Steps: s,
		Inputs:  schema.Record{"mode": {Kind: "string", MaxBytes: 8, Enum: []string{"fast", "slow"}}, "jobs": {Kind: "list", MaxItems: 4, MaxBytes: 512, Element: schema.Record{"kind": {Kind: "string", MaxBytes: 8, Enum: []string{"hot", "cold"}}}}},
		Values:  map[string]schema.Value{"note": schema.Text(""), "ok": schema.Bool(false)},
		Effects: map[string]author.Effect{"a": {Capability: "a", Input: schema.Record{"q": textUpTo(64)}, Output: record}, "b": {Capability: "b", Input: schema.Record{"q": textUpTo(64)}, Output: record}},
		Collections: map[string]schema.Field{
			"list": {Kind: "list", MaxItems: 4, MaxBytes: 512, Element: schema.Record{"text": textUpTo(32)}},
			"todo": {Kind: "list", MaxItems: 4, MaxBytes: 512, Element: schema.Record{"text": textUpTo(32), "kind": {Kind: "string", MaxBytes: 8, Enum: []string{"hot", "cold"}}}},
		},
		Ports: map[string]author.Port{"out": {Peer: "peer", Obligation: "work", Send: schema.Record{"text": textUpTo(64), "note": textUpTo(128)}, Receive: schema.Record{"text": textUpTo(32)}}},
	}
	if edit != nil {
		edit(&d)
	}
	a, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	before := a.ID()
	found, err := author.Check(a)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != before {
		t.Fatal("Check changed the artifact")
	}
	again, _ := author.Check(a)
	if !slices.Equal(found, again) {
		t.Fatalf("two calls differ:\n%v\n%v", found, again)
	}
	out := []string{}
	for _, d := range found {
		if d.ID == "" || d.Severity == "" || d.Position == "" || d.Message == "" || d.Remedy == "" {
			t.Errorf("incomplete diagnostic %+v", d)
		}
		// Most cases use one effect and no port.
		if d.ID != author.CheckUnusedEffect && d.ID != author.CheckUnusedPort {
			out = append(out, d.ID+"@"+d.Position)
		}
	}
	return out
}

func call(effect string) author.Step {
	return author.Request("req_"+effect, effect, exprs{"q": author.String("?")}, nil)
}

func result(effect string) author.Step {
	return author.Await(effect, "req_"+effect, names{"text": effect + "_text", "state": effect + "_state", "rows": effect + "_rows", "bad": effect + "_bad", "ms": effect + "_ms", "verdict": effect + "_verdict", "valid": effect + "_valid", "disposition": effect + "_why"})
}

func send(value, note author.Expr) author.Step {
	return author.Send("out", exprs{"text": value, "note": note})
}

func when(name string, yes, no steps) author.Step {
	return author.IfEqual(v(name), author.Boolean(true), yes, no)
}

func TestCheckFollowsPaths(t *testing.T) {
	ok, fail, none := author.Success(), author.Failure(), author.String("")
	use := send(v("a_text"), none)
	tests := []struct {
		name  string
		steps steps
		want  []string
	}{
		{"used in the valid branch", steps{call("a"), result("a"), when("a_valid", steps{use, ok}, steps{fail})}, nil},
		{"used after a branch that ends", steps{call("a"), result("a"), when("a_valid", nil, steps{fail}), use, ok}, nil},
		{"compared with false", steps{call("a"), result("a"), author.IfEqual(author.Boolean(false), v("a_valid"), steps{fail}, nil), use, ok}, nil},
		{"disposition validated", steps{call("a"), result("a"), author.IfEqual(v("a_why"), author.String("validated"), steps{use, ok}, steps{fail})}, nil},
		{"not checked", steps{call("a"), result("a"), use, ok}, []string{"unchecked-result@steps/2:send:out"}},
		{"another disposition excluded", steps{call("a"), result("a"), author.IfEqual(v("a_why"), author.String("gone"), steps{fail}, nil), use, ok}, []string{"unchecked-result@steps/3:send:out"}},
		{"used in the invalid branch", steps{call("a"), result("a"), when("a_valid", steps{ok}, steps{use, fail})}, []string{"invalid-result@steps/2:if/else/0:send:out"}},
		{"checked, then used on both paths", steps{call("a"), result("a"), when("a_valid", nil, steps{author.Set("ok", author.Boolean(true))}), use, ok}, []string{"unchecked-result@steps/3:send:out"}},
		{"the flag of another call", steps{call("a"), result("a"), call("b"), result("b"), when("b_valid", steps{use, ok}, steps{fail})}, []string{"unchecked-result@steps/4:if/then/0:send:out"}},

		// Results that travel through variables.
		{"copied, then checked", steps{call("a"), result("a"), author.Set("copy", v("a_text")), when("a_valid", steps{send(v("copy"), none), ok}, steps{fail})}, nil},
		{"copied and never checked", steps{call("a"), result("a"), author.Set("copy", v("a_text")), send(v("copy"), none), ok}, []string{"unchecked-result@steps/3:send:out"}},
		{"copied flag", steps{call("a"), result("a"), author.Set("copy", v("a_valid")), when("copy", steps{use, ok}, steps{fail})}, nil},
		{"replaced in the invalid branch", steps{call("a"), result("a"), when("a_valid", nil, steps{author.Set("a_text", author.String("n/a"))}), use, ok}, nil},
		{"own flag set in the valid branch", steps{call("a"), result("a"), when("a_valid", steps{author.Set("ok", author.Boolean(true))}, nil), when("ok", steps{use, ok}, steps{fail})}, nil},

		// The reader can tell.
		{"passed on with the disposition", steps{call("a"), result("a"), send(v("a_text"), v("a_why")), ok}, nil},
		{"passed on with a note set per branch", steps{call("a"), result("a"), when("a_valid", steps{author.Set("note", author.String("ok"))}, steps{author.Set("note", author.String("no answer"))}), send(v("a_text"), v("note")), ok}, nil},
		{"an allowed value implies a result", steps{call("a"), result("a"), author.IfEqual(v("a_state"), author.String("open"), steps{use, ok}, steps{fail})}, nil},
		{"the empty value does not", steps{call("a"), result("a"), author.IfEqual(v("a_state"), none, steps{use, ok}, steps{fail})}, []string{"unchecked-result@steps/2:if", "unchecked-result@steps/2:if/then/0:send:out"}},
		// No rows can also mean that the call failed.
		{"rows exist only in a result", steps{call("a"), result("a"), author.ForEach(v("a_rows"), names{"row": "row"}, send(v("row"), none)), ok}, []string{"unchecked-result@steps/2:foreach"}},

		// Deciding by a result that may be missing. It matters only where the
		// side that a missing result takes can succeed.
		{"missing flag counts as false", steps{call("a"), result("a"), when("a_bad", steps{fail}, steps{ok})}, []string{"unchecked-result@steps/2:if"}},
		{"the same, compared with false", steps{call("a"), result("a"), author.IfEqual(v("a_bad"), author.Boolean(false), steps{ok}, steps{fail})}, []string{"unchecked-result@steps/2:if"}},
		{"missing flag fails the run", steps{call("a"), result("a"), when("a_bad", steps{ok}, steps{fail})}, nil},
		{"flag compared after the check", steps{call("a"), result("a"), when("a_valid", nil, steps{fail}), when("a_bad", steps{fail}, steps{ok})}, nil},
		{"flag compared before the check", steps{call("a"), result("a"), when("a_bad", steps{fail}, nil), when("a_valid", steps{ok}, steps{fail})}, nil},
		{"checked on only one side", steps{call("a"), result("a"), when("a_bad", steps{when("a_valid", nil, steps{fail})}, nil), ok}, []string{"unchecked-result@steps/2:if"}},
		{"flag copied before the comparison", steps{call("a"), result("a"), author.Set("copy", v("a_bad")), when("copy", steps{fail}, steps{ok})}, []string{"unchecked-result@steps/3:if"}},
		{"missing text treated as another value", steps{call("a"), result("a"), author.IfEqual(v("a_text"), author.String("no"), steps{fail}, steps{ok})}, []string{"unchecked-result@steps/2:if"}},
		{"empty text recognized as missing", steps{call("a"), result("a"), author.IfEqual(v("a_verdict"), none, steps{fail}, steps{send(v("a_verdict"), none), ok})}, nil},
		{"empty text recognized and used", steps{call("a"), result("a"), author.IfEqual(v("a_verdict"), none, steps{use, fail}, steps{ok})}, []string{"invalid-result@steps/2:if/then/0:send:out"}},
		{"looped over after the check", steps{call("a"), result("a"), when("a_valid", nil, steps{fail}), author.ForEach(v("a_rows"), names{"row": "row"}, send(v("row"), none)), ok}, nil},
		{"list replaced inside its loop", steps{call("a"), result("a"), when("a_valid", nil, steps{fail}), author.ForEach(v("a_rows"), names{"row": "row"}, call("b"), result("b"), when("b_valid", nil, steps{fail}), author.Set("a_rows", v("b_rows")), send(v("row"), none)), ok}, nil},
		{"unchecked waiting time", steps{call("a"), result("a"), author.Sleep(v("a_ms")), ok}, []string{"unchecked-result@steps/2:sleep:"}},
		{"checked waiting time", steps{call("a"), result("a"), when("a_valid", nil, steps{fail}), author.Sleep(v("a_ms")), ok}, nil},
		{"unchecked match", steps{call("a"), result("a"), author.Receive("out", names{"text": "reply"}).Matching(exprs{"text": v("a_text")}), ok}, []string{"unchecked-result@steps/2:receive:out"}},

		// Success without looking.
		{"outcome ignored", steps{call("a"), result("a"), ok}, []string{"unchecked-outcome@steps/1:await:a"}},
		{"outcome ignored on purpose", steps{call("a"), author.Await("a", "req_a", nil), ok}, []string{"unchecked-outcome@steps/1:await:a"}},
		{"outcome looked at", steps{call("a"), result("a"), when("a_valid", nil, steps{author.Set("note", author.String("no answer"))}), ok}, nil},
		{"failure needs no look", steps{call("a"), result("a"), fail}, nil},

		// Requests.
		{"never awaited", steps{call("a"), ok}, []string{"unawaited-request@steps/0:request:areq_a"}},
		{"never awaited, run fails", steps{call("a"), fail}, []string{"unawaited-request@steps/0:request:areq_a"}},
		{"awaited on one path", steps{call("a"), author.IfEqual(v("mode"), author.String("fast"), steps{ok}, nil), result("a"), when("a_valid", steps{ok}, steps{fail})}, []string{"open-at-success@steps/0:request:areq_a"}},
		{"awaited unless it fails", steps{call("a"), author.IfEqual(v("mode"), author.String("fast"), steps{fail}, nil), result("a"), when("a_valid", steps{ok}, steps{fail})}, nil},
		{"identity overwritten", steps{call("a"), call("a"), result("a"), when("a_valid", steps{ok}, steps{fail})}, []string{"overwritten-request@steps/1:request:areq_a"}},
		{"identity reused after the await", steps{call("a"), result("a"), when("a_valid", nil, steps{fail}), call("a"), result("a"), when("a_valid", steps{ok}, steps{fail})}, nil},
		{"identity kept in another variable", steps{call("a"), author.Set("first", v("req_a")), call("a"), result("a"), when("a_valid", nil, steps{fail}), author.Await("a", "first", names{"valid": "again"}), when("again", steps{ok}, steps{fail})}, nil},

		// Loops.
		{"checked in a loop", steps{author.ForEach(v("todo"), names{"text": "item"}, call("a"), result("a"), when("a_valid", steps{author.Append("list", exprs{"text": v("a_text")})}, nil)), ok}, nil},
		{"not checked in a loop", steps{author.ForEach(v("todo"), names{"text": "item"}, call("a"), result("a"), author.Append("list", exprs{"text": v("a_text")})), ok}, []string{"unchecked-result@steps/0:foreach/body/2:append:list"}},
		{"overwritten by the next round", steps{author.ForEach(v("todo"), names{"text": "item"}, call("a")), ok}, []string{"overwritten-request@steps/0:foreach/body/0:request:areq_a"}},
		{"copies of a repeated step count once", steps{author.Repeat(3, call("a"), result("a"), use), ok}, []string{"unchecked-result@steps/0:repeat/0/2:send:out"}},

		// Comparisons.
		{"input value outside its enum", steps{author.IfEqual(v("mode"), author.String("Fast"), steps{ok}, steps{fail})}, []string{"impossible-comparison@steps/0:if"}},
		{"result value outside its enum", steps{call("a"), result("a"), author.IfEqual(v("a_state"), author.String("opened"), steps{ok}, steps{fail})}, []string{"impossible-comparison@steps/2:if"}},
		{"longer than the field", steps{call("a"), result("a"), author.IfEqual(v("a_text"), author.String(strings.Repeat("x", 33)), steps{ok}, steps{fail})}, []string{"impossible-comparison@steps/2:if"}},
		{"row value outside its enum", steps{author.ForEach(v("todo"), names{"kind": "kind"}, author.IfEqual(v("kind"), author.String("warm"), steps{fail}, nil)), ok}, nil},
		{"input row outside its enum", steps{author.ForEach(v("jobs"), names{"kind": "kind"}, author.IfEqual(v("kind"), author.String("warm"), steps{fail}, nil)), ok}, []string{"impossible-comparison@steps/0:foreach/body/0:if"}},
		{"input row inside its enum", steps{author.ForEach(v("jobs"), names{"kind": "kind"}, author.IfEqual(v("kind"), author.String("hot"), steps{fail}, nil)), ok}, nil},
		{"variables without a common value", steps{author.ForEach(v("jobs"), names{"kind": "kind"}, author.IfEqual(v("kind"), v("mode"), steps{fail}, nil)), ok}, []string{"impossible-comparison@steps/0:foreach/body/0:if"}},
		{"results that can both be missing", steps{call("a"), result("a"), call("b"), result("b"), author.IfEqual(v("a_state"), v("b_verdict"), steps{fail}, steps{fail})}, nil},
		{"a value of its own", steps{author.Set("mine", v("mode")), author.IfEqual(v("ok"), author.Boolean(true), steps{author.Set("mine", author.String("other"))}, nil), author.IfEqual(v("mine"), author.String("other"), steps{ok}, steps{fail})}, []string{"impossible-comparison@steps/2:if"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := checked(t, nil, tc.steps...); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Binding nothing in an Await says that the result does not matter.
func TestCheckSeverityOfIgnoredOutcome(t *testing.T) {
	for _, tc := range []struct {
		await author.Step
		want  author.Severity
	}{{author.Await("a", "req_a", names{"text": "a_text"}), author.SeverityWarning}, {author.Await("a", "req_a", nil), author.SeverityNotice}} {
		a, err := author.Compile(author.Definition{Name: "ignore", Steps: steps{call("a"), tc.await, author.Success()},
			Effects: map[string]author.Effect{"a": {Capability: "a", Input: schema.Record{"q": textUpTo(64)}, Output: schema.Record{"text": textUpTo(32), "state": textUpTo(8), "rows": {Kind: "list", MaxItems: 1, MaxBytes: 512, Element: schema.Record{"row": textUpTo(8)}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		found, err := author.Check(a)
		if err != nil || len(found) != 1 || found[0].ID != author.CheckUncheckedOutcome || found[0].Severity != tc.want {
			t.Errorf("%v %v, want one %s", found, err, tc.want)
		}
	}
}

func TestCheckUnusedDeclarations(t *testing.T) {
	a, err := author.Compile(author.Definition{Name: "unused", Steps: steps{author.Success()},
		Effects: map[string]author.Effect{"a": {Capability: "a", Output: schema.Record{"text": textUpTo(8)}}},
		Ports:   map[string]author.Port{"p": {Peer: "peer", Obligation: "work", Send: schema.Record{"text": textUpTo(8)}}}})
	if err != nil {
		t.Fatal(err)
	}
	found, err := author.Check(a)
	if err != nil || len(found) != 2 || found[0].ID != author.CheckUnusedEffect || found[0].Position != "effects/a" ||
		found[1].ID != author.CheckUnusedPort || found[1].Position != "ports/p" || found[0].Severity != author.SeverityNotice {
		t.Fatalf("%v %v", found, err)
	}
}

// Reading the answer of a sub-agent that did not answer stops the run, so an
// unchecked one matters even more than an effect's.
func TestCheckInvocations(t *testing.T) {
	child, err := author.Compile(author.Definition{Name: "child", Steps: steps{author.Receive("public", names{"q": "q"}), author.Send("public", exprs{"text": v("q")}), author.Success()},
		Ports: map[string]author.Port{"public": {Peer: "caller", Obligation: "work", Receive: schema.Record{"q": textUpTo(8)}, Send: schema.Record{"text": textUpTo(8)}}}})
	if err != nil {
		t.Fatal(err)
	}
	template, err := author.NewTemplate(author.Application{"entry": {Artifact: child}}, "entry", "public")
	if err != nil {
		t.Fatal(err)
	}
	invoke := author.Invoke("pending", "child", exprs{"q": author.String("?")}, nil)
	await := author.AwaitInvocation("child", "pending", author.InvocationOutcomeBindings{Status: "status", Reason: "reason", ResponsePresent: "present", Response: names{"text": "text"}})
	done := author.Set("answer", v("text"))
	for name, tc := range map[string]struct {
		steps steps
		want  string
	}{
		"response present": {steps{invoke, await, when("present", steps{done, author.Success()}, steps{author.Failure()})}, ""},
		"status succeeded": {steps{invoke, await, author.IfEqual(v("status"), author.String("succeeded"), steps{done, author.Success()}, steps{author.Failure()})}, ""},
		"unchecked":        {steps{invoke, await, done, author.Success()}, "unchecked-result@steps/3:end:"},
		"misspelled":       {steps{invoke, await, author.IfEqual(v("status"), author.String("success"), steps{done, author.Success()}, steps{author.Failure()})}, "impossible-comparison@steps/2:if"},
		"never awaited":    {steps{invoke, author.Set("answer", author.String("")), author.Success()}, "unawaited-request@steps/0:invoke:childpending"},
	} {
		a, err := author.Compile(author.Definition{Name: "parent", Invocations: map[string]author.Template{"child": template}, Outputs: schema.Record{"answer": textUpTo(8)}, Steps: tc.steps})
		if err != nil {
			t.Fatal(name, err)
		}
		found, err := author.Check(a)
		if err != nil {
			t.Fatal(name, err)
		}
		var got []string
		for _, d := range found {
			got = append(got, d.ID+"@"+d.Position)
		}
		if tc.want == "" && len(got) > 0 || tc.want != "" && !slices.Contains(got, tc.want) {
			t.Errorf("%s: got %v, want %q", name, got, tc.want)
		}
	}
}

// Many independent calls make 2^n combinations of outcomes. Check must stay
// fast and must not invent a problem.
func TestCheckManyCalls(t *testing.T) {
	var s steps
	for i := range 40 {
		flag := fmt.Sprintf("flag%d", i)
		s = append(s, call("a"), result("a"), when("a_valid", steps{author.Set(flag, author.Boolean(true)), send(v("a_text"), author.String(""))}, steps{author.Set(flag, author.Boolean(false))}))
	}
	for i := range 40 {
		s = append(s, when(fmt.Sprintf("flag%d", i), steps{send(author.String("x"), author.String(""))}, nil))
	}
	if got := checked(t, nil, append(s, author.Success())...); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCheckRefusesAnEmptyArtifact(t *testing.T) {
	if found, err := author.Check(author.Artifact{}); err == nil {
		t.Fatalf("no error, %v", found)
	}
}
