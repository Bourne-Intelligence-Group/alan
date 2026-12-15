package executor

// E5 migration tests, ported from alan-research
// internal/executor/admission_migration_test.go at fe78de10 (02-format §5).
// TestAdmissionLogMigrationRefusesFrozenEvidencePath is not ported: the
// frozen-evidence guard protects research's own evidence tree, and alan's
// MigrateAdmissionLog is a library call that takes any path.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

// --- E5: migration (02-format §5) ---

func legacyAdvancedStore(t *testing.T) string {
	t.Helper()
	p, _ := tamperProvision(t)
	s, path := newLegacyStore(t, p)
	closedTamperRun(t, s)
	if err := s.recordObservation(t.Context(), tamperObservation("spare", 5)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func sameLegacyFields(t *testing.T, a, b ReplayReport) {
	t.Helper()
	if a.Namespace != b.Namespace || a.HistoryCount != b.HistoryCount || a.IntentCount != b.IntentCount ||
		!reflect.DeepEqual(a.Runs, b.Runs) || !reflect.DeepEqual(a.Roots, b.Roots) {
		t.Fatalf("report fields changed:\nbefore %+v\nafter  %+v", a, b)
	}
}

func fileDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestAdmissionLogMigrationMarksPrefixAndDetectsLaterEdits(t *testing.T) {
	path := legacyAdvancedStore(t)
	before := replayOK(t, path)
	if err := MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("RED: migration: %v", err)
	}
	after := replayOK(t, path)
	sameLegacyFields(t, before, after)
	a := requireAdmissionLogReport(t, after)
	if a.MigrationBoundary == 0 || a.MigrationBoundary != a.Length {
		t.Fatalf("migrated prefix not reported separately: %+v", a)
	}
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	requireAdmissionFormat(t, s.conn, ordinaryLogSchema, ordinaryLineage)
	for _, r := range readLog(t, s.conn) {
		if r.Origin != "migrated" {
			t.Fatalf("record %d has origin %s before any admission", r.Position, r.Origin)
		}
	}
	// One observation admitted after migration. Its run is closed, so it stays unconsumed.
	if err = s.recordObservation(t.Context(), tamperObservation("post", 6)); err != nil {
		t.Fatal(err)
	}
	if r := readLog(t, s.conn); r[len(r)-1].Origin != "admitted" || r[len(r)-1].Position != a.MigrationBoundary+1 {
		t.Fatalf("post-migration record %+v", r[len(r)-1])
	}
	replayOK(t, path)
	editUnboundNote(t, s, "post")
	requireAdmissionFailure(t, path, "post")
}

func TestAdmissionLogMigrationDetectsDeletionOfAdmittedRow(t *testing.T) {
	path := legacyAdvancedStore(t)
	if err := MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("RED: migration: %v", err)
	}
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.recordObservation(t.Context(), tamperObservation("post", 6)); err != nil {
		t.Fatal(err)
	}
	deleteObservation(t, s, "post")
	requireAdmissionFailure(t, path, "post")
}

func TestAdmissionLogMigrationTwiceRejected(t *testing.T) {
	path := legacyAdvancedStore(t)
	if err := MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("RED: migration: %v", err)
	}
	digest := fileDigest(t, path)
	if err := MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err == nil {
		t.Fatal("second migration accepted")
	}
	if fileDigest(t, path) != digest {
		t.Fatal("rejected second migration changed the store")
	}
}

// The migration reports boundary "admission.migrate", phase "pre-commit",
// inside its transaction (pinned at Task 2). An observer error there is a
// crash before commit: the store must stay in its old format.
func TestAdmissionLogMigrationCrashBeforeCommitLeavesOldFormat(t *testing.T) {
	path := legacyAdvancedStore(t)
	before := replayOK(t, path)
	crash := errors.New("injected crash before commit")
	reached := false
	ctx := boundary.WithObserver(t.Context(), func(_ context.Context, e boundary.Event) error {
		if e.Boundary == "admission.migrate" && e.Phase == "pre-commit" {
			reached = true
			return crash
		}
		return nil
	})
	err := MigrateAdmissionLog(ctx, path, DefaultLimits())
	if !reached {
		t.Fatalf("RED: migration never reached its pre-commit boundary (err %v)", err)
	}
	if !errors.Is(err, crash) {
		t.Fatalf("migration error %v, want the injected crash", err)
	}
	if schema, user := schemaPairAt(t, path); schema != SchemaVersion || user != SchemaVersion {
		t.Fatalf("crashed migration left format %d/%d", schema, user)
	}
	after := replayOK(t, path)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("crashed migration changed the report:\nbefore %+v\nafter  %+v", before, after)
	}
}

func TestAdmissionLogMigrationComposition(t *testing.T) {
	p, c := invocationFixture(t, "succeeded", 1)
	p.WithoutAdmissionLog = true
	path := filepath.Join(t.TempDir(), "inv.sqlite")
	s, err := createInvocationStore(t.Context(), path, p, c, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	invokeOnce(t, s)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if schema, _ := schemaPairAt(t, path); schema != compositionDrainSchema {
		t.Fatalf("RED: the legacy composition fixture needs the legacy option (format %d)", schema)
	}
	if err = MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("RED: migration: %v", err)
	}
	if schema, _ := schemaPairAt(t, path); schema != compositionDrainLogSchema {
		t.Fatalf("migrated 31 to %d, want 111", schema)
	}
	replayOK(t, path)
}

// --- E5: every legacy format, refusals, post-migration promotion ---

// legacyEffectStore builds a store in base format 3, 17, 31, 32 or 35 with one
// recorded external receipt, and promotes it (6, 20, 33, 34, 37) when promote
// is set, by recording a conflicting receipt.
func legacyEffectStore(t *testing.T, base int, promote bool) (string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "effect.sqlite")
	id := identity("client", 1, 1, 0)
	seedLegacyEffect(t, path, base, id)
	want := base
	if promote {
		s, err := Open(t.Context(), path, DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		a, err := loadExternalAttempt(t.Context(), s.conn, id)
		if err != nil {
			t.Fatal(err)
		}
		loser := receiptFor(a.Request)
		loser.Total = 10
		if err = s.recordExternalReceipt(t.Context(), a, loser); !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting receipt: %v", err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		want = map[int]int{3: 6, 17: 20, 31: 33, 32: 34, 35: 37}[base]
	}
	if schema, user := schemaPairAt(t, path); schema != want || user != want {
		t.Fatalf("legacy fixture format %d/%d, want %d", schema, user, want)
	}
	return path, want
}

// seedLegacyEffect mirrors seedReceiptConflictCrash (integration-tagged) for
// the untagged E5 tests: one client run whose external receipt is recorded.
func seedLegacyEffect(t *testing.T, path string, version int, id string) {
	t.Helper()
	seedEffect(t, t.Context(), path, version, id, true)
}

// seedEffect creates the line of base format version (3, 17, 31, 32 or 35),
// with or without its admission log, and records one external receipt.
func seedEffect(t *testing.T, ctx context.Context, path string, version int, id string, withoutLog bool) {
	t.Helper()
	seedEffectWith(t, ctx, path, version, id, func(p *Provision) { p.WithoutAdmissionLog = withoutLog })
}

// seedEffectWith is seedEffect with adjust applied to the provision.
func seedEffectWith(t *testing.T, ctx context.Context, path string, version int, id string, adjust func(*Provision)) {
	t.Helper()
	p := externalProvision(t, "http://127.0.0.1:1", "non-idempotent")
	adjust(&p)
	if version == 17 || version == 35 {
		p.AssetScopes = map[string][]string{}
	}
	if version >= 31 {
		client := RunID{"client", 1}
		p.Composition = &compositionProvision{Version: compositionDrainProtocolVersion, Roots: []compositionRoot{{
			Run: client, Members: []RunID{client}, Limits: compositionLimits{MaxEffects: 1, MaxInFlight: 1},
		}}}
	}
	if version == 32 {
		p.Reconciliation = &ReconciliationProfile{}
	}
	s, err := Create(ctx, path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Commit(ctx, current(t, s, "client").Authority(), ""); err != nil {
		t.Fatal(err)
	}
	a, _, err := s.prepareExternal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.recordExternalReceipt(ctx, a, receiptFor(a.Request)); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionLogMigrationEveryLegacyFormat(t *testing.T) {
	targets := map[int]int{3: 110, 31: 111, 32: 112, 6: 113, 33: 114, 34: 115, 17: 116, 20: 117, 35: 118, 37: 119}
	for _, base := range []int{3, 17, 31, 32, 35} {
		for _, promote := range []bool{false, true} {
			path, legacy := legacyEffectStore(t, base, promote)
			t.Run(fmt.Sprintf("%d", legacy), func(t *testing.T) {
				before := replayOK(t, path)
				if err := MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err != nil {
					t.Fatal(err)
				}
				target := targets[legacy]
				if schema, user := schemaPairAt(t, path); schema != target || user != target {
					t.Fatalf("migrated %d to %d/%d, want %d", legacy, schema, user, target)
				}
				after := replayOK(t, path)
				sameLegacyFields(t, before, after)
				if !reflect.DeepEqual(before.ReceiptEvidence, after.ReceiptEvidence) {
					t.Fatalf("receipt evidence changed: %+v -> %+v", before.ReceiptEvidence, after.ReceiptEvidence)
				}
				a := requireAdmissionLogReport(t, after)
				if a.MigrationBoundary == 0 || a.MigrationBoundary != a.Length {
					t.Fatalf("report %+v", a)
				}
				s, err := Open(t.Context(), path, DefaultLimits())
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				requireAdmissionFormat(t, s.conn, target, admissionLines[target].lineage)
				log := readLog(t, s.conn)
				kinds := []string{}
				for _, r := range log {
					if r.Origin != "migrated" {
						t.Fatalf("record %d origin %s", r.Position, r.Origin)
					}
					if len(kinds) == 0 || kinds[len(kinds)-1] != r.Kind {
						kinds = append(kinds, r.Kind)
					}
				}
				// 02-format §5 order: store, binding, run, observation, commit.
				order := map[string]int{"store": 0, "binding": 1, "run": 2, "observation": 3, "commit": 4}
				for i := 1; i < len(kinds); i++ {
					if order[kinds[i-1]] >= order[kinds[i]] {
						t.Fatalf("migrated record order %v", kinds)
					}
				}
				// Recovery after migration appends admitted records past the boundary.
				if _, err = s.Run(t.Context(), RunOptions{MaxSteps: 8, MaxDispatch: 8}); err != nil {
					t.Fatal(err)
				}
				if current(t, s, "client").Projection.Status != "succeeded" {
					t.Fatalf("run after migration: %+v", current(t, s, "client").Projection)
				}
				grown := readLog(t, s.conn)
				if len(grown) <= len(log) || grown[len(log)].Origin != "admitted" {
					t.Fatalf("no admitted record after the migrated prefix: %d -> %d", len(log), len(grown))
				}
				again := requireAdmissionLogReport(t, replayOK(t, path))
				if again.MigrationBoundary != a.MigrationBoundary || again.Length <= a.Length {
					t.Fatalf("report after recovery %+v", again)
				}
			})
		}
	}
}

// A store migrated to 110 can still promote. The format record (110, 113)
// explains the new number, and the seed stays bound to 110.
func TestAdmissionLogMigrationThenPromotion(t *testing.T) {
	path, _ := legacyEffectStore(t, 3, false)
	if err := MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := loadExternalAttempt(t.Context(), s.conn, identity("client", 1, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	loser := receiptFor(a.Request)
	loser.Total = 10
	if err = s.recordExternalReceipt(t.Context(), a, loser); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting receipt: %v", err)
	}
	requireAdmissionFormat(t, s.conn, ordinaryLogConflictSchema, ordinaryLineage+"+receipt-conflict")
	positionOf(t, s.conn, "format", refJSON(t, ordinaryLogSchema, ordinaryLogConflictSchema))
	if r := replayOK(t, path); len(r.ReceiptEvidence) != 1 {
		t.Fatalf("promoted report %+v", r)
	}
}

// Migration validates first: it never seals a store Replay rejects.
func TestAdmissionLogMigrationRefusesStoreThatFailsReplay(t *testing.T) {
	path := legacyAdvancedStore(t)
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	execOne(t, s, "UPDATE runs SET sequence=sequence+1")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = replayE6(t, path); err == nil {
		t.Fatal("fixture: the edit must fail Replay")
	}
	digest := fileDigest(t, path)
	if err = MigrateAdmissionLog(t.Context(), path, DefaultLimits()); err == nil {
		t.Fatal("migration sealed a store that fails Replay")
	}
	if schema, _ := schemaPairAt(t, path); schema != SchemaVersion || fileDigest(t, path) != digest {
		t.Fatal("refused migration changed the store")
	}
}

func TestAdmissionLogMigrationNeedsExclusiveOwnership(t *testing.T) {
	path := legacyAdvancedStore(t)
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = MigrateAdmissionLog(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrLocked) {
		t.Fatalf("migration while owned: %v, want ErrLocked", err)
	}
	if schema, _ := schemaPairAt(t, path); schema != SchemaVersion {
		t.Fatalf("format %d after refused migration", schema)
	}
}

// Lines without a log form are refused and left unchanged.
func TestAdmissionLogMigrationRefusesLineWithoutLogForm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.sqlite")
	p := externalProvision(t, "http://127.0.0.1:1", "non-idempotent")
	client := RunID{"client", 1}
	p.Composition = &compositionProvision{Version: compositionProtocolVersion, Roots: []compositionRoot{{
		Run: client, Members: []RunID{client}, Limits: compositionLimits{MaxEffects: 1, MaxInFlight: 1},
	}}}
	s, err := Create(withAdmissionLogForTest(t.Context()), path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if schema, _ := schemaPairAt(t, path); schema != compositionSchemaVersion {
		t.Fatalf("composition v1 created as %d, want 4 (no log form)", schema)
	}
	digest := fileDigest(t, path)
	if err = MigrateAdmissionLog(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrVersion) {
		t.Fatalf("migration of format 4: %v, want ErrVersion", err)
	}
	if fileDigest(t, path) != digest {
		t.Fatal("refused migration changed the store")
	}
	if err = MigrateAdmissionLog(t.Context(), path, DefaultLimits()); errors.Is(err, ErrAlreadyMigrated) {
		t.Fatal("format 4 reported as already migrated")
	}
}
