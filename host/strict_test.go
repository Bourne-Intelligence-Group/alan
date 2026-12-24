package host_test

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

func TestStrictRun(t *testing.T) {
	for _, c := range []struct {
		name, disposition string
		admit             bool
		args              []string
		want              error
		status            int
	}{
		{"succeeded", "validated", true, nil, nil, 0},
		{"failed", "no_such_job", true, nil, host.ErrFailed, host.ExitFailed},
		{"unresolved", "unknown", true, nil, host.ErrUnresolved, host.ExitUnresolved},
		{"waiting for input", "validated", false, nil, host.ErrIncomplete, host.ExitIncomplete},
		{"missing adapter", "validated", true, []string{"--offline"}, host.ErrIncomplete, host.ExitIncomplete},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testApp(t, &doubler{disposition: c.disposition})
			a.Events = new(bytes.Buffer)
			var outputs []string
			for _, flags := range [][]string{nil, {"--strict"}, {"--strict", "--events", "text"}, {"--events=json", "--strict"}} {
				store := filepath.Join(t.TempDir(), "s.sqlite")
				execute(t, a, "init", store)
				if c.admit {
					execute(t, a, "admit", store, "x")
				}
				var out bytes.Buffer
				err := a.Execute(t.Context(), append(append(append([]string{"run"}, flags...), store), c.args...), &out)
				want, status := c.want, c.status
				if flags == nil { // an ordinary run reports success as before
					want, status = nil, 0
				}
				if !errors.Is(err, want) || want == nil && err != nil || host.ExitStatus(err) != status {
					t.Errorf("%v: got %v (status %d), want %v (%d)", flags, err, host.ExitStatus(err), want, status)
				}
				outputs = append(outputs, out.String())
			}
			for _, out := range outputs[1:] {
				if out != outputs[0] {
					t.Errorf("--strict changed the output: %q, was %q", out, outputs[0])
				}
			}
		})
	}
	a := testApp(t, &doubler{})
	a.Options.RequireAdapters = true
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	execute(t, a, "admit", store, "x")
	if err := a.Execute(t.Context(), []string{"run", "--strict", store, "--offline"}, new(bytes.Buffer)); !errors.Is(err, host.ErrIncomplete) {
		t.Errorf("RequireAdapters: %v", err)
	}
	for _, args := range [][]string{{"run", "--strict"}, {"run", "--strict", "--strict", "s"}} {
		if err := a.Execute(t.Context(), args, new(bytes.Buffer)); !errors.Is(err, host.ErrUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := a.Execute(t.Context(), []string{"run", "--strict", filepath.Join(t.TempDir(), "missing.sqlite")}, new(bytes.Buffer)); err == nil || host.ExitStatus(err) != 1 {
		t.Errorf("missing store: %v", err)
	}
}

func TestOutcome(t *testing.T) {
	run := func(subject string, generation int64, status, origin string) *runtime.ExecutionRun {
		r := &runtime.ExecutionRun{ID: runtime.RunID{Subject: subject, Generation: generation}}
		r.Projection.Status, r.OriginOperationID = status, origin
		return r
	}
	late := &runtime.ExecutionEffect{State: runtime.EffectReservedUnknown, Consequence: runtime.ConsequenceUnresolved, TimedOut: true}
	unknown := &runtime.ExecutionEffect{State: runtime.EffectReservedUnknown, Consequence: runtime.ConsequenceUnresolved}
	for _, c := range []struct {
		name    string
		runs    []*runtime.ExecutionRun
		effects []*runtime.ExecutionEffect
		want    error
	}{
		{"empty store", nil, nil, nil},
		{"retried worker", []*runtime.ExecutionRun{run("w", 1, "failed", ""), run("w", 2, "succeeded", "")}, nil, nil},
		{"retry failed too", []*runtime.ExecutionRun{run("w", 1, "failed", ""), run("w", 2, "failed", "")}, nil, host.ErrFailed},
		{"cancelled", []*runtime.ExecutionRun{run("w", 1, "cancelled", "")}, nil, host.ErrFailed},
		{"failed sub-agent, handled", []*runtime.ExecutionRun{run("lead", 1, "succeeded", ""), run("sub", 1, "failed", "op")}, nil, nil},
		{"success beside an unresolved call", []*runtime.ExecutionRun{run("w", 1, "succeeded", "")}, []*runtime.ExecutionEffect{unknown}, host.ErrUnresolved},
		{"success after a call timed out", []*runtime.ExecutionRun{run("w", 1, "succeeded", "")}, []*runtime.ExecutionEffect{late}, host.ErrUnresolved},
		{"success after a call was withdrawn", []*runtime.ExecutionRun{run("w", 1, "succeeded", "")}, []*runtime.ExecutionEffect{{State: runtime.EffectWithdrawn}}, nil},
		{"unresolved comes before failed", []*runtime.ExecutionRun{run("w", 1, "failed", "")}, []*runtime.ExecutionEffect{unknown}, host.ErrUnresolved},
		{"failed comes before open", []*runtime.ExecutionRun{run("a", 1, "open", ""), run("b", 1, "failed", "")}, nil, host.ErrFailed},
		{"never sent", []*runtime.ExecutionRun{run("w", 1, "succeeded", "")}, []*runtime.ExecutionEffect{{State: runtime.EffectCommitted}}, host.ErrIncomplete},
	} {
		err := host.Outcome(&runtime.ExecutionSnapshot{Runs: c.runs, Effects: c.effects})
		if !errors.Is(err, c.want) || c.want == nil && err != nil {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	err := host.Outcome(&runtime.ExecutionSnapshot{Runs: []*runtime.ExecutionRun{run("a", 1, "open", ""), run("b", 1, "failed", "")}})
	if !strings.Contains(err.Error(), "failed runs=1 open runs=1") {
		t.Errorf("message: %v", err)
	}
}
