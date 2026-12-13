package executor

// Ported from alan-research internal/executor/admission_tamper_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

// Phase 2E Task 2 (docs/foundational/phase2e/01-plan.md): out-of-band edits
// shared by the (W) witnesses in admission_legacy_witness_test.go and the red
// admission-log tests in admission_red_test.go (build tag phase2e_red).
//
// Each helper changes retained state the way a writer outside (W) could,
// without touching any admission_* table. A "consistent" helper also rewrites
// every derived copy (history successors, runs.projection, run_origins,
// terminal outcome), so that the existing cross-table checks cannot see it.
// The legacy witnesses demonstrate that consistency at the base commit.

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

const (
	tamperSubject = "worker"
	tamperGen     = int64(42)
)

// tamperObservation is the fixture's selectable observation. The receive
// binds only "number" (to "answer"); "note" is never read.
func tamperObservation(id string, number int64) Observation {
	return Observation{ID: id, Run: RunID{tamperSubject, tamperGen}, Kind: "input", Provenance: "trusted-fixture",
		Source: "sender", SourceGeneration: 1, Obligation: "ob",
		Payload: map[string]Value{"number": Int(number), "note": Text("original-note")}}
}

// tamperProvision is fixture(t, true) plus a second stored program that
// behaves identically on every reachable path: the same code with an
// unreachable trailing end. Rebinding the run to it changes no history.
func tamperProvision(t *testing.T) (Provision, string) {
	t.Helper()
	p := fixture(t, true)
	var original Program
	if err := decode(p.Programs[0].Bytes, &original); err != nil {
		t.Fatal(err)
	}
	alt := original
	alt.Code = append(append([]Instruction{}, original.Code...), Instruction{Op: "end", Outcome: "failed"})
	b, id, err := EncodeProgram(alt)
	if err != nil {
		t.Fatal(err)
	}
	p.Programs = append(p.Programs, Artifact{ID: id, Semantics: SemanticVersion, Bytes: b})
	return p, id
}

// closedTamperRun admits "selected" (number 8), commits it, and commits the
// terminal end, so the run has two history rows and is closed.
func closedTamperRun(t *testing.T, s *Store) {
	t.Helper()
	if err := s.recordObservation(t.Context(), tamperObservation("selected", 8)); err != nil {
		t.Fatal(err)
	}
	after, err := s.Commit(t.Context(), state(t, s).Authority(), "selected")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Commit(t.Context(), after.Authority(), ""); err != nil {
		t.Fatal(err)
	}
}

type blobColumn struct{ table, column string }

// rewriteText replaces from by to inside each listed BLOB column and returns
// the rows changed per column. It fails the test if a listed column has no
// occurrence, so a helper cannot silently become a no-op.
func rewriteText(t *testing.T, s *Store, from, to string, cols ...blobColumn) {
	t.Helper()
	for _, c := range cols {
		res, err := s.conn.ExecContext(t.Context(),
			"UPDATE "+c.table+" SET "+c.column+"=CAST(replace(CAST("+c.column+" AS TEXT),?,?) AS BLOB) WHERE instr(CAST("+c.column+" AS TEXT),?)>0",
			from, to, from)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			t.Fatalf("rewrite %s.%s: no occurrence of %q", c.table, c.column, from)
		}
	}
}

func execOne(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	res, err := s.conn.ExecContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("%s: touched %d rows, want 1", query, n)
	}
}

// editSelectedBoundConsistent changes the bound field "number" of the
// selected observation from 8 to 9, and every derived copy of "answer".
func editSelectedBoundConsistent(t *testing.T, s *Store) {
	t.Helper()
	rewriteText(t, s, `"number":{"Kind":"int","Number":8,`, `"number":{"Kind":"int","Number":9,`, blobColumn{"observations", "descriptor"})
	rewriteText(t, s, `"answer":{"Kind":"int","Number":8,`, `"answer":{"Kind":"int","Number":9,`,
		blobColumn{"history", "successor"}, blobColumn{"runs", "projection"}, blobColumn{"terminal_obligations", "outcome"})
}

// editUnboundNote changes the never-read "note" field of observation id.
func editUnboundNote(t *testing.T, s *Store, id string) {
	t.Helper()
	execOne(t, s, `UPDATE observations SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'original-note','tampered-note') AS BLOB) WHERE id=?`, id)
}

// rebindProgramConsistent points the run, and its run_origins copy, at alt.
func rebindProgramConsistent(t *testing.T, s *Store, alt string) {
	t.Helper()
	var old string
	if err := s.conn.QueryRowContext(t.Context(), "SELECT program_id FROM runs WHERE subject=? AND generation=?", tamperSubject, tamperGen).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if old == alt {
		t.Fatal("rebind target equals the bound program")
	}
	execOne(t, s, "UPDATE runs SET program_id=? WHERE subject=? AND generation=?", alt, tamperSubject, tamperGen)
	rewriteText(t, s, old, alt, blobColumn{"run_origins", "descriptor"})
}

// editInitialConsistent changes the initial "spent" from 0 to 5 and every
// derived copy. The program never reads or writes "spent".
func editInitialConsistent(t *testing.T, s *Store, closed bool) {
	t.Helper()
	from, to := `"spent":{"Kind":"int","Number":0,`, `"spent":{"Kind":"int","Number":5,`
	cols := []blobColumn{{"runs", "initial"}, {"runs", "projection"}, {"run_origins", "descriptor"}}
	if closed {
		cols = append(cols, blobColumn{"history", "successor"}, blobColumn{"terminal_obligations", "outcome"})
	}
	rewriteText(t, s, from, to, cols...)
}

// deleteObservation removes one observation row. It does not touch the log.
func deleteObservation(t *testing.T, s *Store, id string) {
	t.Helper()
	execOne(t, s, "DELETE FROM observations WHERE id=?", id)
}

// truncateLastCommitConsistent removes the terminal commit of a closedTamperRun
// and resets runs.sequence and runs.projection to the first commit's successor.
// The selected observation stays consumed by commit 1, which remains.
func truncateLastCommitConsistent(t *testing.T, s *Store) {
	t.Helper()
	execOne(t, s, "DELETE FROM terminal_obligations WHERE subject=? AND generation=?", tamperSubject, tamperGen)
	execOne(t, s, "DELETE FROM history WHERE subject=? AND generation=? AND sequence=2", tamperSubject, tamperGen)
	execOne(t, s, "UPDATE runs SET sequence=1, projection=(SELECT successor FROM history WHERE subject=? AND generation=? AND sequence=1) WHERE subject=? AND generation=?",
		tamperSubject, tamperGen, tamperSubject, tamperGen)
}

// copyStoreFiles copies a closed store's database and any WAL/SHM sidecars.
func copyStoreFiles(t *testing.T, from, to string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src, err := os.Open(from + suffix)
		if os.IsNotExist(err) && suffix != "" {
			if err = os.Remove(to + suffix); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.OpenFile(to+suffix, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.Copy(dst, src); err != nil {
			t.Fatal(err)
		}
		if err = errors.Join(src.Close(), dst.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

// rollbackScenario is the E3d/E3f schedule: create, record report A, copy the
// closed store, reopen and admit and commit more (report B), close, restore
// the copy, then Replay. It returns reports A, B and the post-restore report.
func rollbackScenario(t *testing.T, create func(path string) *Store) (before, advanced, restored ReplayReport) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "executor.sqlite")
	backup := filepath.Join(dir, "backup.sqlite")
	s := create(path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	if before, err = replayE6(t, path); err != nil {
		t.Fatal(err)
	}
	copyStoreFiles(t, path, backup)
	s, err = Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	closedTamperRun(t, s)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if advanced, err = replayE6(t, path); err != nil {
		t.Fatal(err)
	}
	copyStoreFiles(t, backup, path)
	if restored, err = replayE6(t, path); err != nil {
		t.Fatalf("Replay of the restored copy failed: %v", err)
	}
	return before, advanced, restored
}

func schemaPair(t *testing.T, q queryer) (schema, user int) {
	t.Helper()
	if err := q.QueryRowContext(t.Context(), "SELECT schema_version FROM metadata WHERE singleton=1").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if err := q.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&user); err != nil {
		t.Fatal(err)
	}
	return schema, user
}

func schemaPairAt(t *testing.T, path string) (int, int) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	return schemaPair(t, db)
}
