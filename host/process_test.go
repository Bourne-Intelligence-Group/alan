//go:build integration

package host_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// These tests run testdata/hostapp as separate processes and stop a run while
// the worker call is in flight.

var hostappDir string
var hostapp = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "alan-hostapp-")
	if err != nil {
		return "", err
	}
	hostappDir = dir
	path := filepath.Join(dir, "hostapp")
	args := []string{"build", "-buildvcs=false", "-o", path}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "-race" && s.Value == "true" {
				args = append(args, "-race")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", append(args, "./testdata/hostapp")...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("build: %w: %s", err, out)
	}
	return path, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if hostappDir != "" {
		os.RemoveAll(hostappDir)
	}
	os.Exit(code)
}

func appCmd(t *testing.T, env []string, args ...string) *exec.Cmd {
	t.Helper()
	bin, err := hostapp()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

func app(t *testing.T, args ...string) string {
	t.Helper()
	out, err := appCmd(t, nil, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

func calls(t *testing.T, store string) int {
	t.Helper()
	raw, err := os.ReadFile(store + ".calls")
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "\n")
}

// startInFlight admits a job and starts a run that blocks inside the worker.
func startInFlight(t *testing.T, env ...string) (store string, cmd *exec.Cmd, output *strings.Builder) {
	t.Helper()
	store = filepath.Join(t.TempDir(), "jobs.sqlite")
	app(t, "init", store)
	app(t, "admit", store, "7")
	cmd = appCmd(t, env, "run", store)
	output = new(strings.Builder)
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(store + ".inflight"); err == nil {
			return store, cmd, output
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			t.Fatalf("worker call never started:\n%s", output)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return -int(ws.Signal())
		}
		return exit.ExitCode()
	}
	if err == nil {
		return 0
	}
	return -1000
}

func checkReplay(t *testing.T, store string) {
	t.Helper()
	if out := app(t, "replay", store); !strings.Contains(out, "no calls made") {
		t.Fatalf("replay: %s", out)
	}
}

// SIGTERM cancels the in-flight call. The worker reports an unknown outcome,
// the process exits 130 after retaining it, and the next run does not call the
// worker again.
func TestSIGTERMDuringCallLeavesItUnresolved(t *testing.T) {
	store, cmd, output := startInFlight(t)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(cmd.Wait()); code != 130 || !strings.Contains(output.String(), "interrupted; retained state is intact") {
		t.Fatalf("exit %d:\n%s", code, output)
	}
	if out := app(t, "run", store); !strings.Contains(out, "dispatched=0 open=1") {
		t.Fatalf("second run: %s", out)
	}
	status := app(t, "status", store)
	if calls(t, store) != 1 || !strings.Contains(status, "worker work: sent with no result retained") {
		t.Fatalf("calls=%d status:\n%s", calls(t, store), status)
	}
	checkReplay(t, store)
}

// SIGTERM while the call is in flight, and the call completes during shutdown.
// Its result is retained before exit and the next run delivers it without
// calling the worker again.
func TestSIGTERMKeepsAResultThatArrivesDuringShutdown(t *testing.T) {
	store, cmd, output := startInFlight(t, "HOSTAPP_FINISH_ON_CANCEL=1")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(cmd.Wait()); code != 130 {
		t.Fatalf("exit %d:\n%s", code, output)
	}
	app(t, "run", store)
	status := app(t, "status", store)
	if calls(t, store) != 1 || status != "worker/1 succeeded\n" {
		t.Fatalf("calls=%d status:\n%s", calls(t, store), status)
	}
	checkReplay(t, store)
}

// kill -9 during the call. Nothing is retained after the reservation, so the
// call is unresolved, and the next run does not call the worker again.
func TestKillDuringCallLeavesItUnresolved(t *testing.T) {
	store, cmd, output := startInFlight(t)
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(cmd.Wait()); code != -int(syscall.SIGKILL) {
		t.Fatalf("exit %d:\n%s", code, output)
	}
	app(t, "run", store)
	status := app(t, "status", store)
	if calls(t, store) != 1 || !strings.Contains(status, "worker/1 open") ||
		!strings.Contains(status, "worker work: sent with no result retained") {
		t.Fatalf("calls=%d status:\n%s", calls(t, store), status)
	}
	checkReplay(t, store)
}

// The same application with no interruption, as separate processes.
func TestProcessesCompleteAJob(t *testing.T) {
	store := filepath.Join(t.TempDir(), "jobs.sqlite")
	app(t, "init", store)
	app(t, "admit", store, "7")
	if err := os.WriteFile(store+".release", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := app(t, "run", store); !strings.Contains(out, "open=0") {
		t.Fatalf("run: %s", out)
	}
	if status := app(t, "status", store); calls(t, store) != 1 || status != "worker/1 succeeded\n" {
		t.Fatalf("calls=%d status:\n%s", calls(t, store), status)
	}
	checkReplay(t, store)
	// Usage errors exit 2.
	if code := exitCode(appCmd(t, nil, "bogus", store).Run()); code != 2 {
		t.Fatalf("usage exit %d", code)
	}
}

// The exit status that a script sees, for an ordinary and a strict run.
func TestRunExitStatus(t *testing.T) {
	status := func(args ...string) int {
		t.Helper()
		cmd := appCmd(t, nil, args...)
		out, err := cmd.CombinedOutput()
		t.Logf("%v: %s", args, out)
		return exitCode(err)
	}
	check := func(state, store string, strict int) {
		t.Helper()
		if got := status("run", store); got != 0 {
			t.Errorf("%s: run exits %d, want 0", state, got)
		}
		if got := status("run", "--strict", store); got != strict {
			t.Errorf("%s: run --strict exits %d, want %d", state, got, strict)
		}
	}
	store := filepath.Join(t.TempDir(), "jobs.sqlite")
	app(t, "init", store)
	check("waiting for a job", store, 5)
	app(t, "admit", store, "7")
	if err := os.WriteFile(store+".release", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("succeeded", store, 0)

	store, cmd, _ := startInFlight(t)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	check("killed during the call", store, 4)

	if got := status("run", "--strict", store+".missing"); got != 1 {
		t.Errorf("missing store: exit %d, want 1", got)
	}
	if got := status("run", "--strict"); got != 2 {
		t.Errorf("no store: exit %d, want 2", got)
	}
}
