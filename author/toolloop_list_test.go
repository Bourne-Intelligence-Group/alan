package author_test

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// The Phase 4L witness loop (alan-research research/structuredtools) ported
// to author.ToolLoop: an "order" tool takes a list of {sku, qty}.
const listTurns, listItems = 3, 3

var listAgent = runtime.RunID{Subject: "agent", Generation: 1}

func itemsField() schema.Field {
	return schema.Field{Kind: "list", MaxItems: listItems, MaxBytes: 1024, Element: schema.Record{"sku": str(16), "qty": {Kind: "int"}}}
}

func listOptions() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Name: "orders", Turns: listTurns, Instructions: "Order what the task asks for, then finish.", ModelCapability: "model",
		TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{
			"order": {Capability: "shop", Input: schema.Record{"items": itemsField()}, Output: schema.Record{"text": str(128)}},
			"note":  {Capability: "notebook", Input: schema.Record{"body": str(32)}, Output: schema.Record{"text": str(128)}},
		},
	}
}

func items(rows ...any) schema.Value {
	var out []map[string]schema.Value
	for i := 0; i < len(rows); i += 2 {
		out = append(out, map[string]schema.Value{"sku": schema.Text(rows[i].(string)), "qty": schema.Int(int64(rows[i+1].(int)))})
	}
	return schema.List(out...)
}

func listProvision(t *testing.T) runtime.Provision {
	t.Helper()
	d, err := author.ToolLoop(listOptions())
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("two pens, one pad")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// shop records every list it receives, in call order.
type shop struct {
	mu       sync.Mutex
	received []schema.Value
}

func (s *shop) adapter() effects.Adapter {
	return effects.Func("toolloop-list-test/shop/v1", map[string]effects.ToolFunc{
		"order": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			s.mu.Lock()
			s.received = append(s.received, r.Payload["items"].Clone())
			s.mu.Unlock()
			n, _ := r.Payload["items"].Len()
			return map[string]schema.Value{"text": schema.Text("ordered " + string(rune('0'+n)) + " lines")}, nil
		},
	})
}

func notebook() effects.Adapter {
	return effects.Func("toolloop-list-test/notebook/v1", map[string]effects.ToolFunc{
		"note": func(context.Context, effects.Request) (map[string]schema.Value, error) {
			return map[string]schema.Value{"text": schema.Text("noted")}, nil
		},
	})
}

func TestToolLoopHistoryDeclaration(t *testing.T) {
	h, err := author.ToolLoopHistory(listOptions())
	if err != nil {
		t.Fatal(err)
	}
	f, ok := h["history_items"]
	if len(h) != 1 || !ok || f.MaxItems != listTurns*listItems || f.Element["turn"].Kind != "int" || f.Element["sku"].MaxBytes != 16 {
		t.Fatalf("histories %+v", h)
	}
	if want, _ := schema.WorstListBytes(f.Element, f.MaxItems); f.MaxBytes != want {
		t.Fatalf("history MaxBytes %d, want %d", f.MaxBytes, want)
	}
	transcript, err := author.ToolLoopTranscript(listOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := transcript.Element["items"]; ok {
		t.Fatal("transcript row holds a list")
	}
	if _, ok := transcript.Element["body"]; !ok {
		t.Fatal("transcript row lost a scalar argument")
	}
	d, err := author.ToolLoop(listOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Effects["propose"].Input["history_items"]; !ok {
		t.Fatal("model input lacks the history")
	}
	if got := d.Effects["propose"].Output["items"]; got.Kind != "list" || got.MaxItems != listItems {
		t.Fatalf("proposal items %+v", got)
	}
	if _, ok := d.Outputs["history_items"]; !ok {
		t.Fatal("history is not an output")
	}
	scalar, err := author.ToolLoopHistory(boundOptions())
	if err != nil || len(scalar) != 0 {
		t.Fatalf("scalar loop histories %v %v", scalar, err)
	}
}

// S1, S2, S4: two orders reach the tool equal to the proposed lists, in
// order; the third model request sees all three earlier elements with their
// turns; the run survives a stop after every committed step without a second
// call (CheckRestarts) and Replay agrees.
func TestToolLoopListArgumentReachesToolAndModel(t *testing.T) {
	first, second := items("pen", 2, "ink", 1), items("pad", 1)
	model := alantest.Model(
		alantest.Call("order", map[string]schema.Value{"items": first}),
		alantest.Call("order", map[string]schema.Value{"items": second}),
		alantest.Finish("ordered"),
	)
	s := &shop{}
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: listProvision(t),
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{"model": model, "shop": s.adapter(), "notebook": notebook()}
		},
	})
	r, ok := snap.Run(listAgent)
	if !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("run %+v", r)
	}
	// CheckRestarts runs two stores; each received both lists once, in order.
	if len(s.received) != 4 {
		t.Fatalf("shop calls %d, want 4", len(s.received))
	}
	for i, want := range []schema.Value{first, second, first, second} {
		if !s.received[i].Equal(want) {
			t.Fatalf("call %d: got %+v want %+v", i, s.received[i], want)
		}
	}
	requests := model.Requests()
	last := requests[len(requests)-1]
	rows, _ := last.Payload["history_items"].Records()
	var seen []string
	for _, row := range rows {
		seen = append(seen, row["sku"].Text+"@"+string(rune('0'+row["turn"].Number)))
	}
	if strings.Join(seen, ",") != "pen@0,ink@0,pad@1" {
		t.Fatalf("third request history %v", seen)
	}
	history, _ := r.Projection.Data["history_items"].Records()
	if len(history) != 3 {
		t.Fatalf("history output rows %d", len(history))
	}
}

// S3: a proposed list over MaxItems is an invalid observation; the run fails
// and requests no tool.
func TestToolLoopOverlongListFailsTheRun(t *testing.T) {
	s := &shop{}
	model := alantest.Model(alantest.Call("order", map[string]schema.Value{"items": items("a", 1, "b", 1, "c", 1, "d", 1)}))
	snap := alantest.Run(t, alantest.Agent{
		Provision: listProvision(t),
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{"model": model, "shop": s.adapter(), "notebook": notebook()}
		},
	})
	r, _ := snap.Run(listAgent)
	if r == nil || r.Projection.Status != "failed" || len(s.received) != 0 {
		t.Fatalf("run %+v, shop calls %d", r, len(s.received))
	}
}

// S6 for histories: a model filling every list to MaxItems with escaped
// strings and extreme ints, on every turn, cannot overflow a history. The run
// uses every turn and ends by the loop's rule.
func TestToolLoopWorstCaseHistoryCannotStrand(t *testing.T) {
	sku := strings.Repeat("<", 16)
	worst := schema.List(
		map[string]schema.Value{"sku": schema.Text(sku), "qty": schema.Int(math.MinInt64)},
		map[string]schema.Value{"sku": schema.Text(sku), "qty": schema.Int(math.MinInt64)},
		map[string]schema.Value{"sku": schema.Text(sku), "qty": schema.Int(math.MinInt64)},
	)
	call := alantest.Proposal{Tool: "order", Text: strings.Repeat("<", 128), Args: map[string]schema.Value{"items": worst, "body": schema.Text(strings.Repeat("<", 32))}}
	s := &shop{}
	model := alantest.Model(call, call, call)
	snap := alantest.Run(t, alantest.Agent{
		Provision: listProvision(t),
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{"model": model, "shop": s.adapter(), "notebook": notebook()}
		},
	})
	r, _ := snap.Run(listAgent)
	if r == nil || r.Projection.Status != "failed" {
		t.Fatalf("run %+v", r)
	}
	if rows, _ := r.Projection.Data["history_items"].Records(); len(rows) != listTurns*listItems {
		t.Fatalf("history rows %d", len(rows))
	}
}

// The same loop through the Claude Messages adapter against a loopback
// endpoint: the request schema declares items as an array of objects, the
// model's next request carries history_items, and the tool gets the list.
func TestToolLoopListThroughMessagesAdapter(t *testing.T) {
	replies := []string{
		`{"tool":"order","text":"","body":"","items":[{"sku":"pen","qty":2}]}`,
		`{"tool":"finish","text":"done","body":"","items":[]}`,
	}
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		turn := len(bodies)
		bodies = append(bodies, string(raw))
		mu.Unlock()
		reply := `{"tool":"finish","text":"late","body":"","items":[]}`
		if turn < len(replies) {
			reply = replies[turn]
		}
		text, _ := json.Marshal(reply)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_`+string(rune('a'+turn))+`","type":"message","role":"assistant","model":"loopback","stop_reason":"end_turn","content":[{"type":"text","text":`+string(text)+`}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()
	model, err := anthropic.New(anthropic.Config{APIKey: "loopback-key", Model: "loopback", Endpoint: server.URL, MaxOutputTokens: 256, MaxResponseBytes: 1 << 16})
	if err != nil {
		t.Fatal(err)
	}
	s := &shop{}
	snap := alantest.Run(t, alantest.Agent{
		Provision: listProvision(t),
		Adapters: func() map[string]effects.Adapter {
			return map[string]effects.Adapter{"model": model, "shop": s.adapter(), "notebook": notebook()}
		},
	})
	r, _ := snap.Run(listAgent)
	if r == nil || r.Projection.Status != "succeeded" || len(s.received) != 1 || !s.received[0].Equal(items("pen", 2)) {
		t.Fatalf("run %+v shop %+v", r, s.received)
	}
	if len(bodies) != 2 {
		t.Fatalf("model contacts %d", len(bodies))
	}
	if !strings.Contains(bodies[0], `"items":{"items":{"additionalProperties":false,"properties":{"qty":{"type":"integer"},"sku":{"type":"string"}},"required":["qty","sku"],"type":"object"},"type":"array"}`) {
		t.Fatalf("first request schema %s", bodies[0])
	}
	if !strings.Contains(bodies[1], `\"history_items\":[{\"qty\":2,\"sku\":\"pen\",\"turn\":0}]`) {
		t.Fatalf("second request lacks the history: %s", bodies[1])
	}
}
