package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

const want = `lead: succeeded, answer "The store opens at 10:00 on Saturday."
  turn 0 proposal research: 
  turn 0 result research: Saturdays: 10:00.
  turn 1 proposal finish: The store opens at 10:00 on Saturday.
researcher: succeeded, answer "Saturdays: 10:00."
  turn 0 proposal search: 
  turn 0 result search: The store opens at 9:00 on weekdays and 10:00 on Saturdays.
  turn 1 proposal finish: Saturdays: 10:00.
replay: accepted, no calls made
`

func TestOutput(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), filepath.Join(t.TempDir(), "agents.sqlite"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// Stopping the owner after every committed step, in the lead or the
// researcher, ends the same way and calls nothing twice.
func TestRestartAfterEveryStep(t *testing.T) {
	p, err := provision("When does the store open on Saturday?")
	if err != nil {
		t.Fatal(err)
	}
	snap := alantest.CheckRestarts(t, alantest.Agent{Provision: p, Adapters: adapters})
	if r, _ := snap.Run(runtime.RunID{Subject: "lead", Generation: 1}); r.Projection.Status != "succeeded" || len(snap.Runs) != 2 {
		t.Fatalf("lead %+v, %d runs", r.Projection, len(snap.Runs))
	}
}

// The derived root lists the researcher's template and the three
// capabilities, as the hand-written root did before author.Application.Root.
func TestDerivedRoot(t *testing.T) {
	p, err := provision("q")
	if err != nil {
		t.Fatal(err)
	}
	root := p.Composition.Roots[0]
	if len(root.Templates) != 1 || len(p.Composition.Templates) != 1 || root.Templates[0] != p.Composition.Templates[0].ID ||
		!slices.Equal(root.Capabilities, []string{"lead-model", "notes", "researcher-model"}) ||
		!slices.Equal(root.Members, []runtime.RunID{lead}) || root.Run != lead {
		t.Fatalf("root %+v", root)
	}
}
