package effects

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func funcRequest(effect string, payload map[string]schema.Value) Request {
	return Request{
		ID: "op-1", Key: "key-1", Capability: "corpus", Effect: effect,
		Input:   schema.Retained{ID: "in", Record: schema.Record{"query": {Kind: "string", MaxBytes: 16}}},
		Output:  schema.Retained{ID: "out", Record: schema.Record{"text": {Kind: "string", MaxBytes: 64}}},
		Payload: payload,
	}
}

func TestFuncPrepareRefusesBeforeAnyAttempt(t *testing.T) {
	calls := 0
	a := Func("test/corpus/v1", map[string]ToolFunc{"search": func(context.Context, Request) (map[string]schema.Value, error) {
		calls++
		return nil, nil
	}})
	for name, r := range map[string]Request{
		"undeclared effect": funcRequest("delete", map[string]schema.Value{"query": schema.Text("x")}),
		"missing argument":  funcRequest("search", map[string]schema.Value{}),
		"over bound":        funcRequest("search", map[string]schema.Value{"query": schema.Text(strings.Repeat("x", 17))}),
		"wrong kind":        funcRequest("search", map[string]schema.Value{"query": schema.Int(1)}),
	} {
		if _, err := a.Prepare(r); err == nil {
			t.Errorf("%s: prepared", name)
		}
	}
	if _, err := Func("", map[string]ToolFunc{"search": nil}).Prepare(funcRequest("search", map[string]schema.Value{"query": schema.Text("x")})); err == nil {
		t.Error("empty protocol prepared")
	}
	if _, err := FuncWith(FuncOptions{Protocol: "p", Effects: map[string]ToolFunc{"search": func(context.Context, Request) (map[string]schema.Value, error) { return nil, nil }}, MaxResponseBytes: MaxWireBytes + 1}).Prepare(funcRequest("search", map[string]schema.Value{"query": schema.Text("x")})); err == nil {
		t.Error("oversized response bound prepared")
	}
	if calls != 0 {
		t.Fatalf("Prepare called the function %d times", calls)
	}
}

func TestFuncPrepareIsExactAndChecked(t *testing.T) {
	a := Func("test/corpus/v1", map[string]ToolFunc{"search": func(context.Context, Request) (map[string]schema.Value, error) { return nil, nil }})
	r := funcRequest("search", map[string]schema.Value{"query": schema.Text("sqlite")})
	p, err := a.Prepare(r)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Request, r) || p.Protocol != "test/corpus/v1" || p.MaxResponseBytes != DefaultFuncResponseBytes || CheckPrepared(p) != nil {
		t.Fatalf("prepared %+v", p)
	}
}

func TestFuncExecuteDispositions(t *testing.T) {
	r := funcRequest("search", map[string]schema.Value{"query": schema.Text("sqlite")})
	for _, c := range []struct {
		name        string
		fn          ToolFunc
		disposition string
		payload     bool
	}{
		{"success", func(context.Context, Request) (map[string]schema.Value, error) {
			return map[string]schema.Value{"text": schema.Text("hit")}, nil
		}, "validated", true},
		{"known", func(context.Context, Request) (map[string]schema.Value, error) { return nil, Known("no_match") }, "no_match", false},
		{"wrapped known", func(context.Context, Request) (map[string]schema.Value, error) {
			return nil, fmt.Errorf("search: %w", Known("no_match"))
		}, "no_match", false},
		{"plain error is unknown", func(context.Context, Request) (map[string]schema.Value, error) {
			return map[string]schema.Value{"text": schema.Text("partial")}, errors.New("connection reset")
		}, "unknown", false},
		{"context error is unknown", func(ctx context.Context, _ Request) (map[string]schema.Value, error) {
			return nil, context.DeadlineExceeded
		}, "unknown", false},
		{"known validated is unknown", func(context.Context, Request) (map[string]schema.Value, error) { return nil, Known("validated") }, "unknown", false},
		{"known unknown is unknown", func(context.Context, Request) (map[string]schema.Value, error) { return nil, Known("unknown") }, "unknown", false},
		{"known empty is unknown", func(context.Context, Request) (map[string]schema.Value, error) { return nil, Known("") }, "unknown", false},
		{"known oversized is unknown", func(context.Context, Request) (map[string]schema.Value, error) {
			return nil, Known(strings.Repeat("x", 129))
		}, "unknown", false},
		{"known invalid utf8 is unknown", func(context.Context, Request) (map[string]schema.Value, error) { return nil, Known("\xff") }, "unknown", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := Func("test/corpus/v1", map[string]ToolFunc{"search": c.fn})
			p, err := a.Prepare(r)
			if err != nil {
				t.Fatal(err)
			}
			got := a.Execute(context.Background(), p)
			if got.ID != r.ID || got.Key != r.Key || got.Disposition != c.disposition || (got.Payload != nil) != c.payload {
				t.Fatalf("candidate %+v", got)
			}
		})
	}
}

func TestFuncDoesNotCallAfterContextEnded(t *testing.T) {
	called := false
	a := Func("test/corpus/v1", map[string]ToolFunc{"search": func(context.Context, Request) (map[string]schema.Value, error) {
		called = true
		return nil, nil
	}})
	p, err := a.Prepare(funcRequest("search", map[string]schema.Value{"query": schema.Text("x")}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := a.Execute(ctx, p)
	if called || got.Disposition != NotCalledDisposition {
		t.Fatalf("called=%v candidate=%+v", called, got)
	}
}

func TestFuncGetsItsOwnCopyOfTheRequest(t *testing.T) {
	a := Func("test/corpus/v1", map[string]ToolFunc{"search": func(_ context.Context, r Request) (map[string]schema.Value, error) {
		r.Payload["query"] = schema.Text("changed")
		return map[string]schema.Value{"text": schema.Text("ok")}, nil
	}})
	p, err := a.Prepare(funcRequest("search", map[string]schema.Value{"query": schema.Text("x")}))
	if err != nil {
		t.Fatal(err)
	}
	a.Execute(context.Background(), p)
	if p.Request.Payload["query"].Text != "x" {
		t.Fatal("function changed the prepared request")
	}
}

func TestFuncCopiesItsEffectMap(t *testing.T) {
	fns := map[string]ToolFunc{"search": func(context.Context, Request) (map[string]schema.Value, error) { return nil, nil }}
	a := Func("test/corpus/v1", fns)
	delete(fns, "search")
	if _, err := a.Prepare(funcRequest("search", map[string]schema.Value{"query": schema.Text("x")})); err != nil {
		t.Fatalf("caller's map change reached the adapter: %v", err)
	}
}
