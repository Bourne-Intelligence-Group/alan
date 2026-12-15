package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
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
	send := func(v any) {
		raw, _ := json.Marshal(v)
		out.Write(append(raw, '\n'))
		out.Flush()
	}
	initialized := false
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil {
			continue
		}
		reply := func(result any) { send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}) }
		fail := func(code int, msg string, data any) {
			e := map[string]any{"code": code, "message": msg}
			if data != nil {
				e["data"] = data
			}
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": e})
		}
		var params struct {
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
			Meta      map[string]json.RawMessage `json:"_meta"`
		}
		_ = json.Unmarshal(m.Params, &params)
		modern := mode == "modern" || mode == "exit-on-call"
		if len(m.ID) == 0 {
			continue // notification
		}
		switch m.Method {
		case "server/discover":
			switch mode {
			case "legacy":
				fail(-32601, "Method not found", nil)
			case "legacy-silent":
			case "modern-other":
				fail(-32022, "Unsupported protocol version", map[string]any{"supported": []string{"1999-01-01"}, "requested": ModernVersion})
			default:
				reply(map[string]any{"resultType": "complete", "supportedVersions": []string{ModernVersion}, "capabilities": map[string]any{"tools": map[string]any{}}, "ttlMs": 0, "cacheScope": "private"})
			}
			continue
		case "initialize":
			if modern {
				fail(-32601, "initialize is not supported; use 2026-07-28", nil)
				continue
			}
			initialized = true
			reply(map[string]any{"protocolVersion": LegacyVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "fake", "version": "1"}})
			continue
		}
		if modern {
			var v string
			_ = json.Unmarshal(params.Meta["io.modelcontextprotocol/protocolVersion"], &v)
			if v != ModernVersion {
				fail(-32022, "Unsupported protocol version", map[string]any{"supported": []string{ModernVersion}, "requested": v})
				continue
			}
		} else if !initialized {
			fail(-32600, "not initialized", nil)
			continue
		}
		switch m.Method {
		case "tools/list":
			var p struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if p.Cursor == "" {
				reply(map[string]any{"tools": []any{fakeTools[0]}, "nextCursor": "page2"})
			} else {
				reply(map[string]any{"tools": fakeTools[1:]})
			}
		case "tools/call":
			if logPath != "" {
				f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				fmt.Fprintf(f, "%s %s\n", params.Name, mustJSON(params.Arguments))
				f.Close()
			}
			if mode == "exit-on-call" {
				os.Exit(3)
			}
			text := func(s string, isError bool) {
				r := map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}, "isError": isError}
				if modern {
					r["resultType"] = "complete"
				}
				reply(r)
			}
			switch params.Name {
			case "lookup":
				var order string
				_ = json.Unmarshal(params.Arguments["order"], &order)
				if order == "A-17" {
					text("order A-17: refundable", false)
				} else {
					text("no order "+order, true)
				}
			case "tag":
				var labels []string
				_ = json.Unmarshal(params.Arguments["labels"], &labels)
				_, hasNote := params.Arguments["note"]
				text(fmt.Sprintf("tagged %s note=%v", strings.Join(labels, "+"), hasNote), false)
			case "slow":
				time.Sleep(3 * time.Second)
				text("late", false)
			case "ask":
				reply(map[string]any{"resultType": "input_required", "inputRequests": map[string]any{}})
			case "boom":
				fail(-32603, "internal error", nil)
			case "picture":
				reply(map[string]any{"content": []any{map[string]any{"type": "image", "data": "AA==", "mimeType": "image/png"}, map[string]any{"type": "text", "text": "a dot"}}})
			default:
				fail(-32602, "Unknown tool: "+params.Name, nil)
			}
		default:
			fail(-32601, "Method not found", nil)
		}
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

var fakeTools = []map[string]any{
	{"name": "lookup", "description": "Look up an order.", "inputSchema": map[string]any{
		"type": "object", "required": []string{"order"},
		"properties": map[string]any{"order": map[string]any{"type": "string", "maxLength": 8}},
	}},
	{"name": "tag", "inputSchema": map[string]any{
		"type": "object", "required": []string{"labels"},
		"properties": map[string]any{
			"labels": map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": 4}, "maxItems": 3},
			"note":   map[string]any{"type": "string"},
		},
	}},
	{"name": "price", "inputSchema": map[string]any{
		"type": "object", "properties": map[string]any{"amount": map[string]any{"type": "number"}},
	}},
}

// fakeServerConfig returns a Server that runs this test binary as the fake.
func fakeServerConfig(t *testing.T, mode string) (Server, string) {
	t.Helper()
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
