// Package host runs one ALAN application from the command line.
//
// Every application needs the same few commands around its programs. It must
// create a store, admit application input, run with its trusted adapters,
// show what is waiting, and verify history offline. App supplies those
// commands. The application supplies only what is its own: what to provision,
// how to parse an input, and which adapters a run may use.
//
// The package adds no semantics. Each command opens the store, calls the
// runtime API that the command names, and closes the store. The guarantees
// and limits are the runtime's: one trusted writer on one host, at most one
// automatic attempt for each ordinary effect, and outcomes that stay unknown
// when no result was retained.
//
// Interrupts. Main cancels the run on the first SIGINT or SIGTERM. The runtime
// then stops scheduling, waits for calls already admitted to return or time
// out, and retains what they report before the process exits. A second signal
// ends the process at once. Either way the next run continues from the store,
// and a call that may have been sent without a retained result is reported as
// unresolved instead of being sent again.
package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/observe"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// App describes one application. Provision is required. The other hooks are
// optional, and a command whose hook is nil is not offered.
type App struct {
	// Name is the command name shown in usage text.
	Name string
	// Provision builds the contents of a new store from the arguments after
	// STORE. The init command calls it once and creates the store.
	Provision func(args []string) (runtime.Provision, error)
	// Input parses the arguments after STORE into one application input. The
	// admit command admits it. Redelivery with the same transport ID and
	// content is reported as a duplicate by the runtime, not admitted twice.
	Input func(args []string) (runtime.Input, error)
	// Adapters returns the trusted capabilities for one run, given the
	// store's absolute path and the arguments after STORE. With no hook the
	// run advances local work only, and requests wait for a later run.
	Adapters func(store string, args []string) (map[string]effects.Adapter, error)
	// Status writes the status command's output. With no hook the command
	// writes Summarize. A hook can call Summarize and add its own lines.
	Status func(snapshot *runtime.ExecutionSnapshot, out io.Writer) error
	// Limits bounds the store. A zero value means runtime.DefaultLimits.
	Limits runtime.Limits
	// Options bounds each run. Its Adapters field is ignored. Zero MaxSteps
	// and MaxDispatch default to 1000 and 64. Options.Observer, when set,
	// receives every run's live events (package observe); the run command's
	// --events flag adds a log observer next to it.
	Options runtime.RunOptions
	// Events receives the lines that run --events writes. Nil means
	// os.Stderr, so the command's own output on stdout is unchanged.
	Events io.Writer
}

// ErrUsage reports a command line that App does not accept.
var ErrUsage = errors.New("usage")

// ErrRejected reports an input that the runtime refused to admit.
var ErrRejected = errors.New("input rejected")

// Usage returns the command summary for the hooks that are set.
func (a App) Usage() string {
	name := a.Name
	if name == "" {
		name = "app"
	}
	lines := []string{"usage:", "  " + name + " init STORE [ARGS...]"}
	if a.Input != nil {
		lines = append(lines, "  "+name+" admit STORE [ARGS...]")
	}
	lines = append(lines, "  "+name+" run [--events text|json] STORE [ARGS...]", "  "+name+" status STORE", "  "+name+" replay STORE")
	return strings.Join(lines, "\n")
}

// Main runs the command in os.Args and exits. It exits 2 for a usage error,
// 130 after an interrupt and 1 for any other error.
func (a App) Main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		// Restore default handling so that a second signal ends the process.
		<-ctx.Done()
		stop()
	}()
	err := a.Execute(ctx, os.Args[1:], os.Stdout)
	stop()
	switch {
	case err == nil:
		return
	case errors.Is(err, ErrUsage):
		fmt.Fprintln(os.Stderr, a.Usage())
		os.Exit(2)
	case ctx.Err() != nil && errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, "interrupted; retained state is intact, run again to continue")
		os.Exit(130)
	default:
		fmt.Fprintf(os.Stderr, "%s: %v\n", a.name(), err)
		os.Exit(1)
	}
}

func (a App) name() string {
	if a.Name == "" {
		return "app"
	}
	return a.Name
}

// Execute runs one command. args excludes the program name.
func (a App) Execute(ctx context.Context, args []string, out io.Writer) error {
	var events string
	if len(args) > 1 && args[0] == "run" {
		switch {
		case args[1] == "--events" && len(args) > 2:
			events, args = args[2], append([]string{"run"}, args[3:]...)
		case strings.HasPrefix(args[1], "--events="):
			events, args = strings.TrimPrefix(args[1], "--events="), append([]string{"run"}, args[2:]...)
		}
		if len(args) > 1 && args[1] == "--events" {
			return ErrUsage
		}
	}
	if len(args) < 2 {
		return ErrUsage
	}
	store, err := filepath.Abs(args[1])
	if err != nil {
		return err
	}
	rest := args[2:]
	switch args[0] {
	case "init":
		return a.initialize(ctx, store, rest, out)
	case "admit":
		if a.Input == nil {
			return ErrUsage
		}
		return a.admit(ctx, store, rest, out)
	case "run":
		return a.run(ctx, store, rest, events, out)
	case "status":
		if len(rest) != 0 {
			return ErrUsage
		}
		return a.status(ctx, store, out)
	case "replay":
		if len(rest) != 0 {
			return ErrUsage
		}
		return a.replay(ctx, store, out)
	}
	return ErrUsage
}

func (a App) limits() runtime.Limits {
	if a.Limits == (runtime.Limits{}) {
		return runtime.DefaultLimits()
	}
	return a.Limits
}

func (a App) initialize(ctx context.Context, store string, args []string, out io.Writer) error {
	if a.Provision == nil {
		return errors.New("host: App.Provision is required")
	}
	p, err := a.Provision(args)
	if err != nil {
		return err
	}
	s, err := runtime.Create(ctx, store, p, a.limits())
	if err != nil {
		return err
	}
	if err := s.Close(); err != nil {
		return err
	}
	fmt.Fprintf(out, "created %s: runs=%d\n", filepath.Base(store), len(p.Runs))
	return nil
}

func (a App) admit(ctx context.Context, store string, args []string, out io.Writer) error {
	input, err := a.Input(args)
	if err != nil {
		return err
	}
	if _, err := Admit(ctx, store, a.limits(), input); err != nil {
		return err
	}
	fmt.Fprintf(out, "accepted %s for %s\n", input.LogicalID, input.Target)
	return nil
}

func (a App) run(ctx context.Context, store string, args []string, events string, out io.Writer) error {
	var adapters map[string]effects.Adapter
	if a.Adapters != nil {
		var err error
		if adapters, err = a.Adapters(store, args); err != nil {
			return err
		}
	} else if len(args) != 0 {
		return ErrUsage
	}
	options := a.Options
	options.Adapters = adapters
	if events != "" {
		w := a.Events
		if w == nil {
			w = os.Stderr
		}
		log, err := observe.Log(w, events)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUsage, err)
		}
		options.Observer = both(options.Observer, log)
	}
	report, err := Run(ctx, store, a.limits(), options)
	if errors.Is(err, runtime.ErrCapabilityUnavailable) {
		// The request stays committed and unattempted. A later run with the
		// adapter registered dispatches it.
		fmt.Fprintf(out, "run: steps=%d dispatched=%d; waiting for an adapter this process did not register (%v)\n",
			report.Steps, report.Dispatches, err)
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "run: steps=%d dispatched=%d open=%d", report.Steps, report.Dispatches, len(report.OpenRuns))
	if n := len(report.UnknownAdapters) + len(report.UnknownExternal); n != 0 {
		fmt.Fprintf(out, " unresolved=%d", n)
	}
	fmt.Fprintln(out)
	return nil
}

func (a App) status(ctx context.Context, store string, out io.Writer) error {
	snapshot, err := runtime.InspectExecution(ctx, store, a.limits())
	if err != nil {
		return err
	}
	if a.Status != nil {
		return a.Status(snapshot, out)
	}
	Summarize(snapshot, out)
	return nil
}

func (a App) replay(ctx context.Context, store string, out io.Writer) error {
	report, err := runtime.Replay(ctx, store, a.limits())
	if err != nil {
		return err
	}
	statuses := map[string]int{}
	for _, r := range report.Runs {
		statuses[r.Projection.Status]++
	}
	fmt.Fprintf(out, "replay: commits=%d requests=%d %s; no calls made\n",
		report.HistoryCount, report.IntentCount, counts(statuses))
	return nil
}

func counts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	if len(parts) == 0 {
		return "runs=0"
	}
	return strings.Join(parts, " ")
}

// Admit opens the store, admits one input and closes the store. It returns an
// error wrapping ErrRejected when the runtime refuses the input.
func Admit(ctx context.Context, store string, limits runtime.Limits, input runtime.Input) (result runtime.AdmissionResult, err error) {
	s, err := runtime.Open(ctx, store, limits)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	result, err = s.AdmitInput(ctx, input)
	if err == nil && !result.Accepted {
		err = fmt.Errorf("%w: %s", ErrRejected, result.Reason)
	}
	return result, err
}

// Run opens the store, runs until no supported work remains, and closes the
// store. Zero MaxSteps and MaxDispatch default to 1000 and 64. Steps can
// commit before an error, and the report counts them.
func Run(ctx context.Context, store string, limits runtime.Limits, options runtime.RunOptions) (report runtime.RunReport, err error) {
	if options.MaxSteps == 0 {
		options.MaxSteps = 1000
	}
	if options.MaxDispatch == 0 {
		options.MaxDispatch = 64
	}
	s, err := runtime.Open(ctx, store, limits)
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return s.Run(ctx, options)
}

// Summarize writes each run's status and every effect that is waiting or
// unresolved. An unresolved effect was reserved and may have been sent, has
// no retained result, and is never sent again automatically.
func Summarize(snapshot *runtime.ExecutionSnapshot, out io.Writer) {
	waiting := map[runtime.RunID]bool{}
	for _, p := range snapshot.Pending {
		if strings.HasPrefix(p.Kind, "waiting_") {
			waiting[p.Run] = true
		}
	}
	for _, r := range snapshot.Runs {
		line := fmt.Sprintf("%s/%d %s", r.ID.Subject, r.ID.Generation, r.Projection.Status)
		if waiting[r.ID] && r.Wait != nil {
			line += " waiting for " + strings.TrimSpace(r.Wait.Kind+" "+r.Wait.Obligation)
		}
		fmt.Fprintln(out, line)
	}
	for _, e := range snapshot.Effects {
		switch e.State {
		case runtime.EffectCommitted, runtime.EffectAuthorized:
			fmt.Fprintf(out, "  %s %s: requested, not yet sent\n", e.Capability, e.Name)
		case runtime.EffectReservedUnknown:
			if e.Consequence == runtime.ConsequenceNoDispatch {
				fmt.Fprintf(out, "  %s %s: reserved, not sent\n", e.Capability, e.Name)
			} else {
				fmt.Fprintf(out, "  %s %s: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again\n", e.Capability, e.Name)
			}
		case runtime.EffectResultUnsettled:
			fmt.Fprintf(out, "  %s %s: result retained, not yet delivered\n", e.Capability, e.Name)
		}
	}
}

// both returns an Observer that hands each event to a, when set, then b. A
// panic in a does not keep the event from b.
func both(a, b observe.Observer) observe.Observer {
	if a == nil {
		return b
	}
	return observe.Func(func(ctx context.Context, e observe.Event) {
		func() {
			defer func() { _ = recover() }()
			a.Observe(ctx, e)
		}()
		b.Observe(ctx, e)
	})
}
