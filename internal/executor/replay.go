package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// ReplayReport is evidence of consistency, not an independent policy proof.
// Replay has no dispatcher, endpoint or lifecycle mutation capability.
type ReplayReport struct {
	Namespace                 string
	SQLiteVersion             string
	SQLiteSourceID            string
	HistoryCount, IntentCount int
	Runs                      []RunState
	Roots                     []RootCompletion
	ReceiptEvidence           []ReceiptEvidence `json:",omitempty"`
	// Contested counts the adopted calls whose retained evidence contradicts
	// the adoption (PeerAdoptionStatus.Contested).
	Contested int `json:",omitempty"`
	// AdmissionLog is the verified admission log, present only for a store in an
	// admission-log format (110-119).
	AdmissionLog *AdmissionLogReport `json:",omitempty"`
}

func Replay(ctx context.Context, path string, limits Limits) (report ReplayReport, err error) {
	real, err := canonicalPath(path, false)
	if err != nil {
		return report, err
	}
	s, err := connect(ctx, real, true)
	if err != nil {
		return report, err
	}
	defer func() { err = joinClose(err, s.Close()) }()
	tx, err := s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	report, err = validateLedger(ctx, tx, storeLimits(ctx, tx, limits))
	if err != nil {
		return report, err
	}
	return report, tx.Commit()
}

func joinClose(err, closeErr error) error {
	if err != nil {
		if closeErr != nil {
			return fmt.Errorf("%w; closing: %v", err, closeErr)
		}
		return err
	}
	return closeErr
}
func corrupt(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, args...))
}
func sameJSON(raw []byte, v any) bool {
	canonical, err := json.Marshal(v)
	return err == nil && bytes.Equal(raw, canonical)
}

type retainedObservation struct {
	Observation
	consumed sql.NullInt64
}
type retainedIntent struct {
	Intent
	revision int64
	raw      []byte
}

// validateLedger reconstructs ordinary computation. Future lifecycle operations
// must separately reconcile authority-caused closure and successor creation here;
// a projection mismatch is never treated as an acceptable lifecycle shortcut.
//
// Every query in here for one row follows a reference the store itself holds,
// so a missing row that no check explained first is corruption.
func validateLedger(ctx context.Context, q queryer, limits Limits) (ReplayReport, error) {
	report, err := validateLedgerRows(ctx, q, limits)
	if errors.Is(err, sql.ErrNoRows) && !errors.Is(err, ErrCorrupt) {
		err = fmt.Errorf("%w: a retained row refers to a missing row: %w", ErrCorrupt, err)
	}
	// An object over a protocol limit could not have been committed (REPLAY-13).
	if errors.Is(err, errObjectLimit) && !errors.Is(err, ErrCorrupt) {
		err = fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return report, err
}

func validateLedgerRows(ctx context.Context, q queryer, limits Limits) (ReplayReport, error) {
	stored, err := storedSchemaNumber(ctx, q)
	if err != nil {
		return ReplayReport{}, err
	}
	if err := checkProtocolTables(ctx, q, stored); err != nil {
		return ReplayReport{}, err
	}
	if err := validateListSegments(ctx, q); err != nil {
		return ReplayReport{}, err
	}
	switch protocolSchemaNumber(stored) {
	case SchemaVersion:
		report, err := validateOrdinaryLedger(ctx, q, limits)
		if err == nil {
			err = validateLifecycleChronology(ctx, q, "", nil, false)
		}
		return report, err
	case compositionSchemaVersion, reconciliationSchemaVersion:
		enabled, err := compositionProtocol(ctx, q)
		if err != nil {
			return ReplayReport{}, err
		}
		if !enabled {
			return ReplayReport{}, ErrVersion
		}
		return validateCompositionStore(ctx, q, limits)
	default:
		return ReplayReport{}, ErrVersion
	}
}

func validateOrdinaryLedger(ctx context.Context, q queryer, limits Limits) (ReplayReport, error) {
	report := ReplayReport{Runs: []RunState{}}
	namespace, err := readNamespace(ctx, q)
	if err != nil {
		return report, err
	}
	report.Namespace = namespace
	if report.AdmissionLog, err = validateAdmissionLog(ctx, q, namespace); err != nil {
		return report, err
	}
	if err := limits.protocol.checkRetainedNames(ctx, q); err != nil {
		return report, err
	}
	if err := validateAdapters(ctx, q, limits); err != nil {
		return report, err
	}
	if err := validatePeerAdoptions(ctx, q, limits); err != nil {
		return report, err
	}
	if report.Contested, err = countContested(ctx, q); err != nil {
		return report, err
	}
	if _, err := readInputFences(ctx, q); err != nil {
		return report, err
	}
	if _, err := validateReleases(ctx, q, limits); err != nil {
		return report, err
	}
	if err := q.QueryRowContext(ctx, "SELECT sqlite_version(),sqlite_source_id()").Scan(&report.SQLiteVersion, &report.SQLiteSourceID); err != nil {
		return report, err
	}
	var integrity string
	if err := q.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return report, err
	}
	if integrity != "ok" {
		return report, corrupt("SQLite integrity: %s", integrity)
	}
	if err := checkForeignKeys(ctx, q); err != nil {
		return report, err
	}
	physical, err := physicalSchemaNumber(ctx, q)
	if err != nil {
		return report, err
	}
	ids, err := stringList(ctx, q, "SELECT id FROM programs ORDER BY id")
	if err != nil {
		return report, err
	}
	programs := make(map[string]Program, len(ids))
	for _, id := range ids {
		p, e := loadProgram(ctx, q, id, limits)
		if e != nil {
			return report, e
		}
		if e = checkTimedProgram(p.Semantics, physical); e != nil {
			return report, e
		}
		programs[id] = p
	}
	if err := checkProgramText(ctx, q); err != nil {
		return report, err
	}
	observations, err := readObservations(ctx, q, limits)
	if err != nil {
		return report, err
	}
	order, err := readSelectionOrder(ctx, q, observations)
	if err != nil {
		return report, err
	}
	timers, err := readTimerLedger(ctx, q, order, limits)
	if err != nil {
		return report, err
	}
	intents, err := readIntentDigests(ctx, q)
	if err != nil {
		return report, err
	}
	runIDs, err := readRunIDs(ctx, q)
	if err != nil {
		return report, err
	}
	usedObs := map[string]bool{}
	usedIntents := map[string]bool{}
	for _, id := range runIDs {
		run, e := loadRun(ctx, q, id)
		if e != nil {
			return report, e
		}
		first, e := firstVersion(ctx, q, id)
		if e != nil {
			return report, e
		}
		p, ok := programs[first]
		if !ok {
			return report, corrupt("missing run artifact")
		}
		p, e = boundCompositionProgram(ctx, q, p, id, limits)
		if e != nil {
			return report, e
		}
		var initialRaw []byte
		if e = q.QueryRowContext(ctx, "SELECT initial FROM runs WHERE subject=? AND generation=?", id.Subject, id.Generation).Scan(&initialRaw); e != nil {
			return report, e
		}
		var projection Projection
		if e = decode(initialRaw, &projection); e != nil {
			return report, corrupt("invalid initial: %v", e)
		}
		if e = validateAuthorInitial(p, projection); e != nil {
			return report, e
		}
		if e = validateProjection(projection, p, limits); e != nil {
			return report, e
		}
		if projection.Status != "open" {
			return report, corrupt("initial run is closed")
		}
		upgrades, e := newTransitionReplay(ctx, q, run, first, projection, programs, order, limits)
		if e != nil {
			return report, e
		}
		previousEpoch, rows := int64(1), int64(0)
		e = eachHistoryRow(ctx, q, id, func(h historyRow) error {
			rows++
			// Formats 3–8 retain one authority revision for a subject. Neither
			// reopening nor Retry changes the revision in its original grant.
			if h.seq != rows || h.epoch < 1 || h.epoch < previousEpoch || h.epoch > run.Epoch || h.revision != run.Revision {
				return corrupt("history identity/authority for %+v sequence %d", id, h.seq)
			}
			// Only list-segment formats retain upgrades, and their rows are
			// closed by now, so the store can be read here.
			if p, projection, e = upgrades.apply(ctx, q, p, projection, h.seq-1, previousEpoch, h.epoch); e != nil {
				return e
			}
			previousEpoch = h.epoch
			var selected *Observation
			if h.selected.Valid {
				ob, ok := observations[h.selected.String]
				if !ok || usedObs[h.selected.String] || ob.Run != id || !ob.consumed.Valid || ob.consumed.Int64 != h.seq {
					return corrupt("observation selection %s", h.selected.String)
				}
				selected = &ob.Observation
				usedObs[h.selected.String] = true
			}
			result, e := Reduce(p, projection, selected, id, h.seq, limits)
			if e != nil {
				return corrupt("reduction for %+v sequence %d: %v", id, h.seq, e)
			}
			if order != nil && selected != nil {
				if e = order.consume(p, projection, id, h.seq, selected.ID, limits); e != nil {
					return e
				}
			}
			if !sameJSON(h.successor, result.Projection) || !sameJSON(h.intents, result.Intents) {
				return corrupt("history mismatch for %+v sequence %d", id, h.seq)
			}
			for _, intent := range result.Intents {
				stored, ok := intents[intent.ID]
				if !ok || usedIntents[intent.ID] || stored.revision != h.revision || !sameJSONDigest(stored.digest, intent) {
					return corrupt("intent mismatch %s", intent.ID)
				}
				usedIntents[intent.ID] = true
			}
			if timers != nil {
				if e = timers.reached(p, id, h.seq, result, run.Projection.Status == "open", limits); e != nil {
					return e
				}
			}
			projection = result.Projection
			report.HistoryCount++
			return nil
		})
		if e == nil {
			p, projection, e = upgrades.apply(ctx, q, p, projection, rows, previousEpoch, run.Epoch)
		}
		if e != nil {
			return report, e
		}
		if run.Epoch < 1 || run.Sequence != rows {
			return report, corrupt("current projection/sequence for %+v", id)
		}
		if e = reconcileProjection(ctx, q, run, projection); e != nil {
			return report, e
		}
		if e = validateTerminal(ctx, q, run); e != nil {
			return report, e
		}
		report.Runs = append(report.Runs, run)
	}
	for id, o := range observations {
		if o.consumed.Valid != usedObs[id] {
			return report, corrupt("unexplained consumption %s", id)
		}
	}
	if timers != nil {
		if err = timers.finish(ctx, q); err != nil {
			return report, err
		}
	}
	if len(usedIntents) != len(intents) {
		return report, corrupt("unexplained intent")
	}
	report.IntentCount = len(intents)
	// Every current subject points to an actual run. Fresh-run linkage from Retry is
	// added with its lifecycle ledger rather than inferred from numeric generations.
	var invalidSubjects int
	if err = q.QueryRowContext(ctx, `SELECT count(*) FROM subjects s LEFT JOIN runs r ON r.subject=s.id AND r.generation=s.generation WHERE r.subject IS NULL OR s.owner='' OR s.id=''`).Scan(&invalidSubjects); err != nil {
		return report, err
	}
	if invalidSubjects != 0 {
		return report, corrupt("invalid current subject")
	}
	if err = validateLifecycle(ctx, q); err != nil {
		return report, err
	}
	if err = validateMessaging(ctx, q, limits); err != nil {
		return report, err
	}
	report.ReceiptEvidence, err = readReceiptEvidence(ctx, q, limits)
	if err == nil && report.AdmissionLog != nil {
		report.AdmissionLog.UnconsumedClosed, err = countUnconsumedClosed(ctx, q, report.Runs)
	}
	return report, err
}
func stringList(ctx context.Context, q queryer, query string) ([]string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err = rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
func readRunIDs(ctx context.Context, q queryer) ([]RunID, error) {
	rows, err := q.QueryContext(ctx, "SELECT subject,generation FROM runs ORDER BY subject,generation")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunID{}
	for rows.Next() {
		var id RunID
		if err = rows.Scan(&id.Subject, &id.Generation); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
func readObservations(ctx context.Context, q queryer, l Limits) (map[string]retainedObservation, error) {
	rows, err := q.QueryContext(ctx, "SELECT id,subject,generation,descriptor,consumed_sequence FROM observations")
	if err != nil {
		return nil, err
	}
	return readObservationRows(rows, l)
}

// Full and primary-key readers share exactly the same retained-row checks.
func readObservationRows(rows *sql.Rows, l Limits) (map[string]retainedObservation, error) {
	defer rows.Close()
	var err error
	out := map[string]retainedObservation{}
	for rows.Next() {
		var o retainedObservation
		var id, subject string
		var generation int64
		var raw []byte
		if err = rows.Scan(&id, &subject, &generation, &raw, &o.consumed); err != nil {
			return nil, err
		}
		if err = decode(raw, &o.Observation); err != nil {
			return nil, corrupt("observation JSON: %v", err)
		}
		if o.ID != id || o.Run != (RunID{subject, generation}) || id == "" || o.Kind == "" || o.Provenance == "" || o.Source == "" || o.SourceGeneration <= 0 || o.Payload == nil || !sameJSON(raw, o.Observation) {
			return nil, corrupt("observation identity")
		}
		for k, v := range o.Payload {
			if k == "" || !validValue(v) {
				return nil, corrupt("observation payload")
			}
		}
		if err = checkSize(o.Observation, l.MaxObservationBytes); err != nil {
			return nil, err
		}
		out[id] = o
	}
	return out, rows.Err()
}

// intentDigest is what replay keeps of a retained intent: its revision and the
// SHA-256 of its exact descriptor bytes. Keeping the digest rather than the
// bytes holds replay's memory to O(intents), not O(total intent bytes), when
// each intent carries a growing transcript (CX-20261215-1).
type intentDigest struct {
	revision int64
	digest   [sha256.Size]byte
}

func sameJSONDigest(digest [sha256.Size]byte, v any) bool {
	canonical, err := json.Marshal(v)
	return err == nil && sha256.Sum256(canonical) == digest
}

// intentRow is one intents row with its descriptor reconstructed.
type intentRow struct {
	id, subject     string
	generation, seq int64
	ordinal         int
	revision        int64
	raw             []byte
}

// eachIntentRow reads every intents row and calls fn with each, its
// descriptor reconstructed. In a list-segment store the scan is closed first
// and each descriptor is reconstructed just before fn sees it, so only one
// full descriptor is held at a time.
func eachIntentRow(ctx context.Context, q queryer, fn func(intentRow) error) error {
	rows, err := q.QueryContext(ctx, "SELECT id,subject,generation,sequence,ordinal,source_revision,descriptor FROM intents")
	if err != nil {
		return err
	}
	var all []intentRow
	for rows.Next() {
		var r intentRow
		if err = rows.Scan(&r.id, &r.subject, &r.generation, &r.seq, &r.ordinal, &r.revision, &r.raw); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	segmented, err := segmentedStore(ctx, q)
	if err != nil {
		return err
	}
	for i := range all {
		r := all[i]
		all[i].raw = nil
		if segmented {
			if r.raw, err = joinDocument(ctx, q, intentDoc(r.id), r.raw); err != nil {
				return err
			}
		}
		if err = fn(r); err != nil {
			return err
		}
	}
	return nil
}

func (r intentRow) decode() (Intent, error) {
	var intent Intent
	if err := decode(r.raw, &intent); err != nil {
		return intent, corrupt("intent JSON: %v", err)
	}
	if intent.ID != r.id || intent.Run != (RunID{r.subject, r.generation}) || intent.Sequence != r.seq || intent.Ordinal != r.ordinal {
		return intent, corrupt("intent identity")
	}
	return intent, nil
}

// readIntentDigests validates every retained intent exactly as readIntents
// does and returns only its revision and descriptor digest.
func readIntentDigests(ctx context.Context, q queryer) (map[string]intentDigest, error) {
	out := map[string]intentDigest{}
	err := eachIntentRow(ctx, q, func(r intentRow) error {
		if _, err := r.decode(); err != nil {
			return err
		}
		out[r.id] = intentDigest{revision: r.revision, digest: sha256.Sum256(r.raw)}
		return nil
	})
	return out, err
}
func readIntents(ctx context.Context, q queryer) (map[string]retainedIntent, error) {
	out := map[string]retainedIntent{}
	err := eachIntentRow(ctx, q, func(r intentRow) error {
		intent, err := r.decode()
		if err == nil {
			out[r.id] = retainedIntent{Intent: intent, revision: r.revision, raw: r.raw}
		}
		return err
	})
	return out, err
}
func validateTerminal(ctx context.Context, q queryer, r RunState) error {
	var seq int64
	var outcome, destinations, status []byte
	err := q.QueryRowContext(ctx, "SELECT sequence,outcome,destinations,delivery_status FROM terminal_obligations WHERE subject=? AND generation=?", r.ID.Subject, r.ID.Generation).Scan(&seq, &outcome, &destinations, &status)
	if r.Projection.Status == "open" {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return corrupt("open run has terminal outcome")
	}
	if err != nil {
		return err
	}
	if seq != r.Sequence || !sameJSON(outcome, r.Projection) {
		return corrupt("terminal outcome mismatch")
	}
	var revision int64
	var operation sql.NullString
	if err = q.QueryRowContext(ctx, "SELECT source_revision,operation_id FROM terminal_obligations WHERE subject=? AND generation=?", r.ID.Subject, r.ID.Generation).Scan(&revision, &operation); err != nil {
		return err
	}
	if !operation.Valid {
		var historical int64
		if err = q.QueryRowContext(ctx, "SELECT source_revision FROM history WHERE subject=? AND generation=? AND sequence=?", r.ID.Subject, r.ID.Generation, r.Sequence).Scan(&historical); err != nil {
			return err
		}
		if historical != revision {
			return corrupt("terminal source revision")
		}
	}
	expected, err := terminalDestinations(ctx, q, r.ID.Subject, revision)
	if err != nil {
		return err
	}
	if !sameJSON(destinations, expected) {
		return corrupt("terminal destinations mismatch")
	}
	var deliveries map[string]bool
	if err = decode(status, &deliveries); err != nil || deliveries == nil {
		return corrupt("invalid terminal delivery status")
	}
	for key := range deliveries {
		found := false
		for _, destination := range expected {
			if key == destination.key() {
				found = true
			}
		}
		if !found {
			return corrupt("unknown terminal delivery destination")
		}
	}
	return nil
}
