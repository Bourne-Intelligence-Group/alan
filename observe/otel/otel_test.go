package otel_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/observe"
	alanotel "github.com/Bourne-Intelligence-Group/alan/observe/otel"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var question = schema.Record{"q": {Kind: "string", MaxBytes: 32}}
var reply = schema.Record{"a": {Kind: "string", MaxBytes: 32}}

// model answers every request and reports fixed token usage.
type model struct{}

func (model) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "model/v1", MaxResponseBytes: 128}, nil
}

func (model) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	in, out := int64(12), int64(5)
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated",
		Payload: map[string]schema.Value{"a": schema.Text("yes")}, Usage: &effects.Usage{InputTokens: &in, OutputTokens: &out}}
}

type harness struct {
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
	obs    *alanotel.Observer
}

func newHarness(t *testing.T) harness {
	t.Helper()
	h := harness{spans: tracetest.NewInMemoryExporter(), reader: sdkmetric.NewManualReader()}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(h.spans))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(h.reader))
	var err error
	if h.obs, err = alanotel.New(alanotel.Options{TracerProvider: tp, MeterProvider: mp}); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h harness) metrics(t *testing.T) map[string]metricdata.Aggregation {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := h.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]metricdata.Aggregation{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m.Data
		}
	}
	return out
}

func attrs(kv []attribute.KeyValue) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, a := range kv {
		m[a.Key] = a.Value
	}
	return m
}

func newStore(t *testing.T) string {
	t.Helper()
	a, err := author.Compile(author.Definition{
		Name: "asker", Outputs: reply,
		Effects: map[string]author.Effect{"ask": {Capability: "model", Input: question, Output: reply}},
		Steps: []author.Step{
			author.Request("call", "ask", map[string]author.Expr{"q": author.String("ready?")}, nil),
			author.Await("ask", "call", map[string]string{"a": "a"}),
			author.Success(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"asker": {Artifact: a}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func run(t *testing.T, path string, o observe.Observer) runtime.RunReport {
	t.Helper()
	s, err := runtime.Open(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 10, Adapters: map[string]effects.Adapter{"model": model{}}, Observer: o})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A run through a real store produces one run span with one call span under
// it, and the step, call, latency and GenAI token metrics.
func TestRunThroughStore(t *testing.T) {
	h := newHarness(t)
	report := run(t, newStore(t), h.obs)

	spans := h.spans.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("spans %d: %+v", len(spans), spans)
	}
	call, root := spans[0], spans[1]
	if root.Name != "alan.run" || call.Name != "alan.call" || call.Parent.SpanID() != root.SpanContext.SpanID() {
		t.Fatalf("span tree: %s parent=%s, %s id=%s", call.Name, call.Parent.SpanID(), root.Name, root.SpanContext.SpanID())
	}
	ca := attrs(call.Attributes)
	if ca[alanotel.KeyCapability].AsString() != "model" || ca[alanotel.KeyDisposition].AsString() != "validated" ||
		ca[alanotel.KeyInputTokens].AsInt64() != 12 || ca[alanotel.KeyOutputTokens].AsInt64() != 5 || ca[alanotel.KeySubject].AsString() != "asker" {
		t.Fatalf("call attributes %v", ca)
	}
	ra := attrs(root.Attributes)
	if ra[alanotel.KeySteps].AsInt64() != int64(report.Steps) || !ra[alanotel.KeyQuiescent].AsBool() {
		t.Fatalf("run attributes %v report %+v", ra, report)
	}

	m := h.metrics(t)
	var steps int64
	for _, p := range m[alanotel.MetricSteps].(metricdata.Sum[int64]).DataPoints {
		steps += p.Value
	}
	if steps != int64(report.Steps) {
		t.Fatalf("steps metric %d, report %d", steps, report.Steps)
	}
	calls := m[alanotel.MetricCalls].(metricdata.Sum[int64]).DataPoints
	if len(calls) != 1 || calls[0].Value != 1 {
		t.Fatalf("calls %+v", calls)
	}
	if d, _ := calls[0].Attributes.Value(alanotel.KeyDisposition); d.AsString() != "validated" {
		t.Fatalf("call disposition %v", d)
	}
	if n := m[alanotel.MetricCallDuration].(metricdata.Histogram[float64]).DataPoints[0].Count; n != 1 {
		t.Fatalf("latency samples %d", n)
	}
	tokens := map[string]float64{}
	for _, p := range m[alanotel.MetricTokenUsage].(metricdata.Histogram[float64]).DataPoints {
		k, _ := p.Attributes.Value(alanotel.KeyTokenType)
		tokens[k.AsString()] += p.Sum
	}
	if tokens["input"] != 12 || tokens["output"] != 5 {
		t.Fatalf("tokens %v", tokens)
	}
}

// A finished store's next run is a span with no calls, and replay emits
// nothing at all.
func TestQuiescentRunAndReplay(t *testing.T) {
	path := newStore(t)
	run(t, path, nil)
	h := newHarness(t)
	run(t, path, h.obs)
	if _, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if spans := h.spans.GetSpans(); len(spans) != 1 || spans[0].Name != "alan.run" {
		t.Fatalf("spans %+v", spans)
	}
}

// A call accounted without a start this Observer saw is marked resumed and
// has no latency sample; a call still open when its run ends is marked
// unfinished and gets no disposition.
func TestResumedAndUnfinishedCalls(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	ctx := t.Context()
	h.obs.Observe(ctx, observe.Event{Kind: observe.RunStarted, Time: now})
	h.obs.Observe(ctx, observe.Event{Kind: observe.CallFinished, Time: now, Operation: "old", Capability: "model", Transport: "adapter", Disposition: "unknown"})
	h.obs.Observe(ctx, observe.Event{Kind: observe.CallStarted, Time: now, Operation: "new", Capability: "notes", Transport: "adapter"})
	h.obs.Observe(ctx, observe.Event{Kind: observe.RunFinished, Time: now.Add(time.Second), Err: "boom"})

	byOp := map[string]map[attribute.Key]attribute.Value{}
	for _, s := range h.spans.GetSpans() {
		a := attrs(s.Attributes)
		byOp[a[alanotel.KeyOperation].AsString()] = a
		if s.Name == "alan.run" && s.Status.Description != "boom" {
			t.Fatalf("run status %+v", s.Status)
		}
	}
	if old := byOp["old"]; !old[alanotel.KeyResumed].AsBool() || old[alanotel.KeyDisposition].AsString() != "unknown" {
		t.Fatalf("resumed call %v", old)
	}
	if n := byOp["new"]; !n[alanotel.KeyUnfinished].AsBool() || n[alanotel.KeyDisposition].Type() != attribute.INVALID {
		t.Fatalf("unfinished call %v", n)
	}
	if _, ok := h.metrics(t)[alanotel.MetricCallDuration]; ok {
		t.Fatal("a resumed call recorded a latency")
	}
}
