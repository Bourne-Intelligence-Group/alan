// Package otel sends ALAN runtime events to OpenTelemetry traces and metrics.
//
// It is a separate Go module, so the alan module itself has no OpenTelemetry
// dependency. Pass an Observer as runtime.RunOptions.Observer:
//
//	o, err := otel.New(otel.Options{}) // global providers
//	report, err := store.Run(ctx, runtime.RunOptions{..., Observer: o})
//
// Each Run call becomes one span, "alan.run", a child of any span in the
// context passed to Run. Each adapter or external call becomes a child span,
// "alan.call", from the moment it was admitted to dispatch until its result
// was accounted. Metrics count committed steps, local deliveries and calls by
// retained disposition, record call latency per capability, and record token
// usage under the OpenTelemetry GenAI conventions.
//
// Like every observer, this one cannot change what a store records: the
// runner emits events only after the decision they describe has committed and
// ignores what Observe does. Spans and metrics are not durable. Use Inspect
// and Replay for anything that must be complete.
//
// One Observer follows one Run call at a time. Give each concurrent Run its
// own Observer; they can share providers.
package otel

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/observe"
	api "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of the tracer and meter.
const ScopeName = "github.com/Bourne-Intelligence-Group/alan/observe/otel"

// Attribute keys. GenAI keys follow the OpenTelemetry semantic conventions;
// the rest are in the alan namespace.
const (
	KeySubject     = attribute.Key("alan.subject")
	KeyGeneration  = attribute.Key("alan.generation")
	KeyOperation   = attribute.Key("alan.operation")
	KeyTransport   = attribute.Key("alan.transport")
	KeyCapability  = attribute.Key("alan.capability")
	KeyDisposition = attribute.Key("alan.disposition")
	KeyDelivery    = attribute.Key("alan.delivery")
	KeyStatus      = attribute.Key("alan.status")
	KeySteps       = attribute.Key("alan.run.steps")
	KeyDispatches  = attribute.Key("alan.run.dispatches")
	KeyQuiescent   = attribute.Key("alan.run.quiescent")
	// KeyResumed marks a call span whose start was not seen by this
	// Observer, such as a call admitted by an earlier process.
	KeyResumed = attribute.Key("alan.call.resumed")
	// KeyUnfinished marks a call span that ended with its run before this
	// Observer saw the call accounted. Inspect the store for its outcome.
	KeyUnfinished = attribute.Key("alan.call.unfinished")

	KeyInputTokens  = attribute.Key("gen_ai.usage.input_tokens")
	KeyOutputTokens = attribute.Key("gen_ai.usage.output_tokens")
	KeyTokenType    = attribute.Key("gen_ai.token.type")
)

// Metric names.
const (
	MetricSteps        = "alan.steps"
	MetricDeliveries   = "alan.deliveries"
	MetricCalls        = "alan.calls"
	MetricCallDuration = "alan.call.duration"
	MetricTokenUsage   = "gen_ai.client.token.usage"
)

// Options selects the providers. A nil provider means the global one.
type Options struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
}

// Observer implements observe.Observer.
type Observer struct {
	tracer trace.Tracer

	steps, deliveries, calls metric.Int64Counter
	duration, tokens         metric.Float64Histogram

	mu    sync.Mutex
	run   trace.Span
	runCx context.Context
	open  map[string]trace.Span
}

var _ observe.Observer = (*Observer)(nil)

// New returns an Observer that uses the given providers.
func New(o Options) (*Observer, error) {
	tp, mp := o.TracerProvider, o.MeterProvider
	if tp == nil {
		tp = api.GetTracerProvider()
	}
	if mp == nil {
		mp = api.GetMeterProvider()
	}
	m := mp.Meter(ScopeName)
	x := &Observer{tracer: tp.Tracer(ScopeName), open: map[string]trace.Span{}}
	var errs [5]error
	x.steps, errs[0] = m.Int64Counter(MetricSteps, metric.WithUnit("{step}"), metric.WithDescription("Committed reductions."))
	x.deliveries, errs[1] = m.Int64Counter(MetricDeliveries, metric.WithUnit("{delivery}"), metric.WithDescription("Processed local deliveries, by kind."))
	x.calls, errs[2] = m.Int64Counter(MetricCalls, metric.WithUnit("{call}"), metric.WithDescription("Accounted adapter and external calls, by retained disposition."))
	x.duration, errs[3] = m.Float64Histogram(MetricCallDuration, metric.WithUnit("s"), metric.WithDescription("Time from dispatch admission to accounted result."))
	x.tokens, errs[4] = m.Float64Histogram(MetricTokenUsage, metric.WithUnit("{token}"), metric.WithDescription("Provider-reported tokens per adapter call."))
	return x, errors.Join(errs[:]...)
}

// Observe records one event.
func (x *Observer) Observe(ctx context.Context, e observe.Event) {
	x.mu.Lock()
	defer x.mu.Unlock()
	at := trace.WithTimestamp(e.Time)
	switch e.Kind {
	case observe.RunStarted:
		x.endOpen(e.Time)
		x.runCx, x.run = x.tracer.Start(ctx, "alan.run", at, trace.WithSpanKind(trace.SpanKindInternal))
	case observe.StepCommitted:
		x.steps.Add(ctx, 1, metric.WithAttributes(KeyStatus.String(e.Status)))
	case observe.DeliveryCompleted:
		x.deliveries.Add(ctx, 1, metric.WithAttributes(KeyDelivery.String(e.Delivery)))
	case observe.CallStarted:
		_, s := x.tracer.Start(x.parent(ctx), "alan.call", at, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(callAttrs(e)...))
		x.open[e.Operation] = s
	case observe.CallFinished:
		s, ok := x.open[e.Operation]
		delete(x.open, e.Operation)
		if !ok {
			_, s = x.tracer.Start(x.parent(ctx), "alan.call", at, trace.WithSpanKind(trace.SpanKindClient),
				trace.WithAttributes(append(callAttrs(e), KeyResumed.Bool(true))...))
		}
		s.SetAttributes(KeyDisposition.String(e.Disposition))
		kind := metric.WithAttributes(KeyCapability.String(e.Capability), KeyTransport.String(e.Transport), KeyDisposition.String(e.Disposition))
		x.calls.Add(ctx, 1, kind)
		if ok {
			x.duration.Record(ctx, e.Duration.Seconds(), kind)
		}
		if u := e.Usage; u != nil {
			for _, t := range []struct {
				key  attribute.Key
				kind string
				n    *int64
			}{{KeyInputTokens, "input", u.InputTokens}, {KeyOutputTokens, "output", u.OutputTokens}} {
				if t.n != nil {
					s.SetAttributes(t.key.Int64(*t.n))
					x.tokens.Record(ctx, float64(*t.n), metric.WithAttributes(KeyTokenType.String(t.kind), KeyCapability.String(e.Capability)))
				}
			}
		}
		if e.Err != "" {
			s.SetStatus(codes.Error, e.Err)
		}
		s.End(at)
	case observe.RunFinished:
		x.endOpen(e.Time)
		if x.run != nil {
			x.run.SetAttributes(KeySteps.Int(e.Steps), KeyDispatches.Int(e.Dispatches), KeyQuiescent.Bool(e.Quiescent))
			if e.Err != "" {
				x.run.SetStatus(codes.Error, e.Err)
			}
			x.run.End(at)
			x.run, x.runCx = nil, nil
		}
	}
}

// parent is the run span's context, or ctx when no run is open.
func (x *Observer) parent(ctx context.Context) context.Context {
	if x.runCx != nil {
		return x.runCx
	}
	return ctx
}

// endOpen ends call spans whose accounting this Observer never saw, which
// happens only when a run returns with a call it could not account. The span
// says so; it does not claim a disposition the store did not record.
func (x *Observer) endOpen(at time.Time) {
	for id, s := range x.open {
		s.SetAttributes(KeyUnfinished.Bool(true))
		s.End(trace.WithTimestamp(at))
		delete(x.open, id)
	}
}

func callAttrs(e observe.Event) []attribute.KeyValue {
	return []attribute.KeyValue{
		KeySubject.String(e.Subject), KeyGeneration.Int64(e.Generation), KeyOperation.String(e.Operation),
		KeyTransport.String(e.Transport), KeyCapability.String(e.Capability),
	}
}
