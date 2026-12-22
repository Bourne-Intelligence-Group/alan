package executor

// Release witnesses that need internal entry points: a transport completion
// from an earlier owner (a late receipt), crash boundaries and tampering.
// Ported from research 657722cc (internal/executor/release_test.go); see
// docs/research-ports/unknown-release.md. The public tool-loop flows are in
// author/toolloop_release_test.go.

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

type releaseAdapter struct{ disposition string }

func (a releaseAdapter) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: r, Protocol: "test/v1", MaxResponseBytes: 4096}, nil
}
func (a releaseAdapter) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: a.disposition}
	if a.disposition == "validated" {
		c.Payload = map[string]recordschema.Value{"answer": Text("ok")}
	}
	return c
}

// releaseFixture creates a format-47 store whose one run has committed an
// adapter request. With gap, a set instruction sits between the request and
// its Await.
func releaseFixture(t *testing.T, gap bool, edits ...func(*Provision)) (string, string) {
	t.Helper()
	return releaseFixtureIn(t, t.Context(), gap, edits...)
}

func releaseFixtureIn(t *testing.T, ctx context.Context, gap bool, edits ...func(*Provision)) (string, string) {
	t.Helper()
	empty, _ := recordschema.Record{}.Retain()
	input, _ := (recordschema.Record{"input": {Kind: "string", MaxBytes: 10}}).Retain()
	output, _ := (recordschema.Record{"answer": {Kind: "string", MaxBytes: 20}}).Retain()
	result, _ := recordschema.ResultRecord(output.Record)
	receive, _ := result.Retain()
	code := []Instruction{{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "adapter", Target: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Payload: map[string]Operand{"input": Lit(Text("question"))}}}}
	if gap {
		code = append(code, Instruction{Op: "set", Dst: "x", A: Lit(Int(1))})
	}
	metadata := &ProgramMetadata{Compiler: AuthorCompilerVersion, Inputs: empty, Outputs: empty, Effects: map[string]EffectDeclaration{"call": {Capability: "model", Input: input, Output: output}}, Receives: map[int]recordschema.Retained{len(code): receive}}
	code = append(code, Instruction{Op: "receive", Match: &Match{Kind: "adapter", Provenance: "runtime-adapter", Source: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Operation: Ref("pending")}, Bind: map[string]string{"answer": "answer", "valid": "valid", "disposition": "disposition"}})
	code = append(code, Instruction{Op: "end", Outcome: "succeeded"})
	metadata.Positions = make([]string, len(code))
	raw, id, err := EncodeProgram(Program{Semantics: AuthorSemanticVersion, Code: code, Author: metadata})
	if err != nil {
		t.Fatal(err)
	}
	p := Provision{UnknownRelease: true}
	p.Programs = []Artifact{{ID: id, Semantics: AuthorSemanticVersion, Bytes: raw}}
	p.Subjects = []Subject{{ID: "agent", Generation: 1, Revision: 1, Owner: "owner:agent"}}
	p.Runs = []InitialRun{{ID: RunID{"agent", 1}, ProgramID: id, Projection: Projection{Status: "open", Data: map[string]Value{}}}}
	p.Permissions = []Permission{{Kind: "adapter", Source: "agent", Target: "model", Operation: "call", Revision: 1, Obligation: "call"}}
	for _, edit := range edits {
		edit(&p)
	}
	path := filepath.Join(t.TempDir(), "release.sqlite")
	s, err := Create(ctx, path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	next, err := s.Commit(t.Context(), current(t, s, "agent").Authority(), "")
	if err != nil {
		t.Fatal(err)
	}
	return path, next.Projection.Data["pending"].Text
}

func openRelease(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !s.release {
		t.Fatal("release format not recognised on open")
	}
	return s
}

// gateWith gates id on s and runs its transport, without accounting it.
func gateWith(t *testing.T, ctx context.Context, s *Store, id, disposition string) adapterCompletion {
	t.Helper()
	w, err := s.prepareAdapterWork(ctx, id, map[string]effects.Adapter{"model": releaseAdapter{disposition}}, time.Second)
	if err != nil || w == nil {
		t.Fatalf("gate: work=%v err=%v", w, err)
	}
	return transportAdapter(ctx, *w)
}

func mustReplay(t *testing.T, path string) ReplayReport {
	t.Helper()
	r, err := Replay(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	return r
}

// R5: a receipt that arrives after the release is recorded and settled as
// evidence, but the Await consumes the release and never the receipt, even
// when both are present before the run moves.
func TestReleaseLateReceiptRetainedUnconsumed(t *testing.T) {
	path, id := releaseFixture(t, false)
	s := openRelease(t, path)
	late := gateWith(t, t.Context(), s, id, "validated") // the owner dies before accounting
	s.Close()
	s = openRelease(t, path)
	defer s.Close()
	bases, err := s.UnknownBases(t.Context())
	if err != nil || len(bases) != 1 || bases[0].Operation != id {
		t.Fatalf("bases=%+v err=%v", bases, err)
	}
	r, err := s.ReleaseUnknown(t.Context(), bases[0], "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.accountAdapter(t.Context(), late); err != nil {
		t.Fatalf("late receipt: %v", err)
	}
	if _, err = s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20}); err != nil {
		t.Fatal(err)
	}
	run := current(t, s, "agent")
	if run.Projection.Status != "succeeded" || run.Projection.Data["valid"].Flag || run.Projection.Data["disposition"].Text != releasedDisposition || run.Projection.Data["answer"].Text != "" {
		t.Fatalf("projection=%+v", run.Projection)
	}
	s.Close()
	mustReplay(t, path)
	in, err := Inspect(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Releases) != 1 || !in.Releases[0].Consumed || !in.Releases[0].LateResult || in.Releases[0].Release != r {
		t.Fatalf("releases=%+v", in.Releases)
	}
	unconsumed := 0
	for _, o := range in.Tables["observations"] {
		if o["consumed_sequence"] == nil {
			unconsumed++
			if !strings.Contains(o["id"].(string), `"adapter"`) || strings.Contains(o["id"].(string), "release") {
				t.Fatalf("unexpected unconsumed observation %v", o["id"])
			}
		}
	}
	if unconsumed != 1 || len(in.Tables["late_results"]) != 1 {
		t.Fatalf("unconsumed=%d late=%v", unconsumed, in.Tables["late_results"])
	}
	cut, err := InspectExecution(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatalf("typed inspection: %v", err)
	}
	for _, o := range cut.Observations {
		if (o.Origin == "release") != (o.ID == r.ObservationID) || o.Origin == "release" && o.SelectedAt == nil {
			t.Fatalf("observation %s origin=%s", o.ID, o.Origin)
		}
	}
}

// M6: a basis read before a receipt arrives is stale once it has arrived.
// The run then consumes the real result.
func TestReleaseStaleAfterReceipt(t *testing.T) {
	path, id := releaseFixture(t, false)
	s := openRelease(t, path)
	late := gateWith(t, t.Context(), s, id, "validated")
	s.Close()
	s = openRelease(t, path)
	defer s.Close()
	basis, err := s.UnknownBasis(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.accountAdapter(t.Context(), late); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReleaseUnknown(t.Context(), basis, "too late"); !errors.Is(err, ErrStale) {
		t.Fatalf("release after receipt: %v", err)
	}
	if _, err = s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20}); err != nil {
		t.Fatal(err)
	}
	if run := current(t, s, "agent"); run.Projection.Data["answer"].Text != "ok" || !run.Projection.Data["valid"].Flag {
		t.Fatalf("projection=%+v", run.Projection)
	}
}

// The gate's epoch, not the authorization's, decides R1. An authorization
// that survives a crash is reused by the next owner, which gates and sends.
// Measuring from the authorization would let that sending owner release.
func TestReleaseUsesGateEpochNotAuthorization(t *testing.T) {
	path, id := releaseFixture(t, false)
	s := openRelease(t, path) // epoch 2
	crash := boundary.WithObserver(t.Context(), func(_ context.Context, e boundary.Event) error {
		if e.Boundary == "intent.authorized" {
			return errors.New("crash after authorization")
		}
		return nil
	})
	if _, err := s.prepareAdapterWork(crash, id, map[string]effects.Adapter{"model": releaseAdapter{"validated"}}, time.Second); err == nil {
		t.Fatal("crash not injected")
	}
	s.Close()
	s = openRelease(t, path) // epoch 3
	c := gateWith(t, t.Context(), s, id, "unknown")
	if err := s.accountAdapter(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	auth, err := loadAuthorization(t.Context(), s.conn, id)
	if err != nil {
		t.Fatal(err)
	}
	basis, err := s.UnknownBasis(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if auth.Source.Epoch != 2 || basis.GateEpoch != 3 {
		t.Fatalf("authorization epoch=%d gate epoch=%d", auth.Source.Epoch, basis.GateEpoch)
	}
	if _, err = s.ReleaseUnknown(t.Context(), basis, "same owner"); !errors.Is(err, ErrReleaseRefused) || !strings.Contains(err.Error(), "gate_owner_current") {
		t.Fatalf("sending owner released: %v", err)
	}
	s.Close()
	s = openRelease(t, path) // epoch 4
	defer s.Close()
	if _, err = s.ReleaseUnknown(t.Context(), basis, "later owner"); err != nil {
		t.Fatal(err)
	}
}

// A crash inside the release transaction leaves nothing behind, and the
// release can be made again.
func TestReleaseCrashBeforeCommit(t *testing.T) {
	path, id := releaseFixture(t, false)
	s := openRelease(t, path)
	_ = gateWith(t, t.Context(), s, id, "unknown")
	s.Close()
	s = openRelease(t, path)
	basis, err := s.UnknownBasis(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	crash := boundary.WithObserver(t.Context(), func(_ context.Context, e boundary.Event) error {
		if e.Boundary == "release.staged" {
			return errors.New("crash")
		}
		return nil
	})
	if _, err = s.ReleaseUnknown(crash, basis, "r"); err == nil {
		t.Fatal("crash not injected")
	}
	s.Close()
	if r := mustReplay(t, path); r.HistoryCount != 1 {
		t.Fatalf("history=%d", r.HistoryCount)
	}
	s = openRelease(t, path)
	defer s.Close()
	if bases, err := s.UnknownBases(t.Context()); err != nil || len(bases) != 1 {
		t.Fatalf("bases after crash=%+v err=%v", bases, err)
	}
	if _, err = s.ReleaseUnknown(t.Context(), basis, "r"); err != nil {
		t.Fatal(err)
	}
}

// The release must find the run waiting at this operation's Await.
func TestReleaseRefusedWhenNotAwaiting(t *testing.T) {
	path, id := releaseFixture(t, true)
	s := openRelease(t, path)
	_ = gateWith(t, t.Context(), s, id, "unknown")
	s.Close()
	s = openRelease(t, path)
	defer s.Close()
	basis, err := s.UnknownBasis(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReleaseUnknown(t.Context(), basis, "r"); !errors.Is(err, ErrReleaseRefused) || !strings.Contains(err.Error(), "not_awaiting") {
		t.Fatalf("release away from the Await: %v", err)
	}
}

// Replay rejects a release whose evidence was altered.
func TestReleaseTamperRejected(t *testing.T) {
	cases := map[string]string{
		"late marker removed":  "DELETE FROM late_results",
		"gate epoch rewritten": "UPDATE dispatch_gates SET epoch=99",
		"reason emptied":       `UPDATE unknown_releases SET descriptor=replace(descriptor,'"Reason":"test"','"Reason":""')`,
		"receipt consumed too": `UPDATE observations SET consumed_sequence=2 WHERE id NOT LIKE '%release%' AND consumed_sequence IS NULL`,
		"release unconsumed":   `UPDATE observations SET consumed_sequence=NULL WHERE id LIKE '%adapter-release%'`,
		"release observation":  `UPDATE observations SET descriptor=replace(descriptor,'released_unknown','validated') WHERE id LIKE '%adapter-release%'`,
		"decision renumbered":  "UPDATE unknown_releases SET decision=2",
	}
	for name, stmt := range cases {
		t.Run(name, func(t *testing.T) {
			path, id := releaseFixture(t, false)
			s := openRelease(t, path)
			late := gateWith(t, t.Context(), s, id, "validated")
			s.Close()
			s = openRelease(t, path)
			basis, err := s.UnknownBasis(t.Context(), id)
			if err == nil {
				_, err = s.ReleaseUnknown(t.Context(), basis, "test")
			}
			if err == nil {
				err = s.accountAdapter(t.Context(), late)
			}
			if err == nil {
				_, err = s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20})
			}
			s.Close()
			if err != nil {
				t.Fatal(err)
			}
			mustReplay(t, path)
			db, err := sql.Open("sqlite3", "file:"+path+"?_foreign_keys=off")
			if err != nil {
				t.Fatal(err)
			}
			res, err := db.Exec(stmt)
			if err == nil {
				var n int64
				if n, err = res.RowsAffected(); err == nil && n == 0 {
					err = errors.New("tamper changed nothing")
				}
			}
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			_, err = Replay(t.Context(), path, DefaultLimits())
			t.Logf("replay: %v", err)
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("tampered store replayed: %v", err)
			}
		})
	}
}

// Format 47 needs its release tables, and the release line excludes
// composition and reconciliation.
func TestReleaseFormatGate(t *testing.T) {
	path, _ := releaseFixture(t, false)
	db, err := sql.Open("sqlite3", "file:"+path+"?_foreign_keys=off")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE late_results"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err = Replay(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrVersion) {
		t.Fatalf("format 47 without release tables: %v", err)
	}
	for name, p := range map[string]Provision{
		"composition":    {UnknownRelease: true, Composition: &CompositionProvision{}},
		"reconciliation": {UnknownRelease: true, Reconciliation: &ReconciliationProfile{}},
	} {
		if _, err = Create(t.Context(), filepath.Join(t.TempDir(), name+".sqlite"), p, DefaultLimits()); !errors.Is(err, ErrVersion) {
			t.Fatalf("release with %s: %v", name, err)
		}
	}
}

// Each release number is a table row: the asset-scoped form is 49, and the
// first retained losing receipt promotes 47 to 48 and 49 to 50, keeping the
// release tables.
func TestReleaseFormatNumbers(t *testing.T) {
	for _, c := range []struct {
		name            string
		edit            func(*Provision)
		created, raised int
	}{
		{"ordinary", func(*Provision) {}, releaseSchema, releaseConflictSchema},
		{"asset-scoped", func(p *Provision) { p.AssetScopes = map[string][]string{} }, scopedReleaseSchema, scopedReleaseConflictSchema},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, _ := releaseFixture(t, false, c.edit)
			s := openRelease(t, path)
			stored, err := storedSchemaNumber(t.Context(), s.conn)
			if err != nil || stored != c.created {
				t.Fatalf("created %d err=%v", stored, err)
			}
			tx, err := s.conn.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err = ensureReceiptConflictSchema(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			// A promotion is only valid with its losing receipt, so check
			// the number and tables inside the transaction and roll back.
			if stored, err = storedSchemaNumber(t.Context(), tx); err != nil || stored != c.raised || !isReleaseFormat(stored) {
				t.Fatalf("promoted %d err=%v", stored, err)
			}
			if err = checkProtocolTables(t.Context(), tx, stored); err != nil {
				t.Fatalf("promoted tables: %v", err)
			}
			if err = tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			s.Close()
			mustReplay(t, path)
		})
	}
}
