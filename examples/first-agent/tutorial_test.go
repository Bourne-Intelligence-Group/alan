package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTutorialMatchesExample keeps docs/first-agent.md honest: every Go block
// in it marked <!-- tutorial:NAME --> must equal the region between
// "tutorial:begin NAME" and "tutorial:end NAME" in this example, and every
// region must appear in the tutorial.
func TestTutorialMatchesExample(t *testing.T) {
	doc, err := os.ReadFile("../../docs/first-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	for _, name := range []string{"main.go", "main_test.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(raw)
	}
	regions := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)// tutorial:begin (\w+)\n(.*?)// tutorial:end (\w+)\n`).FindAllStringSubmatch(source.String(), -1) {
		if m[1] != m[3] {
			t.Fatalf("region %s ends as %s", m[1], m[3])
		}
		regions[m[1]] = strings.TrimRight(m[2], "\n")
	}
	if len(regions) == 0 {
		t.Fatal("no tutorial regions in the example")
	}
	blocks := regexp.MustCompile("(?s)<!-- tutorial:(\\w+) -->\n```go\n(.*?)\n```").FindAllStringSubmatch(string(doc), -1)
	seen := map[string]bool{}
	for _, b := range blocks {
		want, ok := regions[b[1]]
		if !ok {
			t.Errorf("tutorial block %s has no region in the example", b[1])
			continue
		}
		if b[2] != want {
			t.Errorf("tutorial block %s differs from the example:\n--- tutorial\n%s\n--- example\n%s", b[1], b[2], want)
		}
		seen[b[1]] = true
	}
	for name := range regions {
		if !seen[name] {
			t.Errorf("example region %s is not in the tutorial", name)
		}
	}
}

// TestTutorialOutput runs the commands of the tutorial's "Run it" section and
// compares what they print with the block marked <!-- tutorial-output -->.
// It runs inside this repository's module, so it cannot see clean-module
// failures such as missing go.sum entries; tools/qualify_tutorial.py
// follows the tutorial in a new module outside the checkout.
func TestTutorialOutput(t *testing.T) {
	doc, err := os.ReadFile("../../docs/first-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)<!-- tutorial-output -->\n```text\n(.*?)```").FindSubmatch(doc)
	if m == nil {
		t.Fatal("no tutorial-output block")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "agent.sqlite")
	var out bytes.Buffer
	for _, args := range [][]string{
		{"init", store, "My order A-17 arrived broken. Can I get a refund?"},
		{"run", store, "--offline"},
		{"status", store},
		{"approve", store, "Photo of the broken teapot checked"},
		{"run", store, "--offline"},
		{"status", store},
		{"replay", store},
	} {
		if err := app.Execute(context.Background(), args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if got := strings.ReplaceAll(out.String(), dir+string(filepath.Separator), ""); got != string(m[1]) {
		t.Fatalf("output differs from the tutorial:\n--- got\n%s--- tutorial\n%s", got, m[1])
	}
	raw, err := os.ReadFile(store + ".refunds")
	if err != nil || strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("refund ledger %q %v", raw, err)
	}
}
