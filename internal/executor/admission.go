package executor

// Admission log: the runtime port of the alan-research Phase 2E admission log
// (research fe78de10, qualification record 25315554;
// docs/research-ports/admission-log.md).
//
// Formats 110-119 retain, in the same transaction as each covered write, a
// record whose digest binds the retained bytes of that write, chained by
// position and summarized by a single head row. Replay recomputes every
// record from the retained rows. Under hypothesis (W_d), that no writer other
// than the executor rewrites the log, this detects any change to logged state
// that leaves the log untouched. It does not detect a writer that rewrites
// the log consistently, a whole-store rollback or a downgrade with the log
// dropped: the log lives in the same file. It is not tamper-proofing.
//
// Each log format has a body: the format without the log, whose tables and
// rules it keeps. storedSchemaNumber returns the body, so every other part of
// the decoder reads a log store exactly as it reads its body.
// physicalSchemaNumber returns the number on disk.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	admissionRecordTag = "alan/admission-record/v1"
	// admissionRecordTagV2 marks a log that also covers input admissions,
	// fences and refusals included (ALN-137). Every record's digest binds the
	// tag, so a store keeps the coverage it was created with. Formats 136-161
	// use it. Development builds before it made stores in 136-145 with the
	// first tag, which stay readable and keep their coverage.
	admissionRecordTagV2 = "alan/admission-record/v2"
	// admissionRecordTagV3 marks a log that covers timed waits and the clock
	// readings of observations as well. Formats 162-165 use it.
	admissionRecordTagV3 = "alan/admission-record/v3"
	// admissionRecordTagV4 marks a log that covers what the second tag does
	// and run transitions as well. Formats 166-169 use it.
	admissionRecordTagV4 = "alan/admission-record/v4"
	// admissionRecordTagV5 marks a log that covers what the third tag does, and
	// the call a timed wait is for, the clock readings of dispatch gates and
	// withdrawn calls as well. Formats 170-173 use it.
	admissionRecordTagV5 = "alan/admission-record/v5"
	admissionChainTag    = "alan/admission-chain/v1"
	admissionSeedTag     = "alan/admission-seed/v1"
)

// Admission-log formats, registered in docs/releases/format-registry.md.
// They are explicit constants looked up in admissionLines, never computed by
// offset, and are not research's numbers for the same protocol (100-109).
const (
	ordinaryLogSchema                       = 110
	compositionDrainLogSchema               = 111
	reconciliationDrainLogSchema            = 112
	ordinaryLogConflictSchema               = 113
	compositionDrainLogConflictSchema       = 114
	reconciliationDrainLogConflictSchema    = 115
	scopedOrdinaryLogSchema                 = 116
	scopedOrdinaryLogConflictSchema         = 117
	scopedCompositionDrainLogSchema         = 118
	scopedCompositionDrainLogConflictSchema = 119
)

// The reserved block is 110-119; keep every assigned number inside it.
const _ = uint(ordinaryLogSchema - 110)
const _ = uint(119 - scopedCompositionDrainLogConflictSchema)

// admissionLine is one log format. body is the format without the log, and
// the number an explicit migration maps from. promoted is the receipt-conflict
// promotion, 0 for a number that already retains conflicts.
type admissionLine struct {
	lineage        string
	body, promoted int
}

var admissionLines = map[int]admissionLine{
	ordinaryLogSchema:                       {"alan/ordinary/log-v1", SchemaVersion, ordinaryLogConflictSchema},
	compositionDrainLogSchema:               {"alan/composition-v2/log-v1", compositionDrainSchema, compositionDrainLogConflictSchema},
	reconciliationDrainLogSchema:            {"alan/reconciliation-v2/log-v1", reconciliationDrainSchema, reconciliationDrainLogConflictSchema},
	ordinaryLogConflictSchema:               {"alan/ordinary/log-v1+receipt-conflict", SchemaVersion + receiptConflictSchemaOffset, 0},
	compositionDrainLogConflictSchema:       {"alan/composition-v2/log-v1+receipt-conflict", compositionDrainConflictSchema, 0},
	reconciliationDrainLogConflictSchema:    {"alan/reconciliation-v2/log-v1+receipt-conflict", reconciliationDrainConflictSchema, 0},
	scopedOrdinaryLogSchema:                 {"alan/scoped-ordinary/log-v1", SchemaVersion + assetScopeFormatOffset, scopedOrdinaryLogConflictSchema},
	scopedOrdinaryLogConflictSchema:         {"alan/scoped-ordinary/log-v1+receipt-conflict", SchemaVersion + receiptConflictSchemaOffset + assetScopeFormatOffset, 0},
	scopedCompositionDrainLogSchema:         {"alan/scoped-composition-v2/log-v1", scopedCompositionDrainSchema, scopedCompositionDrainLogConflictSchema},
	scopedCompositionDrainLogConflictSchema: {"alan/scoped-composition-v2/log-v1+receipt-conflict", scopedCompositionDrainConflictSchema, 0},
}

// admissionLogFor maps a format without a log to its log format.
func admissionLogFor(body int) (int, bool) {
	for n, line := range admissionLines {
		if line.body == body && !hasListSegments(n) {
			return n, true
		}
	}
	return 0, false
}

// formatBody removes the admission log from a stored number.
func formatBody(stored int) int {
	if line, ok := admissionLines[stored]; ok {
		return line.body
	}
	return stored
}

// physicalSchemaNumber is the number on disk, admission log included.
func physicalSchemaNumber(ctx context.Context, q queryer) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT schema_version FROM metadata WHERE singleton=1").Scan(&n)
	return n, err
}

func hasAdmissionLog(stored int) bool {
	_, ok := admissionLines[stored]
	return ok
}

const admissionSchema = `
ALTER TABLE metadata ADD COLUMN lineage TEXT NOT NULL DEFAULT '';
CREATE TABLE admission_profile(singleton INTEGER PRIMARY KEY CHECK(singleton=1), algorithm TEXT NOT NULL CHECK(algorithm='sha-256'), record_tag TEXT NOT NULL, chain_tag TEXT NOT NULL, seed BLOB NOT NULL CHECK(length(seed)=32), migration_boundary INTEGER CHECK(migration_boundary IS NULL OR migration_boundary>=0));
CREATE TABLE admission_log(position INTEGER PRIMARY KEY CHECK(position>0), kind TEXT NOT NULL CHECK(kind IN ('store','binding','run','observation','commit','format')), ref TEXT NOT NULL, digest BLOB NOT NULL CHECK(length(digest)=32), previous BLOB NOT NULL CHECK(length(previous)=32), chain BLOB NOT NULL CHECK(length(chain)=32), origin TEXT NOT NULL CHECK(origin IN ('admitted','migrated')), UNIQUE(kind,ref));
CREATE TABLE admission_head(singleton INTEGER PRIMARY KEY CHECK(singleton=1), length INTEGER NOT NULL CHECK(length>=0), chain BLOB NOT NULL CHECK(length(chain)=32));
CREATE TABLE admission_anchors(position INTEGER PRIMARY KEY REFERENCES admission_log(position), chain BLOB NOT NULL CHECK(length(chain)=32), location TEXT NOT NULL, published TEXT NOT NULL);
`

// --- encoding (02-format §3.4, §3.4.1) ---

func encodeAdmission(fields ...[]byte) []byte {
	var out []byte
	for _, f := range fields {
		if f == nil {
			out = append(out, 0)
			continue
		}
		out = append(out, 1)
		out = binary.BigEndian.AppendUint64(out, uint64(len(f)))
		out = append(out, f...)
	}
	return out
}

func admissionInt(n int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(n)) }

// admissionValue encodes one SQLite value by its storage class.
func admissionValue(v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case int64:
		return admissionInt(x), nil
	case string:
		return append([]byte{}, x...), nil
	case []byte:
		return append([]byte{}, x...), nil
	default:
		return nil, corrupt("admission: unsupported stored value %T", v)
	}
}

func admissionHash(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

func admissionSeed(namespace string, creation int) []byte {
	return admissionHash(encodeAdmission([]byte(admissionSeedTag), []byte(namespace), admissionInt(int64(creation))))
}

func admissionChain(position int64, previous, digest []byte) []byte {
	return admissionHash(encodeAdmission([]byte(admissionChainTag), admissionInt(position), previous, digest))
}

// admissionRow reads one row as encoded fields. Absent: (nil, false, nil).
func admissionRow(ctx context.Context, q queryer, query string, args ...any) ([][]byte, bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, false, rows.Err()
	}
	cols, err := rows.Columns()
	if err != nil {
		return nil, false, err
	}
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	if err = rows.Scan(ptrs...); err != nil {
		return nil, false, err
	}
	fields := make([][]byte, len(cols))
	for i, v := range values {
		if fields[i], err = admissionValue(v); err != nil {
			return nil, false, err
		}
	}
	if rows.Next() {
		return nil, false, corrupt("admission: duplicate covered row for %s", query)
	}
	return fields, true, rows.Err()
}

// nestedRow is a whole row as one field, or NULL when the row is absent.
func nestedRow(ctx context.Context, q queryer, table, query string, args ...any) ([]byte, error) {
	exists, err := tableExists(ctx, q, table)
	if err != nil || !exists {
		return nil, err
	}
	fields, ok, err := admissionRow(ctx, q, query, args...)
	if err != nil || !ok {
		return nil, err
	}
	return encodeAdmission(fields...), nil
}

func tableExists(ctx context.Context, q queryer, name string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n)
	return n == 1, err
}

var errAdmissionRowMissing = errors.New("covered row is missing")

// admissionTagFor is the record tag a new store of a format starts with.
func admissionTagFor(stored int) string {
	if hasCallTimers(stored) {
		return admissionRecordTagV5
	}
	if hasTimers(stored) {
		return admissionRecordTagV3
	}
	if hasUpgrades(stored) {
		return admissionRecordTagV4
	}
	if consumesInAdmissionOrder(stored) {
		return admissionRecordTagV2
	}
	return admissionRecordTag
}

// coversTimers reports whether a log with this record tag covers timed waits
// and readings.
func coversTimers(tag string) bool {
	return tag == admissionRecordTagV3 || tag == admissionRecordTagV5
}

// logsAdmissions reports whether a store's log covers its input admissions.
func logsAdmissions(ctx context.Context, q queryer) (bool, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !hasAdmissionLog(stored) {
		return false, err
	}
	var tag string
	err = q.QueryRowContext(ctx, "SELECT record_tag FROM admission_profile WHERE singleton=1").Scan(&tag)
	return tag == admissionRecordTagV2 || coversTimers(tag) || tag == admissionRecordTagV4, err
}

// recordsAttempts reports whether a store can record the attempt that
// delivered an input. An attempt is only as good as the record that binds it.
func recordsAttempts(ctx context.Context, q queryer) (bool, error) { return logsAdmissions(ctx, q) }

// appendInputAdmission logs an input admission the caller has just inserted,
// in a store whose log covers them.
func appendInputAdmission(ctx context.Context, tx *sql.Tx, transportID string) error {
	covered, err := logsAdmissions(ctx, tx)
	if err != nil || !covered {
		return err
	}
	return appendAdmission(ctx, tx, "admission", admissionRef(transportID))
}

// admissionDigest recomputes a record's digest from the retained rows.
// tag is the store's record tag, and creation is the store's creation format (used only by the store record).
func admissionDigest(ctx context.Context, q queryer, tag, kind, ref string, creation int) ([]byte, error) {
	var key []any
	dec := json.NewDecoder(bytes.NewReader([]byte(ref)))
	dec.UseNumber()
	if err := dec.Decode(&key); err != nil {
		return nil, corrupt("admission ref %s", ref)
	}
	str := func(i int) (string, bool) {
		if i >= len(key) {
			return "", false
		}
		s, ok := key[i].(string)
		return s, ok
	}
	num := func(i int) (int64, bool) {
		if i >= len(key) {
			return 0, false
		}
		n, ok := key[i].(json.Number)
		if !ok {
			return 0, false
		}
		v, err := n.Int64()
		return v, err == nil
	}
	head := [][]byte{[]byte(tag), []byte(kind), []byte(ref)}
	var fields [][]byte
	if record, ok := settlementRecords[kind]; ok {
		operation, ok := str(0)
		args := []any{operation}
		if kind == "conflict" {
			position, numbered := num(1)
			ok = ok && numbered
			args = append(args, position)
		}
		if !ok || len(key) != len(args) {
			return nil, corrupt("admission %s ref %s", kind, ref)
		}
		row, found, err := admissionRow(ctx, q, record.row, args...)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		if kind == "gate" && tag == admissionRecordTagV5 {
			reading, err := nestedRow(ctx, q, "gate_readings", "SELECT reading FROM gate_readings WHERE intent_id=?", operation)
			if err != nil {
				return nil, err
			}
			row = append(row, reading)
		}
		return admissionHash(encodeAdmission(append(head, row...)...)), nil
	}
	switch kind {
	case "store":
		if len(key) != 0 {
			return nil, corrupt("admission store ref %s", ref)
		}
		line, ok := admissionLines[creation]
		if !ok {
			return nil, corrupt("admission store creation format %d", creation)
		}
		row, ok, err := admissionRow(ctx, q, "SELECT semantics,key_version,namespace FROM metadata WHERE singleton=1")
		if err != nil || !ok {
			return nil, errors.Join(err, errAdmissionRowMissing)
		}
		comp, err := nestedRow(ctx, q, "composition_profile", "SELECT singleton,version,descriptor FROM composition_profile")
		if err != nil {
			return nil, err
		}
		rec, err := nestedRow(ctx, q, "reconciliation_profile", "SELECT singleton,descriptor FROM reconciliation_profile")
		if err != nil {
			return nil, err
		}
		// Asset-scoped formats bind their scope manifest through its digest
		// (asset_scopes.go), which the store record covers.
		var scopes []byte
		if hasAssetScopeFormat(line.body) {
			digest, found, err := admissionRow(ctx, q, "SELECT asset_scope_digest FROM metadata WHERE singleton=1")
			if err != nil || !found {
				return nil, errors.Join(err, errAdmissionRowMissing)
			}
			scopes = encodeAdmission(digest...)
		}
		fields = [][]byte{admissionInt(int64(creation)), row[0], row[1], row[2], []byte(line.lineage), comp, rec, scopes}
		if adoptsStatements(creation) {
			routes, err := peerRoutesDigestField(ctx, q)
			if err != nil {
				return nil, err
			}
			fields = append(fields, routes)
		}
	case "binding":
		id, ok := str(0)
		if !ok || len(key) != 1 {
			return nil, corrupt("admission binding ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT id,invocation_id,descriptor FROM composition_bindings WHERE id=?", id)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		fields = row
	case "run":
		subject, ok1 := str(0)
		generation, ok2 := num(1)
		if !ok1 || !ok2 || len(key) != 2 {
			return nil, corrupt("admission run ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT subject,generation,program_id,initial FROM runs WHERE subject=? AND generation=?", subject, generation)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		origin, err := nestedRow(ctx, q, "run_origins", "SELECT kind,operation_id,predecessor_generation,descriptor FROM run_origins WHERE subject=? AND generation=?", subject, generation)
		if err != nil {
			return nil, err
		}
		member, err := nestedRow(ctx, q, "composition_members", "SELECT invocation_id,root_id,member,descriptor FROM composition_members WHERE subject=? AND generation=?", subject, generation)
		if err != nil {
			return nil, err
		}
		fields = append(row, origin, member)
	case "observation":
		id, ok := str(0)
		if !ok || len(key) != 1 {
			return nil, corrupt("admission observation ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT id,subject,generation,descriptor FROM observations WHERE id=?", id)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		if coversTimers(tag) {
			reading, err := nestedRow(ctx, q, "observation_readings", "SELECT reading FROM observation_readings WHERE observation_id=?", id)
			if err != nil {
				return nil, err
			}
			row = append(row, reading)
		}
		fields = row
	case "wait":
		subject, ok1 := str(0)
		generation, ok2 := num(1)
		sequence, ok3 := num(2)
		if !ok1 || !ok2 || !ok3 || len(key) != 3 || !coversTimers(tag) {
			return nil, corrupt("admission wait ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT subject,generation,sequence,reading,deadline FROM timed_waits WHERE subject=? AND generation=? AND sequence=?", subject, generation, sequence)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		if tag == admissionRecordTagV5 {
			call, err := nestedRow(ctx, q, "call_waits", "SELECT call FROM call_waits WHERE subject=? AND generation=? AND sequence=?", subject, generation, sequence)
			if err != nil {
				return nil, err
			}
			row = append(row, call)
		}
		fields = row
	case "upgrade":
		subject, ok1 := str(0)
		generation, ok2 := num(1)
		after, ok3 := num(2)
		ordinal, ok4 := num(3)
		if !ok1 || !ok2 || !ok3 || !ok4 || len(key) != 4 || tag != admissionRecordTagV4 {
			return nil, corrupt("admission upgrade ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT subject,generation,after,ordinal,from_program,to_program,epoch,carried,guard,successor FROM run_transitions WHERE subject=? AND generation=? AND after=? AND ordinal=?", subject, generation, after, ordinal)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		fields = row
	case "admission":
		transport, ok := str(0)
		if !ok || len(key) != 1 || tag == admissionRecordTag {
			return nil, corrupt("admission input ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT id,domain,transport_id,descriptor,result,observation_id FROM admissions WHERE domain='input' AND transport_id=?", transport)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		fields = row
	case "commit":
		subject, ok1 := str(0)
		generation, ok2 := num(1)
		sequence, ok3 := num(2)
		if !ok1 || !ok2 || !ok3 || len(key) != 3 {
			return nil, corrupt("admission commit ref %s", ref)
		}
		row, found, err := admissionRow(ctx, q, "SELECT subject,generation,sequence,epoch,source_revision,selected_observation,successor,intents FROM history WHERE subject=? AND generation=? AND sequence=?", subject, generation, sequence)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errAdmissionRowMissing
		}
		// A list-segment store's record covers the reconstructed row, the
		// bytes its twin format stores (ALN-104).
		if segmented, err := segmentedStore(ctx, q); err != nil {
			return nil, err
		} else if segmented {
			h, err := loadHistoryRow(ctx, q, RunID{subject, generation}, sequence)
			if err != nil {
				return nil, err
			}
			row[6], row[7] = h.successor, h.intents
		}
		fields = row
	case "format":
		from, ok1 := num(0)
		to, ok2 := num(1)
		a, okA := admissionLines[int(from)]
		b, okB := admissionLines[int(to)]
		if !ok1 || !ok2 || !okA || !okB || len(key) != 2 || a.promoted != int(to) {
			return nil, corrupt("admission format ref %s is not a promotion", ref)
		}
		fields = [][]byte{admissionInt(from), admissionInt(to), []byte(a.lineage), []byte(b.lineage)}
	default:
		return nil, corrupt("admission record kind %q", kind)
	}
	return admissionHash(encodeAdmission(append(head, fields...)...)), nil
}

func admissionRef(parts ...any) string {
	if parts == nil {
		parts = []any{}
	}
	raw, _ := json.Marshal(parts)
	return string(raw)
}

// appendAdmission writes the record for (kind, ref) and advances the head,
// inside the caller's transaction (F6). It is a no-op for current formats.
func appendAdmission(ctx context.Context, tx *sql.Tx, kind, ref string) error {
	stored, err := physicalSchemaNumber(ctx, tx)
	if err != nil || !hasAdmissionLog(stored) {
		return err
	}
	return appendAdmissionRecord(ctx, tx, kind, ref, "admitted", stored)
}

func appendAdmissionRecord(ctx context.Context, tx *sql.Tx, kind, ref, origin string, creation int) error {
	var length int64
	var previous []byte
	var tag string
	if err := tx.QueryRowContext(ctx, "SELECT h.length,h.chain,p.record_tag FROM admission_head h, admission_profile p WHERE h.singleton=1 AND p.singleton=1").Scan(&length, &previous, &tag); err != nil {
		return err
	}
	digest, err := admissionDigest(ctx, tx, tag, kind, ref, creation)
	if err != nil {
		return err
	}
	position := length + 1
	chain := admissionChain(position, previous, digest)
	if _, err = tx.ExecContext(ctx, "INSERT INTO admission_log VALUES(?,?,?,?,?,?,?)", position, kind, ref, digest, previous, chain, origin); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE admission_head SET length=?, chain=? WHERE singleton=1", position, chain)
	return err
}

// createAdmissionTables adds the admission tables and the lineage marker. It
// runs as soon as the metadata row carries the digest number, because
// composition provisioning reads through admissionGate (validateHandoff ->
// readNamespace) before the profiles the store record binds are complete.
func createAdmissionTables(ctx context.Context, tx *sql.Tx, stored int) error {
	line, ok := admissionLines[stored]
	if !ok {
		return ErrVersion
	}
	ddl := admissionSchema
	if admissionTagFor(stored) != admissionRecordTag {
		kinds := "'format','admission'"
		for _, kind := range settlementRecordKinds(stored) {
			kinds += ",'" + kind + "'"
		}
		if hasTimers(stored) {
			kinds += ",'wait'"
		}
		if hasUpgrades(stored) {
			kinds += ",'upgrade'"
		}
		ddl = strings.Replace(ddl, "'format'))", kinds+"))", 1)
	}
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE metadata SET lineage=? WHERE singleton=1", line.lineage)
	return err
}

// createAdmissionLog writes the profile, the head at the seed and the store
// record. It runs after every profile row exists.
func createAdmissionLog(ctx context.Context, tx *sql.Tx, stored int, namespace string) error {
	seed := admissionSeed(namespace, stored)
	if _, err := tx.ExecContext(ctx, "INSERT INTO admission_profile VALUES(1,'sha-256',?,?,?,NULL)", admissionTagFor(stored), admissionChainTag, seed); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO admission_head VALUES(1,0,?)", seed); err != nil {
		return err
	}
	return appendAdmissionRecord(ctx, tx, "store", admissionRef(), "admitted", stored)
}

// --- version gate (02-format §3.6, §3.7) ---

// admissionGate checks the lineage marker and the presence of admission
// tables against the stored format number, before any format-specific read.
func admissionGate(ctx context.Context, q queryer) error {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil {
		return err
	}
	var lineageColumn, tables int
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('metadata') WHERE name='lineage'").Scan(&lineageColumn); err != nil {
		return err
	}
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name IN ('admission_profile','admission_log','admission_head','admission_anchors')").Scan(&tables); err != nil {
		return err
	}
	var listTables int
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('list_segments','list_items','list_refs')").Scan(&listTables); err != nil {
		return err
	}
	if (listTables != 0) != hasListSegments(stored) || (listTables != 0 && listTables != 3) {
		return fmt.Errorf("format %d and its list-segment tables disagree: %w", stored, ErrVersion)
	}
	if routes, err := tableExists(ctx, q, "peer_routes"); err != nil {
		return err
	} else if routes != adoptsStatements(stored) {
		return fmt.Errorf("format %d and its peer routes disagree: %w", stored, ErrVersion)
	}
	for _, table := range timedTables {
		if found, err := tableExists(ctx, q, table); err != nil {
			return err
		} else if found != hasTimers(stored) {
			return fmt.Errorf("format %d and its table %s disagree: %w", stored, table, ErrVersion)
		}
	}
	for _, table := range callTimerTables {
		if found, err := tableExists(ctx, q, table); err != nil {
			return err
		} else if found != hasCallTimers(stored) {
			return fmt.Errorf("format %d and its table %s disagree: %w", stored, table, ErrVersion)
		}
	}
	for _, table := range upgradeTables {
		if found, err := tableExists(ctx, q, table); err != nil {
			return err
		} else if found != hasUpgrades(stored) {
			return fmt.Errorf("format %d and its table %s disagree: %w", stored, table, ErrVersion)
		}
	}
	line, digest := admissionLines[stored]
	if !digest {
		if lineageColumn != 0 || tables != 0 {
			return fmt.Errorf("format %d carries an admission log or lineage marker: %w", stored, ErrVersion)
		}
		return nil
	}
	if lineageColumn != 1 || tables != 4 {
		return fmt.Errorf("format %d without its admission log: %w", stored, ErrVersion)
	}
	var lineage string
	if err = q.QueryRowContext(ctx, "SELECT lineage FROM metadata WHERE singleton=1").Scan(&lineage); err != nil {
		return err
	}
	if lineage != line.lineage {
		return fmt.Errorf("format %d with lineage %q: %w", stored, lineage, ErrVersion)
	}
	return nil
}

// --- replay (02-format §3.5) ---

// AdmissionLogReport describes a verified admission log. Replay returns one only
// for a store in an admission-log format (110-119).
//
// Length is the number of log records. Records up to MigrationBoundary were
// written by MigrateAdmissionLog and bind whatever the rows held at migration
// time, so they rest on the single-trusted-writer hypothesis like any store
// without a log; 0 means the store was created with its log. Anchors counts
// external anchor rows, which are retained but not verified. UnconsumedClosed
// counts observations addressed to a closed run that no step consumed: they
// are logged and verified, but no decision ever read them.
type AdmissionLogReport struct {
	Length            int64
	MigrationBoundary int64
	Anchors           int
	UnconsumedClosed  int
}

type admissionRecord struct {
	position                  int64
	kind, ref, origin         string
	digest, previous, chainAt []byte
}

func validateAdmissionLog(ctx context.Context, q queryer, namespace string) (*AdmissionLogReport, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	if err != nil || !hasAdmissionLog(stored) {
		return nil, err
	}
	var algorithm, recordTag, chainTag string
	var seed []byte
	var boundary sql.NullInt64
	if err = q.QueryRowContext(ctx, "SELECT algorithm,record_tag,chain_tag,seed,migration_boundary FROM admission_profile WHERE singleton=1").Scan(&algorithm, &recordTag, &chainTag, &seed, &boundary); err != nil {
		return nil, corrupt("admission profile: %v", err)
	}
	// A timed store always covers its readings and an upgrade store its
	// transitions; other formats may carry the first tag from development
	// builds.
	if algorithm != "sha-256" || recordTag != admissionTagFor(stored) && (recordTag != admissionRecordTag || hasTimers(stored) || hasUpgrades(stored)) || chainTag != admissionChainTag {
		return nil, corrupt("admission profile tags %q %q %q are not recognised", algorithm, recordTag, chainTag)
	}
	rows, err := q.QueryContext(ctx, "SELECT position,kind,ref,digest,previous,chain,origin FROM admission_log ORDER BY position")
	if err != nil {
		return nil, err
	}
	var log []admissionRecord
	for rows.Next() {
		var r admissionRecord
		if err = rows.Scan(&r.position, &r.kind, &r.ref, &r.digest, &r.previous, &r.chainAt, &r.origin); err != nil {
			rows.Close()
			return nil, err
		}
		log = append(log, r)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var headLength int64
	var headChain []byte
	if err = q.QueryRowContext(ctx, "SELECT length,chain FROM admission_head WHERE singleton=1").Scan(&headLength, &headChain); err != nil {
		return nil, corrupt("admission head: %v", err)
	}
	b := boundary.Int64
	// Structure: contiguous positions, unbroken chain, origins, head.
	previous := seed
	for i, r := range log {
		want := int64(i + 1)
		if r.position != want {
			return nil, corrupt("admission log position %d where position %d was expected (gap or reorder)", r.position, want)
		}
		if !bytes.Equal(r.previous, previous) {
			return nil, corrupt("admission log position %d: previous link does not match the chain", r.position)
		}
		if !bytes.Equal(r.chainAt, admissionChain(r.position, previous, r.digest)) {
			return nil, corrupt("admission log position %d: chain value does not recompute", r.position)
		}
		if (r.position <= b) != (r.origin == "migrated") {
			return nil, corrupt("admission log position %d: origin %s is inconsistent with migration boundary %d", r.position, r.origin, b)
		}
		previous = r.chainAt
	}
	if headLength != int64(len(log)) || !bytes.Equal(headChain, previous) {
		return nil, corrupt("admission head (length %d) does not match the log's last position %d", headLength, len(log))
	}
	if b > int64(len(log)) {
		return nil, corrupt("admission migration boundary %d beyond the log's last position %d", b, len(log))
	}
	if len(log) == 0 || log[0].kind != "store" || log[0].ref != admissionRef() {
		return nil, corrupt("admission log position 1 is not the store record")
	}
	// Format history: creation version and every promotion since.
	creation := stored
	var formats []admissionRecord
	for _, r := range log {
		if r.kind == "format" {
			formats = append(formats, r)
		}
	}
	if len(formats) > 0 {
		var steps []int
		for _, f := range formats {
			var pair []int
			if json.Unmarshal([]byte(f.ref), &pair) != nil || len(pair) != 2 {
				return nil, corrupt("admission format record at position %d: ref %s", f.position, f.ref)
			}
			if len(steps) > 0 && steps[len(steps)-1] != pair[0] {
				return nil, corrupt("admission format record at position %d does not continue from %d", f.position, steps[len(steps)-1])
			}
			if len(steps) == 0 {
				steps = append(steps, pair[0])
			}
			steps = append(steps, pair[1])
		}
		creation = steps[0]
		if steps[len(steps)-1] != stored {
			return nil, corrupt("admission format: schema_version %d is not the last logged format %d", stored, steps[len(steps)-1])
		}
	} else if admissionLines[stored].promoted == 0 && !boundary.Valid && !isProtocolFormat(stored) {
		return nil, corrupt("admission format: schema_version %d is not explained by a format record", stored)
	}
	if !bytes.Equal(seed, admissionSeed(namespace, creation)) {
		return nil, corrupt("admission profile seed does not match namespace and creation format %d", creation)
	}
	// Digests, and one record per covered row.
	seen := map[string]bool{}
	for _, r := range log {
		key := r.kind + " " + r.ref
		if seen[key] {
			return nil, corrupt("admission %s record at position %d %s is duplicated", r.kind, r.position, r.ref)
		}
		seen[key] = true
		if r.kind == "store" && r.position != 1 {
			return nil, corrupt("admission store record at position %d", r.position)
		}
		digest, err := admissionDigest(ctx, q, recordTag, r.kind, r.ref, creation)
		if errors.Is(err, errAdmissionRowMissing) {
			return nil, corrupt("admission %s record at position %d %s: covered row is missing", r.kind, r.position, r.ref)
		}
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(digest, r.digest) {
			return nil, corrupt("admission %s record at position %d %s: digest does not match the retained row", r.kind, r.position, r.ref)
		}
	}
	covered := []struct {
		kind, query string
		columns     int
	}{
		{"observation", "SELECT id,0,0 FROM observations", 1},
		{"run", "SELECT subject,generation,0 FROM runs", 2},
		{"commit", "SELECT subject,generation,sequence FROM history", 3},
	}
	if ok, err := tableExists(ctx, q, "composition_bindings"); err != nil {
		return nil, err
	} else if ok {
		covered = append(covered, struct {
			kind, query string
			columns     int
		}{"binding", "SELECT id,0,0 FROM composition_bindings", 1})
	}
	if coversTimers(recordTag) {
		covered = append(covered, struct {
			kind, query string
			columns     int
		}{"wait", "SELECT subject,generation,sequence FROM timed_waits", 3})
	}
	if recordTag != admissionRecordTag {
		covered = append(covered, struct {
			kind, query string
			columns     int
		}{"admission", "SELECT transport_id,0,0 FROM admissions WHERE domain='input'", 1})
	}
	for _, kind := range settlementRecordKinds(stored) {
		columns := 1
		if kind == "conflict" {
			columns = 2
		}
		covered = append(covered, struct {
			kind, query string
			columns     int
		}{kind, settlementRecords[kind].list, columns})
	}
	for _, c := range covered {
		rows, err := q.QueryContext(ctx, c.query)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var generation, sequence int64
			if err = rows.Scan(&id, &generation, &sequence); err != nil {
				rows.Close()
				return nil, err
			}
			ref := []string{admissionRef(id), admissionRef(id, generation), admissionRef(id, generation, sequence)}[c.columns-1]
			if !seen[c.kind+" "+ref] {
				rows.Close()
				return nil, corrupt("admission log has no record for %s %s", c.kind, ref)
			}
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	if recordTag == admissionRecordTagV4 {
		refs, err := transitionRefs(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if !seen["upgrade "+ref] {
				return nil, corrupt("admission log has no record for upgrade %s", ref)
			}
		}
	}
	report := &AdmissionLogReport{Length: int64(len(log)), MigrationBoundary: b}
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM admission_anchors").Scan(&report.Anchors); err != nil {
		return nil, err
	}
	return report, nil
}

// countUnconsumedClosed counts unconsumed observations addressed to runs
// that are no longer open (02-format §8 decision 4).
func countUnconsumedClosed(ctx context.Context, q queryer, runs []RunState) (int, error) {
	closed := map[RunID]bool{}
	for _, r := range runs {
		if r.Projection.Status != "open" {
			closed[r.ID] = true
		}
	}
	rows, err := q.QueryContext(ctx, "SELECT subject,generation FROM observations WHERE consumed_sequence IS NULL")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id RunID
		if err = rows.Scan(&id.Subject, &id.Generation); err != nil {
			return 0, err
		}
		if closed[id] {
			n++
		}
	}
	return n, rows.Err()
}
