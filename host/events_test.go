package host_test

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/host"
)

var updateEvents = flag.Bool("update-events", false, "rewrite testdata/events-*.golden")

// Times and durations vary between runs; everything else in the event lines
// is fixed by the store's content.
var volatile = regexp.MustCompile(`(time=|"time":)("[^"]*"|\S+)|(duration=|"duration":)[0-9.a-zµ]+`)

func TestRunEventsGolden(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			d := &doubler{disposition: "validated"}
			var events bytes.Buffer
			a := testApp(t, d)
			a.Events = &events
			store := filepath.Join(t.TempDir(), "s.sqlite")
			execute(t, a, "init", store)
			execute(t, a, "admit", store, "x")
			out := execute(t, a, "run", "--events", format, store)
			if out != "run: steps=5 dispatched=1 open=0\n" {
				t.Fatalf("stdout changed by --events: %q", out)
			}
			got := volatile.ReplaceAll(events.Bytes(), []byte("${1}${3}X"))
			path := filepath.Join("testdata", "events-"+format+".golden")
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
		})
	}
}

func TestRunEventsFlagForms(t *testing.T) {
	d := &doubler{disposition: "validated"}
	var events bytes.Buffer
	a := testApp(t, d)
	a.Events = &events
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	execute(t, a, "run", "--events=json", store)
	if !bytes.Contains(events.Bytes(), []byte(`"msg":"run.finished"`)) {
		t.Fatalf("--events=json wrote %q", events.String())
	}
	for _, args := range [][]string{{"run", "--events"}, {"run", "--events", "xml", store}, {"run", "--events", "text"}} {
		if err := a.Execute(t.Context(), args, &bytes.Buffer{}); !errors.Is(err, host.ErrUsage) {
			t.Fatalf("%v: err=%v, want ErrUsage", args, err)
		}
	}
}
