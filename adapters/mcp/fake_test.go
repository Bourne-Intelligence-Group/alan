package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain doubles as a fake MCP server: with ALAN_MCP_FAKE set, the test
// binary serves MCP on stdin/stdout instead of running tests.
func TestMain(m *testing.M) {
	if mode := os.Getenv("ALAN_MCP_FAKE"); mode != "" {
		fakeServer(mode, os.Getenv("ALAN_MCP_LOG"))
		os.Exit(0)
	}
	if target := os.Getenv("ALAN_MCP_PROXY_CHILD"); target != "" {
		proxyChild(target)
	}
	os.Exit(m.Run())
}

// fakeServer modes:
//
//	modern        answers server/discover; refuses initialize
//	legacy        refuses server/discover (-32601); needs initialize
//	legacy-silent ignores server/discover entirely
//	modern-other  answers -32022 supporting only 1999-01-01
//	exit-on-call  modern, but exits after reading a tools/call
func fakeServer(mode, logPath string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<22)
	out := bufio.NewWriter(os.Stdout)
	f := &fakeState{mode: mode, log: logPath}
	for in.Scan() {
		reply, exit := f.handle(in.Bytes())
		if exit {
			os.Exit(3)
		}
		if reply != nil {
			raw, _ := json.Marshal(reply)
			out.Write(append(raw, '\n'))
			out.Flush()
		}
	}
}

// fakeState answers one JSON-RPC message at a time, for the stdio fake and
// the HTTP fake alike.
type fakeState struct {
	mode, log   string
	mu          sync.Mutex
	initialized bool
}

// handle returns the reply to one message (nil for none) and whether the
// server should die instead of answering.
func (f *fakeState) handle(line []byte) (map[string]any, bool) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 || m.Method == "" {
		return nil, false // notification or response
	}
	mode := f.mode
	reply := func(result any) (map[string]any, bool) {
		return map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}, false
	}
	fail := func(code int, msg string, data any) (map[string]any, bool) {
		e := map[string]any{"code": code, "message": msg}
		if data != nil {
			e["data"] = data
		}
		return map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": e}, false
	}
	var params struct {
		Name      string                     `json:"name"`
		Arguments map[string]json.RawMessage `json:"arguments"`
		Meta      map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(m.Params, &params)
	modern := mode == "modern" || mode == "exit-on-call"
	switch m.Method {
	case "server/discover":
		switch mode {
		case "legacy":
			return fail(-32601, "Method not found", nil)
		case "legacy-silent":
			return nil, false
		case "modern-other":
			return fail(-32022, "Unsupported protocol version", map[string]any{"supported": []string{"1999-01-01"}, "requested": ModernVersion})
		}
		return reply(map[string]any{"resultType": "complete", "supportedVersions": []string{ModernVersion}, "capabilities": map[string]any{"tools": map[string]any{}}, "ttlMs": 0, "cacheScope": "private"})
	case "initialize":
		if modern {
			return fail(-32601, "initialize is not supported; use 2026-07-28", nil)
		}
		f.mu.Lock()
		f.initialized = true
		f.mu.Unlock()
		return reply(map[string]any{"protocolVersion": LegacyVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "fake", "version": "1"}})
	}
	f.mu.Lock()
	initialized := f.initialized
	f.mu.Unlock()
	if modern {
		var v string
		_ = json.Unmarshal(params.Meta["io.modelcontextprotocol/protocolVersion"], &v)
		if v != ModernVersion {
			return fail(-32022, "Unsupported protocol version", map[string]any{"supported": []string{ModernVersion}, "requested": v})
		}
	} else if !initialized {
		return fail(-32600, "not initialized", nil)
	}
	switch m.Method {
	case "tools/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if p.Cursor == "" {
			return reply(map[string]any{"tools": []any{fakeTools[0]}, "nextCursor": "page2"})
		}
		return reply(map[string]any{"tools": fakeTools[1:]})
	case "tools/call":
		if f.log != "" {
			f.mu.Lock()
			lf, _ := os.OpenFile(f.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			fmt.Fprintf(lf, "%s %s\n", params.Name, mustJSON(params.Arguments))
			lf.Close()
			f.mu.Unlock()
		}
		if mode == "exit-on-call" {
			return nil, true
		}
		text := func(s string, isError bool) (map[string]any, bool) {
			r := map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}, "isError": isError}
			if modern {
				r["resultType"] = "complete"
			}
			return reply(r)
		}
		switch params.Name {
		case "lookup":
			var order string
			_ = json.Unmarshal(params.Arguments["order"], &order)
			if order == "A-17" {
				return text("order A-17: refundable", false)
			}
			return text("no order "+order, true)
		case "tag":
			var labels []string
			_ = json.Unmarshal(params.Arguments["labels"], &labels)
			_, hasNote := params.Arguments["note"]
			return text(fmt.Sprintf("tagged %s note=%v", strings.Join(labels, "+"), hasNote), false)
		case "stock":
			var sku string
			_ = json.Unmarshal(params.Arguments["sku"], &sku)
			structured := map[string]map[string]any{
				"A":   {"count": 4, "level": "ok", "bins": []string{"B1", "C2"}},
				"B":   {"count": 1, "level": "low"},
				"bad": {"count": "lots", "level": "ok"},
			}[sku]
			r := map[string]any{"content": []any{map[string]any{"type": "text", "text": mustJSON(structured)}}, "structuredContent": structured}
			if modern {
				r["resultType"] = "complete"
			}
			return reply(r)
		case "slow":
			time.Sleep(3 * time.Second)
			return text("late", false)
		case "ask":
			return reply(map[string]any{"resultType": "input_required", "inputRequests": map[string]any{}})
		case "boom":
			return fail(-32603, "internal error", nil)
		case "picture":
			return reply(map[string]any{"content": []any{map[string]any{"type": "image", "data": "AA==", "mimeType": "image/png"}, map[string]any{"type": "text", "text": "a dot"}}})
		}
		return fail(-32602, "Unknown tool: "+params.Name, nil)
	}
	return fail(-32601, "Method not found", nil)
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

var fakeTools = []map[string]any{
	{"name": "lookup", "description": "Look up an order.", "inputSchema": map[string]any{
		"type": "object", "required": []string{"order"},
		"properties": map[string]any{"order": map[string]any{"type": "string", "maxLength": 8, "x-mcp-header": "Order"}},
	}},
	{"name": "tag", "inputSchema": map[string]any{
		"type": "object", "required": []string{"labels"},
		"properties": map[string]any{
			"labels": map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": 4}, "maxItems": 3},
			"note":   map[string]any{"type": "string"},
		},
	}},
	{"name": "stock", "inputSchema": map[string]any{
		"type": "object", "required": []string{"sku"},
		"properties": map[string]any{"sku": map[string]any{"type": "string", "maxLength": 8}},
	}, "outputSchema": map[string]any{
		"type": "object", "required": []string{"count", "level"},
		"properties": map[string]any{
			"count": map[string]any{"type": "integer"},
			"level": map[string]any{"type": "string", "enum": []string{"ok", "low"}},
			"bins":  map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": 2}, "maxItems": 2},
		},
	}},
	{"name": "price", "inputSchema": map[string]any{
		"type": "object", "properties": map[string]any{"amount": map[string]any{"type": "number"}},
	}},
}

// fakeServerConfig returns a Server that runs this test binary as the fake.
func fakeServerConfig(t *testing.T, mode string) (Server, string) {
	t.Helper()
	if strings.HasPrefix(mode, "http-") {
		return httpServerConfig(t, mode)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := t.TempDir() + "/calls.log"
	return Server{
		Name: "fake", Command: exe, Args: []string{"-test.run=^$"},
		Env:          append(os.Environ(), "ALAN_MCP_FAKE="+mode, "ALAN_MCP_LOG="+log),
		ProbeTimeout: 500 * time.Millisecond,
	}, log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}
