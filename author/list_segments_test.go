package author_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
	_ "github.com/mattn/go-sqlite3"
)

// segmentLoop runs an n-turn ToolLoop to the end in a new store and returns
// the store's path. segments selects the list-segment format.
func segmentLoop(t *testing.T, n, resultBytes int, segments bool) string {
	t.Helper()
	return segmentLoopIn(t, n, resultBytes, segments, 0)
}

// segmentLoopIn is segmentLoop with the run split into Runs of at most
// steps committed reductions, closing and reopening the store between them
// (0 runs it in one go).
func segmentLoopIn(t *testing.T, n, resultBytes int, segments bool, steps int) string {
	t.Helper()
	tools := map[string]author.Tool{"fetch": {Capability: "tools", Input: schema.Record{"key": str(16)}, Output: schema.Record{"text": str(resultBytes)}}}
	d, err := author.ToolLoop(author.ToolLoopOptions{Name: "seg", Turns: n, Instructions: "Read every key.", ModelCapability: "model", TaskBytes: 32, AnswerBytes: 32, TextBytes: resultBytes, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("read")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	p.ListSegments, p.WithoutListSegments = segments, !segments
	var script []alantest.Proposal
	for i := 0; i < n-1; i++ {
		script = append(script, alantest.Proposal{Tool: "fetch", Text: fmt.Sprintf("turn %d", i), Args: map[string]schema.Value{"key": schema.Text(fmt.Sprintf("k%d", i))}})
	}
	script = append(script, alantest.Finish("done"))
	fetch := func(_ context.Context, req effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"text": schema.Text(strings.Repeat("r", resultBytes))}, nil
	}
	adapters := map[string]effects.Adapter{"model": alantest.Model(script...), "tools": effects.Func("seg/tools/v1", map[string]effects.ToolFunc{"fetch": fetch})}
	path := filepath.Join(t.TempDir(), "loop.db")
	owner, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if steps == 0 {
		report, err := owner.Run(t.Context(), runtime.RunOptions{MaxSteps: 64 * n, MaxDispatch: 4 * n, MaxInFlight: 1, Adapters: adapters})
		if err != nil || !report.Quiescent || len(report.OpenRuns) != 0 {
			t.Fatalf("tool loop did not finish: %+v %v", report, err)
		}
		if err = owner.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for round := 0; ; round++ {
		if round > 64*n {
			t.Fatal("tool loop did not finish across restarts")
		}
		report, err := owner.Run(t.Context(), runtime.RunOptions{MaxSteps: steps, MaxDispatch: 4 * n, MaxInFlight: 1, Adapters: adapters})
		if err != nil && !errors.Is(err, runtime.ErrLimit) {
			t.Fatalf("round %d: %v", round, err)
		}
		if err = owner.Close(); err != nil {
			t.Fatal(err)
		}
		if err == nil && report.Quiescent && len(report.OpenRuns) == 0 {
			return path
		}
		if owner, err = runtime.Open(t.Context(), path, runtime.DefaultLimits()); err != nil {
			t.Fatalf("reopen after round %d: %v", round, err)
		}
	}
}

func storeFormat(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err = db.QueryRow("SELECT schema_version FROM metadata").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var hexDigest = regexp.MustCompile(`[0-9a-f]{64}`)

// normalizedTables returns the reconstructed tables Inspect shows, with the
// per-store random namespace and the digests derived from it masked.
func normalizedTables(t *testing.T, path string, names ...string) map[string]string {
	t.Helper()
	snap, err := runtime.Inspect(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range names {
		b, err := json.Marshal(snap.Tables[name])
		if err != nil {
			t.Fatal(err)
		}
		out[name] = hexDigest.ReplaceAllString(string(b), "H")
	}
	return out
}

// TestToolLoopStoreUsesListSegmentsByDefault creates a tool loop's store from
// its provision with no storage options set: since v0.5 that is the
// list-segment form with the admission-order rule (136), so the transcript is stored once.
func TestToolLoopStoreUsesListSegmentsByDefault(t *testing.T) {
	d, err := author.ToolLoop(author.ToolLoopOptions{Name: "plain", Turns: 2, Instructions: "Answer.", ModelCapability: "model", TaskBytes: 32, AnswerBytes: 32, TextBytes: 32,
		Tools: map[string]author.Tool{"fetch": {Capability: "tools", Input: schema.Record{"key": str(16)}, Output: schema.Record{"text": str(32)}}}})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("read")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "plain.db")
	owner, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = owner.Close(); err != nil {
		t.Fatal(err)
	}
	if got := storeFormat(t, path); got != 136 {
		t.Fatalf("default tool-loop store format %d, want 136", got)
	}
}

func TestListSegmentsToolLoopMatchesLogFormat(t *testing.T) {
	const n = 6
	logged, segmented := segmentLoop(t, n, 64, false), segmentLoop(t, n, 64, true)
	if got := storeFormat(t, logged); got != 110 {
		t.Fatalf("log store format %d", got)
	}
	if got := storeFormat(t, segmented); got != 136 {
		t.Fatalf("segment store format %d", got)
	}
	for _, path := range []string{logged, segmented} {
		if _, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
			t.Fatalf("replay %s: %v", path, err)
		}
	}
	tables := []string{"history", "intents", "attempts", "adapter_attempts", "observations", "runs", "terminal_obligations"}
	a, b := normalizedTables(t, logged, tables...), normalizedTables(t, segmented, tables...)
	for _, name := range tables {
		if a[name] != b[name] {
			t.Errorf("table %s differs between 110 and 136", name)
		}
	}
	if !reflect.DeepEqual(a, b) {
		t.FailNow()
	}
	rawA, rawB := storedHistoryBytes(t, logged), storedHistoryBytes(t, segmented)
	t.Logf("stored history+intents+attempts bytes: 110 %d, 136 %d", rawA, rawB)
	if rawB >= rawA/2 {
		t.Fatalf("segment store keeps %d bytes against %d", rawB, rawA)
	}
	owner, err := runtime.Open(t.Context(), segmented, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	if got := storeFormat(t, segmented); got != 136 {
		t.Fatalf("Open changed the format to %d", got)
	}
}

// storedHistoryBytes is the physical size of the columns list segments
// replace, plus the segment tables when present.
func storedHistoryBytes(t *testing.T, path string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var total int64
	for _, q := range []string{
		"SELECT coalesce(sum(length(successor)+length(intents)),0) FROM history",
		"SELECT coalesce(sum(length(descriptor)),0) FROM intents",
		"SELECT coalesce(sum(length(descriptor)),0) FROM attempts",
		"SELECT coalesce(sum(length(descriptor)),0) FROM adapter_attempts",
	} {
		var n int64
		if err = db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		total += n
	}
	var n int64
	if db.QueryRow("SELECT coalesce(sum(length(item)+length(chain)),0) FROM list_items").Scan(&n) == nil {
		total += n
	}
	if db.QueryRow("SELECT coalesce(count(*)*80,0) FROM list_refs").Scan(&n) == nil {
		total += n
	}
	return total
}

// copyStore copies a closed store to a new path.
func copyStore(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path + "-wal"); err == nil {
		t.Fatalf("store %s left a WAL file after Close", path)
	}
	out := filepath.Join(t.TempDir(), "copy.db")
	if err = os.WriteFile(out, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestListSegmentsTamperFailsReplay edits a 136 store's segment tables or
// skeletons out of band; Replay must refuse every edit.
func TestListSegmentsTamperFailsReplay(t *testing.T) {
	base := segmentLoop(t, 4, 32, true)
	firstItem := "(SELECT segment FROM list_items WHERE idx=1 LIMIT 1)"
	cases := map[string][]string{
		"item bytes":     {"UPDATE list_items SET item=CAST(replace(CAST(item AS TEXT),'r','s') AS BLOB) WHERE segment=(SELECT segment FROM list_items WHERE CAST(item AS TEXT) LIKE '%rrrr%' LIMIT 1)"},
		"item chain":     {"UPDATE list_items SET chain=zeroblob(32) WHERE idx=0 AND segment=" + firstItem},
		"item deleted":   {"DELETE FROM list_items WHERE idx=1 AND segment=" + firstItem},
		"segment gone":   {"DELETE FROM list_items WHERE segment=" + firstItem, "DELETE FROM list_segments WHERE segment NOT IN (SELECT segment FROM list_items)"},
		"orphan segment": {"INSERT INTO list_segments SELECT max(segment)+1,subject,generation,name FROM list_segments"},
		"orphan item":    {"INSERT INTO list_items SELECT segment,idx+1,item,chain FROM list_items WHERE segment=" + firstItem + " ORDER BY idx DESC LIMIT 1"},
		"stray item":     {"INSERT INTO list_items VALUES(999999,0,x'00',zeroblob(32))"},
		"ref shorter":    {"UPDATE list_refs SET length=length-1 WHERE (doc,ordinal) IN (SELECT doc,ordinal FROM list_refs WHERE length>1 LIMIT 1)"},
		"ref segment":    {"UPDATE list_refs SET segment=segment+1 WHERE (doc,ordinal) IN (SELECT doc,ordinal FROM list_refs WHERE length>0 LIMIT 1)"},
		"ref chain":      {"UPDATE list_refs SET chain=zeroblob(32) WHERE (doc,ordinal) IN (SELECT doc,ordinal FROM list_refs WHERE length>0 LIMIT 1)"},
		"ref deleted":    {"DELETE FROM list_refs WHERE (doc,ordinal) IN (SELECT doc,ordinal FROM list_refs WHERE length>0 LIMIT 1)"},
		"ref stray":      {"INSERT INTO list_refs SELECT 'stray',ordinal,segment,length,chain FROM list_refs LIMIT 1"},
		"skeleton item":  {`UPDATE history SET successor=CAST(replace(CAST(successor AS TEXT),'"List":[]','"List":[{"Kind":"text","Text":"x"}]') AS BLOB) WHERE sequence=(SELECT max(sequence) FROM history)`},
		"tables dropped": {"DROP TABLE list_refs"},
		"segment owner":  {"UPDATE list_segments SET subject='other' WHERE segment=" + firstItem},
	}
	for name, edits := range cases {
		t.Run(name, func(t *testing.T) {
			path := copyStore(t, base)
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range edits {
				res, err := db.Exec(q)
				if err != nil {
					t.Fatalf("%s: %v", q, err)
				}
				if n, _ := res.RowsAffected(); n == 0 && !strings.HasPrefix(q, "DROP") {
					t.Fatalf("edit changed nothing: %s", q)
				}
			}
			db.Close()
			_, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits())
			if !errors.Is(err, runtime.ErrCorrupt) && !errors.Is(err, runtime.ErrVersion) {
				t.Fatalf("Replay of the edited store: %v", err)
			}
			t.Log(err)
		})
	}
}

// TestListSegmentsRestartMatchesLogFormat closes and reopens a 136 store
// after every committed reduction, so the writer's segment cache starts empty
// each time. Its tables must match a 110 store run on the same schedule
// (reopening raises epochs, so an uninterrupted run is not the reference).
func TestListSegmentsRestartMatchesLogFormat(t *testing.T) {
	const n = 5
	logged, restarted := segmentLoopIn(t, n, 48, false, 1), segmentLoopIn(t, n, 48, true, 1)
	straight := segmentLoop(t, n, 48, true)
	if _, err := runtime.Replay(t.Context(), restarted, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	tables := []string{"history", "intents", "attempts", "adapter_attempts", "observations", "runs", "terminal_obligations"}
	if a, b := normalizedTables(t, logged, tables...), normalizedTables(t, restarted, tables...); !reflect.DeepEqual(a, b) {
		for _, name := range tables {
			if a[name] != b[name] {
				t.Errorf("table %s differs after restarts", name)
			}
		}
	}
	// Restarts must not cost extra segments: each list name has one per run.
	for _, path := range []string{straight, restarted} {
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		var segments, names int
		err = db.QueryRow("SELECT count(*), count(DISTINCT subject||'/'||generation||'/'||name) FROM list_segments").Scan(&segments, &names)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if segments != names {
			t.Errorf("%s: %d segments for %d list names", path, segments, names)
		}
	}
}

// TestListSegmentsKeepEveryResult checks the final history row of a 136
// store still holds every tool result in full: no truncation or eviction.
func TestListSegmentsKeepEveryResult(t *testing.T) {
	const n, size = 6, 200
	path := segmentLoop(t, n, size, true)
	snap, err := runtime.Inspect(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	rows := snap.Tables["history"]
	last := rows[len(rows)-1]
	raw, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), strings.Repeat("r", size)); got < n-1 {
		t.Fatalf("final history row holds %d of %d tool results", got, n-1)
	}
}

func TestListSegmentsNeedTheAdmissionLog(t *testing.T) {
	d, err := author.ToolLoop(author.ToolLoopOptions{Name: "seg", Turns: 2, Instructions: "x", ModelCapability: "model", TaskBytes: 8, AnswerBytes: 8, TextBytes: 8, Tools: map[string]author.Tool{"fetch": {Capability: "tools", Input: schema.Record{"key": str(8)}, Output: schema.Record{"text": str(8)}}}})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("x")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	p.ListSegments, p.WithoutAdmissionLog = true, true
	if _, err = runtime.Create(t.Context(), filepath.Join(t.TempDir(), "x.db"), p, runtime.DefaultLimits()); !errors.Is(err, runtime.ErrVersion) {
		t.Fatalf("ListSegments without the admission log: %v", err)
	}
}

// listSegmentBytesBound bounds the 16 to 32 turn ratio of the bytes a 136
// store keeps for history, intents and attempts (storedHistoryBytes), with
// 128-byte tool results. Measured when set (2026-12-15): 2.04 at 16->32 and
// 2.02 at 32->64 with list segments; 3.84 and 3.91 for the 110 twin.
const listSegmentBytesBound = 2.4

func TestListSegmentsStoredBytesGrowLinearly(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a 32-turn tool loop")
	}
	small := storedHistoryBytes(t, segmentLoop(t, 16, 128, true))
	large := storedHistoryBytes(t, segmentLoop(t, 32, 128, true))
	ratio := float64(large) / float64(small)
	t.Logf("stored bytes 16 turns %d, 32 turns %d, ratio %.2f (bound %.2f)", small, large, ratio, listSegmentBytesBound)
	if ratio > listSegmentBytesBound {
		t.Fatalf("list-segment store grew %.2fx from 16 to 32 turns; bound %.2f", ratio, listSegmentBytesBound)
	}
}
