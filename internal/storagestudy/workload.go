//go:build storagestudy

package storagestudy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"iter"

	_ "github.com/mattn/go-sqlite3"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// OpenDB opens a SQLite file with the runtime's durability settings.
func OpenDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?_journal_mode=WAL&_synchronous=FULL&_busy_timeout=5000&_foreign_keys=on")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Install creates a representation's tables.
func Install(ctx context.Context, db *sql.DB, r Repr) error {
	for _, s := range r.Schema() {
		if _, err := db.ExecContext(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// CommitRow writes one row in its own transaction. On error the transaction
// is rolled back and the representation's memory is reset.
func CommitRow(ctx context.Context, db *sql.DB, r Repr, row Row) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err = r.Commit(ctx, tx, row); err != nil {
		tx.Rollback()
		r.Reset()
		return err
	}
	if err = tx.Commit(); err != nil {
		r.Reset()
	}
	return err
}

// FromStore yields every history row of a runtime store, split, without
// structural hints.
func FromStore(ctx context.Context, path string) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
		if err != nil {
			yield(Row{}, err)
			return
		}
		defer db.Close()
		rows, err := db.QueryContext(ctx, "SELECT subject||'/'||generation,sequence,successor,intents FROM history ORDER BY subject,generation,sequence")
		if err != nil {
			yield(Row{}, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var r Row
			var s, i []byte
			if err := rows.Scan(&r.Run, &r.Seq, &s, &i); err != nil {
				yield(Row{}, err)
				return
			}
			if r.Succ, err = Split(s); err == nil {
				r.Int, err = Split(i)
			}
			if !yield(r, err) {
				return
			}
		}
	}
}

// Workload describes a synthetic ToolLoop-shaped run. Each turn commits the
// same twelve reductions the generated program commits (request, await,
// checks, two appends, turn counter, loop), with one model intent that
// carries the whole transcript and one tool intent. Result text is m bytes,
// or m/2..3m/2 when Variable. The synthetic run has no 1 MiB list bound: it
// measures the representation, not ToolLoop admissibility.
type Workload struct {
	Run      string
	Turns, M int
	Variable bool
}

// Stats are logical sizes of a synthetic run, computed without
// materializing any row.
type Stats struct {
	Commits         int
	InfoBytes       int64 // text produced by model and tools
	TranscriptBytes int64 // canonical JSON of the final transcript list value
	RequestBytes    int64 // cumulative model request payload bytes
	FullRowBytes    int64 // sum over rows of successor+intents (what C1 stores)
}

const listMark = `"@@LIST@@"`

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func listValueJSON() []byte {
	// A list Value encodes as its scalar fields then "List".
	return []byte(`{"Kind":"list","Number":0,"Text":"","Flag":false,"List":` + listMark + `}`)
}

func filler(seed, n int) string {
	b := make([]byte, n)
	x := uint32(seed*2654435761 + 7)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = "abcdefghijklmnopqrstuvwxyz0123456789 "[(x>>16)%37]
	}
	return string(b)
}

func (w Workload) resultSize(turn int) int {
	if w.Variable {
		return w.M/2 + (turn*7919)%(w.M+1)
	}
	return w.M
}

// Rows yields the run's rows with structural prefixes, and fills st.
func (w Workload) Rows(st *Stats) iter.Seq[Row] {
	return func(yield func(Row) bool) {
		data := map[string]json.RawMessage{
			"answer": mustJSON(schema.Text("")), "arg_key": mustJSON(schema.Text("")), "call": mustJSON(schema.Text("")),
			"draft": mustJSON(schema.Text("")), "proposal": mustJSON(schema.Text("")), "proposal_valid": mustJSON(schema.Bool(false)),
			"result": mustJSON(schema.Text("")), "result_disposition": mustJSON(schema.Text("")), "result_valid": mustJSON(schema.Bool(false)),
			"task": mustJSON(schema.Text("measure the store")), "tool": mustJSON(schema.Text("")), "turn": mustJSON(schema.Int(0)),
			"transcript": listValueJSON(),
		}
		var transcript [][]byte
		var listBytes int64 = 2 // "[]"
		seq := int64(0)
		pc := 0
		emit := func(intents []byte, hasModel bool) bool {
			seq++
			pc++
			succ := mustJSON(struct {
				PC     int
				Data   map[string]json.RawMessage
				Status string
			}{pc, data, "open"})
			succ = bytes.Replace(succ, []byte(listMark), placeholder(0), 1)
			row := Row{Run: w.Run, Seq: seq, Succ: Doc{Skeleton: succ, Lists: []List{{Path: "Data.transcript", Items: transcript}}}, Prefix: []int{len(transcript)}}
			row.Int = Doc{Skeleton: intents}
			if hasModel {
				row.Int.Skeleton = bytes.Replace(intents, []byte(listMark), placeholder(0), 1)
				row.Int.Lists = []List{{Path: "0.Payload.transcript", Items: transcript}}
				row.Prefix = append(row.Prefix, len(transcript))
			}
			st.Commits++
			st.FullRowBytes += int64(len(succ)-len(placeholder(0))) + listBytes + int64(len(row.Int.Skeleton))
			if hasModel {
				st.FullRowBytes += listBytes - int64(len(placeholder(0)))
			}
			return yield(row)
		}
		intent := func(target, obligation string, payload map[string]json.RawMessage) []byte {
			return mustJSON([]any{struct {
				ID  string
				Run struct {
					Subject    string
					Generation int64
				}
				Sequence   int64
				Ordinal    int
				Kind       string
				Target     string
				Generation int64
				Obligation string
				Payload    map[string]json.RawMessage
			}{ID: fmt.Sprintf(`["%s",1,%d,0]`, w.Run, seq+1), Run: struct {
				Subject    string
				Generation int64
			}{w.Run, 1}, Sequence: seq + 1, Kind: "adapter", Target: target, Generation: 1, Obligation: obligation, Payload: payload}})
		}
		appendRow := func(row map[string]schema.Value) {
			b := mustJSON(row)
			if len(transcript) > 0 {
				listBytes++
			}
			listBytes += int64(len(b))
			// Appending never changes earlier items, so a new slice header
			// over the same backing array is an exact successor value.
			transcript = append(transcript[:len(transcript):len(transcript)], b)
		}
		for turn := 0; turn < w.Turns; turn++ {
			last := turn == w.Turns-1
			model := intent("model", "propose", map[string]json.RawMessage{
				"instructions": mustJSON(schema.Text("Study the storage.")), "task": data["task"], "transcript": listValueJSON(),
			})
			st.RequestBytes += int64(len(mustJSON(map[string]json.RawMessage{"instructions": mustJSON(schema.Text("Study the storage.")), "task": data["task"], "transcript": []byte(`{"Kind":"list","Number":0,"Text":"","Flag":false,"List":[]}`)}))) - 2 + listBytes
			data["proposal"] = mustJSON(schema.Text(fmt.Sprintf(`["%s",1,%d,0]`, w.Run, seq+1)))
			if !emit(model, true) { // request proposal
				return
			}
			tool, draft := "fetch", filler(turn, 32)
			if last {
				tool, draft = "finish", "done"
			}
			st.InfoBytes += int64(len(draft))
			data["tool"], data["draft"], data["proposal_valid"] = mustJSON(schema.Text(tool)), mustJSON(schema.Text(draft)), mustJSON(schema.Bool(true))
			data["arg_key"] = mustJSON(schema.Text(fmt.Sprintf("k%d", turn)))
			for _, step := range []bool{false, false} { // await, valid check
				_ = step
				if !emit([]byte("[]"), false) {
					return
				}
			}
			appendRow(map[string]schema.Value{"key": schema.Text(fmt.Sprintf("k%d", turn)), "kind": schema.Text("proposal"), "text": schema.Text(draft), "tool": schema.Text(tool), "turn": schema.Int(int64(turn))})
			if !emit([]byte("[]"), false) { // append proposal row
				return
			}
			if last {
				data["answer"] = data["draft"]
				for range 2 {
					if !emit([]byte("[]"), false) {
						return
					}
				}
				break
			}
			for range 2 { // finish check, tool match
				if !emit([]byte("[]"), false) {
					return
				}
			}
			call := intent("tools", "fetch", map[string]json.RawMessage{"key": data["arg_key"]})
			data["call"] = mustJSON(schema.Text(fmt.Sprintf(`["%s",1,%d,0]`, w.Run, seq+1)))
			if !emit(call, false) {
				return
			}
			text := filler(1000+turn, w.resultSize(turn))
			st.InfoBytes += int64(len(text))
			data["result"], data["result_valid"] = mustJSON(schema.Text(text)), mustJSON(schema.Bool(true))
			for range 2 { // await, valid check
				if !emit([]byte("[]"), false) {
					return
				}
			}
			appendRow(map[string]schema.Value{"key": schema.Text(fmt.Sprintf("k%d", turn)), "kind": schema.Text("result"), "text": schema.Text(text), "tool": schema.Text(tool), "turn": schema.Int(int64(turn))})
			if !emit([]byte("[]"), false) { // append result row
				return
			}
			data["turn"] = mustJSON(schema.Int(int64(turn + 1)))
			for range 2 { // add turn, loop
				if !emit([]byte("[]"), false) {
					return
				}
			}
		}
		st.TranscriptBytes = int64(len(`{"Kind":"list","Number":0,"Text":"","Flag":false,"List":}`)) + listBytes
	}
}
