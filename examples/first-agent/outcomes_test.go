package main

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// TestRefusedRefundIsShownToTheModel: a known outcome is a value the model
// reads on its next turn.
func TestRefusedRefundIsShownToTheModel(t *testing.T) {
	a, _ := newAgent(t,
		alantest.Call("refund", map[string]schema.Value{"order": schema.Text("B-04")}),
		alantest.Finish("Order B-04 is outside the return window."),
	)
	snap := alantest.Run(t, a)
	r, _ := snap.Run(agentRun)
	rows, _ := r.Projection.Data["transcript"].Records()
	if r.Projection.Status != "succeeded" || len(rows) != 3 || rows[1]["text"].Text != "not_refundable" {
		t.Fatalf("status %s transcript %v", r.Projection.Status, rows)
	}
}

// TestDeniedRefundIsNotMade: a refund the person denies is not requested.
// The model reads the denial and the note on its next turn.
func TestDeniedRefundIsNotMade(t *testing.T) {
	a, ledgers := newAgent(t,
		alantest.Call("refund", map[string]schema.Value{"order": schema.Text("A-17")}),
		alantest.Finish("A colleague will look at order A-17."),
	)
	a.Decide = func(c author.ToolCall) (bool, string) {
		if c.Tool != "refund" || c.Arguments["order"].Text != "A-17" {
			t.Errorf("asked about %+v", c)
		}
		return false, "needs a photo first"
	}
	snap := alantest.CheckRestarts(t, a)
	r, _ := snap.Run(agentRun)
	rows, _ := r.Projection.Data["transcript"].Records()
	if r.Projection.Status != "succeeded" || len(rows) != 3 || rows[1]["text"].Text != author.ToolLoopApprovalDenied || rows[1][author.ToolLoopApprovalNote].Text != "needs a photo first" {
		t.Fatalf("status %s transcript %v", r.Projection.Status, rows)
	}
	for _, ledger := range *ledgers {
		if _, err := os.Stat(ledger); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ledger %s written: %v", ledger, err)
		}
	}
}

// TestFailedRefundIsUnknown: an error after the refund may have happened
// leaves the call unknown. The run waits; nothing is sent again and the model
// is not asked again.
func TestFailedRefundIsUnknown(t *testing.T) {
	a, _ := newAgent(t, offlineScript...)
	a.Adapters = func() map[string]effects.Adapter {
		broken := effects.Func("first-agent/payments/v1", map[string]effects.ToolFunc{
			"refund": func(context.Context, effects.Request) (map[string]schema.Value, error) {
				return nil, errors.New("connection reset after the request was sent")
			},
		})
		return map[string]effects.Adapter{"model": alantest.Model(offlineScript...), "shop": shop, "payments": broken}
	}
	snap := alantest.Run(t, a)
	r, _ := snap.Run(agentRun)
	if r.Projection.Status != "open" {
		t.Fatalf("status %s", r.Projection.Status)
	}
	unknown := 0
	for _, e := range snap.Effects {
		if e.State == runtime.EffectReservedUnknown {
			unknown++
		}
	}
	if unknown != 1 {
		t.Fatalf("%d unknown calls", unknown)
	}
}
