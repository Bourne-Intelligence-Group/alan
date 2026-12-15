package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func TestEraNegotiation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		mode, version string
		modern        bool
	}{
		{"modern", ModernVersion, true},
		{"legacy", LegacyVersion, false},
		{"legacy-silent", LegacyVersion, false},
		{"http-modern", ModernVersion, true},
		{"http-legacy", LegacyVersion, false},
		{"http-modern-sse", ModernVersion, true},
		{"http-legacy-sse", LegacyVersion, false},
	} {
		s, _ := fakeServerConfig(t, tc.mode)
		c, err := Start(ctx, s)
		if err != nil {
			t.Fatalf("%s: %v", tc.mode, err)
		}
		if c.Version() != tc.version || c.Modern() != tc.modern {
			t.Errorf("%s: version %q modern %v", tc.mode, c.Version(), c.Modern())
		}
		tools, err := c.ListTools(ctx)
		if err != nil || len(tools) != 4 || tools[0].Name != "lookup" || tools[3].Name != "price" || len(tools[2].OutputSchema) == 0 {
			t.Errorf("%s: tools %v err %v", tc.mode, tools, err)
		}
		if err := c.Close(); err != nil {
			t.Errorf("%s: close: %v", tc.mode, err)
		}
	}
	// A modern server that lacks our version is not treated as legacy.
	s, _ := fakeServerConfig(t, "modern-other")
	if _, err := Start(ctx, s); err == nil || !strings.Contains(err.Error(), "modern server does not support") {
		t.Fatalf("modern-other: %v", err)
	}
}

func declared(t *testing.T, mode string) map[string]Tool {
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
		tool, err := Declare(info, DeclareOptions{Capability: "shop", TextBytes: 64})
		if info.Name == "price" {
			if err == nil || !strings.Contains(err.Error(), `"amount"`) || !strings.Contains(err.Error(), `"number"`) {
				t.Fatalf("price: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out[info.Name] = tool
	}
	return out
}

func TestDeclare(t *testing.T) {
	tools := declared(t, "modern")
	lookup := tools["lookup"].Declaration
	if f := lookup.Input["order"]; f.Kind != "string" || f.MaxBytes != 32 || len(tools["lookup"].Optional) != 0 {
		t.Fatalf("lookup %+v", tools["lookup"])
	}
	if lookup.Output["text"].MaxBytes != 64 || lookup.Capability != "shop" {
		t.Fatalf("lookup output %+v", lookup)
	}
	tag := tools["tag"]
	labels := tag.Declaration.Input["labels"]
	if labels.Kind != "list" || labels.MaxItems != 3 || labels.Element[ValueField].MaxBytes != 16 {
		t.Fatalf("labels %+v", labels)
	}
	if want, _ := schema.WorstListBytes(labels.Element, 3); labels.MaxBytes != want {
		t.Fatalf("labels bytes %d want %d", labels.MaxBytes, want)
	}
	if strings.Join(tag.ScalarLists, ",") != "labels" || strings.Join(tag.Optional, ",") != "note" || tag.Declaration.Input["note"].MaxBytes != 1024 {
		t.Fatalf("tag %+v", tag)
	}

	for name, schemaJSON := range map[string]string{
		"not object":      `{"type":"string"}`,
		"nested object":   `{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}}}}}`,
		"union type":      `{"type":"object","properties":{"a":{"type":["string","null"]}}}`,
		"array no items":  `{"type":"object","properties":{"a":{"type":"array"}}}`,
		"nested array":    `{"type":"object","properties":{"a":{"type":"array","items":{"type":"array","items":{"type":"string"}}}}}`,
		"enum not string": `{"type":"object","properties":{"a":{"enum":[1,2]}}}`,
		"missing req":     `{"type":"object","required":["b"],"properties":{"a":{"type":"string"}}}`,
		"huge list":       `{"type":"object","properties":{"a":{"type":"array","maxItems":10000,"items":{"type":"string","maxLength":1000}}}}`,
		"bad maxLength":   `{"type":"object","properties":{"a":{"type":"string","maxLength":-1}}}`,
	} {
		if _, err := Declare(ToolInfo{Name: "x", InputSchema: json.RawMessage(schemaJSON)}, DeclareOptions{Capability: "c"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Declare(ToolInfo{Name: "x"}, DeclareOptions{}); err == nil {
		t.Error("missing capability accepted")
	}
	enum, err := Declare(ToolInfo{Name: "x", InputSchema: json.RawMessage(`{"type":"object","required":["mode"],"properties":{"mode":{"type":"string","enum":["fast","careful"]},"n":{"type":"integer"},"ok":{"type":"boolean"},"rows":{"type":"array","items":{"type":"object","properties":{"k":{"type":"string"},"v":{"type":"integer"}}}}}}`)}, DeclareOptions{Capability: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if f := enum.Declaration.Input["mode"]; strings.Join(f.Enum, ",") != "fast,careful" || f.MaxBytes != 7 {
		t.Fatalf("enum %+v", f)
	}
	if f := enum.Declaration.Input["rows"]; f.MaxItems != 16 || f.Element["v"].Kind != "int" || len(enum.ScalarLists) != 0 {
		t.Fatalf("rows %+v", f)
	}
	empty, err := Declare(ToolInfo{Name: "now", InputSchema: json.RawMessage(`{"type":"object"}`)}, DeclareOptions{Capability: "c"})
	if err != nil || len(empty.Declaration.Input) != 0 {
		t.Fatalf("no-argument tool: %+v %v", empty, err)
	}
}

func request(t *testing.T, tool Tool, payload map[string]schema.Value) effects.Request {
	t.Helper()
	in, err := tool.Declaration.Input.Retain()
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Declaration.Output.Retain()
	if err != nil {
		t.Fatal(err)
	}
	return effects.Request{ID: "op-" + tool.Name, Key: "key-" + tool.Name, Capability: "shop", Effect: tool.Name, Input: in, Output: out, Payload: payload}
}

func textTool(name string) Tool {
	return Tool{Name: name, Declaration: author.Tool{Capability: "shop", Output: schema.Record{"text": {Kind: "string", MaxBytes: 64}}}}
}

func TestAdapterOutcomes(t *testing.T) {
	for _, mode := range []string{"modern", "legacy", "http-modern", "http-legacy", "http-modern-sse", "http-legacy-sse"} {
		t.Run(mode, func(t *testing.T) {
			tools := declared(t, mode)
			for _, name := range []string{"boom", "ghost", "ask", "picture"} {
				tools[name] = textTool(name)
			}
			s, log := fakeServerConfig(t, mode)
			a, err := New(Config{Server: s, Tools: tools})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			ctx := context.Background()
			run := func(tool string, payload map[string]schema.Value) effects.Candidate {
				t.Helper()
				p, err := a.Prepare(request(t, tools[tool], payload))
				if err != nil {
					t.Fatalf("%s: prepare: %v", tool, err)
				}
				return a.Execute(ctx, p)
			}
			labels := schema.List(map[string]schema.Value{ValueField: schema.Text("red")}, map[string]schema.Value{ValueField: schema.Text("big")})
			for _, tc := range []struct {
				tool        string
				payload     map[string]schema.Value
				disposition string
				text        string
			}{
				{"lookup", map[string]schema.Value{"order": schema.Text("A-17")}, "validated", "order A-17: refundable"},
				{"lookup", map[string]schema.Value{"order": schema.Text("B-04")}, "unknown", ""},
				{"tag", map[string]schema.Value{"labels": labels, "note": schema.Text("")}, "validated", "tagged red+big note=false"},
				{"tag", map[string]schema.Value{"labels": labels, "note": schema.Text("hi")}, "validated", "tagged red+big note=true"},
				{"boom", map[string]schema.Value{}, "unknown", ""},
				{"ghost", map[string]schema.Value{}, RejectedDisposition, ""},
				{"ask", map[string]schema.Value{}, "unknown", ""},
				{"picture", map[string]schema.Value{}, "validated", "[image]\na dot"},
			} {
				c := run(tc.tool, tc.payload)
				if c.Disposition != tc.disposition || c.Payload["text"].Text != tc.text {
					t.Errorf("%s %v: got %q %q (response %s)", tc.tool, tc.payload, c.Disposition, c.Payload["text"].Text, c.Response)
				}
			}
			// isError is known only when the deployer says so.
			k := tools["lookup"]
			k.KnownErrors = true
			tools["lookup"] = k
			ka, _ := New(Config{Server: s, Tools: tools})
			defer ka.Close()
			p, _ := ka.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("B-04")}))
			if c := ka.Execute(ctx, p); c.Disposition != ToolErrorDisposition {
				t.Errorf("known error: %q", c.Disposition)
			}
			// Every Execute sent exactly one call; ghost, boom and ask included.
			if got := calls(t, log); len(got) != 9 {
				t.Errorf("server saw %d calls: %v", len(got), got)
			}
			// The retained wire omits the empty optional note and sends the
			// scalar list as a plain array.
			p, _ = a.Prepare(request(t, tools["tag"], map[string]schema.Value{"labels": labels, "note": schema.Text("")}))
			if p.Wire != `{"arguments":{"labels":["red","big"]},"name":"tag"}` {
				t.Errorf("wire %s", p.Wire)
			}
		})
	}
}

func TestAdapterNeverResends(t *testing.T) {
	ctx := context.Background()
	tools := declared(t, "modern")
	s, log := fakeServerConfig(t, "exit-on-call")
	a, err := New(Config{Server: s, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	p, _ := a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("A-17")}))
	if c := a.Execute(ctx, p); c.Disposition != "unknown" {
		t.Fatalf("lost server: %q", c.Disposition)
	}
	// The next call starts a fresh server; the lost call is not repeated.
	if c := a.Execute(ctx, p); c.Disposition != "unknown" {
		t.Fatalf("second: %q", c.Disposition)
	}
	if got := calls(t, log); len(got) != 2 {
		t.Fatalf("calls %v", got)
	}

	// A context that ended before sending: nothing is sent.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if c := a.Execute(ended, p); c.Disposition != effects.NotCalledDisposition {
		t.Fatalf("ended context: %q", c.Disposition)
	}
	// A server that cannot start: nothing is sent.
	broken, _ := New(Config{Server: Server{Name: "fake", Command: "/nonexistent/alan-mcp"}, Tools: tools})
	if c := broken.Execute(ctx, p); c.Disposition != NotSentDisposition {
		t.Fatalf("no server: %q", c.Disposition)
	}
	// A context that ends while the call is in flight leaves it unknown.
	tools["slow"] = textTool("slow")
	ms, _ := fakeServerConfig(t, "modern")
	slow, _ := New(Config{Server: ms, Tools: tools})
	defer slow.Close()
	sp, _ := slow.Prepare(request(t, tools["slow"], map[string]schema.Value{}))
	short, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	if c := slow.Execute(short, sp); c.Disposition != "unknown" {
		t.Fatalf("cancelled in flight: %q", c.Disposition)
	}
	// A request prepared for another server is not sent.
	other, _ := New(Config{Server: Server{Name: "other", Command: s.Command}, Tools: tools})
	if c := other.Execute(ctx, p); c.Disposition != "unknown" || calls(t, log) == nil {
		t.Fatalf("foreign endpoint: %q", c.Disposition)
	}
}

func TestPrepareRefusals(t *testing.T) {
	tools := declared(t, "modern")
	s, _ := fakeServerConfig(t, "modern")
	a, _ := New(Config{Server: s, Tools: tools})
	if _, err := a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text(strings.Repeat("x", 40))})); err == nil {
		t.Error("over-bound argument prepared")
	}
	r := request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("A-17")})
	r.Effect = "missing"
	if _, err := a.Prepare(r); err == nil {
		t.Error("undeclared effect prepared")
	}
	for name, c := range map[string]Config{
		"no tools":       {Server: s},
		"name mismatch":  {Server: s, Tools: map[string]Tool{"other": tools["lookup"]}},
		"no server name": {Server: Server{Command: "x"}, Tools: tools},
		"bad output":     {Server: s, Tools: map[string]Tool{"x": {Name: "x"}}},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A ToolLoop whose tools come from an MCP server, through CheckRestarts:
// both stores reach the same end and no call is made twice.
func TestToolLoopWithMCPServer(t *testing.T) {
	for _, mode := range []string{"modern", "legacy", "http-modern", "http-legacy-sse"} {
		t.Run(mode, func(t *testing.T) {
			tools := declared(t, mode)
			loopTools := map[string]author.Tool{}
			for name, tool := range tools {
				loopTools[name] = tool.Declaration
			}
			d, err := author.ToolLoop(author.ToolLoopOptions{
				Name: "mcp-agent", Turns: 4, Instructions: "Look up the order, tag it, finish.", ModelCapability: "model",
				TaskBytes: 64, AnswerBytes: 64, TextBytes: 64, Tools: loopTools,
			})
			if err != nil {
				t.Fatal(err)
			}
			artifact, err := author.Compile(d)
			if err != nil {
				t.Fatal(err)
			}
			p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("check A-17")}}}.Provision()
			if err != nil {
				t.Fatal(err)
			}
			model := alantest.Model(
				alantest.Call("lookup", map[string]schema.Value{"order": schema.Text("A-17")}),
				alantest.Call("tag", map[string]schema.Value{"labels": schema.List(map[string]schema.Value{ValueField: schema.Text("ok")})}),
				alantest.Finish("A-17 is refundable"),
			)
			s, log := fakeServerConfig(t, mode)
			var opened []*Adapter
			snap := alantest.CheckRestarts(t, alantest.Agent{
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
			var results []string
			for _, row := range rows {
				if row["kind"].Text == "result" {
					results = append(results, row["text"].Text)
				}
			}
			if strings.Join(results, "|") != "order A-17: refundable|tagged ok note=false" {
				t.Fatalf("results %q", results)
			}
			// Two stores, two calls each.
			if got := calls(t, log); len(got) != 4 {
				t.Fatalf("server calls %v", got)
			}
		})
	}
}
