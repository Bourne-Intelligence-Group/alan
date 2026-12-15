package anthropic_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/conformance"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// messages writes Anthropic Messages fixture replies.
type messages struct{}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func (messages) Text(id, model, text string) string {
	return `{"id":` + quote(id) + `,"type":"message","role":"assistant","model":` + quote(model) + `,"content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"text","text":` + quote(text) + `}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":8}}`
}
func (messages) Refusal() string {
	return `{"id":"r","type":"message","role":"assistant","model":"m","content":[],"stop_reason":"refusal","usage":{"input_tokens":1,"output_tokens":0}}`
}
func (messages) Incomplete() string {
	return `{"id":"r","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"{\"ans"}],"stop_reason":"max_tokens","usage":{"input_tokens":1,"output_tokens":1}}`
}
func (messages) Failed() string {
	return `{"type":"error","error":{"type":"overloaded_error","message":"x"}}`
}
func (messages) NativeToolCall() string {
	return `{"id":"r","type":"message","role":"assistant","model":"m","content":[{"type":"tool_use","id":"t1","name":"lookup","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
}
func (messages) TwoTexts(text string) string {
	return `{"id":"r","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":` + quote(text) + `},{"type":"text","text":` + quote(text) + `}],"stop_reason":"end_turn"}`
}
func (m messages) NoncanonicalKey(text string) string {
	return strings.Replace(m.Text("r", "m", text), `"stop_reason":"end_turn"`, `"Stop_Reason":"end_turn"`, 1)
}
func (m messages) DuplicateKey(text string) string {
	return strings.Replace(m.Text("r", "m", text), `"stop_reason":"end_turn"`, `"stop_reason":"refusal","stop_reason":"end_turn"`, 1)
}
func (m messages) UnknownField(text string) string {
	return strings.Replace(m.Text("r", "m", text), `{"id"`, `{"container":null,"id"`, 1)
}

func target() conformance.Target {
	return conformance.Target{
		Protocol: anthropic.Protocol,
		New: func(c conformance.Config) (effects.Adapter, error) {
			return anthropic.New(anthropic.Config{APIKey: c.Key, Model: c.Model, Endpoint: c.Endpoint, AllowCustomEndpoint: c.AllowCustomEndpoint, MaxOutputTokens: c.MaxOutputTokens, MaxResponseBytes: c.MaxResponseBytes})
		},
		DefaultHeader:   "X-Api-Key",
		SetLookup:       anthropic.SetLookupForTest,
		RequestIDHeader: "request-id",
		Dialect:         messages{},
	}
}

func TestConformanceFixtures(t *testing.T) { conformance.Fixtures(t, target()) }
func TestEndpointSecurity(t *testing.T)    { conformance.Security(t, target()) }
func TestLiveConformance(t *testing.T)     { conformance.Live(t, target(), "anthropic") }

func (messages) Answer(response string) string {
	var body map[string]any
	if json.Unmarshal([]byte(response), &body) != nil {
		return response
	}
	if blocks, ok := body["content"].([]any); ok {
		kept := []any{}
		for _, block := range blocks {
			if m, ok := block.(map[string]any); ok && (m["type"] == "thinking" || m["type"] == "redacted_thinking") {
				continue
			}
			kept = append(kept, block)
		}
		body["content"] = kept
	}
	b, _ := json.Marshal(body)
	return string(b)
}
