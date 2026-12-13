package executor

// Ported from alan-research internal/executor/admission_e6_export_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

// Phase 2E Task 5 (E6): export every store that an admission-log test hands
// to Replay, with Replay's verdict, so that the independent checker
// (tools/check_admission_log.py in this repository) can be compared
// with Replay on the same bytes. Export is off unless ALAN_E6_EXPORT names a
// directory. This file only copies stores; it computes nothing.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
)

var e6Mu sync.Mutex
var e6Count = map[string]int{}
var e6Name = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// replayE6 is Replay with the E6 export hook.
func replayE6(t *testing.T, path string) (ReplayReport, error) {
	t.Helper()
	r, err := Replay(t.Context(), path, DefaultLimits())
	dir := os.Getenv("ALAN_E6_EXPORT")
	if dir == "" {
		return r, err
	}
	e6Mu.Lock()
	base := e6Name.ReplaceAllString(t.Name(), "_")
	e6Count[base]++
	name := fmt.Sprintf("%s.%d", base, e6Count[base])
	e6Mu.Unlock()
	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	copyStoreFiles(t, path, filepath.Join(dir, name+".sqlite"))
	verdict := map[string]any{"test": t.Name(), "accepted": err == nil}
	if err != nil {
		verdict["error"] = err.Error()
		verdict["corrupt"] = errors.Is(err, ErrCorrupt)
		verdict["version"] = errors.Is(err, ErrVersion)
	} else if r.AdmissionLog != nil {
		verdict["length"] = r.AdmissionLog.Length
		verdict["migration_boundary"] = r.AdmissionLog.MigrationBoundary
	}
	raw, jerr := json.MarshalIndent(verdict, "", "  ")
	if jerr != nil {
		t.Fatal(jerr)
	}
	if werr := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); werr != nil {
		t.Fatal(werr)
	}
	return r, err
}
