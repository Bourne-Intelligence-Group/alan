package mcp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// httpFake serves fakeState over Streamable HTTP. A modern fake checks the
// 2026-07-28 request headers; a legacy fake assigns a session at initialize,
// refuses server/discover the way legacy servers do (400 without a JSON-RPC
// body) and, with sse, sends a ping on the stream and waits for the answer.
type httpFake struct {
	state  *fakeState
	modern bool
	sse    bool

	mu       sync.Mutex
	token    string
	session  string
	sessions int
	pings    int
	deletes  int
	served   int
	pong     chan struct{}
}

// newHTTPFake starts a fake for mode "modern", "legacy" or "exit-on-call".
func newHTTPFake(t *testing.T, mode string, sse bool) (*httpFake, *httptest.Server, string) {
	t.Helper()
	log := t.TempDir() + "/calls.log"
	f := &httpFake{state: &fakeState{mode: mode, log: log}, modern: mode != "legacy", sse: sse, pong: make(chan struct{}, 8)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv, log
}

func (f *httpFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	token, session := f.token, f.session
	f.mu.Unlock()
	if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodDelete && !f.modern && session != "" && r.Header.Get("Mcp-Session-Id") == session {
		f.mu.Lock()
		f.deletes++
		f.session = ""
		f.mu.Unlock()
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	accept := r.Header.Get("Accept")
	if !strings.Contains(accept, "application/json") || !strings.Contains(accept, "text/event-stream") {
		http.Error(w, "bad accept", http.StatusNotAcceptable)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Params struct {
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
			Meta      map[string]json.RawMessage `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &m) != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if f.modern {
		if msg := checkModernHeaders(r, m.Method, m.Params.Name, m.Params.Arguments, m.Params.Meta); msg != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32020,"message":%q}}`, m.ID, msg)
			return
		}
	} else {
		switch {
		case m.Method == "server/discover":
			http.Error(w, "Bad Request: Server not initialized", http.StatusBadRequest)
			return
		case m.Method == "initialize":
			f.mu.Lock()
			f.sessions++
			f.session = fmt.Sprintf("sess-%d", f.sessions)
			w.Header().Set("Mcp-Session-Id", f.session)
			f.mu.Unlock()
		case r.Header.Get("Mcp-Session-Id") == "":
			http.Error(w, "Bad Request: missing session", http.StatusBadRequest)
			return
		case r.Header.Get("Mcp-Session-Id") != session:
			http.Error(w, "session not found", http.StatusNotFound)
			return
		case r.Header.Get("Mcp-Protocol-Version") != LegacyVersion:
			http.Error(w, "bad protocol version", http.StatusBadRequest)
			return
		}
		if len(m.ID) > 0 && m.Method == "" && string(m.Result) == "{}" {
			f.mu.Lock()
			f.pings++
			f.mu.Unlock()
			f.pong <- struct{}{}
			w.WriteHeader(http.StatusAccepted)
			return
		}
	}
	f.mu.Lock()
	f.served++
	f.mu.Unlock()
	reply, exit := f.state.handle(body)
	if exit {
		panic(http.ErrAbortHandler)
	}
	if reply == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	raw, _ := json.Marshal(reply)
	if !f.sse {
		w.Header().Set("Content-Type", "application/json")
		if e, ok := reply["error"].(map[string]any); ok && e["code"] == -32022 {
			w.WriteHeader(http.StatusBadRequest)
		}
		w.Write(raw)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	flush := func(s string) {
		io.WriteString(w, s)
		w.(http.Flusher).Flush()
	}
	flush(": keep-alive\n\n")
	flush(`event: message` + "\n" + `data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}` + "\n\n")
	if !f.modern && m.Method == "tools/call" {
		flush(`data: {"jsonrpc":"2.0","id":"srv-1","method":"ping"}` + "\n\n")
		select {
		case <-f.pong:
		case <-time.After(5 * time.Second):
			return // no answer: the stream ends without a response
		}
	}
	// Split the response over two data lines, as SSE allows.
	text := string(raw)
	half := strings.Index(text, `"jsonrpc"`) + len(`"jsonrpc"`)
	flush("event: message\ndata: " + text[:half] + "\ndata: " + text[half:] + "\n\n")
}

// checkModernHeaders checks the 2026-07-28 request headers against the body.
func checkModernHeaders(r *http.Request, method, name string, args, meta map[string]json.RawMessage) string {
	var v string
	_ = json.Unmarshal(meta["io.modelcontextprotocol/protocolVersion"], &v)
	if r.Header.Get("MCP-Protocol-Version") != v || v == "" {
		return "MCP-Protocol-Version does not match the body"
	}
	if r.Header.Get("Mcp-Method") != method {
		return "Mcp-Method does not match the body"
	}
	if method != "tools/call" {
		return ""
	}
	if decodeHeader(r.Header.Get("Mcp-Name")) != name {
		return "Mcp-Name does not match the body"
	}
	if name == "lookup" {
		var order string
		_, present := args["order"]
		_ = json.Unmarshal(args["order"], &order)
		got, has := r.Header["Mcp-Param-Order"]
		if present != has || (has && decodeHeader(got[0]) != order) {
			return "Mcp-Param-Order does not match the body"
		}
	}
	return ""
}

func decodeHeader(v string) string {
	if strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?=") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(v, "=?base64?"), "?="))
		if err != nil {
			return "\x00invalid"
		}
		return string(raw)
	}
	return v
}

// httpServerConfig returns a Server for an HTTP fake: mode "http-modern",
// "http-legacy", either with a "-sse" suffix.
func httpServerConfig(t *testing.T, mode string) (Server, string) {
	t.Helper()
	inner := strings.TrimSuffix(strings.TrimPrefix(mode, "http-"), "-sse")
	_, srv, log := newHTTPFake(t, inner, strings.HasSuffix(mode, "-sse"))
	return Server{Name: "fake", URL: srv.URL + "/mcp", ProbeTimeout: 2 * time.Second}, log
}
