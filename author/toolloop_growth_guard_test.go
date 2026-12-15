package author_test

import (
	"context"
	"fmt"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// toolLoopRun runs a ToolLoop of n turns, each tool result 128 bytes, to the
// end in one Store.Run and returns the Go heap bytes allocated by that Run.
// Allocated bytes, not allocation counts, are measured: the CX-20261215-1
// costs are bytes decoded and copied, which a count does not see.
func toolLoopRun(t *testing.T, n int) uint64 {
	t.Helper()
	tools := map[string]author.Tool{"fetch": {Capability: "tools", Input: schema.Record{"key": str(16)}, Output: schema.Record{"text": str(128)}}}
	d, err := author.ToolLoop(author.ToolLoopOptions{Name: "guard", Turns: n, Instructions: "Read every key.", ModelCapability: "model", TaskBytes: 32, AnswerBytes: 32, TextBytes: 128, Tools: tools})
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
	var script []alantest.Proposal
	for i := 0; i < n-1; i++ {
		script = append(script, alantest.Proposal{Tool: "fetch", Text: fmt.Sprintf("turn %d", i), Args: map[string]schema.Value{"key": schema.Text(fmt.Sprintf("k%d", i))}})
	}
	script = append(script, alantest.Finish("done"))
	fetch := func(_ context.Context, req effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"text": schema.Text(strings.Repeat("r", 128))}, nil
	}
	adapters := map[string]effects.Adapter{"model": alantest.Model(script...), "tools": effects.Func("guard/tools/v1", map[string]effects.ToolFunc{"fetch": fetch})}
	owner, err := runtime.Create(t.Context(), filepath.Join(t.TempDir(), "loop.db"), p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	var before, after goruntime.MemStats
	goruntime.GC()
	goruntime.ReadMemStats(&before)
	report, err := owner.Run(t.Context(), runtime.RunOptions{MaxSteps: 64 * n, MaxDispatch: 4 * n, MaxInFlight: 1, Adapters: adapters})
	goruntime.ReadMemStats(&after)
	if err != nil || !report.Quiescent || len(report.OpenRuns) != 0 {
		t.Fatalf("tool loop did not finish: %+v %v", report, err)
	}
	return after.TotalAlloc - before.TotalAlloc
}

// toolLoopBytesBound bounds the 16 to 32 turn ratio of bytes allocated by
// toolLoopRun. Measured when set (2026-12-15, go1.27.5 linux/amd64): 4.04 with
// the runner's intent-kind cache, 4.69 with the old full intent decode on every
// loop iteration. Full-row history keeps the run itself quadratic (about 4 per
// doubling); the bound catches a return of the cubic rescan.
const toolLoopBytesBound = 4.35

func TestToolLoopGrowthRatio(t *testing.T) {
	if testing.Short() {
		t.Skip("growth-ratio guard runs about 20 seconds of store work")
	}
	growthRatio(t, "tool loop bytes (CX-20261215-1)", 16, toolLoopBytesBound, toolLoopRun)
}
