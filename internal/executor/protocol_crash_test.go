package executor

// Crash points (spec chapter 05) and logical corruption (CORRUPT-1) for the
// protocol conformance driver.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"

	"github.com/mattn/go-sqlite3"

	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
)

type pCrashPlan struct {
	step int
	at   string
	spec map[string]any

	mu        sync.Mutex
	commits   int
	armed     bool
	armedTx   int
	installed bool
}

// die records the crash and kills the process, as a crash of the owner.
func (h *pHarness) die() {
	h.st.Crashed = true
	h.save()
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

func (h *pHarness) crashing(at string) bool {
	return h.crash != nil && h.step == h.crash.step && h.crash.at == at
}

func (h *pHarness) crashCall() string {
	if h.crash == nil {
		return ""
	}
	s, subj, seq, ord, err := pCallRef(h.crash.spec["call"])
	if err != nil {
		return ""
	}
	return pCallKey(s, subj, seq, ord)
}

func (h *pHarness) crashBeforeSend(key string) {
	if h.crashing("CP-SEND-BEFORE") && key == h.crashCall() {
		h.die()
	}
}

func (h *pHarness) crashAfterSend(key string) {
	if h.crashing("CP-SEND-AFTER") && key == h.crashCall() {
		h.die()
	}
}

// crashIfReached kills the process after an operation returns when its crash
// point is at or after a commit the operation made.
func (h *pHarness) crashIfReached(op, store string) {
	if h.crash == nil || h.step != h.crash.step {
		return
	}
	switch h.crash.at {
	case "CP-ADMIT-AFTER":
		h.die()
	case "CP-STEP-AFTER", "CP-RESULT-AFTER":
		h.crash.mu.Lock()
		armed := h.crash.armed
		h.crash.mu.Unlock()
		if armed {
			h.die()
		}
	}
}

// armCrash installs the crash point of the current step on the store's
// connection. A commit point is armed by a trigger on the commit's own row
// and fires at the first write of any later transaction, or when the
// operation returns.
func (h *pHarness) armCrash(op, store string, s *Store) {
	if h.crash == nil || h.step != h.crash.step || h.crash.installed {
		return
	}
	if s == nil {
		s = h.open[store]
	}
	if s == nil {
		return
	}
	var arm string
	switch h.crash.at {
	case "CP-ADMIT-BEFORE":
		h.crash.installed = true
		h.crashExec(s, func(c *sqlite3.SQLiteConn) error {
			return c.RegisterFunc("protocol_crash", func() int { h.die(); return 0 }, false)
		}, `CREATE TEMP TRIGGER protocol_admit_before BEFORE INSERT ON main.admissions WHEN NEW.domain='input' BEGIN SELECT protocol_crash(); END`)
		return
	case "CP-STEP-AFTER":
		entry, _ := h.crash.spec["entry"].(map[string]any)
		arm = fmt.Sprintf(`CREATE TEMP TRIGGER protocol_arm AFTER INSERT ON main.history WHEN NEW.subject=%s AND NEW.sequence=%d BEGIN SELECT protocol_arm(); END`, sqlQuote(fmt.Sprint(entry["subject"])), pIndex(entry["sequence"]))
	case "CP-RESULT-AFTER":
		_, subj, seq, ord, _ := pCallRef(h.crash.spec["call"])
		arm = fmt.Sprintf(`CREATE TEMP TRIGGER protocol_arm AFTER INSERT ON main.settlements WHEN NEW.intent_id=%s BEGIN SELECT protocol_arm(); END`, sqlQuote(pGoIntentID(subj, seq, ord)))
	default:
		return
	}
	h.crash.installed = true
	cp := h.crash
	stmts := []string{arm}
	rows, err := s.conn.QueryContext(h.ctx, `SELECT name FROM main.sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		h.unusable("listing tables for the crash point: %v", err)
		return
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			h.unusable("%v", err)
			return
		}
		for _, ev := range []string{"INSERT", "UPDATE", "DELETE"} {
			stmts = append(stmts, fmt.Sprintf(`CREATE TEMP TRIGGER protocol_later_%s_%s BEFORE %s ON main.%s BEGIN SELECT protocol_later(); END`, name, ev, ev, name))
		}
	}
	rows.Close()
	h.crashExec(s, func(c *sqlite3.SQLiteConn) error {
		c.RegisterCommitHook(func() int {
			cp.mu.Lock()
			cp.commits++
			cp.mu.Unlock()
			return 0
		})
		if err := c.RegisterFunc("protocol_arm", func() int {
			cp.mu.Lock()
			cp.armed, cp.armedTx = true, cp.commits
			cp.mu.Unlock()
			return 0
		}, false); err != nil {
			return err
		}
		return c.RegisterFunc("protocol_later", func() int {
			cp.mu.Lock()
			fire := cp.armed && cp.commits > cp.armedTx
			cp.mu.Unlock()
			if fire {
				h.die()
			}
			return 0
		}, false)
	}, stmts...)
}

func (h *pHarness) crashExec(s *Store, register func(*sqlite3.SQLiteConn) error, stmts ...string) {
	if err := s.conn.Raw(func(c any) error { return register(c.(*sqlite3.SQLiteConn)) }); err != nil {
		h.unusable("installing the crash point: %v", err)
		return
	}
	for _, q := range stmts {
		if _, err := s.conn.ExecContext(h.ctx, q); err != nil {
			h.unusable("installing the crash point: %v", err)
			return
		}
	}
}

func sqlQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// corrupt applies a logical corruption operation to a store with no owner by
// editing this runtime's tables directly, as an out-of-band writer would.
func (h *pHarness) corrupt(store string, args map[string]any) pOutcome {
	ss := h.st.Stores[store]
	if ss == nil || h.open[store] != nil {
		h.unusable("corrupt needs an existing store with no owner")
		return pOutcome{}
	}
	db, err := sql.Open("sqlite3", "file:"+ss.Path+"?_foreign_keys=off")
	if err != nil {
		h.unusable("%v", err)
		return pOutcome{}
	}
	defer db.Close()
	ctx := h.ctx
	exec := func(q string, a ...any) bool {
		r, err := db.ExecContext(ctx, q, a...)
		if err != nil {
			h.unusable("corruption %q: %v", q, err)
			return false
		}
		if n, _ := r.RowsAffected(); n != 1 {
			h.unusable("corruption %q changed %d rows", q, n)
			return false
		}
		return true
	}
	op := fmt.Sprint(args["operation"])
	switch op {
	case "delete_intent":
		_, subj, seq, ord, _ := pCallRef(args["intent"])
		exec(`DELETE FROM intents WHERE id=?`, pGoIntentID(subj, seq, ord))
	case "set_pending_payload_field":
		ref, _ := args["observation"].(map[string]any)
		id, err := protocol.ObservationIdentity("input", fmt.Sprint(ref["input"]))
		if err != nil {
			h.unusable("%v", err)
			return pOutcome{}
		}
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT descriptor FROM observations WHERE id=? AND consumed_sequence IS NULL`, id).Scan(&raw); err != nil {
			h.unusable("pending observation %s: %v", id, err)
			return pOutcome{}
		}
		var ob Observation
		if err := json.Unmarshal(raw, &ob); err != nil {
			h.unusable("%v", err)
			return pOutcome{}
		}
		v, err := pValue(args["value"])
		if err != nil {
			h.unusable("%v", err)
			return pOutcome{}
		}
		ob.Payload[fmt.Sprint(args["field"])] = v
		next, _ := json.Marshal(ob)
		exec(`UPDATE observations SET descriptor=? WHERE id=?`, next, id)
	case "set_successor_field":
		var raw []byte
		subject, entry := fmt.Sprint(args["run"]), pIndex(args["entry"])
		if err := db.QueryRowContext(ctx, `SELECT successor FROM history WHERE subject=? AND generation=1 AND sequence=?`, subject, entry).Scan(&raw); err != nil {
			h.unusable("history entry: %v", err)
			return pOutcome{}
		}
		var p Projection
		if err := json.Unmarshal(raw, &p); err != nil {
			h.unusable("%v", err)
			return pOutcome{}
		}
		v, err := pValue(args["value"])
		if err != nil {
			h.unusable("%v", err)
			return pOutcome{}
		}
		p.Data[fmt.Sprint(args["variable"])] = v
		next, _ := json.Marshal(p)
		exec(`UPDATE history SET successor=? WHERE subject=? AND generation=1 AND sequence=?`, next, subject, entry)
	case "add_second_dispatch_record":
		// CORRUPT-3: a dispatch record is the adapter_attempts row, keyed
		// by intent; the representation cannot hold a second one.
		_, subj, seq, ord, _ := pCallRef(args["intent"])
		_, err := db.ExecContext(ctx, `INSERT INTO adapter_attempts(intent_id, descriptor) SELECT intent_id, descriptor FROM adapter_attempts WHERE intent_id=?`, pGoIntentID(subj, seq, ord))
		var se sqlite3.Error
		if errors.As(err, &se) && se.Code == sqlite3.ErrConstraint {
			h.st.Satisfied = "This runtime's representation cannot hold a second dispatch record for one call (adapter_attempts is keyed by intent), so the vector is satisfied (CORRUPT-3)."
			return pOutcome{result: map[string]any{}}
		}
		if err != nil {
			h.unusable("%v", err)
			return pOutcome{}
		}
	case "swap_admission_order":
		ids, _ := args["transport_ids"].([]any)
		if len(ids) != 2 {
			h.unusable("swap_admission_order needs two transport identities")
			return pOutcome{}
		}
		// Admission order is the order of the observations' admission
		// log entries. Swap what the two entries record.
		var refs [2]string
		var pos [2]int64
		for i, tid := range ids {
			if err := db.QueryRowContext(ctx, `SELECT observation_id FROM admissions WHERE domain='input' AND transport_id=?`, tid).Scan(&refs[i]); err != nil {
				h.unusable("admission %v: %v", tid, err)
				return pOutcome{}
			}
			if err := db.QueryRowContext(ctx, `SELECT position FROM admission_log WHERE kind='observation' AND ref=?`, identity(refs[i])).Scan(&pos[i]); err != nil {
				h.unusable("admission log entry of %v: %v", tid, err)
				return pOutcome{}
			}
		}
		tmp := pos[0] + pos[1] + 1<<40
		if exec(`UPDATE admission_log SET position=? WHERE position=?`, tmp, pos[0]) &&
			exec(`UPDATE admission_log SET position=? WHERE position=?`, pos[0], pos[1]) {
			exec(`UPDATE admission_log SET position=? WHERE position=?`, pos[1], tmp)
		}
	default:
		h.unusable("corruption operation %q", op)
	}
	return pOutcome{result: map[string]any{}}
}
