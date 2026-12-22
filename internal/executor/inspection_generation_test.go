package executor

import "testing"

// Only a message receive of a generation-following program may omit its
// generation, and it still has to match in every other respect.
func TestReadWaitAnyGeneration(t *testing.T) {
	m := Match{Kind: "message", Provenance: "ordinary-message", Source: Lit(Text("p")), Obligation: Lit(Text("ask")), Operation: Lit(Text(""))}
	o := Observation{Kind: "message", Provenance: "ordinary-message", Source: "p", SourceGeneration: 2, Obligation: "ask"}
	receive := func(m Match) Instruction { return Instruction{Op: "receive", Match: &m} }
	follow := Program{Semantics: GenerationSemanticVersion}
	if w := readWait(follow, receive(m), Projection{}, RunID{}, 0); !w.matches(o) {
		t.Fatalf("generation 2 does not match %+v", w)
	}
	for name, change := range map[string]func(*Observation){
		"kind":       func(o *Observation) { o.Kind = "input" },
		"provenance": func(o *Observation) { o.Provenance = "forged" },
		"source":     func(o *Observation) { o.Source = "q" },
		"obligation": func(o *Observation) { o.Obligation = "other" },
		"operation":  func(o *Observation) { o.Operation = "other" },
	} {
		other := o
		change(&other)
		if readWait(follow, receive(m), Projection{}, RunID{}, 0).matches(other) {
			t.Errorf("matched an observation with a different %s", name)
		}
	}
	if w := readWait(Program{Semantics: SemanticVersion}, receive(m), Projection{}, RunID{}, 0); w.Resolved || w.matches(o) {
		t.Errorf("a program without generation following resolved %+v", w)
	}
	input := m
	input.Kind = "input"
	if w := readWait(follow, receive(input), Projection{}, RunID{}, 0); w.Resolved {
		t.Errorf("an input receive without a generation resolved %+v", w)
	}
	exact := m
	exact.Generation = Lit(Int(1))
	if readWait(follow, receive(exact), Projection{}, RunID{}, 0).matches(o) {
		t.Error("a receive of generation 1 matched generation 2")
	}
}
