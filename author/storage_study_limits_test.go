//go:build storagestudy

package author_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"

	"github.com/Bourne-Intelligence-Group/alan/author"
)

// TestStorageStudyAdmissible prints the largest Turns the ToolLoop accepts for
// each per-turn result size used by the study.
func TestStorageStudyAdmissible(t *testing.T) {
	for _, m := range []int{64, 128, 1024, 10240, 102400} {
		hi := 0
		for n := 1; n <= 10000; n++ {
			if _, err := author.ToolLoop(studyOptions(studyCase{Kind: "fixed", Turns: n, Bytes: m})); err != nil {
				break
			}
			hi = n
		}
		t.Logf("result bytes %6d: max admissible Turns %d", m, hi)
	}
}

var studySmall = flag.String("study.small", "", "a small tmpfs mount point for the disk-exhaustion case (remounted larger by the test)")

// TestStorageStudyDiskFull runs a ToolLoop on a filesystem too small for its
// history, then enlarges the filesystem and resumes. It records what the
// runtime does when an ordinary commit cannot be written.
func TestStorageStudyDiskFull(t *testing.T) {
	if *studySmall == "" {
		t.Skip("set -study.small")
	}
	ctx := context.Background()
	c := studyCase{Kind: "fixed", Turns: 40, Bytes: 1024}
	o := studyOptions(c)
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	artifact, _ := author.Compile(d)
	p, _ := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("measure the store")}}}.Provision()
	var script []alantest.Proposal
	for i := 0; i < c.Turns-1; i++ {
		script = append(script, alantest.Proposal{Tool: "fetch", Text: studyText(i, 32), Args: map[string]schema.Value{"key": schema.Text(fmt.Sprintf("k%d", i))}})
	}
	script = append(script, alantest.Finish("done"))
	executed := map[string]int{}
	var mu sync.Mutex
	adapters := func() map[string]effects.Adapter {
		var calls atomic.Int64
		fn := func(_ context.Context, req effects.Request) (map[string]schema.Value, error) {
			mu.Lock()
			executed[req.Key]++
			mu.Unlock()
			turn := int(calls.Add(1)) - 1
			return map[string]schema.Value{"text": schema.Text(studyText(1000+turn, c.Bytes))}, nil
		}
		return map[string]effects.Adapter{"model": alantest.Model(script...), "tools": effects.Func("study/tools/v1", map[string]effects.ToolFunc{"fetch": fn})}
	}
	limits := runtime.DefaultLimits()
	// Reference: the same run on an ordinary filesystem.
	refPath := filepath.Join(t.TempDir(), "ref.sqlite")
	ref, err := runtime.Create(ctx, refPath, p, limits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ref.Run(ctx, runtime.RunOptions{Adapters: adapters(), MaxSteps: 100000, MaxDispatch: 100000}); err != nil {
		t.Fatal(err)
	}
	ref.Close()
	refSnap, _ := runtime.InspectExecution(ctx, refPath, limits)
	refRun, _ := refSnap.Run(runtime.RunID{Subject: "agent", Generation: 1})

	exec.Command("mount", "-o", "remount,size=3m", *studySmall).Run()
	path := filepath.Join(*studySmall, "agent.sqlite")
	os.Remove(path)
	os.Remove(path + "-wal")
	os.Remove(path + "-shm")
	executed = map[string]int{}
	ad := adapters()
	store, err := runtime.Create(ctx, path, p, limits)
	if err != nil {
		t.Fatal(err)
	}
	var runErr error
	for {
		progress, err := store.RunProgress(ctx, runtime.RunOptions{Adapters: ad, MaxSteps: 1, MaxDispatch: 1})
		if err != nil && !errors.Is(err, runtime.ErrLimit) {
			runErr = err
			break
		}
		if err == nil && progress.Quiescent {
			break
		}
	}
	t.Logf("run on full disk stopped with: %v", runErr)
	cerr := store.Close()
	t.Logf("close: %v", cerr)
	if _, err := runtime.Replay(ctx, path, limits); err != nil {
		t.Logf("replay on full disk: %v", err)
	} else {
		t.Logf("replay on full disk: accepted")
	}
	if s, err := runtime.Open(ctx, path, limits); err != nil {
		t.Logf("open on full disk: %v", err)
	} else {
		t.Logf("open on full disk: ok")
		s.Close()
	}
	snap, err := runtime.InspectExecution(ctx, path, limits)
	if err == nil {
		r, _ := snap.Run(runtime.RunID{Subject: "agent", Generation: 1})
		t.Logf("state on full disk: status=%s pc=%d", r.Projection.Status, r.Projection.PC)
	} else {
		t.Logf("inspect on full disk: %v", err)
	}
	if out, err := exec.Command("mount", "-o", "remount,size=256m", *studySmall).CombinedOutput(); err != nil {
		t.Fatalf("remount: %v %s", err, out)
	}
	store, err = runtime.Open(ctx, path, limits)
	if err != nil {
		t.Fatalf("open after enlarging: %v", err)
	}
	if _, err := store.Run(ctx, runtime.RunOptions{Adapters: ad, MaxSteps: 100000, MaxDispatch: 100000}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	store.Close()
	if _, err := runtime.Replay(ctx, path, limits); err != nil {
		t.Fatalf("replay after resume: %v", err)
	}
	snap, _ = runtime.InspectExecution(ctx, path, limits)
	r, _ := snap.Run(runtime.RunID{Subject: "agent", Generation: 1})
	a, _ := json.Marshal(r.Projection)
	b, _ := json.Marshal(refRun.Projection)
	if string(a) != string(b) {
		t.Fatalf("resumed projection differs from the reference run")
	}
	for k, n := range executed {
		if n > 1 {
			t.Errorf("adapter call %s executed %d times", k, n)
		}
	}
	t.Logf("resumed to %s; final projection equals the reference; %d adapter calls, none repeated", r.Projection.Status, len(executed))
}
