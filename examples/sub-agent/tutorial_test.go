package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// docBlock returns the fenced block after <!-- marker --> in
// docs/first-agent.md's sub-agent chapter.
func docBlock(t *testing.T, marker, lang string) string {
	t.Helper()
	doc, err := os.ReadFile("../../docs/first-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)<!-- " + regexp.QuoteMeta(marker) + " -->\n```" + lang + "\n(.*?)```").FindSubmatch(doc)
	if m == nil {
		t.Fatalf("no %s block in docs/first-agent.md", marker)
	}
	return string(m[1])
}

// TestTutorialChapterMatchesExample keeps the tutorial's sub-agent chapter
// honest: each Go block marked <!-- subagent:NAME --> equals the region
// between "subagent:begin NAME" and "subagent:end NAME" in main.go, with
// the function body's indentation removed, and every region is shown.
func TestTutorialChapterMatchesExample(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	regions := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)// subagent:begin (\w+)\n(.*?)\t// subagent:end (\w+)\n`).FindAllStringSubmatch(string(src), -1) {
		if m[1] != m[3] {
			t.Fatalf("region %s ends as %s", m[1], m[3])
		}
		lines := strings.Split(strings.TrimRight(m[2], "\n"), "\n")
		for i, l := range lines {
			lines[i] = strings.TrimPrefix(l, "\t")
		}
		regions[m[1]] = strings.Join(lines, "\n")
	}
	if len(regions) != 3 {
		t.Fatalf("regions %v", regions)
	}
	for name, want := range regions {
		if got := strings.TrimRight(docBlock(t, "subagent:"+name, "go"), "\n"); got != want {
			t.Errorf("chapter block %s differs from main.go:\n--- chapter\n%s\n--- main.go\n%s", name, got, want)
		}
	}
	if got := docBlock(t, "subagent-output", "text"); got != want {
		t.Errorf("chapter output differs from the example:\n--- chapter\n%s--- example\n%s", got, want)
	}
}

// TestTutorialStuckStatus produces the status the chapter shows for a
// researcher whose search outcome is unknown.
func TestTutorialStuckStatus(t *testing.T) {
	ctx := context.Background()
	p, err := provision("When does the store open on Saturday?")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "agents.sqlite")
	store, err := runtime.Create(ctx, path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	a := adapters()
	a["notes"] = effects.Func("sub-agent/notes/v1", map[string]effects.ToolFunc{
		"search": func(context.Context, effects.Request) (map[string]schema.Value, error) {
			return nil, errors.New("connection lost after sending")
		},
	})
	if _, err = store.Run(ctx, runtime.RunOptions{MaxSteps: 10000, MaxDispatch: 100, Adapters: a}); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	snap, err := runtime.InspectExecution(ctx, path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	host.Summarize(snap, &out)
	if want := docBlock(t, "subagent-stuck", "text"); out.String() != want {
		t.Fatalf("status differs from the chapter:\n--- got\n%s--- chapter\n%s", out.String(), want)
	}
}
