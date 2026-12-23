package executor_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
)

// SIGKILL just before and just after the commit of an upgrade, with a request
// open and a message pending: the upgrade is absent or complete, and either
// way the run goes on.
func TestSIGKILLUpgradeCommit(t *testing.T) {
	version := func(note string) author.Definition {
		return agent(call("h", "e", "q"), let("note", note), hear("x"), await("e", "h", "r"), tell(author.Var("x")))
	}
	if point := os.Getenv("ALAN_UPGRADE_POINT"); point != "" {
		f := startAgent(t, version("old"))
		if err := os.Symlink(f.path, os.Getenv("ALAN_UPGRADE_STORE")); err != nil {
			t.Fatal(err)
		}
		f.step(2)
		f.say("hi")
		ctx := boundary.WithObserver(f.ctx, func(_ context.Context, e boundary.Event) error {
			if e.Boundary == point {
				os.Stdout.WriteString(point + "\n")
				time.Sleep(time.Hour)
			}
			return nil
		})
		_, err := f.s.UpgradeRun(ctx, subjectA, artifact(t, version("new")))
		t.Fatalf("not stopped: %v", err)
	}
	for point, note := range map[string]string{"upgrade.staged": "old", "upgrade.committed": "new"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			link := filepath.Join(dir, "link")
			cmd := exec.Command(os.Args[0], "-test.run=^TestSIGKILLUpgradeCommit$")
			// The child's own temporary directory is inside this test's.
			cmd.Env = append(os.Environ(), "ALAN_UPGRADE_POINT="+point, "ALAN_UPGRADE_STORE="+link, "TMPDIR="+dir)
			pipe, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			watchdog := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
			line, err := bufio.NewReader(pipe).ReadString('\n')
			watchdog.Stop()
			if err != nil || strings.TrimSpace(line) != point {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("child said %q: %v", line, err)
			}
			if err = cmd.Process.Signal(syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if err = cmd.Wait(); err == nil {
				t.Fatal("child exited normally")
			}
			f := &upgraded{T: t, ctx: executor.ProductionFormatsForUpgrades(t.Context()), adapter: &answers{}}
			if f.path, err = os.Readlink(link); err != nil {
				t.Fatal(err)
			}
			if err = f.replay(); err != nil {
				t.Fatal(err)
			}
			if f.s, err = executor.Open(f.ctx, f.path, executor.DefaultLimits()); err != nil {
				t.Fatal(err)
			}
			defer func() { f.s.Close() }()
			if got := f.state().Projection.Data["note"].Text; got != note {
				t.Fatalf("the run holds %q, want %q", got, note)
			}
			f.run()
			if got := f.heard(); !slices.Equal(got, []string{"hi"}) || len(f.adapter.sent) != 1 {
				t.Fatalf("b heard %q, %d calls", got, len(f.adapter.sent))
			}
			f.valid()
		})
	}
}
