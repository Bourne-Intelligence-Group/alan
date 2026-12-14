//go:build integration

package anthropic_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// transcriptField is the bounded transcript a tool loop retains: one row per
// proposal or result (docs: alan-research phase4a).
func transcriptField() schema.Field {
	return schema.Field{Kind: "list", MaxItems: 4, MaxBytes: 4096, Element: schema.Record{
		"turn": {Kind: "int"},
		"kind": {Kind: "string", MaxBytes: 16, Enum: []string{"proposal", "result"}},
		"tool": {Kind: "string", MaxBytes: 32},
		"text": {Kind: "string", MaxBytes: 256},
	}}
}

func proposalRequest(t *testing.T, rows ...map[string]schema.Value) effects.Request {
	t.Helper()
	in, err := (schema.Record{"instructions": {Kind: "string", MaxBytes: 1000}, "task": {Kind: "string", MaxBytes: 256}, "transcript": transcriptField()}).Retain()
	if err != nil {
		t.Fatal(err)
	}
	out, err := (schema.Record{"tool": {Kind: "string", MaxBytes: 32, Enum: []string{"search", "note", "finish"}}, "query": {Kind: "string", MaxBytes: 128}, "text": {Kind: "string", MaxBytes: 256}}).Retain()
	if err != nil {
		t.Fatal(err)
	}
	return effects.Request{ID: "local", Key: "global-key", Capability: "model", Effect: "propose", Input: in, Output: out, Payload: map[string]schema.Value{
		"instructions": schema.Text("choose the next tool"),
		"task":         schema.Text("find the opening date"),
		"transcript":   schema.List(rows...),
	}}
}

var history = []map[string]schema.Value{
	{"turn": schema.Int(0), "kind": schema.Text("proposal"), "tool": schema.Text("search"), "text": schema.Text("opening date")},
	{"turn": schema.Int(0), "kind": schema.Text("result"), "tool": schema.Text("search"), "text": schema.Text("opens 2027-01-04")},
}

func newAdapter(t *testing.T, endpoint string) *anthropic.Adapter {
	t.Helper()
	a, err := anthropic.New(anthropic.Config{APIKey: "runtime-secret", Model: "m", Endpoint: endpoint, MaxOutputTokens: 64, MaxResponseBytes: 8192})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// The transcript is sent as an array of objects in the user turn, in retained
// row order, and the tool enum is sent as the output schema's enum.
func TestTranscriptInputAndToolEnumOnTheWire(t *testing.T) {
	a := newAdapter(t, "http://127.0.0.1:1")
	p, err := a.Prepare(proposalRequest(t, history...))
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []struct{ Role, Content string } `json:"messages"`
		Output   struct {
			Format struct {
				Schema struct {
					Properties map[string]struct {
						Enum []string `json:"enum"`
					} `json:"properties"`
				} `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if err = json.Unmarshal([]byte(p.Wire), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 1 || body.Messages[0].Role != "user" {
		t.Fatalf("messages %+v", body.Messages)
	}
	want := `{"task":"find the opening date","transcript":[{"kind":"proposal","text":"opening date","tool":"search","turn":0},{"kind":"result","text":"opens 2027-01-04","tool":"search","turn":0}]}`
	if body.Messages[0].Content != want {
		t.Fatalf("user turn\n got %s\nwant %s", body.Messages[0].Content, want)
	}
	// Retained enums are canonical (sorted), so the order is the retained one.
	if got := body.Output.Format.Schema.Properties["tool"].Enum; len(got) != 3 || got[0] != "finish" || got[1] != "note" || got[2] != "search" {
		t.Fatalf("tool enum %v", got)
	}
	again, err := a.Prepare(proposalRequest(t, history...))
	if err != nil || again.Wire != p.Wire || again.Digest != p.Digest {
		t.Fatal("prepared request is not deterministic")
	}
	empty, err := a.Prepare(proposalRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(empty.Wire), &body); err != nil || body.Messages[0].Content != `{"task":"find the opening date","transcript":[]}` {
		t.Fatalf("empty transcript %q %v", body.Messages[0].Content, err)
	}
}

// A scalar request keeps the exact user turn it had before lists were accepted.
func TestScalarRecordInputUnchanged(t *testing.T) {
	in, _ := (schema.Record{"instructions": {Kind: "string", MaxBytes: 100}, "query": {Kind: "string", MaxBytes: 100}, "limit": {Kind: "int"}, "strict": {Kind: "bool"}}).Retain()
	out, _ := (schema.Record{"answer": {Kind: "string", MaxBytes: 100}}).Retain()
	r := effects.Request{ID: "local", Key: "k", Capability: "model", Effect: "e", Input: in, Output: out, Payload: map[string]schema.Value{"instructions": schema.Text("i"), "query": schema.Text("q"), "limit": schema.Int(3), "strict": schema.Bool(true)}}
	p, err := newAdapter(t, "http://127.0.0.1:1").Prepare(r)
	if err != nil {
		t.Fatal(err)
	}
	const wire = `{"max_tokens":64,"messages":[{"content":"{\"limit\":3,\"query\":\"q\",\"strict\":true}","role":"user"}],"model":"m","output_config":{"format":{"schema":{"additionalProperties":false,"properties":{"answer":{"type":"string"}},"required":["answer"],"type":"object"},"type":"json_schema"}},"system":"i"}`
	if p.Wire != wire {
		t.Fatalf("scalar wire changed\n got %s\nwant %s", p.Wire, wire)
	}
}

func TestTranscriptPrepareRejections(t *testing.T) {
	a := newAdapter(t, "http://127.0.0.1:1")
	over := append(append(append([]map[string]schema.Value{}, history...), history...), history[0])
	if _, err := a.Prepare(proposalRequest(t, over...)); err == nil {
		t.Fatal("transcript over MaxItems prepared")
	}
	bad := proposalRequest(t, map[string]schema.Value{"turn": schema.Int(0), "kind": schema.Text("thought"), "tool": schema.Text("x"), "text": schema.Text("y")})
	if _, err := a.Prepare(bad); err == nil {
		t.Fatal("row outside its element schema prepared")
	}
	// A list output has been accepted since v0.3.0 (ALN-98): it is sent as an
	// array of closed objects. Before, it was refused.
	r := proposalRequest(t)
	listOut, _ := (schema.Record{"rows": transcriptField()}).Retain()
	r.Output = listOut
	p, err := a.Prepare(r)
	if err != nil || !strings.Contains(p.Wire, `"rows":{"items":{"additionalProperties":false,`) || !strings.Contains(p.Wire, `"type":"array"`) {
		t.Fatalf("list output: err %v wire %s", err, p.Wire)
	}
}

// The model's proposal is returned, never executed. A tool outside the enum is
// schema_invalid, so the program receives valid=false and typed defaults.
func TestProposalDispositions(t *testing.T) {
	envelope := func(text string) string {
		return `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":` + text + `}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`
	}
	for _, tc := range []struct{ name, text, want, tool string }{
		{"declared tool", `"{\"tool\":\"search\",\"query\":\"opening date\",\"text\":\"\"}"`, "validated", "search"},
		{"finish", `"{\"tool\":\"finish\",\"query\":\"\",\"text\":\"2027-01-04\"}"`, "validated", "finish"},
		{"undeclared tool", `"{\"tool\":\"delete_everything\",\"query\":\"*\",\"text\":\"\"}"`, "schema_invalid", ""},
		{"missing argument", `"{\"tool\":\"search\",\"text\":\"\"}"`, "schema_invalid", ""},
		{"extra field", `"{\"tool\":\"search\",\"query\":\"q\",\"text\":\"\",\"shell\":\"rm\"}"`, "schema_invalid", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, envelope(tc.text)) }))
			defer server.Close()
			a := newAdapter(t, server.URL)
			p, err := a.Prepare(proposalRequest(t, history...))
			if err != nil {
				t.Fatal(err)
			}
			c := a.Execute(context.Background(), p)
			if c.Disposition != tc.want || c.Payload["tool"].Text != tc.tool {
				t.Fatalf("got %s %+v", c.Disposition, c.Payload)
			}
			if err := anthropic.VerifyResponseEvidence(p, c); err != nil {
				t.Fatalf("evidence: %v", err)
			}
		})
	}
}
