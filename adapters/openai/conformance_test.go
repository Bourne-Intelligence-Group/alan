package openai_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/conformance"
	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// responses writes OpenAI Responses fixture replies.
type responses struct{}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func (responses) Text(id, model, text string) string {
	return `{"id":` + quote(id) + `,"model":` + quote(model) + `,"status":"completed","output":[{"type":"reasoning"},{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + quote(text) + `}]}],"usage":{"input_tokens":12,"output_tokens":8,"total_tokens":20}}`
}
func (responses) Refusal() string {
	return `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"no"}]}]}`
}
func (responses) Incomplete() string {
	return `{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`
}
func (responses) Failed() string {
	return `{"id":"r","status":"failed","error":{"code":"server_error","message":"x"},"output":[]}`
}
func (responses) NativeToolCall() string {
	return `{"id":"r","status":"completed","output":[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}","status":"completed"}]}`
}
func (responses) TwoTexts(text string) string {
	return `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":` + quote(text) + `},{"type":"output_text","text":` + quote(text) + `}]}]}`
}
func (r responses) NoncanonicalKey(text string) string {
	return strings.Replace(r.Text("r", "m", text), `"status":"completed","output"`, `"Status":"completed","output"`, 1)
}
func (r responses) DuplicateKey(text string) string {
	return strings.Replace(r.Text("r", "m", text), `"status":"completed","output"`, `"status":"failed","status":"completed","output"`, 1)
}
func (r responses) UnknownField(text string) string {
	return strings.Replace(r.Text("r", "m", text), `{"id"`, `{"service_tier":"default","id"`, 1)
}

func target() conformance.Target {
	return conformance.Target{
		Protocol: "openai/responses/v1",
		New: func(c conformance.Config) (effects.Adapter, error) {
			return openai.New(openai.Config{APIKey: c.Key, APIKeyHeader: c.KeyHeader, Model: c.Model, Endpoint: c.Endpoint, AllowCustomEndpoint: c.AllowCustomEndpoint, MaxOutputTokens: c.MaxOutputTokens, MaxResponseBytes: c.MaxResponseBytes})
		},
		DefaultHeader: "Authorization", DefaultPrefix: "Bearer ",
		KeyHeader:       true,
		SetLookup:       openai.SetLookupForTest,
		RequestIDHeader: "x-request-id",
		Dialect:         responses{},
	}
}

func TestConformanceFixtures(t *testing.T) { conformance.Fixtures(t, target()) }
func TestEndpointSecurity(t *testing.T)    { conformance.Security(t, target()) }
func TestLiveConformance(t *testing.T)     { conformance.Live(t, target(), "openai") }

func (responses) Answer(response string) string {
	var body map[string]any
	if json.Unmarshal([]byte(response), &body) != nil {
		return response
	}
	if items, ok := body["output"].([]any); ok {
		kept := []any{}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok && m["type"] == "reasoning" {
				continue
			}
			kept = append(kept, item)
		}
		body["output"] = kept
	}
	b, _ := json.Marshal(body)
	return string(b)
}
