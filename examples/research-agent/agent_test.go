package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// script is the fixture conversation of testdata/messages.py, without HTTP.
func fixtureScript() []alantest.Proposal {
	return []alantest.Proposal{
		alantest.Call("search", map[string]schema.Value{"query": schema.Text("reading room reopens")}),
		alantest.Call("read", map[string]schema.Value{"document": schema.Text("access")}),
		alantest.Call("note", map[string]schema.Value{"body": schema.Text("Reopens Mon 4 Jan 2027 at 9:00. Main-entrance ramp open since 15 Dec.")}),
		alantest.Finish("The reading room reopens on Monday 4 January 2027 at 9:00."),
	}
}

// TestAgentSurvivesARestartAfterEveryStep runs the agent with a scripted
// model, once straight through and once with the owner closed and reopened
// after every committed step. The notebook is a real file per store, so a
// note written twice would show.
func TestAgentSurvivesARestartAfterEveryStep(t *testing.T) {
	p, err := readCase([]string{filepath.Join("testdata", "case.json")})
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			path := filepath.Join(t.TempDir(), "notes")
			notes = append(notes, path)
			return map[string]effects.Adapter{"model": alantest.Model(fixtureScript()...), "corpus": corpus, "notebook": notebook(path)}
		},
	})
	r, ok := snap.Run(agentRun)
	if !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("run %+v", r)
	}
	rows, _ := r.Projection.Data["transcript"].Records()
	var results []string
	for _, row := range rows {
		if row["kind"].Text == "result" {
			results = append(results, row["tool"].Text+"="+strings.SplitN(row["text"].Text, "\n", 2)[0])
		}
	}
	want := "search=hours: The reading room reopens on Monday 4 January 2027 at 9:00.|read=Access update|note=saved"
	if got := strings.Join(results, "|"); got != want {
		t.Fatalf("results\n got %s\nwant %s", got, want)
	}
	for _, path := range notes {
		raw, err := os.ReadFile(path)
		if err != nil || strings.Count(string(raw), "\n") != 1 {
			t.Fatalf("notebook %s: %q %v", path, raw, err)
		}
	}
}

func TestUnknownDocumentIsAKnownResult(t *testing.T) {
	p, err := readCase([]string{filepath.Join("testdata", "case.json")})
	if err != nil {
		t.Fatal(err)
	}
	snap := alantest.Run(t, alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{
				"model":    alantest.Model(alantest.Call("read", map[string]schema.Value{"document": schema.Text("menu")}), alantest.Finish("no menu")),
				"corpus":   corpus,
				"notebook": notebook(filepath.Join(t.TempDir(), "notes")),
			}
		},
	})
	r, _ := snap.Run(agentRun)
	rows, _ := r.Projection.Data["transcript"].Records()
	if r.Projection.Status != "succeeded" || len(rows) != 3 || rows[1]["text"].Text != "no_such_document" {
		t.Fatalf("run %s transcript %v", r.Projection.Status, rows)
	}
}
