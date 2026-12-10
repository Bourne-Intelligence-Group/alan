//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

var binaryDir string
var agentBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "alan-research-agent-bin-")
	if err != nil {
		return "", err
	}
	binaryDir = dir
	path := filepath.Join(dir, "research-agent")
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
	if out, err := exec.CommandContext(ctx, "go", append(args, ".")...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("build: %w: %s", err, out)
	}
	return path, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if binaryDir != "" {
		os.RemoveAll(binaryDir)
	}
	os.Exit(code)
}

var script = []map[string]string{
	{"tool": "search", "query": "reading room reopens", "document": "", "body": "", "text": ""},
	{"tool": "read", "query": "", "document": "access", "body": "", "text": ""},
	{"tool": "note", "query": "", "document": "", "body": "Reopens 4 Jan 2027; ramp open.", "text": ""},
	{"tool": "finish", "query": "", "document": "", "body": "", "text": "Reopens Monday 4 January 2027 at 9:00; the ramp is open."},
}

// fixture is a loopback Messages endpoint. It counts contacts per turn and can
// hold one turn's request open until the test releases it.
type fixture struct {
	*httptest.Server
	mu      sync.Mutex
	perTurn map[int]int
	holdOn  int
	held    chan struct{}
	release chan struct{}
}

func newFixture(t *testing.T, holdOn int) *fixture {
	f := &fixture{perTurn: map[int]int{}, holdOn: holdOn, held: make(chan struct{}, 8), release: make(chan struct{})}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		var user struct {
			Transcript []json.RawMessage `json:"transcript"`
		}
		if json.Unmarshal(raw, &req) != nil || len(req.Messages) != 1 || json.Unmarshal([]byte(req.Messages[0].Content), &user) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		turn := len(user.Transcript) / 2
		f.mu.Lock()
		f.perTurn[turn]++
		f.mu.Unlock()
		if turn == f.holdOn {
			f.held <- struct{}{}
			select {
			case <-f.release:
			case <-r.Context().Done():
				return
			}
		}
		proposal, _ := json.Marshal(script[min(turn, len(script)-1)])
		body, _ := json.Marshal(map[string]any{"id": fmt.Sprint("t", turn), "type": "message", "role": "assistant", "model": "fixture",
			"content": []any{map[string]string{"type": "text", "text": string(proposal)}}, "stop_reason": "end_turn", "stop_sequence": nil,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
		w.Write(body)
	}))
	t.Cleanup(func() { close(f.release); f.Close() })
	return f
}

func (f *fixture) contacts(turn int) int { f.mu.Lock(); defer f.mu.Unlock(); return f.perTurn[turn] }
func (f *fixture) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.perTurn {
		n += c
	}
	return n
}

func agentCmd(t *testing.T, env []string, args ...string) *exec.Cmd {
	t.Helper()
	bin, err := agentBinary()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

func runAgent(t *testing.T, args ...string) string {
	t.Helper()
	out, err := agentCmd(t, nil, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

func newStore(t *testing.T) string {
	store := filepath.Join(t.TempDir(), "agent.sqlite")
	runAgent(t, "init", store, "testdata/case.json")
	return store
}

// Each command is a separate process. Replay makes no model contact.
func TestResearchAgentProcesses(t *testing.T) {
	f := newFixture(t, -1)
	store := newStore(t)
	runAgent(t, "run", store, "--endpoint", f.URL+"/v1/messages")
	status := runAgent(t, "status", store)
	if !strings.Contains(status, "status: succeeded") || !strings.Contains(status, "answer: Reopens Monday 4 January 2027") {
		t.Fatalf("status:\n%s", status)
	}
	if f.total() != 4 {
		t.Fatalf("model contacts %v", f.perTurn)
	}
	if out := runAgent(t, "replay", store); !strings.Contains(out, "no calls made") || f.total() != 4 {
		t.Fatalf("replay %s contacts %d", out, f.total())
	}
	notes, err := os.ReadFile(store + ".notes")
	if err != nil || strings.Count(string(notes), "\n") != 1 {
		t.Fatalf("notes %q %v", notes, err)
	}
}

// SIGKILL while the model is answering turn 1. The model call was sent and has
// no result, so it is unknown. A new owner does not send it again, and the loop
// cannot continue: the agent reports the unresolved call.
func TestResearchAgentKilledDuringModelCall(t *testing.T) {
	f := newFixture(t, 1)
	store := newStore(t)
	cmd := agentCmd(t, nil, "run", store, "--endpoint", f.URL+"/v1/messages")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.held:
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		t.Fatal("turn 1 never reached the model")
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	runAgent(t, "run", store, "--endpoint", f.URL+"/v1/messages")
	status := runAgent(t, "status", store)
	if f.contacts(0) != 1 || f.contacts(1) != 1 || f.total() != 2 {
		t.Fatalf("contacts %v", f.perTurn)
	}
	if !strings.Contains(status, "status: open") || !strings.Contains(status, "unresolved: propose call") {
		t.Fatalf("status:\n%s", status)
	}
	runAgent(t, "replay", store)
}

// The process dies after the notebook write and before its result is retained.
// The note exists; the store records the call as unresolved; a new owner does
// not write it again and does not ask the model again.
func TestResearchAgentDiesAfterNoteWrite(t *testing.T) {
	f := newFixture(t, -1)
	store := newStore(t)
	out, err := agentCmd(t, []string{"RESEARCH_AGENT_EXIT_AFTER_NOTE=1"}, "run", store, "--endpoint", f.URL+"/v1/messages").CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 {
		t.Fatalf("expected exit 3, got %v\n%s", err, out)
	}
	runAgent(t, "run", store, "--endpoint", f.URL+"/v1/messages")
	status := runAgent(t, "status", store)
	notes, _ := os.ReadFile(store + ".notes")
	if strings.Count(string(notes), "\n") != 1 || f.total() != 3 {
		t.Fatalf("notes %q contacts %v", notes, f.perTurn)
	}
	if !strings.Contains(status, "status: open") || !strings.Contains(status, "unresolved: note call") {
		t.Fatalf("status:\n%s", status)
	}
}
