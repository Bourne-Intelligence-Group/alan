package openai_test

import (
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// TestPrepareSendsListOutput: since v0.3.0 a list output is sent in the strict
// schema as an array of closed objects (ALN-98). Before, it was refused, as a
// list input was before ALN-95 (TestPrepareEncodesListInput).
func TestPrepareSendsListOutput(t *testing.T) {
	a, err := openai.New(openai.Config{APIKey: "controlled-secret", Model: "controlled-model", Endpoint: "http://127.0.0.1:1", MaxOutputTokens: 10, MaxResponseBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	list := schema.Field{Kind: "list", MaxItems: 2, MaxBytes: 512, Element: schema.Record{"x": {Kind: "int"}}}
	for _, side := range []string{"output"} {
		t.Run(side, func(t *testing.T) {
			in := schema.Record{"instructions": {Kind: "string", MaxBytes: 100}, "input": {Kind: "string", MaxBytes: 100}}
			out := schema.Record{"answer": {Kind: "string", MaxBytes: 100}}
			payload := map[string]schema.Value{"instructions": schema.Text("controlled"), "input": schema.Text("work")}
			if side == "input" {
				in["items"] = list
				payload["items"] = schema.List()
			} else {
				out["items"] = list
			}
			input, err := in.Retain()
			if err != nil {
				t.Fatal(err)
			}
			output, err := out.Retain()
			if err != nil {
				t.Fatal(err)
			}
			p, err := a.Prepare(effects.Request{Input: input, Output: output, Payload: payload})
			if err != nil || !strings.Contains(p.Wire, `"items":{"items":{"additionalProperties":false,"properties":{"x":{"type":"integer"}},"required":["x"],"type":"object"},"type":"array"}`) {
				t.Fatalf("list output: err %v wire %s", err, p.Wire)
			}
		})
	}
}
