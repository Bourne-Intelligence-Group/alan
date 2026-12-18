package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const tutorial = "../../docs/getting-started.md"

// TestTutorialMatchesExample keeps docs/getting-started.md honest: every Go
// block in it marked <!-- tutorial:NAME --> must equal the region between
// "tutorial:begin NAME" and "tutorial:end NAME" in this example, and every
// region must appear in the tutorial.
func TestTutorialMatchesExample(t *testing.T) {
	doc, err := os.ReadFile(tutorial)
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
	seen := map[string]bool{}
	for _, b := range regexp.MustCompile("(?s)<!-- tutorial:(\\w+) -->\n```go\n(.*?)\n```").FindAllStringSubmatch(string(doc), -1) {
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

// TestTutorialCommands builds the example as ./welcome and runs every block
// marked <!-- tutorial-run --> in order, in one directory, as separate
// processes. What each block prints must equal the <!-- tutorial-output -->
// block after it. The crash step really kills the process with SIGKILL.
// Lines that run the go command are skipped: inside this repository the
// example is already a package of the main module. tools/qualify_tutorial.py
// runs every line in a new module outside the checkout.
func TestTutorialCommands(t *testing.T) {
	doc, err := os.ReadFile(tutorial)
	if err != nil {
		t.Fatal(err)
	}
	runs := regexp.MustCompile("(?s)<!-- tutorial-run -->\n```sh\n(.*?)\n```").FindAllSubmatch(doc, -1)
	outputs := regexp.MustCompile("(?s)<!-- tutorial-output -->\n```text\n(.*?)\n```").FindAllSubmatch(doc, -1)
	if len(runs) == 0 || len(runs) != len(outputs) {
		t.Fatalf("%d tutorial-run blocks and %d tutorial-output blocks", len(runs), len(outputs))
	}
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "welcome"), ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for i, run := range runs {
		var script []string
		for _, line := range strings.Split(string(run[1]), "\n") {
			if !strings.HasPrefix(line, "go ") {
				script = append(script, line)
			}
		}
		cmd := exec.Command("sh", "-eu", "-c", strings.Join(script, "\n"))
		cmd.Dir = dir
		cmd.Stderr = os.Stderr
		got, err := cmd.Output()
		if err != nil {
			t.Fatalf("tutorial-run block %d: %v", i+1, err)
		}
		if want := string(outputs[i][1]); strings.TrimRight(string(got), "\n") != want {
			t.Fatalf("tutorial-run block %d output differs:\n--- got\n%s--- tutorial\n%s", i+1, got, want)
		}
	}
	for _, outbox := range []string{"bob.sqlite.outbox", "ada.sqlite.outbox"} {
		raw, err := os.ReadFile(filepath.Join(dir, outbox))
		if err != nil || strings.Count(string(raw), "\n") != 1 {
			t.Fatalf("%s should hold one email: %q %v", outbox, raw, err)
		}
	}
}
