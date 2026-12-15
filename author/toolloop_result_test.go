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

// The Phase 4M witness loop (alan-research research/structuredresults) ported
// to author.ToolLoop: "inventory" returns text, an int, an enum and a list;
// "note" returns only text.
const resultTurns, resultLots = 3, 2

func lotsField() schema.Field {
	element := schema.Record{"lot": str(8), "qty": {Kind: "int"}}
	n, _ := schema.WorstListBytes(element, resultLots)
	return schema.Field{Kind: "list", MaxItems: resultLots, MaxBytes: n, Element: element}
}

func resultOptions() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Name: "stock", Turns: resultTurns, Instructions: "Check stock, then finish.", ModelCapability: "model",
		TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{
			"inventory": {Capability: "shop", Input: schema.Record{"sku": str(16)}, Output: schema.Record{
				"text": str(128), "stock": {Kind: "int"}, "level": {Kind: "string", MaxBytes: 4, Enum: []string{"ok", "low"}}, "lots": lotsField()}},
			"note": {Capability: "notebook", Input: schema.Record{"memo": str(32)}, Output: schema.Record{"text": str(128)}},
		},
	}
}

func resultProvision(t *testing.T, o author.ToolLoopOptions) runtime.Provision {
	t.Helper()
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("check teapots")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func lots(pairs ...any) schema.Value {
	var out []map[string]schema.Value
	for i := 0; i < len(pairs); i += 2 {
		var qty int64
		switch n := pairs[i+1].(type) {
		case int:
			qty = int64(n)
		case int64:
			qty = n
		}
		out = append(out, map[string]schema.Value{"lot": schema.Text(pairs[i].(string)), "qty": schema.Int(qty)})
	}
	return schema.List(out...)
}

// stockroom counts calls per tool.
type stockroom struct {
	mu    sync.Mutex
	calls map[string]int
}

func (s *stockroom) hit(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[name]++
}

func (s *stockroom) adapters() map[string]effects.Adapter {
	worst := strings.Repeat("<", 8)
	shop := effects.Func("toolloop-result-test/shop/v1", map[string]effects.ToolFunc{
		"inventory": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			s.hit("inventory")
			switch sku := r.Payload["sku"].Text; sku {
			case "teapot":
				return map[string]schema.Value{"text": schema.Text("2 lots"), "stock": schema.Int(7), "level": schema.Text("ok"), "lots": lots("A1", 4, "B2", 3)}, nil
			case "many":
				return map[string]schema.Value{"text": schema.Text("3 lots"), "stock": schema.Int(9), "level": schema.Text("ok"), "lots": lots("D1", 3, "D2", 3, "D3", 3)}, nil
			case strings.Repeat("<", 16):
				return map[string]schema.Value{"text": schema.Text(strings.Repeat("<", 128)), "stock": schema.Int(math.MinInt64), "level": schema.Text("low"), "lots": lots(worst, math.MinInt64, worst, math.MinInt64)}, nil
			}
			return nil, effects.Known("no_such_sku")
		},
	})
	notes := effects.Func("toolloop-result-test/notebook/v1", map[string]effects.ToolFunc{
		"note": func(context.Context, effects.Request) (map[string]schema.Value, error) {
			s.hit("note")
			return map[string]schema.Value{"text": schema.Text("noted")}, nil
		},
	})
	return map[string]effects.Adapter{"shop": shop, "notebook": notes}
}

func TestToolLoopResultDeclaration(t *testing.T) {
	o := resultOptions()
	transcript, err := author.ToolLoopTranscript(o)
	if err != nil {
		t.Fatal(err)
	}
	e := transcript.Element
	if e["stock"].Kind != "int" || e["level"].Kind != "string" || len(e["level"].Enum) != 0 || e["level"].MaxBytes != 4 {
		t.Fatalf("row element %+v", e)
	}
	if _, ok := e["lots"]; ok {
		t.Fatal("a list result is a row column")
	}
	h, err := author.ToolLoopHistory(o)
	if err != nil {
		t.Fatal(err)
	}
	lots := h[author.ToolLoopResultPrefix+"lots"]
	if lots.MaxItems != resultTurns*resultLots || lots.Element["turn"].Kind != "int" || lots.Element["lot"].MaxBytes != 8 {
		t.Fatalf("result history %+v", lots)
	}
	if want, _ := schema.WorstListBytes(lots.Element, resultTurns*resultLots); lots.MaxBytes != want {
		t.Fatalf("result history bytes %d want %d", lots.MaxBytes, want)
	}
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Effects["propose"].Input["result_lots"]; !ok {
		t.Fatal("the model does not receive the result history")
	}
	if _, ok := d.Outputs["result_lots"]; !ok {
		t.Fatal("the result history is not an output")
	}
}

// M1 and M3: the next model request sees the inventory's stock, level and
// lots; the note's rows and every proposal row carry typed defaults, and no
// lot is copied twice. CheckRestarts also stops the run between every two
// commits (M5) and compares with an uninterrupted store.
func TestToolLoopStructuredResultReachesModel(t *testing.T) {
	model := alantest.Model(
		alantest.Call("inventory", map[string]schema.Value{"sku": schema.Text("teapot")}),
		alantest.Call("note", map[string]schema.Value{"memo": schema.Text("checked")}),
		alantest.Finish("7 teapots"),
	)
	s := &stockroom{}
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: resultProvision(t, resultOptions()),
		Adapters: func() map[string]effects.Adapter {
			a := s.adapters()
			a["model"] = model
			return a
		},
	})
	r, ok := snap.Run(listAgent)
	if !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("run %+v", r)
	}
	// Two stores, one call of each tool each.
	if s.calls["inventory"] != 2 || s.calls["note"] != 2 {
		t.Fatalf("calls %v", s.calls)
	}
	requests := model.Requests()
	last := requests[len(requests)-1]
	rows, _ := last.Payload["transcript"].Records()
	for i, row := range rows {
		stock, level := int64(0), ""
		if row["kind"].Text == "result" && row["tool"].Text == "inventory" {
			stock, level = 7, "ok"
		}
		if row["stock"].Number != stock || row["level"].Text != level {
			t.Fatalf("row %d (%s %s): stock %d level %q", i, row["kind"].Text, row["tool"].Text, row["stock"].Number, row["level"].Text)
		}
	}
	got, _ := last.Payload["result_lots"].Records()
	var seen []string
	for _, row := range got {
		seen = append(seen, row["lot"].Text+"@"+string(rune('0'+row["turn"].Number)))
	}
	if strings.Join(seen, ",") != "A1@0,B2@0" {
		t.Fatalf("result history seen by the model %v", seen)
	}
}

// M4: a list over MaxItems (schema_invalid) and a known outcome both leave
// typed defaults and the disposition as the row text, copy no lot, and the
// loop continues.
func TestToolLoopInvalidResultsCarryDefaults(t *testing.T) {
	model := alantest.Model(
		alantest.Call("inventory", map[string]schema.Value{"sku": schema.Text("many")}),
		alantest.Call("inventory", map[string]schema.Value{"sku": schema.Text("kettle")}),
		alantest.Finish("none"),
	)
	s := &stockroom{}
	snap := alantest.Run(t, alantest.Agent{
		Provision: resultProvision(t, resultOptions()),
		Adapters: func() map[string]effects.Adapter {
			a := s.adapters()
			a["model"] = model
			return a
		},
	})
	r, _ := snap.Run(listAgent)
	if r == nil || r.Projection.Status != "succeeded" || s.calls["inventory"] != 2 {
		t.Fatalf("run %+v calls %v", r, s.calls)
	}
	rows, _ := r.Projection.Data["transcript"].Records()
	var texts []string
	for _, row := range rows {
		if row["kind"].Text == "result" {
			texts = append(texts, row["text"].Text)
			if row["stock"].Number != 0 || row["level"].Text != "" {
				t.Fatalf("invalid result row %v", row)
			}
		}
	}
	if strings.Join(texts, ",") != "schema_invalid,no_such_sku" {
		t.Fatalf("result texts %v", texts)
	}
	if got, _ := r.Projection.Data["result_lots"].Records(); len(got) != 0 {
		t.Fatalf("lots copied from invalid results: %v", got)
	}
}

// M6: adversarial results on every turn (strings at their bound in escaped
// characters, ints at MinInt64, lists at MaxItems) fill the transcript and the
// result history without stranding the run, which ends by the turn rule.
func TestToolLoopWorstCaseResultsCannotStrand(t *testing.T) {
	worst := alantest.Proposal{Tool: "inventory", Text: strings.Repeat("<", 128), Args: map[string]schema.Value{"sku": schema.Text(strings.Repeat("<", 16)), "memo": schema.Text(strings.Repeat("<", 32))}}
	model := alantest.Model(worst, worst, worst)
	s := &stockroom{}
	snap := alantest.Run(t, alantest.Agent{
		Provision: resultProvision(t, resultOptions()),
		Adapters: func() map[string]effects.Adapter {
			a := s.adapters()
			a["model"] = model
			return a
		},
	})
	r, _ := snap.Run(listAgent)
	if r == nil || r.Projection.Status != "failed" || s.calls["inventory"] != resultTurns {
		t.Fatalf("run %+v calls %v", r, s.calls)
	}
	if got, _ := r.Projection.Data["result_lots"].Records(); len(got) != resultTurns*resultLots {
		t.Fatalf("result history rows %d", len(got))
	}
}

// Through the Claude Messages adapter against a loopback endpoint: the
// second request carries the inventory's stock in the transcript and its
// lots in result_lots.
func TestToolLoopResultsThroughMessagesAdapter(t *testing.T) {
	replies := []string{
		`{"tool":"inventory","text":"","sku":"teapot","memo":""}`,
		`{"tool":"finish","text":"7","sku":"","memo":""}`,
	}
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		turn := len(bodies)
		bodies = append(bodies, string(raw))
		mu.Unlock()
		reply := replies[min(turn, len(replies)-1)]
		text, _ := json.Marshal(reply)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_`+string(rune('a'+turn))+`","type":"message","role":"assistant","model":"loopback","stop_reason":"end_turn","content":[{"type":"text","text":`+string(text)+`}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()
	model, err := anthropic.New(anthropic.Config{APIKey: "loopback-key", Model: "loopback", Endpoint: server.URL, MaxOutputTokens: 256, MaxResponseBytes: 1 << 16})
	if err != nil {
		t.Fatal(err)
	}
	s := &stockroom{}
	snap := alantest.Run(t, alantest.Agent{
		Provision: resultProvision(t, resultOptions()),
		Adapters: func() map[string]effects.Adapter {
			a := s.adapters()
			a["model"] = model
			return a
		},
	})
	r, _ := snap.Run(listAgent)
	if r == nil || r.Projection.Status != "succeeded" || len(bodies) != 2 {
		t.Fatalf("run %+v bodies %d", r, len(bodies))
	}
	if !strings.Contains(bodies[1], `\"result_lots\":[{\"lot\":\"A1\",\"qty\":4,\"turn\":0},{\"lot\":\"B2\",\"qty\":3,\"turn\":0}]`) {
		t.Fatalf("second request lacks the lots: %s", bodies[1])
	}
	if !strings.Contains(bodies[1], `\"level\":\"ok\"`) || !strings.Contains(bodies[1], `\"stock\":7`) {
		t.Fatalf("second request lacks the result fields: %s", bodies[1])
	}
}
