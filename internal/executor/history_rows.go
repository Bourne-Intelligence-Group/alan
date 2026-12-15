package executor

import (
	"context"
	"database/sql"
)

// historyRow is one committed reduction as retained in the history table.
//
// Every reader of history.successor and history.intents goes through this
// file, so that a change of physical representation (CX-20261215-1) has one
// place to land. Readers that need only the identity columns (sequence, epoch,
// source revision, selected observation) may still query them directly. The
// admission log's commit record (admission.go) and the composition
// history-row digest (composition_facts.go) hash these column values: what a
// new representation must reproduce for them is part of its design decision.
type historyRow struct {
	seq, epoch, revision int64
	selected             sql.NullString
	successor, intents   []byte
}

const historyColumns = "sequence,epoch,source_revision,selected_observation,successor,intents"

func (h *historyRow) scanFrom(s interface{ Scan(...any) error }) error {
	return s.Scan(&h.seq, &h.epoch, &h.revision, &h.selected, &h.successor, &h.intents)
}

// loadHistoryRow reads one committed row. It returns sql.ErrNoRows when the run
// has no row at seq.
func loadHistoryRow(ctx context.Context, q queryer, id RunID, seq int64) (historyRow, error) {
	var h historyRow
	if err := h.scanFrom(q.QueryRowContext(ctx, "SELECT "+historyColumns+" FROM history WHERE subject=? AND generation=? AND sequence=?", id.Subject, id.Generation, seq)); err != nil {
		return h, err
	}
	segmented, err := segmentedStore(ctx, q)
	if err == nil && segmented {
		err = h.join(ctx, q, id)
	}
	return h, err
}

// join replaces a segmented row's skeletons with the documents they stand for.
func (h *historyRow) join(ctx context.Context, q queryer, id RunID) (err error) {
	if h.successor, err = joinDocument(ctx, q, historySuccessorDoc(id, h.seq), h.successor); err == nil {
		h.intents, err = joinDocument(ctx, q, historyIntentsDoc(id, h.seq), h.intents)
	}
	return err
}

// eachHistoryRow streams a run's rows in sequence order, one at a time, so a
// reader holds one row rather than the run's whole history. fn must not use q:
// the rows stay open while it runs.
func eachHistoryRow(ctx context.Context, q queryer, id RunID, fn func(historyRow) error) error {
	segmented, err := segmentedStore(ctx, q)
	if err != nil {
		return err
	}
	if segmented {
		// Skeletons are small; reconstruct each row after the scan, because
		// reconstruction reads q.
		var skeletons []historyRow
		if err = eachStoredHistoryRow(ctx, q, id, func(h historyRow) error { skeletons = append(skeletons, h); return nil }); err != nil {
			return err
		}
		for _, h := range skeletons {
			if err = h.join(ctx, q, id); err != nil {
				return err
			}
			if err = fn(h); err != nil {
				return err
			}
		}
		return nil
	}
	return eachStoredHistoryRow(ctx, q, id, fn)
}

func eachStoredHistoryRow(ctx context.Context, q queryer, id RunID, fn func(historyRow) error) error {
	rows, err := q.QueryContext(ctx, "SELECT "+historyColumns+" FROM history WHERE subject=? AND generation=? ORDER BY sequence", id.Subject, id.Generation)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var h historyRow
		if err = h.scanFrom(rows); err != nil {
			return err
		}
		if err = fn(h); err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return rows.Close()
}

// historySequences lists a run's committed sequence numbers without reading
// the retained projections.
func historySequences(ctx context.Context, q queryer, id RunID) ([]int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT sequence FROM history WHERE subject=? AND generation=? ORDER BY sequence", id.Subject, id.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var seq int64
		if err = rows.Scan(&seq); err != nil {
			return nil, err
		}
		out = append(out, seq)
	}
	return out, rows.Err()
}
