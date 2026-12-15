//go:build storagestudy

// Storage study for audit finding CX-20261215-1 (ToolLoop history growth).
// Research harness only: it is excluded from every ordinary build and CI run
// by its build tag. Run it with
//
//	go test -tags storagestudy -run TestStorageStudy -v -timeout 0 ./author/ \
//	    -args -study.cases=<spec> -study.out=<file.jsonl>
//
// Every case uses a deterministic scripted model and deterministic tools, so
// byte counts are reproducible; times depend on the machine.
package author_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var (
	studyCases = flag.String("study.cases", "fixed:4:1024,fixed:8:1024", "comma-separated kind:turns:bytes[:restartEvery]; kind is fixed, variable or mixed")
	studyOut   = flag.String("study.out", "", "append one JSON line per case to this file")
	studyDump  = flag.String("study.dump", "", "directory to keep each case's store in (for the representation prototypes)")
	studySeg   = flag.Bool("study.segments", false, "create list-segment stores (Provision.ListSegments, formats 126-135)")
)

type studyCase struct {
	Kind         string // fixed: every tool result m bytes; variable: m/2..3m/2; mixed: two tools, 1-in-5 known rejections
	Turns, Bytes int
	RestartEvery int // 0: one owner; k: close and reopen after every k RunProgress calls
}

type studyResult struct {
	Case               studyCase
	ListSegments       bool
	Admissible         bool
	WorstTranscript    int
	Status             string
	Commits            int
	TranscriptRows     int
	InfoBytes          int64 // text bytes the model and tools produced (information content)
	TranscriptBytes    int64 // canonical JSON of the final transcript list (logical size)
	FinalProjection    int64
	Columns            map[string]int64 // sum(length(col)) per retained column
	FileBytes          int64            // page_count * page_size after close
	HistoryBytes       int64            // successor + intents in history
	Amplification      float64          // FileBytes / TranscriptBytes
	RequestBytes       int64            // cumulative JSON payload bytes sent to the model
	ModelRequests      int
	RunSeconds         float64
	CommitMeanFirstMs  float64 // mean commit latency, first tenth of commits
	CommitMeanLastMs   float64 // mean commit latency, last tenth of commits
	AllocsPerCommit    float64
	BytesPerCommit     float64
	PeakHeapMiB        float64
	OpenSeconds        float64 // latest-state recovery: runtime.Open on the finished store
	ReplaySeconds      float64 // evidence verification: runtime.Replay (includes admission log)
	ReplayPeakHeapMiB  float64
	HistoryReadMidMs   float64 // read + decode one historical successor (middle)
	HistoryReadLastMs  float64
	SerializeLastUs    float64 // json.Marshal of the last successor (decoded generically)
	HashLastUs         float64 // sha256 of the last successor bytes
	Restarts           int
	SuccessorGrowthFit string
}

func parseStudyCases(spec string) ([]studyCase, error) {
	var out []studyCase
	for _, part := range strings.Split(spec, ",") {
		f := strings.Split(strings.TrimSpace(part), ":")
		if len(f) < 3 {
			return nil, fmt.Errorf("case %q", part)
		}
		c := studyCase{Kind: f[0]}
		var err error
		if c.Turns, err = strconv.Atoi(f[1]); err != nil {
			return nil, err
		}
		if c.Bytes, err = strconv.Atoi(f[2]); err != nil {
			return nil, err
		}
		if len(f) > 3 {
			if c.RestartEvery, err = strconv.Atoi(f[3]); err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// studyText is deterministic filler with no JSON-escaped characters.
func studyText(seed, n int) string {
	if n <= 0 {
		return ""
	}
	b := make([]byte, n)
	x := uint32(seed*2654435761 + 12345)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = "abcdefghijklmnopqrstuvwxyz0123456789 "[(x>>16)%37]
	}
	return string(b)
}

func studyResultSize(c studyCase, turn int) int {
	switch c.Kind {
	case "variable":
		return c.Bytes/2 + (turn*7919)%(c.Bytes+1)
	default:
		return c.Bytes
	}
}

func studyOptions(c studyCase) author.ToolLoopOptions {
	text := c.Bytes
	if c.Kind == "variable" {
		text = c.Bytes/2 + c.Bytes
	}
	tools := map[string]author.Tool{
		"fetch": {Capability: "tools", Input: schema.Record{"key": str(16)}, Output: schema.Record{"text": str(text)}},
	}
	if c.Kind == "mixed" {
		tools["search"] = author.Tool{Capability: "tools", Input: schema.Record{"query": str(32)}, Output: schema.Record{"text": str(text)}}
	}
	return author.ToolLoopOptions{
		Name: "study", Turns: c.Turns, Instructions: "Study the storage.", ModelCapability: "model",
		TaskBytes: 64, AnswerBytes: 64, TextBytes: text, Tools: tools,
	}
}

func TestStorageStudy(t *testing.T) {
	cases, err := parseStudyCases(*studyCases)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		r := runStudyCase(t, c)
		line, _ := json.Marshal(r)
		t.Logf("%s", line)
		if *studyOut != "" {
			f, err := os.OpenFile(*studyOut, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			f.Write(append(line, '\n'))
			f.Close()
		}
	}
}

type heapSampler struct {
	peak atomic.Uint64
	stop chan struct{}
	done sync.WaitGroup
}

func sampleHeap() *heapSampler {
	goruntime.GC()
	h := &heapSampler{stop: make(chan struct{})}
	h.done.Add(1)
	go func() {
		defer h.done.Done()
		var m goruntime.MemStats
		for {
			goruntime.ReadMemStats(&m)
			if m.HeapInuse > h.peak.Load() {
				h.peak.Store(m.HeapInuse)
			}
			select {
			case <-h.stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return h
}

func (h *heapSampler) end() float64 {
	close(h.stop)
	h.done.Wait()
	return float64(h.peak.Load()) / (1 << 20)
}

func runStudyCase(t *testing.T, c studyCase) studyResult {
	ctx := context.Background()
	r := studyResult{Case: c, Columns: map[string]int64{}}
	o := studyOptions(c)
	worst, err := author.ToolLoopTranscriptBytes(o)
	r.WorstTranscript = worst
	d, err := author.ToolLoop(o)
	if err != nil {
		r.Status = "inadmissible: " + err.Error()
		return r
	}
	r.Admissible = true
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("measure the store")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	p.ListSegments = *studySeg
	r.ListSegments = *studySeg
	var script []alantest.Proposal
	var info int64
	for i := 0; i < c.Turns-1; i++ {
		tool, args := "fetch", map[string]schema.Value{"key": schema.Text(fmt.Sprintf("k%d", i))}
		if c.Kind == "mixed" && i%2 == 1 {
			tool, args = "search", map[string]schema.Value{"query": schema.Text(fmt.Sprintf("q%d", i))}
		}
		text := studyText(i, 32)
		info += int64(len(text) + studyResultSize(c, i))
		script = append(script, alantest.Proposal{Tool: tool, Text: text, Args: args})
	}
	script = append(script, alantest.Finish("done"))
	model := alantest.Model(script...)
	var calls atomic.Int64
	toolFn := func(_ context.Context, req effects.Request) (map[string]schema.Value, error) {
		turn := int(calls.Add(1)) - 1
		if c.Kind == "mixed" && turn%5 == 4 {
			return nil, effects.Known("rejected")
		}
		return map[string]schema.Value{"text": schema.Text(studyText(1000+turn, studyResultSize(c, turn)))}, nil
	}
	tools := effects.Func("study/tools/v1", map[string]effects.ToolFunc{"fetch": toolFn, "search": toolFn})
	adapters := map[string]effects.Adapter{"model": model, "tools": tools}
	r.InfoBytes = info

	dir := t.TempDir()
	if *studyDump != "" {
		dir = filepath.Join(*studyDump, fmt.Sprintf("%s-%d-%d-r%d", c.Kind, c.Turns, c.Bytes, c.RestartEvery))
		os.RemoveAll(dir)
		os.MkdirAll(dir, 0o755)
	}
	path := filepath.Join(dir, "agent.sqlite")
	limits := runtime.DefaultLimits()
	store, err := runtime.Create(ctx, path, p, limits)
	if err != nil {
		t.Fatal(err)
	}
	options := runtime.RunOptions{Adapters: adapters, MaxSteps: 1, MaxDispatch: 1}
	var latencies []time.Duration
	var allocs, allocBytes uint64
	calls0 := 0
	heap := sampleHeap()
	start := time.Now()
	var ms0, ms1 goruntime.MemStats
	for {
		goruntime.ReadMemStats(&ms0)
		t0 := time.Now()
		progress, err := store.RunProgress(ctx, options)
		el := time.Since(t0)
		goruntime.ReadMemStats(&ms1)
		if err != nil && !errors.Is(err, runtime.ErrLimit) {
			t.Fatalf("%+v: %v", c, err)
		}
		if progress.Steps > 0 {
			latencies = append(latencies, el)
			allocs += ms1.Mallocs - ms0.Mallocs
			allocBytes += ms1.TotalAlloc - ms0.TotalAlloc
		}
		if err == nil && progress.Quiescent {
			break
		}
		calls0++
		if c.RestartEvery > 0 && calls0%c.RestartEvery == 0 {
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			if store, err = runtime.Open(ctx, path, limits); err != nil {
				t.Fatal(err)
			}
			r.Restarts++
		}
	}
	r.RunSeconds = time.Since(start).Seconds()
	r.PeakHeapMiB = heap.end()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	r.Commits = len(latencies)
	if n := len(latencies); n > 0 {
		k := max(1, n/10)
		r.CommitMeanFirstMs = meanMs(latencies[:k])
		r.CommitMeanLastMs = meanMs(latencies[n-k:])
		r.AllocsPerCommit = float64(allocs) / float64(n)
		r.BytesPerCommit = float64(allocBytes) / float64(n)
	}
	for _, req := range model.Requests() {
		b, _ := json.Marshal(req.Payload)
		r.RequestBytes += int64(len(b))
		r.ModelRequests++
	}

	t0 := time.Now()
	reopened, err := runtime.Open(ctx, path, limits)
	if err != nil {
		t.Fatal(err)
	}
	r.OpenSeconds = time.Since(t0).Seconds()
	reopened.Close()

	heap = sampleHeap()
	t0 = time.Now()
	if _, err := runtime.Replay(ctx, path, limits); err != nil {
		t.Fatalf("replay: %v", err)
	}
	r.ReplaySeconds = time.Since(t0).Seconds()
	r.ReplayPeakHeapMiB = heap.end()

	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, col := range [][2]string{
		{"history", "successor"}, {"history", "intents"}, {"intents", "descriptor"}, {"observations", "descriptor"},
		{"runs", "projection"}, {"runs", "initial"}, {"terminal_obligations", "outcome"}, {"admissions", "descriptor"},
		{"admissions", "result"}, {"adapter_attempts", "descriptor"}, {"adapter_results", "descriptor"},
		{"attempts", "descriptor"}, {"attempts", "result"}, {"programs", "bytes"}, {"settlements", "descriptor"},
		{"list_items", "item"}, {"list_items", "chain"}, {"list_refs", "doc"}, {"list_refs", "chain"},
	} {
		var n sql.NullInt64
		if err := db.QueryRow(fmt.Sprintf("SELECT sum(length(%s)) FROM %s", col[1], col[0])).Scan(&n); err == nil {
			r.Columns[col[0]+"."+col[1]] = n.Int64
		}
	}
	// The admission log's own rows, whatever its columns are.
	var logBytes sql.NullInt64
	if err := db.QueryRow("SELECT sum(length(CAST(admission_log.rowid AS BLOB))) FROM admission_log").Scan(&logBytes); err == nil {
		var cols []string
		rows, _ := db.Query("SELECT name FROM pragma_table_info('admission_log')")
		for rows.Next() {
			var name string
			rows.Scan(&name)
			cols = append(cols, "coalesce(length("+name+"),0)")
		}
		rows.Close()
		var total sql.NullInt64
		db.QueryRow("SELECT sum(" + strings.Join(cols, "+") + ") FROM admission_log").Scan(&total)
		r.Columns["admission_log.*"] = total.Int64
	}
	var pages, pageSize int64
	db.QueryRow("PRAGMA page_count").Scan(&pages)
	db.QueryRow("PRAGMA page_size").Scan(&pageSize)
	r.FileBytes = pages * pageSize
	// In a list-segment store the history columns hold skeletons; the
	// segment tables hold their lists.
	r.HistoryBytes = r.Columns["history.successor"] + r.Columns["history.intents"] + r.Columns["list_items.item"] + r.Columns["list_items.chain"]

	var last []byte
	var lastSeq int64
	if err := db.QueryRow("SELECT sequence,successor FROM history ORDER BY sequence DESC LIMIT 1").Scan(&lastSeq, &last); err != nil {
		t.Fatal(err)
	}
	if *studySeg {
		// The history column holds a skeleton here; the run's current
		// projection is kept whole and equals the last successor.
		if err := db.QueryRow("SELECT projection FROM runs LIMIT 1").Scan(&last); err != nil {
			t.Fatal(err)
		}
	}
	r.FinalProjection = int64(len(last))
	var generic struct {
		Data   map[string]schema.Value
		Status string
	}
	if err := json.Unmarshal(last, &generic); err != nil {
		t.Fatal(err)
	}
	r.Status = generic.Status
	tr, _ := json.Marshal(generic.Data["transcript"])
	r.TranscriptBytes = int64(len(tr))
	rows, _ := generic.Data["transcript"].Records()
	r.TranscriptRows = len(rows)
	if r.TranscriptBytes > 0 {
		r.Amplification = float64(r.FileBytes) / float64(r.TranscriptBytes)
	}
	r.HistoryReadMidMs = timeHistoryRead(t, db, lastSeq/2)
	r.HistoryReadLastMs = timeHistoryRead(t, db, lastSeq)
	const reps = 20
	t0 = time.Now()
	for i := 0; i < reps; i++ {
		json.Marshal(generic)
	}
	r.SerializeLastUs = float64(time.Since(t0).Microseconds()) / reps
	t0 = time.Now()
	for i := 0; i < reps; i++ {
		sha256.Sum256(last)
	}
	r.HashLastUs = float64(time.Since(t0).Nanoseconds()) / reps / 1000
	return r
}

func timeHistoryRead(t *testing.T, db *sql.DB, seq int64) float64 {
	const reps = 10
	t0 := time.Now()
	for i := 0; i < reps; i++ {
		var b []byte
		if err := db.QueryRow("SELECT successor FROM history WHERE sequence=?", seq).Scan(&b); err != nil {
			t.Fatal(err)
		}
		var v struct{ Data map[string]schema.Value }
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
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
