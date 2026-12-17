package main

import (
	"reflect"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// The root author.Application.Root derives equals the one this example
// writes by hand.
func TestDerivedRootMatchesHandWritten(t *testing.T) {
	limits := runtime.ResourceLimits{MaxInvocations: 2, MaxCreatedRuns: 2, MaxDepth: 1, MaxEffects: 8, MaxInFlight: 1}
	p, err := investigatorProvision("q", [2]string{"a", "b"}, "{}", limits)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := researchTemplate()
	if err != nil {
		t.Fatal(err)
	}
	parent, err := investigatorProgram(worker)
	if err != nil {
		t.Fatal(err)
	}
	root, err := author.Application{"investigator": {Artifact: parent}}.Root("investigator", limits)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(root, p.Composition.Roots[0]) {
		t.Fatalf("derived %+v\nhand-written %+v", root, p.Composition.Roots[0])
	}
}
