package executor

import (
	"errors"
	"path/filepath"
	"testing"
)

// A conflicting receipt promotes an upgrade store within its block.
func TestUpgradeFormatPromotion(t *testing.T) {
	ctx := withAdmissionOrderForTest(t.Context())
	for _, tc := range []struct{ body, created, promoted int }{{SchemaVersion, 166, 167}, {17, 168, 169}} {
		id, path := identity("client", 1, 1, 0), filepath.Join(t.TempDir(), "upgrades.sqlite")
		seedEffectWith(t, ctx, path, tc.body, id, func(p *Provision) { p.Upgrades = true })
		if schema, user := schemaPairAt(t, path); schema != tc.created || user != tc.created {
			t.Fatalf("created %d/%d, want %d", schema, user, tc.created)
		}
		replayOK(t, path)
		s, err := Open(ctx, path, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		a, err := loadExternalAttempt(ctx, s.conn, id)
		if err != nil {
			t.Fatal(err)
		}
		loser := receiptFor(a.Request)
		loser.Total = 10
		if err = s.recordExternalReceipt(ctx, a, loser); !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting receipt: %v", err)
		}
		if schema, user := schemaPairAt(t, path); schema != tc.promoted || user != tc.promoted {
			t.Fatalf("promoted to %d/%d, want %d", schema, user, tc.promoted)
		}
		if got := replayOK(t, path); len(got.ReceiptEvidence) != 1 {
			t.Fatalf("%+v", got)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
