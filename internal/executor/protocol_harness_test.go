package executor

// Protocol conformance harness: runs the pinned alan-protocol conformance
// vectors (conformance/alan-protocol/) against this runtime and records a
// verdict for each one in conformance/results/. See
// docs/protocol-conformance.md#go-harness.
//
// The vectors are normative and were derived from the protocol specification,
// never from Go. This file only maps each protocol operation onto the nearest
// Go entry point and compares what Go does with what the vector expects. A
// failing vector is a finding about Go (or about this mapping), not a reason
// to change the vector.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var updateProtocolResults = flag.Bool("update-protocol-results", false, "rewrite conformance/results/go-<version>.json from this run")

const protocolRoot = "../../conformance/alan-protocol/v0.1.1"
const protocolResults = "../../conformance/results/go-0.1.1.json"

// pVerdict is one vector's outcome on Go.
type pVerdict struct {
	Vector  string   `json:"vector"`
	Verdict string   `json:"verdict"` // pass, fail or unsupported
	Step    *int     `json:"step,omitempty"`
	Detail  string   `json:"detail,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

type pResults struct {
	Notice         string         `json:"notice"`
	Protocol       string         `json:"protocol_version"`
	ProtocolCommit string         `json:"protocol_commit"`
	SpecSHA256     string         `json:"spec_sha256"`
	Summary        map[string]int `json:"summary"`
	Vectors        []pVerdict     `json:"vectors"`
}

type pPin struct {
	Commit          string            `json:"commit"`
	ProtocolVersion string            `json:"protocol_version"`
	SpecSHA256      string            `json:"spec_sha256"`
	Files           map[string]string `json:"files"`
}

func TestProtocolConformance(t *testing.T) {
	if os.Getenv(pChildEnv) != "" {
		return // a crash child runs TestProtocolConformanceChild instead
	}
	raw, err := os.ReadFile(filepath.Join(protocolRoot, "PIN.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pin pPin
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, want := range pin.Files {
		b, err := os.ReadFile(filepath.Join(protocolRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != want {
			t.Fatalf("%s does not match PIN.json: the vendored vectors were edited", name)
		}
		names = append(names, name)
	}
	if found, _ := filepath.Glob(filepath.Join(protocolRoot, "vectors", "*", "*.json")); len(found) != len(names) {
		t.Fatalf("PIN.json lists %d vectors, the directory holds %d", len(names), len(found))
	}
	sort.Strings(names)
	results := pResults{
		Notice:         "Verdicts of the Go runtime on the pinned alan-protocol conformance vectors, recomputed by TestProtocolConformance. A fail or unsupported verdict is a known gap in Go or in the harness mapping, never a change to the protocol.",
		Protocol:       pin.ProtocolVersion,
		ProtocolCommit: pin.Commit,
		SpecSHA256:     pin.SpecSHA256,
		Summary:        map[string]int{"pass": 0, "fail": 0, "unsupported": 0},
	}
	for _, name := range names {
		if strings.HasPrefix(name, "vectors/encoding/") {
			continue // no store: internal/protocol runs these
		}
		v := loadProtocolVector(t, filepath.Join(protocolRoot, name))
		var verdict pVerdict
		t.Run(v.ID, func(t *testing.T) {
			verdict = runProtocolVector(t, v)
			t.Logf("%s: %s %s", v.ID, verdict.Verdict, verdict.Detail)
		})
		results.Summary[verdict.Verdict]++
		results.Vectors = append(results.Vectors, verdict)
	}
	got, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateProtocolResults {
		if err := os.MkdirAll(filepath.Dir(protocolResults), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(protocolResults, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(protocolResults)
	if err != nil {
		t.Fatalf("%v (run with -args -update-protocol-results to create it)", err)
	}
	if string(want) != string(got) {
		t.Fatalf("protocol verdicts changed; review the difference and regenerate with\n  go test ./internal/executor -run TestProtocolConformance -args -update-protocol-results\n%s", pDiffVerdicts(want, got))
	}
}

func pDiffVerdicts(want, got []byte) string {
	var w, g pResults
	_ = json.Unmarshal(want, &w)
	_ = json.Unmarshal(got, &g)
	old := map[string]pVerdict{}
	for _, v := range w.Vectors {
		old[v.Vector] = v
	}
	var b strings.Builder
	for _, v := range g.Vectors {
		o, ok := old[v.Vector]
		if !ok {
			fmt.Fprintf(&b, "  new %s: %s %s\n", v.Vector, v.Verdict, v.Detail)
			continue
		}
		if o.Verdict != v.Verdict || o.Detail != v.Detail {
			fmt.Fprintf(&b, "  %s: %s -> %s %s\n", v.Vector, o.Verdict, v.Verdict, v.Detail)
		}
		delete(old, v.Vector)
	}
	for name := range old {
		fmt.Fprintf(&b, "  removed %s\n", name)
	}
	return b.String()
}
