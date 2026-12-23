package executor

import (
	"context"
	"testing"
)

// Hooks for upgrade_test.go, which compiles its programs with package author
// and so is in the external test package.

func ProductionFormatsForUpgrades(ctx context.Context) context.Context {
	return withAdmissionOrderForTest(ctx)
}

// EditForTest runs a statement on the store's own connection.
func (s *Store) EditForTest(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := s.conn.ExecContext(t.Context(), "PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conn.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// QueryForTest reads one value.
func (s *Store) QueryForTest(t *testing.T, into any, query string, args ...any) {
	t.Helper()
	if err := s.conn.QueryRowContext(t.Context(), query, args...).Scan(into); err != nil {
		t.Fatal(err)
	}
}

// RedigestForTest makes the admission log agree with the edited rows, as
// someone who can write the whole file could.
func (s *Store) RedigestForTest(t *testing.T) {
	t.Helper()
	for _, r := range readLog(t, s.conn) {
		if r.Kind == "store" {
			continue
		}
		digest, err := admissionDigest(t.Context(), s.conn, admissionRecordTagV4, r.Kind, r.Ref, 0)
		if err != nil {
			t.Fatal(err)
		}
		execOne(t, s, "UPDATE admission_log SET digest=? WHERE position=?", digest, r.Position)
	}
	rechainFrom(t, s, 1)
}

// SwapRecordsForTest exchanges the places of two log records.
func (s *Store) SwapRecordsForTest(t *testing.T, kindA, refA, kindB, refB string) {
	t.Helper()
	swapLogRecords(t, s, kindA, refA, kindB, refB)
}

// DropRecordForTest removes a log record and closes the gap.
func (s *Store) DropRecordForTest(t *testing.T, kind, ref string) {
	t.Helper()
	deleteRecordAndCompact(t, s, positionOf(t, s.conn, kind, ref))
}

func SchemaPairForTest(t *testing.T, path string) (int, int) { return schemaPairAt(t, path) }

// CompareForTest applies rules R1 to R3 to two versions that are both at their
// start, without a store.
func CompareForTest(from, to Program, at, next Projection) error {
	if refusal := comparePorts(from, to); refusal != nil {
		return refusal
	}
	if refusal := compareSlices(from, to, at, next); refusal != nil {
		return refusal
	}
	return nil
}

// ReduceForTest is Reduce without its validation of the whole program.
var ReduceForTest = reduceInstruction
