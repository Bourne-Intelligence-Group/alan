package executor

// Strict reading of retained programs (ALN-139, before any release made these
// formats). encoding/json matches keys to fields case-insensitively, keeps the
// last of repeated keys and replaces invalid Unicode with U+FFFD. A program's
// ID is the hash of its bytes, so where two readers could take one text for
// two programs, one ID would name both. The admission-order and settlement
// formats refuse such a text. Every earlier format keeps the lenient reading
// under which it admitted its programs.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// refusesAmbiguousPrograms reports whether a format requires strict program
// text: 136-157.
func refusesAmbiguousPrograms(physical int) bool { return consumesInAdmissionOrder(physical) }

// strictProgramText checks raw against the program it decoded into, by the
// rule admission bundles follow (strictText), except that map keys, such as
// variable names, may differ only in case. A field in the wrong case is still
// refused, because it is not spelled as its field. Text that is already the
// runtime's own encoding is unambiguous.
func strictProgramText(raw []byte, p Program) error {
	own, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if bytes.Equal(raw, own) {
		return nil
	}
	if err = strictText(raw, p, func(key string) string { return key }); err != nil {
		return fmt.Errorf("program text %w", err)
	}
	return nil
}

// checkProgramText refuses a store whose format requires strict program text
// and that retains a program without it. Create and template admission check
// each program before retaining it, so this can only be corruption.
func checkProgramText(ctx context.Context, q queryer) error {
	physical, err := physicalSchemaNumber(ctx, q)
	// A protocol store's programs are canonical, which loading them checks.
	if err != nil || !refusesAmbiguousPrograms(physical) || isProtocolFormat(physical) {
		return err
	}
	rows, err := q.QueryContext(ctx, "SELECT id,bytes FROM programs ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		var p Program
		if err = decode(raw, &p); err != nil {
			return corrupt("program %s: %v", id, err)
		}
		if err = strictProgramText(raw, p); err != nil {
			return corrupt("program %s: %v", id, err)
		}
	}
	return rows.Err()
}
