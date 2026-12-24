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
// then stops scheduling, ends the context of every call in progress, waits up
// to five seconds for those calls to return, and retains what they report
// before the process exits. A call that honors its context is cut off, so its
// outcome is usually unknown. A second signal ends the process at once. Either way the next run continues from the store,
// and a call that may have been sent without a retained result is reported as
// unresolved instead of being sent again.
package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/observe"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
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
	// Options bounds each run. Its Adapters field is ignored. Set its
	// RequireAdapters field to have the run command check, before its first
	// external call, that no adapter is missing. Zero MaxSteps
	// and MaxDispatch default to 1000 and 64. Options.Observer, when set,
	// receives every run's live events (package observe); the run command's
	// --events flag adds a log observer next to it.
	Options runtime.RunOptions
	// Events receives the lines that run --events writes. Nil means
	// os.Stderr, so the command's own output on stdout is unchanged.
	Events io.Writer
	// Approvals offers the approve and deny commands, for an application
	// whose tool loop has tools that need approval (author.Tool.Approval).
	// Each decides the one call waiting for a decision; with several, name
	// the run's subject with --run.
	Approvals bool
}

// ErrUsage reports a command line that App does not accept.
var ErrUsage = errors.New("usage")

// ErrRejected reports an input that the runtime refused to admit.
var ErrRejected = errors.New("input rejected")

// The errors of a strict run (run --strict, or Outcome). When several apply,
// the first in this order is reported.
var (
	// ErrUnresolved: a call may have acted and has no retained result. Main
	// exits 4.
	ErrUnresolved = errors.New("unresolved")
	// ErrFailed: a run ended, but not in success. Main exits 3.
	ErrFailed = errors.New("failed")
	// ErrIncomplete: a run is still open or a request has not been sent, and
	// nothing else is wrong. Main exits 5.
	ErrIncomplete = errors.New("incomplete")
)

// Exit statuses that Main uses only for run --strict.
const (
	ExitFailed     = 3
	ExitUnresolved = 4
	ExitIncomplete = 5
)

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
	lines = append(lines, "  "+name+" run [--strict] [--events text|json] STORE [ARGS...]")
	if a.Approvals {
		lines = append(lines, "  "+name+" approve STORE [--run SUBJECT] [NOTE]", "  "+name+" deny STORE [--run SUBJECT] [NOTE]")
	}
	lines = append(lines, "  "+name+" status STORE", "  "+name+" replay STORE")
	return strings.Join(lines, "\n")
}

// Main runs the command in os.Args and exits. It exits 2 for a usage error,
// 130 after an interrupt and 1 for any other error. An ordinary run exits 0
// when it stops cleanly, whatever became of the agents; run --strict exits
// ExitFailed, ExitUnresolved or ExitIncomplete unless all of them succeeded.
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
		os.Exit(ExitStatus(err))
	}
}

// ExitStatus is the status for an error of a strict run: ExitUnresolved,
// ExitFailed or ExitIncomplete. It is 0 for nil and 1 for any other error.
func ExitStatus(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUnresolved):
		return ExitUnresolved
	case errors.Is(err, ErrFailed):
		return ExitFailed
	case errors.Is(err, ErrIncomplete):
		return ExitIncomplete
	}
	return 1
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
	var strict bool
	for len(args) > 1 && args[0] == "run" {
		n := 0 // arguments this flag takes
		switch {
		case args[1] == "--strict" && !strict:
			strict, n = true, 1
		case args[1] == "--events" && len(args) > 2 && events == "":
			events, n = args[2], 2
		case strings.HasPrefix(args[1], "--events=") && events == "":
			events, n = strings.TrimPrefix(args[1], "--events="), 1
		case args[1] == "--events" || args[1] == "--strict":
			return ErrUsage
		}
		if n == 0 {
			break
		}
		args = append([]string{"run"}, args[1+n:]...)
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
		err := a.run(ctx, store, rest, events, out)
		if err != nil || !strict {
			return err
		}
		snapshot, err := runtime.InspectExecution(ctx, store, a.limits())
		if err != nil {
			return err
		}
		return Outcome(snapshot)
	case "approve", "deny":
		if !a.Approvals {
			return ErrUsage
		}
		return a.decide(ctx, store, args[0] == "approve", rest, out)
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
	if missing := (*runtime.MissingAdaptersError)(nil); errors.As(err, &missing) &&
		slices.ContainsFunc(missing.Missing, func(m runtime.MissingAdapter) bool { return m.Registered }) {
		// An adapter without the function it needs is a mistake in this
		// process, not work left for another one.
		return err
	}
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
	if !report.NextDeadline.IsZero() {
		fmt.Fprintf(out, " next deadline %s", formatDeadline(report.NextDeadline))
	}
	fmt.Fprintln(out)
	return nil
}

// decide admits the operator's decision on the tool call a run waits on.
func (a App) decide(ctx context.Context, store string, approved bool, args []string, out io.Writer) error {
	subject := ""
	if len(args) > 0 && args[0] == "--run" {
		if len(args) < 2 {
			return ErrUsage
		}
		subject, args = args[1], args[2:]
	}
	if len(args) > 1 {
		return ErrUsage
	}
	note := ""
	if len(args) == 1 {
		note = args[0]
	}
	snapshot, err := runtime.InspectExecution(ctx, store, a.limits())
	if err != nil {
		return err
	}
	calls := PendingToolCalls(snapshot)
	if subject != "" {
		kept := calls[:0]
		for _, c := range calls {
			if c.Run.Subject == subject {
				kept = append(kept, c)
			}
		}
		calls = kept
	}
	switch len(calls) {
	case 0:
		return errors.New("no tool call is waiting for a decision")
	case 1:
	default:
		return fmt.Errorf("%d tool calls are waiting for a decision; name the run with --run SUBJECT", len(calls))
	}
	call := calls[0]
	if _, err := Admit(ctx, store, a.limits(), call.Decide(approved, note)); err != nil {
		return err
	}
	verb := "denied"
	if approved {
		verb = "approved"
	}
	fmt.Fprintf(out, "%s %s for %s/%d (turn %d); run again to continue\n", verb, call.Tool, call.Run.Subject, call.Run.Generation, call.Turn)
	return nil
}

// PendingToolCalls returns every tool call that a run in the snapshot waits
// to have approved or denied (author.PendingToolCall), in run order.
func PendingToolCalls(snapshot *runtime.ExecutionSnapshot) []author.ToolCall {
	var calls []author.ToolCall
	for _, r := range snapshot.Runs {
		if c, ok := author.PendingToolCall(snapshot, r.ID); ok {
			calls = append(calls, c)
		}
	}
	return calls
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

// Outcome judges a store after a run. It returns nil when every agent
// succeeded and no call is unresolved, and otherwise an error that wraps
// ErrUnresolved, ErrFailed or ErrIncomplete, in that order of precedence, and
// counts all three.
//
//   - Unresolved: calls that may have acted and have no retained result,
//     including those of a run that has ended.
//   - Failed: runs that ended failed, cancelled or abandoned. Only the latest
//     generation of a subject counts, so a worker that failed and succeeded
//     when retried does not. A run that another run invoked, such as a
//     sub-agent, does not count either: its caller received the failure and
//     decided what to do.
//   - Incomplete: open runs, and requests or results not yet delivered. An
//     agent that waits for input, a deadline or an approval is incomplete,
//     which may be exactly what is expected of it.
//
// It says what the store records. It cannot tell whether an adapter reported
// the truth, or whether a program that ended in success did what was wanted.
func Outcome(snapshot *runtime.ExecutionSnapshot) error {
	latest := map[string]int64{}
	for _, r := range snapshot.Runs {
		latest[r.ID.Subject] = max(latest[r.ID.Subject], r.ID.Generation)
	}
	var unresolved, failed, open, undelivered int
	for _, r := range snapshot.Runs {
		switch {
		case r.Projection.Status == "open":
			open++
		case r.Projection.Status != "succeeded" && r.ID.Generation == latest[r.ID.Subject] && r.OriginOperationID == "":
			failed++
		}
	}
	for _, e := range snapshot.Effects {
		switch e.State {
		case runtime.EffectReservedUnknown:
			if e.Consequence == runtime.ConsequenceNoDispatch {
				undelivered++
			} else {
				unresolved++
			}
		case runtime.EffectCommitted, runtime.EffectAuthorized, runtime.EffectResultUnsettled:
			undelivered++
		}
	}
	var kind error
	switch {
	case unresolved > 0:
		kind = ErrUnresolved
	case failed > 0:
		kind = ErrFailed
	case open+undelivered > 0:
		kind = ErrIncomplete
	default:
		return nil
	}
	return fmt.Errorf("%w: unresolved calls=%d failed runs=%d open runs=%d undelivered=%d", kind, unresolved, failed, open, undelivered)
}

// Summarize writes each run's status and every effect that is waiting or
// unresolved. An unresolved effect was reserved and may have been sent, has
// no retained result, and is never sent again automatically.
//
// A run created by an invocation, such as a sub-agent, is named after its
// caller and the invoking declaration ("lead/1 > research"), with "#2",
// "#3" for later invocations of the same declaration by the same caller.
// Such runs are listed after the provisioned runs, and their waiting or
// unresolved effects end with "(in NAME)".
func Summarize(snapshot *runtime.ExecutionSnapshot, out io.Writer) {
	waiting := map[runtime.RunID]bool{}
	for _, p := range snapshot.Pending {
		if strings.HasPrefix(p.Kind, "waiting_") {
			waiting[p.Run] = true
		}
	}
	names := runNames(snapshot)
	var provisioned, created []*runtime.ExecutionRun
	for _, r := range snapshot.Runs {
		if _, ok := names[r.ID]; ok {
			created = append(created, r)
		} else {
			provisioned = append(provisioned, r)
		}
	}
	slices.SortStableFunc(created, func(a, b *runtime.ExecutionRun) int { return strings.Compare(names[a.ID], names[b.ID]) })
	for _, r := range append(provisioned, created...) {
		line := fmt.Sprintf("%s/%d %s", r.ID.Subject, r.ID.Generation, r.Projection.Status)
		if name, ok := names[r.ID]; ok {
			line = name + " " + r.Projection.Status
		}
		if call, ok := author.PendingToolCall(snapshot, r.ID); ok {
			line += " waiting for approval of " + call.Tool + describeArguments(call.Arguments)
		} else if waiting[r.ID] && r.Wait != nil {
			if r.Wait.Kind == "invocation" {
				line += " waiting for sub-agent " + r.Wait.Obligation
			} else if r.Wait.Kind == "timer" {
				line += " waiting"
			} else {
				line += " waiting for " + strings.TrimSpace(r.Wait.Kind+" "+r.Wait.Obligation)
			}
			if !r.Wait.Deadline.IsZero() {
				line += " until " + formatDeadline(r.Wait.Deadline)
				if !time.Now().Before(r.Wait.Deadline) {
					line += " (passed; times out at the next run)"
				}
			}
		}
		fmt.Fprintln(out, line)
	}
	for _, e := range snapshot.Effects {
		where := ""
		if name, ok := names[e.Source]; ok {
			where = " (in " + name + ")"
		}
		if e.TimedOut && e.ResultDisposition == "" {
			// The run no longer waits for it, or waits for it again.
			fmt.Fprintf(out, "  %s %s: timed out after it was sent; its outcome is unknown and it is never sent again%s\n", e.Capability, e.Name, where)
			continue
		}
		switch e.State {
		case runtime.EffectWithdrawn:
			fmt.Fprintf(out, "  %s %s: timed out before it was sent; it is never sent%s\n", e.Capability, e.Name, where)
		case runtime.EffectCommitted, runtime.EffectAuthorized:
			fmt.Fprintf(out, "  %s %s: requested, not yet sent%s\n", e.Capability, e.Name, where)
		case runtime.EffectReservedUnknown:
			if e.Consequence == runtime.ConsequenceNoDispatch {
				fmt.Fprintf(out, "  %s %s: reserved, not sent%s\n", e.Capability, e.Name, where)
			} else {
				fmt.Fprintf(out, "  %s %s: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again%s\n", e.Capability, e.Name, where)
			}
		case runtime.EffectResultUnsettled:
			fmt.Fprintf(out, "  %s %s: result retained, not yet delivered%s\n", e.Capability, e.Name, where)
		}
	}
}

// formatDeadline writes a deadline in UTC, to the minute when it is a whole
// one. A fraction of a second is rounded up, so that a run started at the
// printed time finds the deadline passed.
func formatDeadline(t time.Time) string {
	t = t.UTC()
	if whole := t.Truncate(time.Second); !whole.Equal(t) {
		t = whole.Add(time.Second)
	}
	if t.Second() == 0 {
		return t.Format("2006-01-02 15:04 UTC")
	}
	return t.Format("2006-01-02 15:04:05 UTC")
}

// runNames names every run created by an invocation after its caller's name
// and the invoking declaration. Provisioned runs are absent from the map.
func runNames(snapshot *runtime.ExecutionSnapshot) map[runtime.RunID]string {
	type invocation struct {
		operation *runtime.Intent
		runs      []runtime.RunID
	}
	byOperation := map[string]*invocation{}
	origin := map[runtime.RunID]*invocation{}
	for _, r := range snapshot.Runs {
		if r.OriginOperationID == "" {
			continue
		}
		op, ok := snapshot.Operation(r.OriginOperationID)
		if !ok {
			continue
		}
		i := byOperation[op.ID]
		if i == nil {
			i = &invocation{operation: op}
			byOperation[op.ID] = i
		}
		i.runs = append(i.runs, r.ID)
		origin[r.ID] = i
	}
	invocations := make([]*invocation, 0, len(byOperation))
	for _, i := range byOperation {
		slices.SortFunc(i.runs, func(a, b runtime.RunID) int { return strings.Compare(a.Subject, b.Subject) })
		invocations = append(invocations, i)
	}
	slices.SortFunc(invocations, func(a, b *invocation) int {
		return cmp.Or(strings.Compare(a.operation.Run.Subject, b.operation.Run.Subject),
			cmp.Compare(a.operation.Run.Generation, b.operation.Run.Generation),
			cmp.Compare(a.operation.Sequence, b.operation.Sequence),
			cmp.Compare(a.operation.Ordinal, b.operation.Ordinal))
	})
	// "#k" for the k-th invocation of one declaration by one caller, and
	// ".m" for the m-th member of a template with several.
	suffix := map[runtime.RunID]string{}
	ordinal := map[string]int{}
	for _, i := range invocations {
		key := fmt.Sprint(i.operation.Run, "\x00", i.operation.Obligation)
		ordinal[key]++
		base := ""
		if ordinal[key] > 1 {
			base = fmt.Sprintf("#%d", ordinal[key])
		}
		for m, run := range i.runs {
			suffix[run] = base
			if m > 0 {
				suffix[run] += fmt.Sprintf(".%d", m+1)
			}
		}
	}
	names := map[runtime.RunID]string{}
	var name func(id runtime.RunID, depth int) string
	name = func(id runtime.RunID, depth int) string {
		if n, ok := names[id]; ok {
			return n
		}
		i, ok := origin[id]
		if !ok || depth > len(origin) {
			return fmt.Sprintf("%s/%d", id.Subject, id.Generation)
		}
		n := name(i.operation.Run, depth+1) + " > " + i.operation.Obligation + suffix[id]
		names[id] = n
		return n
	}
	for id := range origin {
		name(id, 0)
	}
	return names
}

// describeArguments writes scalar arguments as " name=value", in name order.
func describeArguments(args map[string]schema.Value) string {
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		v := args[name]
		switch v.Kind {
		case "string":
			fmt.Fprintf(&b, " %s=%q", name, v.Text)
		case "int":
			fmt.Fprintf(&b, " %s=%d", name, v.Number)
		case "bool":
			fmt.Fprintf(&b, " %s=%t", name, v.Flag)
		}
	}
	return b.String()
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
