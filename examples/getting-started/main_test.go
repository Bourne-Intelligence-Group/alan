package main

// tutorial:begin test
import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// TestWelcomeSurvivesRestarts runs the welcomer twice: once straight through,
// and once stopping and reopening the store after every committed step. Both
// must end the same way, and each store must send exactly one email.
func TestWelcomeSurvivesRestarts(t *testing.T) {
	p, err := provision(nil)
	if err != nil {
		t.Fatal(err)
	}
	input, err := app.Input([]string{"ada@example.org", "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	var outboxes []string
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Inputs:    []runtime.Input{input},
		Adapters: func() map[string]effects.Adapter {
			outbox := filepath.Join(t.TempDir(), "outbox")
			outboxes = append(outboxes, outbox)
			return map[string]effects.Adapter{"mail": mailer(outbox, false)}
		},
	})
	if r, ok := snap.Run(welcomer); !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("welcomer did not succeed: %+v", r)
	}
	for _, outbox := range outboxes {
		raw, err := os.ReadFile(outbox)
		if err != nil || strings.Count(string(raw), "\n") != 1 {
			t.Fatalf("outbox %s: %q %v", outbox, raw, err)
		}
	}
}

// tutorial:end test
