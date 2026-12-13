package executor

// Explicit admission-log migration, ported from alan-research Phase 2E Task 4
// (research e40ac3af, 02-format §5).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

// ErrAlreadyMigrated reports that a store is already in an admission-log
// format. Migration is never repeated (02-format §5).
var ErrAlreadyMigrated = errors.New("store already has an admission log")

// admissionMigrationTarget maps a format without a log to its log format.
func admissionMigrationTarget(stored int) (int, bool) { return admissionLogFor(stored) }

// MigrateAdmissionLog converts a store in a format without a log to its
// admission-log counterpart, in one transaction: 3 to 110, 31 to 111, 32 to
// 112, 6 to 113, 33 to 114, 34 to 115, 17 to 116, 20 to 117, 35 to 118 and 37
// to 119. Any other format is refused with ErrVersion.
//
//   - it first validates the store exactly as Replay would, so corrupt
//     retained state is never sealed into digests;
//   - it creates the admission tables and the lineage marker;
//   - it appends one "migrated" record per covered row, in the order store,
//     binding by id, run by (subject, generation), observation by id, commit
//     by (subject, generation, sequence);
//   - it sets the head and migration_boundary to the last migrated position,
//     and rewrites schema_version and user_version to the log number;
//   - it validates the result as Replay would, reports the
//     "admission.migrate"/"pre-commit" boundary, and commits.
//
// The chain seed binds the namespace and the format at migration time, so the
// migrated prefix is the start of the chain (02-format §8 decision 3). A
// receipt-conflict promotion that happened before migration is not
// reconstructed: the store record binds the promoted number.
//
// Migration never happens on Open. It needs exclusive ownership of the store,
// like Open, and it does not advance run epochs. A crash before commit leaves
// the store in its old format. A store already in a log format is refused
// with ErrAlreadyMigrated and left unchanged.
//
// The migrated prefix keeps the single-trusted-writer hypothesis only: the digests
// bind whatever the rows held at migration time. Replay reports the prefix as
// AdmissionLogReport.MigrationBoundary.
func MigrateAdmissionLog(ctx context.Context, path string, limits Limits) (err error) {
	real, err := canonicalPath(path, false)
	if err != nil {
		return err
	}
	lock, err := acquire(real)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	s, err := connect(ctx, real, false)
	if err != nil {
		return err
	}
	defer func() { err = joinClose(err, s.Close()) }()
	tx, err := beginOwnedTx(ctx, s.conn)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stored, err := physicalSchemaNumber(ctx, tx)
	if err != nil {
		return err
	}
	if hasAdmissionLog(stored) {
		return fmt.Errorf("format %d: %w", stored, ErrAlreadyMigrated)
	}
	target, ok := admissionMigrationTarget(stored)
	if !ok {
		return fmt.Errorf("format %d has no admission-log counterpart: %w", stored, ErrVersion)
	}
	var userVersion int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion); err != nil {
		return err
	}
	if userVersion != stored {
		return fmt.Errorf("schema_version %d with user_version %d: %w", stored, userVersion, ErrVersion)
	}
	before, err := validateLedger(ctx, tx, limits)
	if err != nil {
		return fmt.Errorf("store fails replay before migration: %w", err)
	}

	if err = createAdmissionTables(ctx, tx, target); err != nil {
		return err
	}
	seed := admissionSeed(before.Namespace, target)
	if _, err = tx.ExecContext(ctx, "INSERT INTO admission_profile VALUES(1,'sha-256',?,?,?,NULL)", admissionRecordTag, admissionChainTag, seed); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO admission_head VALUES(1,0,?)", seed); err != nil {
		return err
	}
	if err = migrateAdmissionRecords(ctx, tx, target); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE admission_profile SET migration_boundary=(SELECT length FROM admission_head WHERE singleton=1) WHERE singleton=1"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE metadata SET schema_version=? WHERE singleton=1", target); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", target)); err != nil {
		return err
	}

	after, err := validateLedger(ctx, tx, limits)
	if err != nil {
		return fmt.Errorf("migrated store fails replay: %w", err)
	}
	if after.AdmissionLog == nil || after.AdmissionLog.MigrationBoundary != after.AdmissionLog.Length {
		return corrupt("admission migration boundary is not the end of the migrated log")
	}
	if err = boundary.Reached(ctx, boundary.Event{Boundary: "admission.migrate", Phase: "pre-commit", Store: real}); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = migrationLockIntact(lock, real+".lock"); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateAdmissionRecords appends the migrated prefix in the order fixed by
// 02-format §5.
func migrateAdmissionRecords(ctx context.Context, tx *sql.Tx, creation int) error {
	if err := appendAdmissionRecord(ctx, tx, "store", admissionRef(), "migrated", creation); err != nil {
		return err
	}
	bindings, err := tableExists(ctx, tx, "composition_bindings")
	if err != nil {
		return err
	}
	type pass struct {
		kind, query string
		columns     int
	}
	passes := []pass{}
	if bindings {
		passes = append(passes, pass{"binding", "SELECT id,0,0 FROM composition_bindings ORDER BY id", 1})
	}
	passes = append(passes,
		pass{"run", "SELECT subject,generation,0 FROM runs ORDER BY subject,generation", 2},
		pass{"observation", "SELECT id,0,0 FROM observations ORDER BY id", 1},
		pass{"commit", "SELECT subject,generation,sequence FROM history ORDER BY subject,generation,sequence", 3},
	)
	for _, p := range passes {
		refs, err := migrationRefs(ctx, tx, p.query, p.columns)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if err = appendAdmissionRecord(ctx, tx, p.kind, ref, "migrated", creation); err != nil {
				return fmt.Errorf("admission migration %s %s: %w", p.kind, ref, err)
			}
		}
	}
	return nil
}

// migrationRefs reads every key first, so no query is open while records are
// appended in the same transaction.
func migrationRefs(ctx context.Context, tx *sql.Tx, query string, columns int) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	var refs []string
	for rows.Next() {
		var id string
		var generation, sequence int64
		if err = rows.Scan(&id, &generation, &sequence); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, []string{admissionRef(id), admissionRef(id, generation), admissionRef(id, generation, sequence)}[columns-1])
	}
	return refs, errors.Join(rows.Err(), rows.Close())
}

// migrationLockIntact refuses to commit a migration whose owner lock file was
// unlinked or replaced while it ran (see Store.checkOwnership). It is
// detection, not exclusion.
func migrationLockIntact(lock *os.File, path string) error {
	held, err := lock.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !os.SameFile(held, current) {
		return ErrOwnershipLost
	}
	return err
}
