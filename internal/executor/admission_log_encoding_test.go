package executor

// Ported from alan-research internal/executor/admission_log_encoding_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

// A test-side encoder for the admission log, written from 02-format §3.4
// (field order pinned at Task 2, §3.4.1). The E3 boundary witnesses use it to
// rewrite the log consistently, as a writer outside (W_d) could. It shares
// nothing with the executor's own encoder, which does not exist yet.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"testing"
)

// field is one encoded field: nil is SQL NULL (presence byte 0).
type field []byte

func textField(s string) field { return field(s) }
func intField(n int64) field {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(n))
	return b[:]
}
func blobField(b []byte) field {
	if b == nil {
		return field{}
	}
	return field(b)
}

func encodeFields(fields ...field) []byte {
	var out []byte
	for _, f := range fields {
		if f == nil {
			out = append(out, 0)
			continue
		}
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(f)))
		out = append(out, 1)
		out = append(out, n[:]...)
		out = append(out, f...)
	}
	return out
}

func sha(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

type logRecord struct {
	Position int64
	Kind     string
	Ref      string
	Digest   []byte
	Previous []byte
	Chain    []byte
	Origin   string
}

func readLog(t *testing.T, q queryer) []logRecord {
	t.Helper()
	rows, err := q.QueryContext(t.Context(), "SELECT position,kind,ref,digest,previous,chain,origin FROM admission_log ORDER BY position")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []logRecord
	for rows.Next() {
		var r logRecord
		if err = rows.Scan(&r.Position, &r.Kind, &r.Ref, &r.Digest, &r.Previous, &r.Chain, &r.Origin); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func readProfileTags(t *testing.T, q queryer) (recordTag, chainTag string, seed []byte) {
	t.Helper()
	if err := q.QueryRowContext(t.Context(), "SELECT record_tag,chain_tag,seed FROM admission_profile WHERE singleton=1").Scan(&recordTag, &chainTag, &seed); err != nil {
		t.Fatal(err)
	}
	stored, err := physicalSchemaNumber(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	want := "alan/admission-record/v1"
	if stored >= 136 {
		want = "alan/admission-record/v2"
	}
	if stored >= 162 {
		want = "alan/admission-record/v3"
	}
	if stored >= 166 {
		want = "alan/admission-record/v4"
	}
	if stored >= 170 {
		want = "alan/admission-record/v5"
	}
	if recordTag != want || chainTag != "alan/admission-chain/v1" {
		t.Fatalf("unexpected tags %q %q", recordTag, chainTag)
	}
	return recordTag, chainTag, seed
}

func refJSON(t *testing.T, parts ...any) string {
	t.Helper()
	if parts == nil {
		parts = []any{}
	}
	b, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func recordDigest(recordTag, kind, ref string, fields ...field) []byte {
	return sha(encodeFields(append([]field{textField(recordTag), textField(kind), textField(ref)}, fields...)...))
}

// observationDigest recomputes an observation record from the stored row.
func observationDigest(t *testing.T, q queryer, recordTag, id string) []byte {
	t.Helper()
	var subject string
	var generation int64
	var descriptor []byte
	if err := q.QueryRowContext(t.Context(), "SELECT subject,generation,descriptor FROM observations WHERE id=?", id).Scan(&subject, &generation, &descriptor); err != nil {
		t.Fatal(err)
	}
	return recordDigest(recordTag, "observation", refJSON(t, id), textField(id), textField(subject), intField(generation), blobField(descriptor))
}

func nullText(s sql.NullString) field {
	if !s.Valid {
		return nil
	}
	return textField(s.String)
}
func nullInt(n sql.NullInt64) field {
	if !n.Valid {
		return nil
	}
	return intField(n.Int64)
}

// runDigest recomputes a run record: the runs creation columns, then the
// run_origins row and the composition_members row, each nested or NULL.
func runDigest(t *testing.T, q queryer, recordTag, subject string, generation int64) []byte {
	t.Helper()
	var programID string
	var initial []byte
	if err := q.QueryRowContext(t.Context(), "SELECT program_id,initial FROM runs WHERE subject=? AND generation=?", subject, generation).Scan(&programID, &initial); err != nil {
		t.Fatal(err)
	}
	var origin field
	var kind string
	var operation sql.NullString
	var predecessor sql.NullInt64
	var descriptor []byte
	switch err := q.QueryRowContext(t.Context(), "SELECT kind,operation_id,predecessor_generation,descriptor FROM run_origins WHERE subject=? AND generation=?", subject, generation).Scan(&kind, &operation, &predecessor, &descriptor); err {
	case nil:
		origin = encodeFields(textField(kind), nullText(operation), nullInt(predecessor), blobField(descriptor))
	case sql.ErrNoRows:
	default:
		t.Fatal(err)
	}
	var member field
	var hasMembers int
	if err := q.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='composition_members'").Scan(&hasMembers); err != nil {
		t.Fatal(err)
	}
	if hasMembers == 1 {
		var invocation, root, name string
		switch err := q.QueryRowContext(t.Context(), "SELECT invocation_id,root_id,member,descriptor FROM composition_members WHERE subject=? AND generation=?", subject, generation).Scan(&invocation, &root, &name, &descriptor); err {
		case nil:
			member = encodeFields(textField(invocation), textField(root), textField(name), blobField(descriptor))
		case sql.ErrNoRows:
		default:
			t.Fatal(err)
		}
	}
	return recordDigest(recordTag, "run", refJSON(t, subject, generation),
		textField(subject), intField(generation), textField(programID), blobField(initial), origin, member)
}

func chainValue(chainTag string, position int64, previous, digest []byte) []byte {
	return sha(encodeFields(textField(chainTag), intField(position), blobField(previous), blobField(digest)))
}

// rechainFrom rewrites previous and chain for every record at or after
// position from, then sets the head to the last record. It is the consistent
// rewrite that (W_d) excludes.
func rechainFrom(t *testing.T, s *Store, from int64) {
	t.Helper()
	_, chainTag, seed := readProfileTags(t, s.conn)
	log := readLog(t, s.conn)
	previous := seed
	for _, r := range log {
		if r.Position >= from {
			chain := chainValue(chainTag, r.Position, previous, r.Digest)
			execOne(t, s, "UPDATE admission_log SET previous=?, chain=? WHERE position=?", previous, chain, r.Position)
			r.Chain = chain
		}
		previous = r.Chain
	}
	execOne(t, s, "UPDATE admission_head SET length=?, chain=? WHERE singleton=1", int64(len(log)), previous)
}

// positionOf returns the log position of the record covering (kind, ref).
func positionOf(t *testing.T, q queryer, kind, ref string) int64 {
	t.Helper()
	var p int64
	if err := q.QueryRowContext(t.Context(), "SELECT position FROM admission_log WHERE kind=? AND ref=?", kind, ref).Scan(&p); err != nil {
		t.Fatalf("no %s record for %s: %v", kind, ref, err)
	}
	return p
}

// deleteRecordAndCompact removes the record at position p and renumbers every
// later record down by one, keeping positions contiguous. Chains are not
// recomputed.
func deleteRecordAndCompact(t *testing.T, s *Store, p int64) {
	t.Helper()
	execOne(t, s, "DELETE FROM admission_log WHERE position=?", p)
	for _, r := range readLog(t, s.conn) {
		if r.Position > p {
			execOne(t, s, "UPDATE admission_log SET position=? WHERE position=?", r.Position-1, r.Position)
		}
	}
}
