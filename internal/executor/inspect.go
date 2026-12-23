package executor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

type ConnectionSettings struct {
	JournalMode, SQLiteVersion, SQLiteSourceID         string
	Synchronous, ForeignKeys, BusyTimeoutMS, QueryOnly int
}

// Inspection exposes exact retained BLOB bytes as UTF-8 JSON strings, including
// program artifacts. It is a coherent read-only snapshot, with no policy reducer.
type Inspection struct {
	Namespace       string
	KeyVersion      int
	Settings        ConnectionSettings
	Tables          map[string][]map[string]any
	Roots           []RootCompletion
	ReceiptEvidence []ReceiptEvidence `json:",omitempty"`
	// Releases lists operator releases of unknown adapter awaits (formats
	// 47-50 and 146-157), each checked against its gate.
	Releases []ReleaseStatus `json:",omitempty"`
	// TemplateAdmissions lists Phase 4F template admissions (formats 57-60),
	// each checked by the F7 replay check.
	TemplateAdmissions []TemplateAdmission `json:",omitempty"`
	// PeerRoutes are the store's routes by capability (formats 150-157).
	PeerRoutes map[string]PeerRoute `json:",omitempty"`
	// PeerAdoptions lists adoptions of peer answers (formats 51-54 and
	// 150-157), each
	// checked, with any conflicting answers and late results.
	PeerAdoptions []PeerAdoptionStatus `json:",omitempty"`
	// InputFences lists the input keys this store fenced (Store.FenceInput).
	InputFences []InputFence `json:",omitempty"`
}

var inspectionTables = []string{"metadata", "programs", "subjects", "permissions", "runs", "history", "observations", "intents", "attempts", "admissions", "lifecycle_results", "settlements", "terminal_obligations", "message_acknowledgments", "run_origins", "external_attempts", "external_receipts", "corpus_assets", "adapter_attempts", "adapter_results"}

func Inspect(ctx context.Context, path string, limits Limits) (snapshot Inspection, err error) {
	real, err := canonicalPath(path, false)
	if err != nil {
		return snapshot, err
	}
	store, err := connect(ctx, real, true)
	if err != nil {
		return snapshot, err
	}
	defer func() { err = joinClose(err, store.Close()) }()
	tx, err := store.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback()
	version, source, err := verifyConnection(ctx, tx, true)
	if err != nil {
		return snapshot, err
	}
	snapshot.Settings.SQLiteVersion = version
	snapshot.Settings.SQLiteSourceID = source
	for _, entry := range []struct {
		query  string
		target any
	}{
		{"PRAGMA journal_mode", &snapshot.Settings.JournalMode}, {"PRAGMA synchronous", &snapshot.Settings.Synchronous}, {"PRAGMA foreign_keys", &snapshot.Settings.ForeignKeys}, {"PRAGMA busy_timeout", &snapshot.Settings.BusyTimeoutMS}, {"PRAGMA query_only", &snapshot.Settings.QueryOnly},
	} {
		if err = tx.QueryRowContext(ctx, entry.query).Scan(entry.target); err != nil {
			return snapshot, err
		}
	}
	stored, err := storedSchemaNumber(ctx, tx)
	if err != nil {
		return snapshot, err
	}
	limits = storeLimits(ctx, tx, limits)
	schemaVersion := protocolSchemaNumber(stored)
	tables := protocolTables(stored)
	if physical, err := physicalSchemaNumber(ctx, tx); err != nil {
		return snapshot, err
	} else if timed := timedTablesOf(physical); timed != nil {
		tables = append(tables, timed...)
	} else if hasUpgrades(physical) {
		tables = append(tables, upgradeTables...)
	}
	var evidence []ReceiptEvidence
	if isCompositionSchema(schemaVersion) {
		report, e := validateLedger(ctx, tx, limits)
		if e != nil {
			return snapshot, e
		}
		snapshot.Roots = report.Roots
		evidence = report.ReceiptEvidence
	} else if schemaVersion == SchemaVersion {
		if err := checkProtocolTables(ctx, tx, stored); err != nil {
			return snapshot, err
		}
		evidence, err = readReceiptEvidence(ctx, tx, limits)
		if err != nil {
			return snapshot, err
		}
		if len(evidence) != 0 {
			// Baseline inspection does not run the policy reducer. Verify the
			// original reservation, source permission and first-result settlement.
			if err = validateExternal(ctx, tx); err != nil {
				return snapshot, err
			}
			if err = validateLifecycleSettlements(ctx, tx); err != nil {
				return snapshot, err
			}
			if err = validateMessaging(ctx, tx, limits); err != nil {
				return snapshot, err
			}
		}
	} else {
		return snapshot, ErrVersion
	}
	snapshot.Namespace, err = readNamespace(ctx, tx)
	if err != nil {
		return snapshot, err
	}
	snapshot.KeyVersion = ExternalKeyVersion
	if limits.protocol != nil {
		snapshot.KeyVersion = protocolKeyVersion
	}
	ids, err := stringList(ctx, tx, "SELECT id FROM programs ORDER BY id")
	if err != nil {
		return snapshot, err
	}
	for _, id := range ids {
		if _, err = loadProgram(ctx, tx, id, limits); err != nil {
			return snapshot, err
		}
	}
	if err = validateAdapters(ctx, tx, limits); err != nil {
		return snapshot, err
	}
	if isReleaseFormat(stored) {
		if _, err = validateReleases(ctx, tx, limits); err != nil {
			return snapshot, err
		}
		if snapshot.Releases, err = releaseStatuses(ctx, tx); err != nil {
			return snapshot, err
		}
	}
	if isPeerSettlementFormat(stored) {
		if err = validatePeerAdoptions(ctx, tx, limits); err != nil {
			return snapshot, err
		}
		if snapshot.PeerAdoptions, err = peerAdoptionStatuses(ctx, tx); err != nil {
			return snapshot, err
		}
		if statements, err := adoptsStatementsIn(ctx, tx); err != nil {
			return snapshot, err
		} else if statements {
			if snapshot.PeerRoutes, err = readPeerRoutes(ctx, tx); err != nil {
				return snapshot, err
			}
		}
	}
	if snapshot.InputFences, err = readInputFences(ctx, tx); err != nil {
		return snapshot, err
	}
	if isTemplateAdmissionFormat(stored) {
		// validateLedger has already run validateTemplateAdmissions.
		if snapshot.TemplateAdmissions, err = readTemplateAdmissions(ctx, tx); err != nil {
			return snapshot, err
		}
	}
	snapshot.Tables = map[string][]map[string]any{}
	for _, table := range tables {
		records, e := inspectTable(ctx, tx, table)
		if e != nil {
			return snapshot, e
		}
		if schemaVersion == SchemaVersion && table == "admissions" {
			// Older raw inspection does not run messaging Replay. A format
			// without slots still cannot present operator continuation evidence.
			for _, row := range records {
				var tag struct{ Continuation json.RawMessage }
				if err := json.Unmarshal([]byte(inspectText(row, "descriptor")), &tag); err != nil || tag.Continuation != nil {
					return snapshot, ErrVersion
				}
			}
		}
		snapshot.Tables[table] = records
	}
	snapshot.ReceiptEvidence = evidence
	return snapshot, tx.Commit()
}
func inspectTable(ctx context.Context, q queryer, table string) ([]map[string]any, error) {
	return scanInspectionTable(ctx, q, table, false)
}

func scanInspectionTable(ctx context.Context, q queryer, table string, strict bool) ([]map[string]any, error) {
	// table comes only from the closed inspectionTables list, never command input.
	rows, err := q.QueryContext(ctx, "SELECT * FROM "+table+" ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var types []*sql.ColumnType
	if strict {
		types, err = rows.ColumnTypes()
		if err != nil {
			return nil, err
		}
	}
	records := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range targets {
			targets[i] = &values[i]
		}
		if err = rows.Scan(targets...); err != nil {
			return nil, err
		}
		record := map[string]any{}
		for i, column := range columns {
			value := values[i]
			if strict && value != nil {
				var ok bool
				switch types[i].DatabaseTypeName() {
				case "INTEGER":
					_, ok = value.(int64)
				case "TEXT":
					_, ok = value.(string)
				case "BLOB":
					_, ok = value.([]byte)
				}
				if !ok {
					return nil, corrupt("invalid storage type in %s.%s", table, column)
				}
			}
			if blob, ok := value.([]byte); ok {
				if !json.Valid(blob) {
					return nil, fmt.Errorf("invalid JSON in %s.%s: %w", table, column, ErrCorrupt)
				}
				value = string(blob)
			}
			record[column] = value
		}
		records = append(records, record)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return records, joinScannedDocuments(ctx, q, table, records)
}
