package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
)

var updateEvents = flag.Bool("update-events", false, "rewrite testdata/run-events.golden")

// The nested demo is deterministic apart from times and durations.
func TestCLIRunEventsGolden(t *testing.T) {
	db := filepath.Join(t.TempDir(), "nested.sqlite")
	var out, events bytes.Buffer
	if err := runCLI(t.Context(), []string{"init", "--db", db, "--demo", "nested"}, &out); err != nil {
		t.Fatal(err)
	}
	eventsOut = &events
	defer func() { eventsOut = os.Stderr }()
	out.Reset()
	if err := runCLI(t.Context(), []string{"run", "--db", db, "--events", "text"}, &out); err != nil {
		t.Fatal(err)
	}
	var report executor.RunReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || !report.Quiescent {
		t.Fatalf("stdout report %v %s", err, out.String())
	}
	got := regexp.MustCompile(`(time=|duration=)\S+`).ReplaceAll(events.Bytes(), []byte("${1}X"))
	path := filepath.Join("testdata", "run-events.golden")
	if *updateEvents {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("events:\n%s\nwant:\n%s", got, want)
	}
	if err := runCLI(t.Context(), []string{"run", "--db", db, "--events", "xml"}, &out); err == nil {
		t.Fatal("--events xml accepted")
	}
}
