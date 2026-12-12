package author_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/observe"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

type recorder struct {
	mu     sync.Mutex
	events []observe.Event
}

func (r *recorder) Observe(_ context.Context, e observe.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (f *loopFixture) runObserved(o observe.Observer) runtime.RunReport {
	f.t.Helper()
	s, err := runtime.Open(f.t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		f.t.Fatal(err)
	}
	defer s.Close()
	report, err := s.Run(f.t.Context(), runtime.RunOptions{MaxSteps: 500, MaxDispatch: 50, Adapters: f.adapters(), Observer: o})
	if err != nil {
		f.t.Fatal(err)
	}
	return report
}

// The recorder sees the tool loop as it runs: each model turn and tool call
// starts and finishes with its retained disposition, model calls carry the
// provider's token usage, and the run's summary matches its report.
func TestObserverSeesToolLoop(t *testing.T) {
	f := newLoop(t, researchScript, nil)
	r := &recorder{}
	report := f.runObserved(r)
	ev := r.events
	if len(ev) < 2 || ev[0].Kind != observe.RunStarted || ev[len(ev)-1].Kind != observe.RunFinished {
		t.Fatalf("events %+v", ev)
	}
	last := ev[len(ev)-1]
	if last.Steps != report.Steps || last.Dispatches != report.Dispatches || last.Quiescent != report.Quiescent || last.Err != "" {
		t.Fatalf("summary %+v, report %+v", last, report)
	}
	calls := map[string]int{}
	open := map[string]bool{}
	var steps int64
	for _, e := range ev {
		if e.Time.IsZero() {
			t.Fatalf("event without time %+v", e)
		}
		switch e.Kind {
		case observe.CallStarted:
			if open[e.Operation] || e.Transport != "adapter" || e.Subject != "researcher" {
				t.Fatalf("start %+v", e)
			}
			open[e.Operation] = true
		case observe.CallFinished:
			if !open[e.Operation] || e.Disposition != "validated" || e.Duration <= 0 {
				t.Fatalf("finish %+v", e)
			}
			delete(open, e.Operation)
			calls[e.Capability]++
			if (e.Capability == "model") != (e.Usage != nil) {
				t.Fatalf("usage %+v", e)
			}
			if e.Usage != nil && (e.Usage.InputTokens == nil || *e.Usage.InputTokens != 1) {
				t.Fatalf("usage %+v", e.Usage)
			}
		case observe.StepCommitted:
			if e.Subject != "researcher" || e.Sequence <= steps {
				t.Fatalf("step %+v after %d", e, steps)
			}
			steps = e.Sequence
		}
	}
	if len(open) != 0 || !reflect.DeepEqual(calls, map[string]int{"model": 3, "corpus": 1, "notebook": 1}) {
		t.Fatalf("calls %v, still open %v", calls, open)
	}
	if steps != int64(report.Steps) {
		t.Fatalf("last step %d, report %d", steps, report.Steps)
	}
}

// An observer cannot change what is recorded. Two copies of one store run the
// same script, one with no observer and one whose observer panics on every
// event and sleeps; Inspect reports the same tables for both.
func TestObserverCannotChangeRecords(t *testing.T) {
	quiet := newLoop(t, researchScript, nil)
	noisy := newLoop(t, researchScript, nil)
	// One model server for both copies: its endpoint is part of each prepared
	// request, and the script answers by transcript length, not call count.
	noisy.model = quiet.model
	raw, err := os.ReadFile(quiet.path)
	if err != nil {
		t.Fatal(err)
	}
	noisy.path = filepath.Join(t.TempDir(), "copy.sqlite")
	if err = os.WriteFile(noisy.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	quiet.runObserved(nil)
	noisy.runObserved(observe.Func(func(context.Context, observe.Event) {
		time.Sleep(time.Millisecond)
		panic("observer failure")
	}))
	a, err := runtime.Inspect(t.Context(), quiet.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	b, err := runtime.Inspect(t.Context(), noisy.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	ja, _ := json.Marshal(a.Tables)
	jb, _ := json.Marshal(b.Tables)
	if !bytes.Equal(ja, jb) {
		t.Fatalf("observer changed the store:\n%s\n%s", ja, jb)
	}
	for _, p := range []string{quiet.path, noisy.path} {
		if _, err = runtime.Replay(t.Context(), p, runtime.DefaultLimits()); err != nil {
			t.Fatal(err)
		}
	}
}

// A resumed run that only accounts already-retained work reports it, and a
// finished store's Run emits only its start and end.
func TestObserverOnQuiescentStore(t *testing.T) {
	f := newLoop(t, researchScript, nil)
	f.runObserved(nil)
	r := &recorder{}
	f.runObserved(r)
	if len(r.events) != 2 || r.events[0].Kind != observe.RunStarted || r.events[1].Kind != observe.RunFinished || !r.events[1].Quiescent || r.events[1].Steps != 0 {
		t.Fatalf("events %+v", r.events)
	}
}

func TestSlogObserver(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&buf, nil))
	f := newLoop(t, researchScript, nil)
	f.runObserved(observe.Slog(l))
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var finished map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &finished); err != nil {
		t.Fatal(err)
	}
	if finished["msg"] != "run.finished" || finished["quiescent"] != true {
		t.Fatalf("last line %s", lines[len(lines)-1])
	}
	if !strings.Contains(buf.String(), `"msg":"call.finished","subject":"researcher","generation":1,"operation":`) || !strings.Contains(buf.String(), `"input_tokens":1`) {
		t.Fatalf("log:\n%s", buf.String())
	}
}
