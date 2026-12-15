package author_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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
	p.ListSegments = segments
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
	report, err := owner.Run(t.Context(), runtime.RunOptions{MaxSteps: 64 * n, MaxDispatch: 4 * n, MaxInFlight: 1, Adapters: adapters})
	if err != nil || !report.Quiescent || len(report.OpenRuns) != 0 {
		t.Fatalf("tool loop did not finish: %+v %v", report, err)
	}
	if err = owner.Close(); err != nil {
		t.Fatal(err)
	}
	return path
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

func TestListSegmentsToolLoopMatchesLogFormat(t *testing.T) {
	const n = 6
	logged, segmented := segmentLoop(t, n, 64, false), segmentLoop(t, n, 64, true)
	if got := storeFormat(t, logged); got != 110 {
		t.Fatalf("log store format %d", got)
	}
	if got := storeFormat(t, segmented); got != 126 {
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
			t.Errorf("table %s differs between 110 and 126", name)
		}
	}
	if !reflect.DeepEqual(a, b) {
		t.FailNow()
	}
	rawA, rawB := storedHistoryBytes(t, logged), storedHistoryBytes(t, segmented)
	t.Logf("stored history+intents+attempts bytes: 110 %d, 126 %d", rawA, rawB)
	if rawB >= rawA/2 {
		t.Fatalf("segment store keeps %d bytes against %d", rawB, rawA)
	}
	owner, err := runtime.Open(t.Context(), segmented, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	if got := storeFormat(t, segmented); got != 126 {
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
