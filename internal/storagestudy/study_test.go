//go:build storagestudy

package storagestudy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var (
	storesGlob   = flag.String("study.stores", "", "glob of runtime stores (agent.sqlite) to replay through every representation")
	scalingCases = flag.String("study.scaling", "", "comma-separated turns:m[:v] synthetic cases for TestScaling")
	scalingReprs = flag.String("study.reprs", "C1,C1z,C2,C3,C4", "representations for TestScaling")
	scalingOut   = flag.String("study.out", "", "append JSON lines here")
	ceilingBytes = flag.Int64("study.ceiling", 1<<30, "skip a representation whose predicted stored bytes exceed this")
)

func reprs() []Repr {
	return []Repr{Full{}, Full{Compress: true}, NewSegments(), NewChains(), NewDeltas(16)}
}

func newDB(t testing.TB, r Repr) *sql.DB {
	t.Helper()
	db, err := OpenDB(filepath.Join(t.TempDir(), "h.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Install(context.Background(), db, r); err != nil {
		t.Fatal(err)
	}
	return db
}

type want struct {
	run       string
	seq       int64
	succ, int []byte
}

// checkAll reads every row back, byte-compares it and verifies it.
func checkAll(t *testing.T, ctx context.Context, db *sql.DB, r Repr, rows []want) {
	t.Helper()
	for _, w := range rows {
		s, i, err := r.Read(ctx, db, w.run, w.seq)
		if err != nil {
			t.Fatalf("%s: read %s/%d: %v", r.Name(), w.run, w.seq, err)
		}
		if !bytes.Equal(s, w.succ) || !bytes.Equal(i, w.int) {
			t.Fatalf("%s: %s/%d differs:\n got %.300q\nwant %.300q", r.Name(), w.run, w.seq, s, w.succ)
		}
		if err := r.Verify(ctx, db, w.run, w.seq); err != nil {
			t.Fatalf("%s: verify %s/%d: %v", r.Name(), w.run, w.seq, err)
		}
	}
}

func TestSplitJoinRoundTrip(t *testing.T) {
	v := map[string]schema.Value{"a": schema.Text(`{"Kind":"list","List":[1]} \u0000 "x"`), "b": schema.Int(3)}
	b, _ := json.Marshal(v)
	doc := []byte(`{"PC":1,"Data":{"t":{"Kind":"list","Number":0,"Text":"","Flag":false,"List":[` + string(b) + `,` + string(b) + `]},"u":{"Kind":"list","Number":0,"Text":"","Flag":false,"List":[]}},"Status":"open"}`)
	d, err := Split(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Lists) != 2 || len(d.Lists[0].Items) != 2 || len(d.Lists[1].Items) != 0 {
		t.Fatalf("lists %+v", d.Lists)
	}
	back, err := Join(d.Skeleton, items(d.Lists))
	if err != nil || !bytes.Equal(back, doc) {
		t.Fatalf("round trip: %v\n%s\n%s", err, back, doc)
	}
}

// TestRealStoreEquivalence replays every history row of real ToolLoop stores
// (from the author storage study) through every representation and requires
// byte-identical reconstruction of every successor and intent array.
func TestRealStoreEquivalence(t *testing.T) {
	if *storesGlob == "" {
		t.Skip("set -study.stores")
	}
	paths, _ := filepath.Glob(*storesGlob)
	if len(paths) == 0 {
		t.Fatal("no stores")
	}
	ctx := context.Background()
	for _, p := range paths {
		var ws []want
		var rows []Row
		for row, err := range FromStore(ctx, p) {
			if err != nil {
				t.Fatal(err)
			}
			s, i, err := row.Materialize()
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
			ws = append(ws, want{row.Run, row.Seq, s, i})
		}
		for _, r := range reprs() {
			r.Reset()
			db := newDB(t, r)
			for k, row := range rows {
				if k == len(rows)/2 {
					r.Reset() // a reopen in the middle of the run
				}
				if err := CommitRow(ctx, db, r, row); err != nil {
					t.Fatalf("%s %s: commit %d: %v", p, r.Name(), row.Seq, err)
				}
			}
			checkAll(t, ctx, db, r, ws)
			size := fileBytes(t, db)
			t.Logf("%-28s %-22s rows=%4d bytes=%9d", filepath.Base(filepath.Dir(p)), r.Name(), len(rows), size)
		}
	}
}

// TestAdversarialSequences covers list replacement, shrinking, emptying, a
// stale list in an intent, two runs with the same content (branching), and
// text that looks like the encoding's own markers.
func TestAdversarialSequences(t *testing.T) {
	item := func(s string) []byte { b, _ := json.Marshal(map[string]schema.Value{"text": schema.Text(s)}); return b }
	listDoc := func(pc int, lists ...[][]byte) Doc {
		var sk bytes.Buffer
		fmt.Fprintf(&sk, `{"PC":%d,"Data":{`, pc)
		var ls []List
		for i, l := range lists {
			if i > 0 {
				sk.WriteByte(',')
			}
			fmt.Fprintf(&sk, `"l%d":{"Kind":"list","Number":0,"Text":"","Flag":false,"List":`, i)
			sk.Write(placeholder(i))
			sk.WriteByte('}')
			ls = append(ls, List{Path: fmt.Sprintf("Data.l%d", i), Items: l})
		}
		sk.WriteString(`},"Status":"open"}`)
		return Doc{Skeleton: sk.Bytes(), Lists: ls}
	}
	intentDoc := func(l [][]byte) Doc {
		if l == nil {
			return Doc{Skeleton: []byte("[]")}
		}
		sk := append([]byte(`[{"Payload":{"l0":{"Kind":"list","Number":0,"Text":"","Flag":false,"List":`), placeholder(0)...)
		sk = append(sk, []byte(`}}}]`)...)
		return Doc{Skeleton: sk, Lists: []List{{Path: "0.Payload.l0", Items: l}}}
	}
	a, b, c, d := item("a"), item(`"List":[\u0000]`), item(`:{"Kind":"list"`), item("d")
	seqs := map[string][][2]any{
		"append-replace-shrink-empty": {
			{[][][]byte{{a}}, [][]byte(nil)},
			{[][][]byte{{a, b}}, [][]byte{a, b}},
			{[][][]byte{{c, b}}, [][]byte(nil)},     // replaced
			{[][][]byte{{c}}, [][]byte{c}},          // shrunk
			{[][][]byte{{}}, [][]byte(nil)},         // emptied
			{[][][]byte{{d, d, d}}, [][]byte{d, d}}, // intent carries a stale prefix
			{[][][]byte{{d, d, d, a}}, [][]byte{a}}, // intent carries a different list
		},
		"two-lists": {
			{[][][]byte{{a}, {b}}, [][]byte(nil)},
			{[][][]byte{{a, c}, {b}}, [][]byte(nil)},
			{[][][]byte{{a, c}, {b, d}}, [][]byte{a, c}},
		},
	}
	ctx := context.Background()
	for name, seq := range seqs {
		for _, r := range reprs() {
			r.Reset()
			db := newDB(t, r)
			var ws []want
			for _, run := range []string{"g1", "g2"} { // g2 repeats g1: a retry generation
				for k, step := range seq {
					row := Row{Run: run, Seq: int64(k + 1), Succ: listDoc(k, step[0].([][][]byte)...), Int: intentDoc(step[1].([][]byte))}
					s, i, err := row.Materialize()
					if err != nil {
						t.Fatal(err)
					}
					if err := CommitRow(ctx, db, r, row); err != nil {
						t.Fatalf("%s %s: %v", name, r.Name(), err)
					}
					ws = append(ws, want{run, row.Seq, s, i})
				}
			}
			checkAll(t, ctx, db, r, ws)
		}
	}
}

func synthetic(turns, m int) ([]Row, []want, Stats) {
	var st Stats
	var rows []Row
	var ws []want
	for row := range (Workload{Run: "agent", Turns: turns, M: m}).Rows(&st) {
		s, i, err := row.Materialize()
		if err != nil {
			panic(err)
		}
		rows = append(rows, row)
		ws = append(ws, want{row.Run, row.Seq, s, i})
	}
	return rows, ws, st
}

func TestSyntheticEquivalence(t *testing.T) {
	rows, ws, st := synthetic(25, 300)
	ctx := context.Background()
	var total int64
	for _, w := range ws {
		total += int64(len(w.succ) + len(w.int))
	}
	if total != st.FullRowBytes {
		t.Fatalf("analytic full-row bytes %d, materialized %d", st.FullRowBytes, total)
	}
	for _, r := range reprs() {
		r.Reset()
		db := newDB(t, r)
		for _, row := range rows {
			if err := CommitRow(ctx, db, r, row); err != nil {
				t.Fatal(err)
			}
		}
		checkAll(t, ctx, db, r, ws)
	}
	// The same rows without structural hints must store the same thing.
	for _, r := range []Repr{NewSegments(), NewChains()} {
		db := newDB(t, r)
		for _, row := range rows {
			row.Prefix = nil
			if err := CommitRow(ctx, db, r, row); err != nil {
				t.Fatal(err)
			}
		}
		checkAll(t, ctx, db, r, ws)
	}
}

// TestInterruptedWrite: a transaction that fails after writing segment items
// leaves no trace, and the next attempt of the same row commits normally.
// The writer must drop its in-memory segment state when a transaction does
// not commit; the negative control shows what happens if it does not.
func TestInterruptedWrite(t *testing.T) {
	rows, ws, _ := synthetic(6, 200)
	ctx := context.Background()
	for _, keepStaleMemory := range []bool{false, true} {
		for _, r := range []Repr{NewSegments(), NewChains(), NewDeltas(4)} {
			db := newDB(t, r)
			for k, row := range rows {
				if k%5 == 3 {
					tx, _ := db.BeginTx(ctx, nil)
					if err := r.Commit(ctx, tx, row); err != nil {
						t.Fatal(err)
					}
					tx.Rollback() // crash before commit
					if !keepStaleMemory {
						r.Reset()
					}
				}
				if err := CommitRow(ctx, db, r, row); err != nil {
					t.Fatal(err)
				}
			}
			bad, silent := 0, 0
			for _, w := range ws {
				s, i, err := r.Read(ctx, db, w.run, w.seq)
				wrong := err != nil || !bytes.Equal(s, w.succ) || !bytes.Equal(i, w.int)
				detected := err != nil || r.Verify(ctx, db, w.run, w.seq) != nil
				if wrong || detected {
					bad++
				}
				if wrong && !detected {
					silent++
				}
			}
			if silent != 0 {
				t.Errorf("%s (stale memory %v): %d rows reconstruct wrongly and still verify", r.Name(), keepStaleMemory, silent)
			}
			switch {
			case !keepStaleMemory && bad != 0:
				t.Fatalf("%s: %d rows wrong after interrupted writes", r.Name(), bad)
			case keepStaleMemory:
				t.Logf("negative control %s: stale writer memory after rollback leaves %d of %d rows unreadable or wrong, %d of them undetected", r.Name(), bad, len(ws), silent)
			}
		}
	}
}

func TestDuplicateCommitRefused(t *testing.T) {
	rows, ws, _ := synthetic(3, 100)
	ctx := context.Background()
	for _, r := range reprs() {
		r.Reset()
		db := newDB(t, r)
		for k, row := range rows {
			if err := CommitRow(ctx, db, r, row); err != nil {
				t.Fatal(err)
			}
			if k == 10 {
				if err := CommitRow(ctx, db, r, row); err == nil {
					t.Fatalf("%s: duplicate commit accepted", r.Name())
				}
			}
		}
		checkAll(t, ctx, db, r, ws)
	}
}

// TestCorruptionDetected edits the stored representation out of band and
// requires Verify to fail for the affected row.
func TestCorruptionDetected(t *testing.T) {
	rows, _, _ := synthetic(5, 100)
	ctx := context.Background()
	type attack struct {
		name string
		sql  []string
	}
	attacks := map[string][]attack{
		"C1-full": {{"edit successor", []string{"UPDATE h1 SET successor=replace(successor,'k1','k9') WHERE seq=50"}}},
		"C2-segments": {
			{"edit item", []string{"UPDATE seg_items SET item=replace(item,'k1','k9') WHERE idx=2"}},
			{"delete item", []string{"DELETE FROM seg_items WHERE idx=2"}},
			{"reorder items", []string{"UPDATE seg_items SET idx=-1 WHERE idx=1", "UPDATE seg_items SET idx=1 WHERE idx=2", "UPDATE seg_items SET idx=2 WHERE idx=-1"}},
			{"substitute item and chain", []string{"UPDATE seg_items SET (item,chain)=(SELECT item,chain FROM seg_items s2 WHERE s2.idx=3 AND s2.seg=seg_items.seg) WHERE idx=2"}},
			{"edit skeleton", []string{"UPDATE h2 SET skel=replace(skel,'open','shut') WHERE seq=50"}},
		},
		"C3-content-addressed": {
			{"edit item blob", []string{"UPDATE blobs SET bytes=replace(bytes,'k1','k9') WHERE bytes LIKE '%\"k1\"%' AND bytes NOT LIKE '%PC%'"}},
			{"delete node", []string{"DELETE FROM nodes WHERE depth=2"}},
			{"relink node", []string{"UPDATE nodes SET prev=(SELECT hash FROM nodes WHERE depth=1) WHERE depth=3"}},
		},
	}
	for _, r := range []Repr{Full{}, NewSegments(), NewChains()} {
		for _, a := range attacks[r.Name()] {
			r.Reset()
			db := newDB(t, r)
			for _, row := range rows {
				if err := CommitRow(ctx, db, r, row); err != nil {
					t.Fatal(err)
				}
			}
			for _, s := range a.sql {
				if _, err := db.ExecContext(ctx, s); err != nil {
					t.Fatalf("%s %s: %v", r.Name(), a.name, err)
				}
			}
			detected := 0
			for _, row := range rows {
				if err := r.Verify(ctx, db, row.Run, row.Seq); err != nil {
					if !errors.Is(err, ErrCorrupt) && !errors.Is(err, sql.ErrNoRows) {
						t.Logf("%s %s: seq %d: %v", r.Name(), a.name, row.Seq, err)
					}
					detected++
				}
			}
			if detected == 0 {
				t.Errorf("%s: %s not detected", r.Name(), a.name)
			} else {
				t.Logf("%s: %s detected in %d rows", r.Name(), a.name, detected)
			}
		}
	}
}

// TestConcurrentReaders: one writer commits while readers on their own
// connections read and verify the latest committed row.
func TestConcurrentReaders(t *testing.T) {
	rows, ws, _ := synthetic(15, 500)
	ctx := context.Background()
	for _, r := range []Repr{NewSegments(), NewChains()} {
		dir := t.TempDir()
		path := filepath.Join(dir, "h.sqlite")
		w, _ := OpenDB(path)
		if err := Install(ctx, w, r); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		committed := int64(0)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		done := make(chan struct{})
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rd, _ := OpenDB(path)
				defer rd.Close()
				for {
					select {
					case <-done:
						return
					default:
					}
					mu.Lock()
					seq := committed
					mu.Unlock()
					if seq == 0 {
						continue
					}
					tx, err := rd.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
					if err != nil {
						errs <- err
						return
					}
					s, i, err := r.Read(ctx, tx, "agent", seq)
					if err == nil {
						err = r.Verify(ctx, tx, "agent", seq)
					}
					tx.Rollback()
					if err != nil || !bytes.Equal(s, ws[seq-1].succ) || !bytes.Equal(i, ws[seq-1].int) {
						errs <- fmt.Errorf("%s: reader at %d: %v", r.Name(), seq, err)
						return
					}
				}
			}()
		}
		for _, row := range rows {
			if err := CommitRow(ctx, w, r, row); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			committed = row.Seq
			mu.Unlock()
		}
		close(done)
		wg.Wait()
		w.Close()
		select {
		case err := <-errs:
			t.Fatal(err)
		default:
		}
	}
}

func fileBytes(t testing.TB, db *sql.DB) int64 {
	db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	var pages, size int64
	db.QueryRow("PRAGMA page_count").Scan(&pages)
	db.QueryRow("PRAGMA page_size").Scan(&size)
	return pages * size
}

type scaleResult struct {
	Repr                              string
	Turns, M                          int
	Variable                          bool
	Skipped                           string `json:",omitempty"`
	Commits                           int
	InfoBytes, TranscriptBytes        int64
	RequestBytes, FullRowBytes        int64
	StoredBytes                       int64
	AmpVsTranscript                   float64
	CommitSeconds                     float64
	CommitFirstMs, CommitLastMs       float64
	ReadLatestMs, ReadMidMs           float64
	VerifyLatestMs                    float64
	VerifyAllSeconds                  float64 `json:",omitempty"`
	ReopenFirstCommitMs               float64
	PredictedC1Bytes, PredictedLinear int64
}

func newRepr(name string) Repr {
	switch name {
	case "C1":
		return Full{}
	case "C1z":
		return Full{Compress: true}
	case "C2":
		return NewSegments()
	case "C3":
		return NewChains()
	case "C4":
		return NewDeltas(64)
	}
	panic(name)
}

// TestScaling measures each representation over synthetic runs. Byte counts
// are deterministic; times are indicative.
func TestScaling(t *testing.T) {
	if *scalingCases == "" {
		t.Skip("set -study.scaling")
	}
	ctx := context.Background()
	for _, spec := range strings.Split(*scalingCases, ",") {
		f := strings.Split(spec, ":")
		turns, _ := strconv.Atoi(f[0])
		m, _ := strconv.Atoi(f[1])
		variable := len(f) > 2 && f[2] == "v"
		w := Workload{Run: "agent", Turns: turns, M: m, Variable: variable}
		// Analytic sizes first (no rows stored).
		var st Stats
		for range w.Rows(&st) {
		}
		for _, name := range strings.Split(*scalingReprs, ",") {
			r := newRepr(name)
			res := scaleResult{Repr: r.Name(), Turns: turns, M: m, Variable: variable, Commits: st.Commits, InfoBytes: st.InfoBytes, TranscriptBytes: st.TranscriptBytes, RequestBytes: st.RequestBytes, FullRowBytes: st.FullRowBytes, PredictedC1Bytes: st.FullRowBytes, PredictedLinear: st.InfoBytes*2 + int64(st.Commits)*2048}
			predicted := st.FullRowBytes
			switch name {
			case "C2", "C3":
				predicted = res.PredictedLinear
			case "C4":
				predicted = st.FullRowBytes / 64
			case "C1z":
				predicted = st.FullRowBytes / 4
			}
			if predicted > *ceilingBytes || st.InfoBytes > *ceilingBytes/2 {
				res.Skipped = fmt.Sprintf("predicted %d bytes above ceiling %d", predicted, *ceilingBytes)
				writeScale(t, res)
				continue
			}
			path := filepath.Join(t.TempDir(), "h.sqlite")
			db, _ := OpenDB(path)
			if err := Install(ctx, db, r); err != nil {
				t.Fatal(err)
			}
			var lat []time.Duration
			t0 := time.Now()
			var st2 Stats
			for row := range w.Rows(&st2) {
				c0 := time.Now()
				if err := CommitRow(ctx, db, r, row); err != nil {
					t.Fatal(err)
				}
				lat = append(lat, time.Since(c0))
			}
			res.CommitSeconds = time.Since(t0).Seconds()
			k := max(1, len(lat)/10)
			res.CommitFirstMs, res.CommitLastMs = meanMs(lat[:k]), meanMs(lat[len(lat)-k:])
			last := int64(st.Commits)
			res.ReadLatestMs = timeMs(func() { r.Read(ctx, db, "agent", last) })
			res.ReadMidMs = timeMs(func() { r.Read(ctx, db, "agent", last/2) })
			res.VerifyLatestMs = timeMs(func() {
				if err := r.Verify(ctx, db, "agent", last); err != nil {
					t.Fatal(err)
				}
			})
			if st.FullRowBytes <= 256<<20 {
				v0 := time.Now()
				for s := int64(1); s <= last; s++ {
					if err := r.Verify(ctx, db, "agent", s); err != nil {
						t.Fatal(err)
					}
				}
				res.VerifyAllSeconds = time.Since(v0).Seconds()
			}
			res.StoredBytes = fileBytes(t, db)
			res.AmpVsTranscript = float64(res.StoredBytes) / float64(st.TranscriptBytes)
			db.Close()
			os.Remove(path)
			writeScale(t, res)
		}
	}
}

func writeScale(t *testing.T, r scaleResult) {
	b, _ := json.Marshal(r)
	t.Logf("%s", b)
	if *scalingOut != "" {
		f, _ := os.OpenFile(*scalingOut, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		f.Write(append(b, '\n'))
		f.Close()
	}
}

func timeMs(f func()) float64 {
	const reps = 3
	t0 := time.Now()
	for range reps {
		f()
	}
	return float64(time.Since(t0).Microseconds()) / reps / 1000
}

func meanMs(d []time.Duration) float64 {
	var s time.Duration
	for _, x := range d {
		s += x
	}
	return float64(s.Microseconds()) / float64(len(d)) / 1000
}
