package main

// tutorial:begin test
import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

func newAgent(t *testing.T, script ...alantest.Proposal) (alantest.Agent, *[]string) {
	t.Helper()
	p, err := provision([]string{"My order A-17 arrived broken. Can I get a refund?"})
	if err != nil {
		t.Fatal(err)
	}
	var ledgers []string
	return alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			ledger := filepath.Join(t.TempDir(), "refunds")
			ledgers = append(ledgers, ledger)
			return map[string]effects.Adapter{"model": alantest.Model(script...), "shop": shop, "payments": payments(ledger)}
		},
		// Decide stands in for the person who approves refunds.
		Decide: func(author.ToolCall) (bool, string) { return true, "approved in test" },
	}, &ledgers
}

// TestRefundSurvivesRestarts stops the agent after every committed step and
// continues it in a new owner. The refund is made once per store.
func TestRefundSurvivesRestarts(t *testing.T) {
	a, ledgers := newAgent(t, offlineScript...)
	snap := alantest.CheckRestarts(t, a)
	r, _ := snap.Run(agentRun)
	if r == nil || r.Projection.Status != "succeeded" {
		t.Fatalf("run %+v", r)
	}
	for _, ledger := range *ledgers {
		raw, err := os.ReadFile(ledger)
		if err != nil || strings.Count(string(raw), "refund A-17") != 1 {
			t.Fatalf("ledger %s: %q %v", ledger, raw, err)
		}
	}
}

// tutorial:end test
