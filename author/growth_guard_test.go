package author_test

import (
	"fmt"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// Growth-ratio guards for audit findings CX-20261201-2 (series Execute grows
// about quadratically in positions) and CX-20261201-3 (the runner rescans the
// store on each loop iteration). They count Go heap allocations, which are
// deterministic for a fixed workload, instead of wall time, so the bound does
// not depend on CI hardware. Each guard runs one workload at size n and 2n and
// fails if the allocation ratio exceeds a stated bound. The bounds and the
// ratios measured when they were set are in docs/performance.md.

// allocations returns the number of heap allocations made by f. It runs a GC
// first so finalizers and sweeping from earlier work are not charged to f.
func allocations(f func()) uint64 {
	var before, after goruntime.MemStats
	goruntime.GC()
	goruntime.ReadMemStats(&before)
	f()
	goruntime.ReadMemStats(&after)
	return after.Mallocs - before.Mallocs
}

func growthRatio(t *testing.T, name string, n int, bound float64, measure func(t *testing.T, n int) uint64) {
	t.Helper()
	small, large := measure(t, n), measure(t, 2*n)
	ratio := float64(large) / float64(small)
	t.Logf("%s: allocations n=%d: %d, n=%d: %d, ratio %.2f (bound %.2f)", name, n, small, 2*n, large, ratio, bound)
	if ratio > bound {
		t.Fatalf("%s: allocation growth ratio %.2f from n=%d to n=%d exceeds the bound %.2f in docs/performance.md", name, ratio, n, 2*n, bound)
	}
}

// executeSeries approves and runs every position of an n-position series, as
// the series evidence module's BenchmarkSeriesRuntime/Execute does. Only the
// execution window is measured, not Create.
func executeSeries(t *testing.T, n int) uint64 {
	s, err := author.BoundedSeries(seriesDefinition(), seriesOptions(n))
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Provision()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "series.db")
	owner, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	meter := new(seriesMeter)
	opts := runtime.RunOptions{MaxSteps: 16*n + 32, MaxDispatch: n + 8, MaxInFlight: 1, Adapters: map[string]effects.Adapter{"meter": meter}}
	got := allocations(func() {
		for i := 1; i <= n; i++ {
			if i > 1 {
				cut, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
				if err != nil {
					t.Fatal(err)
				}
				id, _ := s.Run(i)
				basis, err := cut.ContinuationBasis(id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = owner.ApproveContinuation(t.Context(), basis, "observe again"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := owner.Run(t.Context(), opts); err != nil {
				t.Fatal(err)
			}
		}
	})
	if meter.calls != n {
		t.Fatalf("adapter entries %d, want %d", meter.calls, n)
	}
	return got
}

// runIndependent runs n independent local runs of a few steps each to
// completion in one Run call. Total work is n runs times a per-step cost, so a
// per-step cost that rescans the store shows up as a ratio near 4 per
// doubling instead of 2.
func runIndependent(t *testing.T, n int) uint64 {
	local, err := author.Compile(author.Definition{Name: "local", Steps: []author.Step{
		author.Set("a", author.Integer(1)), author.Set("b", author.Integer(2)), author.Set("c", author.Integer(3)), author.Success()}})
	if err != nil {
		t.Fatal(err)
	}
	app := author.Application{}
	for i := range n {
		app[fmt.Sprintf("local-%03d", i)] = author.Instance{Artifact: local}
	}
	p, err := app.Provision()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "independent.db")
	owner, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	var report runtime.RunReport
	got := allocations(func() {
		report, err = owner.Run(t.Context(), runtime.RunOptions{MaxSteps: 8*n + 8, MaxDispatch: 1, MaxInFlight: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Quiescent || len(report.OpenRuns) != 0 || report.Steps < 4*n {
		t.Fatalf("independent runs did not finish: %+v", report)
	}
	return got
}

func TestExecutionGrowthRatio(t *testing.T) {
	if testing.Short() {
		t.Skip("growth-ratio guard runs a few seconds of store work")
	}
	t.Run("series-execute", func(t *testing.T) {
		growthRatio(t, "series Execute (CX-20261201-2)", 16, seriesExecuteBound, executeSeries)
	})
	t.Run("runner-rescan", func(t *testing.T) {
		growthRatio(t, "runner over independent runs (CX-20261201-3)", 32, runnerRescanBound, runIndependent)
	})
}

// Bounds on the n to 2n allocation ratio. Measured when set (2026-12-12, alan
// 6c6c775, go1.27.5 linux/amd64): series Execute 16 to 32 = 3.31, runner over
// independent runs 32 to 64 = 2.36. Each bound leaves about 20-25% headroom and
// stays below the next growth order (4 for a quadratic per-step cost, 8 for
// a cubic Execute). Raise a bound only with a measured reason in
// docs/performance.md.
const (
	seriesExecuteBound = 4.0
	runnerRescanBound  = 3.0
)
