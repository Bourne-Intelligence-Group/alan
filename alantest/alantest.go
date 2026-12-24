// Package alantest helps an application test its ALAN agents without a
// network, a model provider or a fixture server.
//
// [Model] is a scripted model for an [author.ToolLoop]: it answers each turn
// with the next proposal from a list. [Run] creates a store in a temporary
// directory, runs it until no work remains and returns its snapshot.
// [CheckRestarts] runs the same agent twice, once straight through and once
// closing and reopening the owner after every committed step, and fails the
// test unless both end the same way, Replay accepts both stores, and no
// adapter call was executed twice. When a tool loop waits for an operator to
// approve a call ([author.Tool].Approval), [Agent].Decide answers for the
// operator.
//
//	func TestAgent(t *testing.T) {
//		snap := alantest.CheckRestarts(t, alantest.Agent{
//			Provision: provision, // the application's runtime.Provision
//			Adapters: func() map[string]effects.Adapter {
//				return map[string]effects.Adapter{
//					"model": alantest.Model(
//						alantest.Call("search", map[string]schema.Value{"query": schema.Text("hours")}),
//						alantest.Finish("Monday at 9:00."),
//					),
//					"corpus": corpus,
//				}
//			},
//		})
//		r, _ := snap.Run(runtime.RunID{Subject: "agent", Generation: 1})
//		if r.Projection.Status != "succeeded" {
//			t.Fatal(r.Projection.Status)
//		}
//	}
//
// Deadlines (author.ReceiveWithin, author.AwaitWithin, author.Sleep) run on a test clock that
// starts at [Start] and moves only when the agent has nothing left to do: it
// then jumps to the next deadline or the next of [Agent].Arrivals, whichever
// comes first, so an agent that waits 48 hours is tested in milliseconds. A
// call takes no time on it: [NoAnswer] and [Agent].Unsent give a call that is
// still open at its deadline.
//
// What CheckRestarts covers: a clean stop of the owner between any two
// commits, followed by a new owner. It does not kill a process while an
// adapter call is in flight; the runtime's own crash tests cover that, and a
// call cut off that way stays unknown rather than being sent again (see the
// package runtime documentation). Both owners live in the test's process: the
// adapters, and anything else the program keeps in memory, survive the restart
// unless [Agent].AdaptersPerOwner rebuilds the adapters. The check assumes
// deterministic adapters: a request answered differently on the second run
// makes the two runs differ.
package alantest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/callhold"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// Agent is what a test runs: a provision, the inputs to admit before the
// first run, and the adapters.
type Agent struct {
	// Provision is passed to runtime.Create.
	Provision runtime.Provision
	// Inputs are admitted, in order, after Create and before the first run.
	Inputs []runtime.Input
	// Arrivals are inputs that arrive later on the test clock, for an agent
	// that waits on time. One that arrives at or after a deadline is too late
	// for it. An arrival that finds its run ended is dropped; any other
	// refusal fails the test.
	Arrivals []Arrival
	// Adapters returns a fresh set of adapters for one store. CheckRestarts
	// calls it once for each of its two stores and keeps the same set across
	// every reopen of that store, so what an adapter keeps in memory survives
	// a restart in the test although it would not in production. Set
	// AdaptersPerOwner to test for that.
	Adapters func() map[string]effects.Adapter
	// Unsent names capabilities whose calls are never sent, as when nothing
	// runs the agent before their deadline. A wait for one with a deadline
	// (author.AwaitWithin, author.Tool.Timeout) withdraws the call.
	Unsent []string
	// AdaptersPerOwner replaces Adapters and rebuilds the adapters at each
	// restart. It is called once for each store, to set up whatever outlives a
	// process, such as a fake provider. The function it returns is called for
	// each owner and builds that owner's adapters from nothing but that. In
	// CheckRestarts the store that is restarted gets new adapters every time it
	// is opened to run, and the other store keeps one set throughout, so an
	// adapter that depends on its own memory makes the two differ. Set
	// Adapters or AdaptersPerOwner, not both.
	AdaptersPerOwner func() (newOwner func() map[string]effects.Adapter)
	// Options are the run options. Adapters in them are ignored. Zero
	// MaxSteps and MaxDispatch mean 10000.
	Options runtime.RunOptions
	// Limits are the store limits. Nil means runtime.DefaultLimits().
	Limits *runtime.Limits
	// Decide answers for the operator when a run waits for approval of a
	// tool call (author.PendingToolCall). Each time the agent has no more
	// work, every pending call gets the decision Decide returns, admitted
	// with author.ToolCall.Decide, and the agent runs again. Nil leaves
	// pending calls waiting.
	Decide func(author.ToolCall) (approved bool, note string)
}

// Arrival is an input that is admitted when the test clock reaches After,
// counted from Start.
type Arrival struct {
	After time.Duration
	Input runtime.Input
}

// Start is where the test clock of every store starts.
var Start = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// timeline is the test clock of one store and the inputs still to arrive.
type timeline struct {
	mu       sync.Mutex
	now      time.Time
	arrivals []Arrival // earliest first
}

func newTimeline(arrivals []Arrival) *timeline {
	l := &timeline{now: Start, arrivals: slices.Clone(arrivals)}
	slices.SortStableFunc(l.arrivals, func(a, b Arrival) int { return cmp.Compare(a.After, b.After) })
	return l
}

func (l *timeline) read() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now.UnixMilli()
}

func (l *timeline) set(t time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.After(l.now) {
		l.now = t
	}
}

// advance moves the clock of the closed, quiescent store at path to its next
// event and reports whether there was one.
func (l *timeline) advance(ctx context.Context, path string, limits runtime.Limits, deadline time.Time) (bool, error) {
	if len(l.arrivals) == 0 || !deadline.IsZero() && deadline.Before(Start.Add(l.arrivals[0].After)) {
		if deadline.IsZero() {
			return false, nil
		}
		l.set(deadline)
		return true, nil
	}
	next := l.arrivals[0]
	l.arrivals = l.arrivals[1:]
	l.set(Start.Add(next.After))
	store, err := runtime.Open(ctx, path, limits)
	if err != nil {
		return false, fmt.Errorf("open: %w", err)
	}
	result, err := store.AdmitInput(ctx, next.Input)
	if err = errors.Join(err, store.Close()); err != nil {
		return false, fmt.Errorf("admit %s: %w", next.Input.TransportID, err)
	}
	if !result.Accepted && result.Reason != "target_closed" && result.Reason != "target_retired" {
		return false, fmt.Errorf("admit %s: refused (%+v)", next.Input.TransportID, result)
	}
	return true, nil
}

// maxRestarts bounds CheckRestarts, so that a program that never quiesces
// fails instead of hanging.
const maxRestarts = 100000

// Run creates a store from a in a temporary directory, admits its inputs,
// runs it until no supported work remains and returns the snapshot. It fails
// the test on any error and when Replay does not accept the store.
func Run(t testing.TB, a Agent) *runtime.ExecutionSnapshot {
	t.Helper()
	snap, _, err := run(t, a, false)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// CheckRestarts runs a twice, each in its own store: once straight through,
// and once closing the owner after every committed step and opening a new
// one. It fails the test unless
//
//   - every run ends with the same projection (status, data and position) in
//     both stores,
//   - both stores hold the same number of operations, and of effects in each
//     state,
//   - Replay accepts both stores, and
//   - no adapter call was executed more than once in either store.
//
// It returns the snapshot of the store that was restarted.
func CheckRestarts(t testing.TB, a Agent) *runtime.ExecutionSnapshot {
	t.Helper()
	straight, steps, err := run(t, a, false)
	if err != nil {
		t.Fatalf("uninterrupted run: %v", err)
	}
	stepped, opens, err := run(t, a, true)
	if err != nil {
		t.Fatalf("run with a restart after every step: %v", err)
	}
	if opens < steps {
		t.Fatalf("restarted run opened the store %d times for %d steps", opens, steps)
	}
	for _, problem := range compare(straight, stepped) {
		t.Error(problem)
	}
	return stepped
}

// run returns the snapshot and, for a straight run, the steps committed, or,
// for a stepped run, the number of owners that opened the store.
func run(t testing.TB, a Agent, step bool) (*runtime.ExecutionSnapshot, int, error) {
	t.Helper()
	if a.Adapters != nil && a.AdaptersPerOwner != nil {
		return nil, 0, errors.New("set Agent.Adapters or Agent.AdaptersPerOwner, not both")
	}
	line := newTimeline(a.Arrivals)
	ctx := storeclock.With(context.Background(), line.read)
	if len(a.Unsent) > 0 {
		ctx = callhold.With(ctx, func(capability string) bool { return slices.Contains(a.Unsent, capability) })
	}
	path := filepath.Join(t.TempDir(), "agent.sqlite")
	limits := runtime.DefaultLimits()
	if a.Limits != nil {
		limits = *a.Limits
	}
	store, err := runtime.Create(ctx, path, a.Provision, limits)
	if err != nil {
		return nil, 0, fmt.Errorf("create: %w", err)
	}
	for _, in := range a.Inputs {
		result, err := store.AdmitInput(ctx, in)
		if err != nil {
			store.Close()
			return nil, 0, fmt.Errorf("admit %s: %w", in.TransportID, err)
		}
		if !result.Accepted {
			store.Close()
			return nil, 0, fmt.Errorf("admit %s: refused (%+v)", in.TransportID, result)
		}
	}
	options := a.Options
	if options.MaxSteps == 0 {
		options.MaxSteps = 10000
	}
	if options.MaxDispatch == 0 {
		options.MaxDispatch = 10000
	}
	counter := &executions{seen: map[string]int{}}
	register := func(adapters map[string]effects.Adapter) {
		options.Adapters = make(map[string]effects.Adapter, len(adapters))
		for name, adapter := range adapters {
			options.Adapters[name] = counted{adapter, counter}
		}
	}
	var newOwner func() map[string]effects.Adapter
	switch {
	case a.AdaptersPerOwner != nil:
		newOwner = a.AdaptersPerOwner()
		register(newOwner())
	case a.Adapters != nil:
		register(a.Adapters())
	default:
		register(nil)
	}
	opens := 1
	if !step {
		opens = 0
		for {
			report, err := store.Run(ctx, options)
			opens += report.Steps
			if cerr := store.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return nil, 0, fmt.Errorf("run: %w", err)
			}
			decided, err := decide(ctx, path, limits, a.Decide)
			if err == nil && !decided {
				decided, err = line.advance(ctx, path, limits, report.NextDeadline)
			}
			if err != nil {
				return nil, opens, err
			}
			if !decided {
				break
			}
			if store, err = runtime.Open(ctx, path, limits); err != nil {
				return nil, opens, fmt.Errorf("open: %w", err)
			}
		}
	} else {
		options.MaxSteps, options.MaxDispatch = 1, 1
		for {
			progress, err := store.RunProgress(ctx, options)
			if cerr := store.Close(); err == nil && cerr != nil {
				return nil, opens, fmt.Errorf("close: %w", cerr)
			}
			if err != nil && !errors.Is(err, runtime.ErrLimit) {
				return nil, opens, fmt.Errorf("run after %d restarts: %w", opens-1, err)
			}
			if err == nil && progress.Quiescent {
				decided, err := decide(ctx, path, limits, a.Decide)
				if err == nil && !decided {
					decided, err = line.advance(ctx, path, limits, progress.NextDeadline)
				}
				if err != nil {
					return nil, opens, err
				}
				if !decided {
					break
				}
			}
			if opens >= maxRestarts {
				return nil, opens, fmt.Errorf("no quiescence after %d restarts", opens)
			}
			if store, err = runtime.Open(ctx, path, limits); err != nil {
				return nil, opens, fmt.Errorf("open after %d restarts: %w", opens, err)
			}
			opens++
			if newOwner != nil {
				register(newOwner())
			}
		}
	}
	if twice := counter.repeated(); len(twice) > 0 {
		return nil, opens, fmt.Errorf("adapter calls executed more than once: %v", twice)
	}
	if _, err = runtime.Replay(ctx, path, limits); err != nil {
		return nil, opens, fmt.Errorf("replay: %w", err)
	}
	snap, err := runtime.InspectExecution(ctx, path, limits)
	if err != nil {
		return nil, opens, fmt.Errorf("inspect: %w", err)
	}
	return snap, opens, nil
}

// decide admits the operator's decision for every tool call a run of the
// closed store at path waits on. It reports whether it admitted any.
func decide(ctx context.Context, path string, limits runtime.Limits, operator func(author.ToolCall) (bool, string)) (bool, error) {
	if operator == nil {
		return false, nil
	}
	snap, err := runtime.InspectExecution(ctx, path, limits)
	if err != nil {
		return false, fmt.Errorf("inspect: %w", err)
	}
	var calls []author.ToolCall
	for _, r := range snap.Runs {
		if call, ok := author.PendingToolCall(snap, r.ID); ok {
			calls = append(calls, call)
		}
	}
	if len(calls) == 0 {
		return false, nil
	}
	store, err := runtime.Open(ctx, path, limits)
	if err != nil {
		return false, fmt.Errorf("open: %w", err)
	}
	for _, call := range calls {
		approved, note := operator(call)
		result, err := store.AdmitInput(ctx, call.Decide(approved, note))
		if err == nil && !result.Accepted {
			err = fmt.Errorf("refused (%+v)", result)
		}
		if err != nil {
			store.Close()
			return false, fmt.Errorf("decide %s turn %d: %w", call.Tool, call.Turn, err)
		}
	}
	if err = store.Close(); err != nil {
		return false, fmt.Errorf("close: %w", err)
	}
	return true, nil
}

func compare(straight, stepped *runtime.ExecutionSnapshot) []string {
	var out []string
	// Runs that exist in both stores were provisioned and keep their IDs.
	// A run created at run time, such as an invoked sub-agent, has an ID
	// derived from its store's random namespace, so the two stores name it
	// differently. Such runs are matched by program, generation and
	// projection, with every created run's ID written as a placeholder.
	ids := map[runtime.RunID]bool{}
	for _, r := range straight.Runs {
		ids[r.ID] = true
	}
	shared := map[runtime.RunID]bool{}
	for _, r := range stepped.Runs {
		if ids[r.ID] {
			shared[r.ID] = true
		}
	}
	straightRuns, straightCreated := canonicalRuns(straight, shared)
	steppedRuns, steppedCreated := canonicalRuns(stepped, shared)
	for id, want := range straightRuns {
		if got := steppedRuns[id]; got != want {
			out = append(out, fmt.Sprintf("run %s/%d differs after restarts:\n straight: %s\n restarted: %s", id.Subject, id.Generation, want, got))
		}
	}
	for key, n := range straightCreated {
		if m := steppedCreated[key]; m != n {
			out = append(out, fmt.Sprintf("created run occurs %d times straight and %d times after restarts: %s", n, m, key))
		}
	}
	for key, m := range steppedCreated {
		if _, ok := straightCreated[key]; !ok {
			out = append(out, fmt.Sprintf("created run occurs 0 times straight and %d times after restarts: %s", m, key))
		}
	}
	if len(straight.Operations) != len(stepped.Operations) {
		out = append(out, fmt.Sprintf("operations: %d straight, %d after restarts", len(straight.Operations), len(stepped.Operations)))
	}
	if a, b := effectStates(straight), effectStates(stepped); !reflect.DeepEqual(a, b) {
		out = append(out, fmt.Sprintf("effect states: straight %v, after restarts %v", a, b))
	}
	sort.Strings(out)
	return out
}

// canonicalRuns renders each run of s as its program, status, data and
// position, with the subject of every run not in shared replaced by a
// placeholder. Shared runs are keyed by ID; the others are counted by
// their rendering.
func canonicalRuns(s *runtime.ExecutionSnapshot, shared map[runtime.RunID]bool) (map[runtime.RunID]string, map[string]int) {
	var created []string
	for _, r := range s.Runs {
		if !shared[r.ID] {
			created = append(created, r.ID.Subject)
		}
	}
	// Longest first, so that no subject is replaced inside a longer one.
	sort.Slice(created, func(i, j int) bool { return len(created[i]) > len(created[j]) })
	render := func(r *runtime.ExecutionRun) string {
		raw, err := json.Marshal(struct {
			Program    string
			Generation int64
			Projection runtime.Projection
		}{r.ProgramID, r.ID.Generation, r.Projection})
		if err != nil {
			return fmt.Sprintf("unrenderable run: %v", err)
		}
		text := string(raw)
		for _, subject := range created {
			text = strings.ReplaceAll(text, subject, "<created run>")
		}
		return text
	}
	byID, counts := map[runtime.RunID]string{}, map[string]int{}
	for _, r := range s.Runs {
		if shared[r.ID] {
			byID[r.ID] = render(r)
		} else {
			counts[render(r)]++
		}
	}
	return byID, counts
}

func effectStates(s *runtime.ExecutionSnapshot) map[string]int {
	m := map[string]int{}
	for _, e := range s.Effects {
		m[fmt.Sprint(e.State)]++
	}
	return m
}

// executions counts Execute calls by request ID across reopens of one store.
type executions struct {
	mu   sync.Mutex
	seen map[string]int
}

func (e *executions) add(id string) {
	e.mu.Lock()
	e.seen[id]++
	e.mu.Unlock()
}

func (e *executions) repeated() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for id, n := range e.seen {
		if n > 1 {
			out = append(out, fmt.Sprintf("%s x%d", id, n))
		}
	}
	sort.Strings(out)
	return out
}

// counted wraps an adapter and records each Execute.
type counted struct {
	effects.Adapter
	n *executions
}

func (c counted) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	c.n.add(p.Request.ID)
	return c.Adapter.Execute(ctx, p)
}
