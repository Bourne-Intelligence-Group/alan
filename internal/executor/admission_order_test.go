package executor

// Admission-order formats (136-145, ALN-136): a receive consumes the eligible
// observation admitted first, Commit refuses any other selection, and Replay
// checks every retained one. Formats without the rule keep observation-ID order.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// orderProvision has one run that receives obligations[0], obligations[1], ...
// into got0, got1, ... and ends.
func orderProvision(t *testing.T, obligations ...string) Provision {
	t.Helper()
	var p Provision
	var code []Instruction
	granted := map[string]bool{}
	for i, obligation := range obligations {
		receive := inputProgram()[0]
		match := *receive.Match
		match.Obligation = Lit(Text(obligation))
		receive.Match, receive.Bind = &match, map[string]string{"number": fmt.Sprintf("got%d", i)}
		code = append(code, receive)
		if !granted[obligation] {
			granted[obligation] = true
			p.Permissions = append(p.Permissions, Permission{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: obligation})
		}
	}
	addProgram(t, &p, "r", append(code, Instruction{Op: "end", Outcome: "succeeded"}), map[string]Value{})
	return p
}

func orderAdmit(t *testing.T, s *Store, logical, obligation string, n int64) string {
	t.Helper()
	a, err := s.AdmitInput(t.Context(), Input{TransportID: "t-" + logical, LogicalID: logical, Target: "r", Obligation: obligation, Payload: map[string]Value{"number": Int(n)}})
	if err != nil || !a.Accepted {
		t.Fatalf("admit %s: %+v %v", logical, a, err)
	}
	var id string
	if err = s.conn.QueryRowContext(t.Context(), "SELECT observation_id FROM admissions WHERE domain='input' AND transport_id=?", "t-"+logical).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// orderStores runs fn on an ordinary store and on a composition store that has
// the incremental readiness index (static_execution.go).
func orderStores(t *testing.T, ctx context.Context, p Provision, fn func(t *testing.T, s *Store, path string)) {
	t.Helper()
	t.Run("ordinary", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "order.sqlite")
		s, err := Create(ctx, path, p, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		fn(t, s, path)
	})
	t.Run("static composition", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "order.sqlite")
		run := RunID{"r", 1}
		c := CompositionProvision{Version: compositionDrainProtocolVersion, Roots: []ResourceRoot{{Run: run, Members: []RunID{run}, Limits: ResourceLimits{MaxInvocations: 1, MaxCreatedRuns: 1, MaxDepth: 1, MaxEffects: 1, MaxInFlight: 1}}}}
		s, err := createInvocationStore(ctx, path, p, c, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		if s.execution == nil {
			t.Fatal("fixture does not use the incremental readiness index")
		}
		fn(t, s, path)
	})
}

func orderGot(t *testing.T, s *Store, want ...int64) {
	t.Helper()
	data := current(t, s, "r").Projection.Data
	for i, n := range want {
		if got := data[fmt.Sprintf("got%d", i)]; got != Int(n) {
			t.Fatalf("receive %d consumed %+v, want %d (data %+v)", i, got, n, data)
		}
	}
}

func TestAdmissionOrderRun(t *testing.T) {
	// c, a, b: neither ascending nor descending by ID.
	admit := func(t *testing.T, s *Store) {
		for i, name := range []string{"c", "a", "b"} {
			orderAdmit(t, s, name, "work", int64(i+1))
		}
	}
	run := func(t *testing.T, s *Store, path string) {
		if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 100, MaxDispatch: 100, MaxInFlight: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
			t.Fatal(err)
		}
	}
	p := orderProvision(t, "work", "work", "work")
	orderStores(t, withAdmissionOrderForTest(t.Context()), p, func(t *testing.T, s *Store, path string) {
		admit(t, s)
		run(t, s, path)
		orderGot(t, s, 1, 2, 3)
	})
	t.Run("formats without the rule keep ID order", func(t *testing.T) {
		orderStores(t, withListSegmentsForTest(t.Context()), p, func(t *testing.T, s *Store, path string) {
			admit(t, s)
			run(t, s, path)
			orderGot(t, s, 2, 3, 1)
		})
	})
	t.Run("reopened with inputs pending", func(t *testing.T) {
		orderStores(t, withAdmissionOrderForTest(t.Context()), p, func(t *testing.T, s *Store, path string) {
			admit(t, s)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			orderAdmit(t, s, "0", "work", 4) // sorts first, admitted last
			run(t, s, path)
			orderGot(t, s, 1, 2, 3)
		})
	})
}

// A selective receive takes the earliest eligible input and leaves an earlier
// ineligible one pending.
func TestAdmissionOrderSelectiveReceive(t *testing.T) {
	orderStores(t, withAdmissionOrderForTest(t.Context()), orderProvision(t, "work", "other", "work"), func(t *testing.T, s *Store, path string) {
		orderAdmit(t, s, "z", "other", 1)
		orderAdmit(t, s, "y", "work", 2)
		orderAdmit(t, s, "x", "work", 3)
		if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 100, MaxDispatch: 100, MaxInFlight: 1}); err != nil {
			t.Fatal(err)
		}
		orderGot(t, s, 2, 1, 3)
		if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestAdmissionOrderCommitRefusesLaterInput(t *testing.T) {
	orderStores(t, withAdmissionOrderForTest(t.Context()), orderProvision(t, "work", "work"), func(t *testing.T, s *Store, path string) {
		first := orderAdmit(t, s, "z", "work", 1)
		second := orderAdmit(t, s, "a", "work", 2)
		before := current(t, s, "r")
		if _, err := s.Commit(t.Context(), before.Authority(), second); !errors.Is(err, ErrIneligible) {
			t.Fatalf("commit of a later input: %v, want ErrIneligible", err)
		}
		if after := current(t, s, "r"); after.Sequence != before.Sequence {
			t.Fatalf("refused commit advanced the run: %+v", after)
		}
		after, err := s.Commit(t.Context(), before.Authority(), first)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Commit(t.Context(), after.Authority(), second); err != nil {
			t.Fatal(err)
		}
		orderGot(t, s, 1, 2)
	})
}

// Exchanging two admissions in the log, with every chain value recomputed, is
// a rewrite the log alone cannot see. The recorded selections contradict it.
func TestAdmissionOrderReplayChecksSelections(t *testing.T) {
	ctx := withAdmissionOrderForTest(t.Context())
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, s *Store, first, second string)
		want string
	}{
		{"two inputs exchanged", func(t *testing.T, s *Store, first, second string) {
			swapLogRecords(t, s, "observation", refJSON(t, first), "observation", refJSON(t, second))
		}, "admitted earlier"},
		{"input after its consumption", func(t *testing.T, s *Store, _, second string) {
			swapLogRecords(t, s, "observation", refJSON(t, second), "commit", refJSON(t, "r", 1, 2))
		}, "admitted after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orderStores(t, ctx, orderProvision(t, "work", "work"), func(t *testing.T, s *Store, path string) {
				first, second := orderAdmit(t, s, "z", "work", 1), orderAdmit(t, s, "a", "work", 2)
				if _, err := s.Run(t.Context(), RunOptions{MaxSteps: 100, MaxDispatch: 100, MaxInFlight: 1}); err != nil {
					t.Fatal(err)
				}
				if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
					t.Fatal(err)
				}
				tc.edit(t, s, first, second)
				_, err := Replay(t.Context(), path, DefaultLimits())
				if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("replay: %v, want ErrCorrupt naming %q", err, tc.want)
				}
			})
		})
	}
}

// swapLogRecords exchanges the positions of two log records and recomputes
// every later chain value and the head.
func swapLogRecords(t *testing.T, s *Store, kindA, refA, kindB, refB string) {
	t.Helper()
	a, b := positionOf(t, s.conn, kindA, refA), positionOf(t, s.conn, kindB, refB)
	execOne(t, s, "UPDATE admission_log SET position=1000000 WHERE position=?", a)
	execOne(t, s, "UPDATE admission_log SET position=? WHERE position=?", a, b)
	execOne(t, s, "UPDATE admission_log SET position=? WHERE position=1000000", b)
	rechainFrom(t, s, min(a, b))
}

// Create picks the admission-order twin of every list-segment line, and a
// conflicting receipt promotes it within the block (136->139, ..., 144->145).
func TestAdmissionOrderCreateAndPromoteEveryLine(t *testing.T) {
	for _, tc := range []struct{ body, logged, created, promoted int }{
		{SchemaVersion, ordinaryLogSchema, ordinaryOrderedSchema, ordinaryOrderedConflictSchema},
		{SchemaVersion + assetScopeFormatOffset, scopedOrdinaryLogSchema, scopedOrdinaryOrderedSchema, scopedOrdinaryOrderedConflictSchema},
		{compositionDrainSchema, compositionDrainLogSchema, compositionDrainOrderedSchema, compositionDrainOrderedConflictSchema},
		{reconciliationDrainSchema, reconciliationDrainLogSchema, reconciliationDrainOrderedSchema, reconciliationDrainOrderedConflictSchema},
		{scopedCompositionDrainSchema, scopedCompositionDrainLogSchema, scopedCompositionDrainOrderedSchema, scopedCompositionDrainOrderedConflictSchema},
	} {
		t.Run(fmt.Sprint(tc.created), func(t *testing.T) {
			ctx, id := withAdmissionOrderForTest(t.Context()), identity("client", 1, 1, 0)
			for _, c := range []struct {
				name   string
				adjust func(*Provision)
				want   int
			}{
				{"default", func(*Provision) {}, tc.created},
				{"ListSegments", func(p *Provision) { p.ListSegments = true }, tc.created},
				{"WithoutListSegments", func(p *Provision) { p.WithoutListSegments = true }, tc.logged},
				{"WithoutAdmissionLog", func(p *Provision) { p.WithoutAdmissionLog = true }, tc.body},
			} {
				path := filepath.Join(t.TempDir(), c.name+".sqlite")
				seedEffectWith(t, ctx, path, tc.body, id, c.adjust)
				if schema, user := schemaPairAt(t, path); schema != c.want || user != c.want {
					t.Fatalf("%s: created %d/%d, want %d", c.name, schema, user, c.want)
				}
				replayOK(t, path)
			}
			path := filepath.Join(t.TempDir(), "promote.sqlite")
			seedEffectWith(t, ctx, path, tc.body, id, func(*Provision) {})
			s, err := Open(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a, err := loadExternalAttempt(t.Context(), s.conn, id)
			if err != nil {
				t.Fatal(err)
			}
			loser := receiptFor(a.Request)
			loser.Total = 10
			if err = s.recordExternalReceipt(t.Context(), a, loser); !errors.Is(err, ErrConflict) {
				t.Fatalf("conflicting receipt: %v", err)
			}
			lineage := admissionLines[tc.promoted].lineage
			if !strings.HasSuffix(lineage, "/log-v1/segments-v1/admission-order-v1+receipt-conflict") {
				t.Fatalf("lineage %q", lineage)
			}
			requireAdmissionFormat(t, s.conn, tc.promoted, lineage)
			if r := replayOK(t, path); len(r.ReceiptEvidence) != 1 {
				t.Fatalf("promoted report %+v", r)
			}
		})
	}
}
