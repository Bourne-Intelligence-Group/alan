//go:build integration

package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func request(t *testing.T) effects.Request {
	t.Helper()
	in, _ := (schema.Record{"instructions": {Kind: "string", MaxBytes: 1000}, "input": {Kind: "string", MaxBytes: 1000}}).Retain()
	out, _ := (schema.Record{"kind": {Kind: "string", MaxBytes: 30, Enum: []string{"lookup", "clarify"}}, "query": {Kind: "string", MaxBytes: 100}}).Retain()
	return effects.Request{ID: "local", Key: "global-key", Capability: "model", Effect: "plan", Input: in, Output: out, Payload: map[string]schema.Value{"instructions": schema.Text("retained instructions"), "input": schema.Text("complete question")}}
}

const validBody = `{"id":"msg_1","type":"message","role":"assistant","model":"returned-model","content":[{"type":"thinking","thinking":"","signature":"sig"},{"type":"text","text":"{\"kind\":\"lookup\",\"query\":\"durability\"}"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":8,"cache_read_input_tokens":0}}`

func TestMessagesProtocol(t *testing.T) {
	var contacts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacts.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		if body["model"] != "explicit-model" || body["system"] != "retained instructions" || body["max_tokens"] != float64(512) {
			t.Errorf("wire %s", raw)
		}
		messages := body["messages"].([]any)
		if len(messages) != 1 || messages[0].(map[string]any)["role"] != "user" || messages[0].(map[string]any)["content"] != "complete question" {
			t.Errorf("incomplete input: %s", raw)
		}
		for _, field := range []string{"tools", "tool_choice", "thinking", "temperature", "stream"} {
			if _, ok := body[field]; ok {
				t.Errorf("unexpected %s", field)
			}
		}
		if r.Header.Get("X-Api-Key") != "runtime-secret" || r.Header.Get("Anthropic-Version") != anthropic.APIVersion || r.Header.Get("Authorization") != "" {
			t.Error("missing runtime authorization or API version")
		}
		output := body["output_config"].(map[string]any)
		if output["effort"] != "low" {
			t.Errorf("effort %v", output["effort"])
		}
		f := output["format"].(map[string]any)
		outputSchema := f["schema"].(map[string]any)
		properties := outputSchema["properties"].(map[string]any)
		if f["type"] != "json_schema" || outputSchema["additionalProperties"] != false || len(outputSchema["required"].([]any)) != 2 || len(properties) != 2 {
			t.Errorf("incorrect closed payload schema %v", f)
		}
		w.Header().Set("request-id", "req_http")
		io.WriteString(w, validBody)
	}))
	defer server.Close()
	a, err := anthropic.New(anthropic.Config{APIKey: "runtime-secret", Model: "explicit-model", Endpoint: server.URL, Effort: "low", MaxOutputTokens: 512, MaxResponseBytes: 8192})
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Prepare(request(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Protocol != anthropic.Protocol {
		t.Fatal(p.Protocol)
	}
	c := a.Execute(context.Background(), p)
	if c.Disposition != "validated" || c.Payload["kind"].Text != "lookup" || c.ResponseID != "msg_1" || c.RequestID != "req_http" || c.ReturnedModel != "returned-model" ||
		c.Usage == nil || *c.Usage.InputTokens != 12 || *c.Usage.OutputTokens != 8 || c.Usage.TotalTokens != nil {
		t.Fatalf("candidate %+v", c)
	}
	if err := anthropic.VerifyResponseEvidence(p, c); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(struct {
		P effects.Prepared
		C effects.Candidate
	}{p, c})
	if strings.Contains(string(b), "runtime-secret") {
		t.Fatal("credential retained")
	}
	if contacts.Load() != 1 {
		t.Fatal("hidden retry")
	}
}

func TestMessagesConfiguration(t *testing.T) {
	ok := anthropic.Config{APIKey: "k", Model: "m", MaxOutputTokens: 1, MaxResponseBytes: 1}
	if _, err := anthropic.New(ok); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*anthropic.Config){
		"other host":   func(c *anthropic.Config) { c.Endpoint = "https://example.com/v1/messages" },
		"plain http":   func(c *anthropic.Config) { c.Endpoint = "http://api.anthropic.com/v1/messages" },
		"other path":   func(c *anthropic.Config) { c.Endpoint = "https://api.anthropic.com/v1/complete" },
		"no key":       func(c *anthropic.Config) { c.APIKey = "" },
		"header key":   func(c *anthropic.Config) { c.APIKey = "k\r\nX: y" },
		"no model":     func(c *anthropic.Config) { c.Model = "" },
		"zero tokens":  func(c *anthropic.Config) { c.MaxOutputTokens = 0 },
		"many tokens":  func(c *anthropic.Config) { c.MaxOutputTokens = anthropic.MaxOutputTokensLimit + 1 },
		"zero bytes":   func(c *anthropic.Config) { c.MaxResponseBytes = 0 },
		"unknown mode": func(c *anthropic.Config) { c.Effort = "extreme" },
	} {
		c := ok
		change(&c)
		if _, err := anthropic.New(c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestMessagesDispositionsAndCredentialExclusion(t *testing.T) {
	envelope := func(stop, content string) string {
		return `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":` + content + `,"stop_reason":"` + stop + `","usage":{"input_tokens":1,"output_tokens":2}}`
	}
	text := `[{"type":"text","text":"{\"kind\":\"lookup\",\"query\":\"q\"}"}]`
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"validated", envelope("end_turn", text), "validated", 200},
		{"redacted thinking allowed", envelope("end_turn", `[{"type":"redacted_thinking","data":"x"},`+text[1:]), "validated", 200},
		{"refusal", envelope("refusal", `[]`), "refusal", 200},
		{"max tokens", envelope("max_tokens", `[{"type":"thinking","thinking":"","signature":"s"}]`), "incomplete", 200},
		{"context window", envelope("model_context_window_exceeded", `[]`), "incomplete", 200},
		{"tool use", envelope("tool_use", `[{"type":"tool_use","id":"t","name":"n","input":{}}]`), "protocol_invalid", 200},
		{"two texts", envelope("end_turn", `[{"type":"text","text":"{}"},{"type":"text","text":"{}"}]`), "protocol_invalid", 200},
		{"schema", envelope("end_turn", `[{"type":"text","text":"{\"kind\":\"other\",\"query\":\"q\"}"}]`), "schema_invalid", 200},
		{"alias", strings.Replace(envelope("end_turn", text), `"stop_reason"`, `"Stop_Reason"`, 1), "protocol_invalid", 200},
		{"duplicate", strings.Replace(envelope("end_turn", text), `"type":"message"`, `"type":"message","type":"message"`, 1), "protocol_invalid", 200},
		{"wrong role", strings.Replace(envelope("end_turn", text), `"assistant"`, `"user"`, 1), "protocol_invalid", 200},
		{"error envelope", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, "provider_failed", 200},
		{"http error", `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, "http_rejected", 429},
		{"echoed key", envelope("end_turn", `[{"type":"text","text":"{\"kind\":\"lookup\",\"query\":\"runtime-secret\"}"}]`), "credential_redacted", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var contacts atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				contacts.Add(1)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			a, _ := anthropic.New(anthropic.Config{APIKey: "runtime-secret", Model: "m", Endpoint: server.URL, MaxOutputTokens: 64, MaxResponseBytes: 8192})
			p, err := a.Prepare(request(t))
			if err != nil {
				t.Fatal(err)
			}
			c := a.Execute(context.Background(), p)
			if c.Disposition != tc.want || (c.Payload != nil) != (tc.want == "validated") || contacts.Load() != 1 {
				t.Fatalf("got %s payload=%v contacts=%d", c.Disposition, c.Payload, contacts.Load())
			}
			if strings.Contains(c.Response, "runtime-secret") {
				t.Fatal("credential retained")
			}
			if err := anthropic.VerifyResponseEvidence(p, c); err != nil && !errors.Is(err, anthropic.ErrUnverifiableResponseEvidence) {
				t.Fatalf("genuine evidence rejected: %v", err)
			}
			if tc.want != "credential_redacted" && tc.want != "validated" {
				// A retained negative cannot be relabelled as a success.
				forged := c
				forged.Disposition, forged.Payload = "validated", map[string]schema.Value{"kind": schema.Text("lookup"), "query": schema.Text("q")}
				if anthropic.VerifyResponseEvidence(p, forged) == nil {
					t.Fatal("forged success verified")
				}
			}
		})
	}
}

func TestMessagesResponseLimitAndPrepareChecks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, validBody)
	}))
	defer server.Close()
	a, _ := anthropic.New(anthropic.Config{APIKey: "runtime-secret", Model: "m", Endpoint: server.URL, MaxOutputTokens: 64, MaxResponseBytes: 32})
	p, err := a.Prepare(request(t))
	if err != nil {
		t.Fatal(err)
	}
	c := a.Execute(context.Background(), p)
	if c.Disposition != "response_limit" || len(c.Response) != 32 || c.Usage != nil {
		t.Fatalf("candidate %+v", c)
	}
	if err := anthropic.VerifyResponseEvidence(p, c); err != nil {
		t.Fatal(err)
	}
	// A prepared request from another protocol is never sent.
	other := p
	other.Protocol = "openai/responses/v1"
	if c := a.Execute(context.Background(), other); c.Disposition != "unknown" || c.HTTPStatus != 0 {
		t.Fatalf("foreign protocol executed: %+v", c)
	}
	r := request(t)
	r.Payload["instructions"] = schema.Text("contains runtime-secret")
	if _, err := a.Prepare(r); err == nil {
		t.Fatal("credential prepared into the wire")
	}
	r = request(t)
	r.Payload["input"] = schema.Text("")
	if _, err := a.Prepare(r); err == nil {
		t.Fatal("empty user turn prepared")
	}
}
