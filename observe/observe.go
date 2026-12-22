// Package observe reports what a running ALAN store is doing, for live
// visibility: which run committed a step, which model or tool call is in
// flight, how long it took, what disposition was recorded and how many tokens
// the provider reported.
//
// Events are a view, never a record. The runner emits an event only after the
// decision it describes is committed (or, for a call that has started, after
// the call's attempt was reserved and its dispatch admitted). It ignores what
// an Observer does: nothing is returned, a panic is recovered and dropped, and
// no stored state depends on an event. Replay, Inspect and recovery emit
// nothing. Inspect and Replay remain the authoritative after-the-fact views.
//
// The runner calls Observe synchronously from its scheduling goroutine, one
// event at a time, so a slow Observer slows the runner but cannot reorder or
// change its decisions. Buffer in the Observer if that matters.
package observe

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// Kind names an event.
type Kind string

const (
	// RunStarted is emitted when Store.Run or Store.RunProgress begins.
	RunStarted Kind = "run.started"
	// RunFinished is emitted when that call returns. Steps, Dispatches,
	// Quiescent and Err summarize it.
	RunFinished Kind = "run.finished"
	// StepCommitted is emitted after one reduction of Subject/Generation was
	// committed at Sequence. Status is the run's status after it.
	StepCommitted Kind = "step.committed"
	// TimerFired is emitted after the deadline of a timed wait of
	// Subject/Generation passed undecided and its timeout was committed. The
	// run takes its timeout branch in a later step.
	TimerFired Kind = "timer.fired"
	// DeliveryCompleted is emitted after a local delivery was processed.
	// Delivery names its kind: "message", "invocation", "lifecycle",
	// "adapter" or "external" (a retained call result handed to its run),
	// each with Operation set, or "terminal" (a run's terminal outcome sent
	// to its supervisor or caller), with Subject and Generation naming the
	// run that ended.
	DeliveryCompleted Kind = "delivery.completed"
	// CallStarted is emitted when an adapter or external call for Operation
	// was admitted to dispatch, before the call is made.
	CallStarted Kind = "call.started"
	// CallFinished is emitted after the call's result was accounted.
	// Disposition is the retained disposition, or "unknown" when no result
	// was retained. Duration runs from CallStarted.
	CallFinished Kind = "call.finished"
)

// Event is one observation of the runner. Fields that do not apply to a Kind
// are zero.
type Event struct {
	Kind Kind
	Time time.Time

	// Subject and Generation identify the run, when the event has one.
	Subject    string
	Generation int64
	// Sequence and Status describe a committed step.
	Sequence int64
	Status   string

	// Operation is the intent ID of a delivery or call.
	Operation string
	// Delivery is the kind of a local delivery.
	Delivery string
	// Transport is "adapter" or "external" for a call; Capability is the
	// capability it was granted under.
	Transport, Capability string
	Duration              time.Duration
	Disposition           string
	// Usage is the provider-reported token usage of an adapter call, when
	// the adapter reported any. It is a copy; changing it has no effect.
	Usage *effects.Usage

	// Steps, Dispatches, Quiescent and Err summarize a RunFinished event.
	Steps, Dispatches int
	Quiescent         bool
	Err               string
}

// Observer receives events. Implementations must be safe to call from the
// runner's goroutine; Observe should return quickly.
type Observer interface {
	Observe(context.Context, Event)
}

// Func adapts a function to Observer.
type Func func(context.Context, Event)

// Observe calls f.
func (f Func) Observe(ctx context.Context, e Event) { f(ctx, e) }

// Slog returns an Observer that logs each event to l at Info level, with the
// event's nonzero fields as attributes. A nil logger uses slog.Default().
func Slog(l *slog.Logger) Observer {
	if l == nil {
		l = slog.Default()
	}
	return Func(func(ctx context.Context, e Event) {
		l.LogAttrs(ctx, slog.LevelInfo, string(e.Kind), Attrs(e)...)
	})
}

// Log returns an Observer that writes one line per event to w through Slog:
// logfmt-style key=value text for format "text", or one JSON object per line
// for "json". Any other format is an error. The host package's and the alan
// command's --events flag use it.
func Log(w io.Writer, format string) (Observer, error) {
	var h slog.Handler
	switch format {
	case "text":
		h = slog.NewTextHandler(w, nil)
	case "json":
		h = slog.NewJSONHandler(w, nil)
	default:
		return nil, fmt.Errorf("events format %q: want text or json", format)
	}
	return Slog(slog.New(h)), nil
}

// Attrs returns the event's nonzero fields as slog attributes, in a fixed
// order, without Kind and Time.
func Attrs(e Event) []slog.Attr {
	var a []slog.Attr
	str := func(k, v string) {
		if v != "" {
			a = append(a, slog.String(k, v))
		}
	}
	num := func(k string, v int64) {
		if v != 0 {
			a = append(a, slog.Int64(k, v))
		}
	}
	str("subject", e.Subject)
	num("generation", e.Generation)
	num("sequence", e.Sequence)
	str("status", e.Status)
	str("operation", e.Operation)
	str("delivery", e.Delivery)
	str("transport", e.Transport)
	str("capability", e.Capability)
	if e.Duration != 0 {
		a = append(a, slog.Duration("duration", e.Duration))
	}
	str("disposition", e.Disposition)
	if u := e.Usage; u != nil {
		for _, c := range []struct {
			k string
			v *int64
		}{{"input_tokens", u.InputTokens}, {"output_tokens", u.OutputTokens}, {"total_tokens", u.TotalTokens}} {
			if c.v != nil {
				a = append(a, slog.Int64(c.k, *c.v))
			}
		}
	}
	if e.Kind == RunFinished {
		a = append(a, slog.Int("steps", e.Steps), slog.Int("dispatches", e.Dispatches), slog.Bool("quiescent", e.Quiescent))
	}
	str("err", e.Err)
	return a
}
