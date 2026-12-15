package mcp

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func structuredTools(t *testing.T, mode string) map[string]Tool {
	t.Helper()
	s, _ := fakeServerConfig(t, mode)
	c, err := Start(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	infos, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Tool{}
	for _, info := range infos {
		if info.Name == "price" {
			continue
		}
		tool, err := Declare(info, DeclareOptions{Capability: "shop", TextBytes: 64, StructuredOutput: true})
		if err != nil {
			t.Fatal(err)
		}
		out[info.Name] = tool
	}
	return out
}

func TestDeclareStructuredOutput(t *testing.T) {
	stock := structuredTools(t, "modern")["stock"]
	out := stock.Declaration.Output
	if len(out) != 4 || out["text"].MaxBytes != 64 || out["count"].Kind != "int" {
		t.Fatalf("output %+v", out)
	}
	if f := out["level"]; strings.Join(f.Enum, ",") != "ok,low" {
		t.Fatalf("level %+v", f)
	}
	if f := out["bins"]; f.Kind != "list" || f.MaxItems != 2 || f.Element[ValueField].MaxBytes != 8 {
		t.Fatalf("bins %+v", f)
	}
	if strings.Join(stock.OptionalResults, ",") != "bins" || strings.Join(stock.ScalarResultLists, ",") != "bins" {
		t.Fatalf("stock %+v", stock)
	}
	// Without StructuredOutput the same tool returns only text.
	if plain := declared(t, "modern")["stock"]; len(plain.Declaration.Output) != 1 {
		t.Fatalf("plain output %+v", plain.Declaration.Output)
	}

	in := json.RawMessage(`{"type":"object"}`)
	for name, outSchema := range map[string]string{
		"not object":  `{"type":"array","items":{"type":"string"}}`,
		"text clash":  `{"type":"object","properties":{"text":{"type":"string"}}}`,
		"valid clash": `{"type":"object","properties":{"valid":{"type":"boolean"}}}`,
		"disposition": `{"type":"object","properties":{"disposition":{"type":"string"}}}`,
		"number":      `{"type":"object","properties":{"price":{"type":"number"}}}`,
		"nested":      `{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}}}}}`,
		"missing req": `{"type":"object","required":["a"],"properties":{}}`,
		"bad json":    `{"type":`,
	} {
		if _, err := Declare(ToolInfo{Name: "x", InputSchema: in, OutputSchema: json.RawMessage(outSchema)}, DeclareOptions{Capability: "c", StructuredOutput: true}); err == nil {
			t.Errorf("%s: accepted", name)
		}
		// The same schema is ignored without StructuredOutput.
		if _, err := Declare(ToolInfo{Name: "x", InputSchema: in, OutputSchema: json.RawMessage(outSchema)}, DeclareOptions{Capability: "c"}); err != nil {
			t.Errorf("%s without StructuredOutput: %v", name, err)
		}
	}
}

// decodeResult fills declared fields from structuredContent. A field that
// cannot be read is left out, so the runtime finds the payload invalid.
func TestDecodeStructuredResult(t *testing.T) {
	stock, err := Declare(ToolInfo{Name: "stock", OutputSchema: json.RawMessage(`{"type":"object","required":["count","level"],"properties":{
		"count":{"type":"integer"},"level":{"type":"string","enum":["ok","low"]},
		"bins":{"type":"array","maxItems":2,"items":{"type":"string","maxLength":2}},
		"rows":{"type":"array","maxItems":2,"items":{"type":"object","properties":{"k":{"type":"string"},"n":{"type":"integer"},"b":{"type":"boolean"}}}}}}`)},
		DeclareOptions{Capability: "c", TextBytes: 64, StructuredOutput: true})
	if err != nil {
		t.Fatal(err)
	}
	out := stock.Declaration.Output
	decode := func(structured string) (map[string]schema.Value, error) {
		c := decodeResult(out, stock, effects.Candidate{Response: `{"content":[{"type":"text","text":"t"}],"structuredContent":` + structured + `}`})
		if c.Disposition != "validated" {
			t.Fatalf("%s: disposition %q", structured, c.Disposition)
		}
		return c.Payload, out.Validate(c.Payload)
	}
	full, err := decode(`{"count":4,"level":"low","bins":["B1"],"rows":[{"k":"a","n":-2,"b":true}],"extra":"ignored"}`)
	if err != nil {
		t.Fatal(err)
	}
	if full["count"].Number != 4 || full["level"].Text != "low" || full["text"].Text != "t" {
		t.Fatalf("full %v", full)
	}
	bins, _ := full["bins"].Records()
	rows, _ := full["rows"].Records()
	if len(bins) != 1 || bins[0][ValueField].Text != "B1" || len(rows) != 1 || rows[0]["n"].Number != -2 || !rows[0]["b"].Flag {
		t.Fatalf("lists %v %v", bins, rows)
	}
	// Optional fields left out or null get typed defaults.
	sparse, err := decode(`{"count":0,"level":"ok","bins":null}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := sparse["bins"].Records(); len(got) != 0 {
		t.Fatalf("sparse %v", sparse)
	}
	for _, bad := range []string{
		`{"level":"ok"}`,                                // required count missing
		`{"count":"4","level":"ok"}`,                    // wrong type
		`{"count":1.5,"level":"ok"}`,                    // not an integer
		`{"count":1e30,"level":"ok"}`,                   // out of range
		`{"count":1,"level":"high"}`,                    // not in the enum
		`{"count":1,"level":"ok","bins":[1]}`,           // element of the wrong type
		`{"count":1,"level":"ok","bins":["a","b","c"]}`, // over maxItems
		`{"count":1,"level":"ok","bins":["123456789"]}`, // over the byte bound (4 × maxLength)
		`{"count":1,"level":"ok","rows":[{"k":"a"}]}`,   // element field missing
		`{"count":1,"level":"ok","rows":["a"]}`,         // element not an object
		`null`,                                          // no structured content
		`[1]`,                                           // not an object
	} {
		if p, err := decode(bad); err == nil {
			t.Errorf("%s: accepted as %v", bad, p)
		}
	}
	// isError results carry no payload, structured or not.
	c := decodeResult(out, stock, effects.Candidate{Response: `{"isError":true,"structuredContent":{"count":1,"level":"ok"}}`})
	if c.Payload != nil || c.Disposition != "" {
		t.Fatalf("isError %+v", c)
	}
}

// Structured results from a real MCP server reach the transcript row and the
// result history, and a malformed result is schema_invalid with defaults.
func TestStructuredResultsThroughToolLoop(t *testing.T) {
	for _, mode := range []string{"modern", "http-legacy"} {
		t.Run(mode, func(t *testing.T) {
			tools := structuredTools(t, mode)
			loopTools := map[string]author.Tool{"stock": tools["stock"].Declaration}
			d, err := author.ToolLoop(author.ToolLoopOptions{
				Name: "stock-agent", Turns: 4, Instructions: "Check stock.", ModelCapability: "model",
				TaskBytes: 64, AnswerBytes: 64, TextBytes: 64, Tools: loopTools,
			})
			if err != nil {
				t.Fatal(err)
			}
			artifact, err := author.Compile(d)
			if err != nil {
				t.Fatal(err)
			}
			p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("stock")}}}.Provision()
			if err != nil {
				t.Fatal(err)
			}
			model := alantest.Model(
				alantest.Call("stock", map[string]schema.Value{"sku": schema.Text("A")}),
				alantest.Call("stock", map[string]schema.Value{"sku": schema.Text("bad")}),
				alantest.Call("stock", map[string]schema.Value{"sku": schema.Text("B")}),
				alantest.Finish("done"),
			)
			s, log := fakeServerConfig(t, mode)
			var opened []*Adapter
			snap := alantest.Run(t, alantest.Agent{
				Provision: p,
				Adapters: func() map[string]effects.Adapter {
					a, err := New(Config{Server: s, Tools: tools})
					if err != nil {
						t.Fatal(err)
					}
					opened = append(opened, a)
					return map[string]effects.Adapter{"model": model, "shop": a}
				},
			})
			for _, a := range opened {
				_ = a.Close()
			}
			r, _ := snap.Run(runtime.RunID{Subject: "agent", Generation: 1})
			if r == nil || r.Projection.Status != "succeeded" {
				t.Fatalf("run %+v", r)
			}
			rows, _ := r.Projection.Data["transcript"].Records()
			var got []string
			for _, row := range rows {
				if row["kind"].Text == "result" {
					got = append(got, strconv.FormatInt(row["count"].Number, 10)+"/"+row["level"].Text+"/"+strings.SplitN(row["text"].Text, ",", 2)[0])
				}
			}
			if want := `4/ok/{"bins":["B1"|0//schema_invalid|1/low/{"count":1`; strings.Join(got, "|") != want {
				t.Fatalf("result rows %q want %q", strings.Join(got, "|"), want)
			}
			bins, _ := r.Projection.Data["result_bins"].Records()
			if len(bins) != 2 || bins[0][ValueField].Text != "B1" || bins[1][ValueField].Text != "C2" || bins[0]["turn"].Number != 0 {
				t.Fatalf("result_bins %v", bins)
			}
			if got := calls(t, log); len(got) != 3 {
				t.Fatalf("server calls %v", got)
			}
		})
	}
}
