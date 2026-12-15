package mcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func TestHTTPServerConfig(t *testing.T) {
	ok := []Server{
		{Name: "a", URL: "https://mcp.example.com/mcp"},
		{Name: "a", URL: "https://mcp.example.com/mcp?tenant=7"},
		{Name: "a", URL: "http://127.0.0.1:9000/mcp"},
		{Name: "a", URL: "http://[::1]:9000/mcp"},
		{Name: "a", URL: "http://localhost:9000/mcp", Header: http.Header{"Authorization": {"Bearer t"}, "X-Api-Key": {"k"}}},
	}
	for _, s := range ok {
		if err := s.check(); err != nil {
			t.Errorf("%s: %v", s.URL, err)
		}
	}
	for name, s := range map[string]Server{
		"plain http remote":  {Name: "a", URL: "http://mcp.example.com/mcp"},
		"plain http LAN":     {Name: "a", URL: "http://192.168.1.5/mcp"},
		"user info":          {Name: "a", URL: "https://user:pw@mcp.example.com/mcp"},
		"fragment":           {Name: "a", URL: "https://mcp.example.com/mcp#x"},
		"scheme":             {Name: "a", URL: "ftp://mcp.example.com/mcp"},
		"relative":           {Name: "a", URL: "/mcp"},
		"both":               {Name: "a", URL: "https://mcp.example.com/mcp", Command: "x"},
		"neither":            {Name: "a"},
		"no name":            {URL: "https://mcp.example.com/mcp"},
		"content-type":       {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Content-Type": {"text/plain"}}},
		"session header":     {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Mcp-Session-Id": {"s"}}},
		"version header":     {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"MCP-Protocol-Version": {"x"}}},
		"bad header name":    {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Bad Name": {"x"}}},
		"bad header value":   {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"X-Key": {"a\r\nb"}}},
		"header on stdio":    {Name: "a", Command: "x", Header: http.Header{"X-Key": {"k"}}},
		"TLS on stdio":       {Name: "a", Command: "x", TLSClientConfig: &tls.Config{}},
		"newline in name":    {Name: "a\nb", URL: "https://mcp.example.com/mcp"},
		"accept header":      {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Accept": {"*/*"}}},
		"host header":        {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Host": {"evil"}}},
		"mcp-param header":   {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Mcp-Param-Region": {"x"}}},
		"content-len header": {Name: "a", URL: "https://mcp.example.com/mcp", Header: http.Header{"Content-Length": {"1"}}},
	} {
		if err := s.check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHeaderValueEncoding(t *testing.T) {
	// The examples of the 2026-07-28 Streamable HTTP transport, Value Encoding.
	for in, want := range map[string]string{
		"us-west1":           "us-west1",
		"Hello, 世界":          "=?base64?SGVsbG8sIOS4lueVjA==?=",
		" padded ":           "=?base64?IHBhZGRlZCA=?=",
		"line1\nline2":       "=?base64?bGluZTEKbGluZTI=?=",
		"=?base64?literal?=": "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?=",
		"a b\tc":             "a b\tc",
	} {
		if got := headerValue(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestHTTPEndpointAndHeaders(t *testing.T) {
	tools := declared(t, "http-modern")
	if tools["lookup"].HeaderParams["order"] != "Order" {
		t.Fatalf("x-mcp-header not declared: %+v", tools["lookup"])
	}
	s, log := httpServerConfig(t, "http-modern")
	a, err := New(Config{Server: s, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	// The URL is not retained: the endpoint names the server only.
	p, err := a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("A-17")}))
	if err != nil || p.Endpoint != "mcp-http:fake" || strings.Contains(p.Wire, "127.0.0.1") {
		t.Fatalf("prepared %+v %v", p, err)
	}
	// The fake refuses (-32020) a call whose Mcp-Param-Order header is
	// missing or differs from the body, so validated proves it was sent.
	if c := a.Execute(context.Background(), p); c.Disposition != "validated" {
		t.Fatalf("lookup: %q %s", c.Disposition, c.Response)
	}
	// Non-ASCII values travel base64-encoded.
	p, _ = a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("Ä-1")}))
	if c := a.Execute(context.Background(), p); c.Disposition != "unknown" || !strings.Contains(c.Response, "no order Ä-1") {
		t.Fatalf("encoded lookup: %q %s", c.Disposition, c.Response)
	}
	if got := calls(t, log); len(got) != 2 {
		t.Fatalf("calls %v", got)
	}
}

func TestHTTPLegacySession(t *testing.T) {
	ctx := context.Background()
	tools := declared(t, "http-legacy")
	f, srv, log := newHTTPFake(t, "legacy", true)
	s := Server{Name: "fake", URL: srv.URL + "/mcp", ProbeTimeout: 2 * time.Second}
	a, err := New(Config{Server: s, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("A-17")}))
	if c := a.Execute(ctx, p); c.Disposition != "validated" {
		t.Fatalf("first: %q %s", c.Disposition, c.Response)
	}
	f.mu.Lock()
	pings := f.pings
	f.session = "ended-by-server"
	f.mu.Unlock()
	if pings != 1 {
		t.Fatalf("ping on the stream answered %d times", pings)
	}
	// The server ended the session: it answers 404 and did not run the call.
	if c := a.Execute(ctx, p); c.Disposition != RejectedDisposition {
		t.Fatalf("ended session: %q %s", c.Disposition, c.Response)
	}
	// The next call starts a new session.
	if c := a.Execute(ctx, p); c.Disposition != "validated" {
		t.Fatalf("new session: %q %s", c.Disposition, c.Response)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessions != 2 || f.deletes != 1 {
		t.Fatalf("sessions %d deletes %d", f.sessions, f.deletes)
	}
	if got := calls(t, log); len(got) != 2 {
		t.Fatalf("calls %v", got)
	}
}

func TestHTTPCredentials(t *testing.T) {
	ctx := context.Background()
	tools := declared(t, "http-modern")
	f, srv, log := newHTTPFake(t, "modern", false)
	f.token = "t0k"
	s := Server{Name: "fake", URL: srv.URL + "/mcp"}
	if _, err := Start(ctx, s); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("no credentials: %v", err)
	}
	s.Header = http.Header{"Authorization": {"Bearer t0k"}}
	a, err := New(Config{Server: s, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	p, _ := a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("A-17")}))
	if c := a.Execute(ctx, p); c.Disposition != "validated" {
		t.Fatalf("with token: %q %s", c.Disposition, c.Response)
	}
	// The token is revoked: 401 means the call was not processed.
	f.mu.Lock()
	f.token = "rotated"
	f.mu.Unlock()
	if c := a.Execute(ctx, p); c.Disposition != RejectedDisposition || strings.Contains(c.Response, "t0k") {
		t.Fatalf("revoked: %q %s", c.Disposition, c.Response)
	}
	if got := calls(t, log); len(got) != 1 {
		t.Fatalf("calls %v", got)
	}
}

func TestHTTPNeverResends(t *testing.T) {
	ctx := context.Background()
	tools := declared(t, "http-modern")

	// The server drops the connection after reading the call: unknown, and
	// the next Execute sends it once more only because it was asked to.
	_, srv, log := newHTTPFake(t, "exit-on-call", false)
	a, _ := New(Config{Server: Server{Name: "fake", URL: srv.URL + "/mcp"}, Tools: tools})
	defer a.Close()
	p, _ := a.Prepare(request(t, tools["lookup"], map[string]schema.Value{"order": schema.Text("A-17")}))
	if c := a.Execute(ctx, p); c.Disposition != "unknown" {
		t.Fatalf("dropped: %q", c.Disposition)
	}
	if got := calls(t, log); len(got) != 1 {
		t.Fatalf("calls after one Execute: %v", got)
	}

	// The server goes away between calls: nothing reaches it. The server
	// closes each connection after its response, so the second call dials
	// anew and is refused. (Over a pooled connection that the server closed,
	// the write could race the close notice, and the call would be unknown:
	// conservative, but not what this case checks.)
	_, gone, glog := newHTTPFake(t, "modern", false)
	gone.Config.SetKeepAlivesEnabled(false)
	g, _ := New(Config{Server: Server{Name: "fake", URL: gone.URL + "/mcp"}, Tools: tools})
	defer g.Close()
	if c := g.Execute(ctx, p); c.Disposition != "validated" {
		t.Fatalf("before close: %q", c.Disposition)
	}
	gone.Close()
	if c := g.Execute(ctx, p); c.Disposition != NotSentDisposition {
		t.Fatalf("server gone: %q %s", c.Disposition, c.Response)
	}
	if got := calls(t, glog); len(got) != 1 {
		t.Fatalf("calls %v", got)
	}

	// A context that ends while the call is in flight leaves it unknown.
	tools["slow"] = textTool("slow")
	_, ssrv, _ := newHTTPFake(t, "modern", true)
	slow, _ := New(Config{Server: Server{Name: "fake", URL: ssrv.URL + "/mcp"}, Tools: tools})
	defer slow.Close()
	sp, _ := slow.Prepare(request(t, tools["slow"], map[string]schema.Value{}))
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if c := slow.Execute(short, sp); c.Disposition != "unknown" {
		t.Fatalf("cancelled in flight: %q", c.Disposition)
	}

	// A 5xx without a JSON-RPC answer is unknown: the server may have acted.
	var hits atomic.Int32
	_, okSrv, _ := newHTTPFake(t, "modern", false)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "tools/call" {
			hits.Add(1)
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		proxy(w, r, okSrv.URL+"/mcp")
	}))
	defer flaky.Close()
	fa, _ := New(Config{Server: Server{Name: "fake", URL: flaky.URL + "/mcp"}, Tools: tools})
	defer fa.Close()
	if c := fa.Execute(ctx, p); c.Disposition != "unknown" || !strings.Contains(c.Response, "502") {
		t.Fatalf("502: %q %s", c.Disposition, c.Response)
	}

	// Redirects are not followed.
	var redirected atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusSeeOther)
	})
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) })
	rsrv := httptest.NewServer(mux)
	defer rsrv.Close()
	if _, err := Start(ctx, Server{Name: "r", URL: rsrv.URL + "/mcp"}); err == nil || redirected.Load() != 0 {
		t.Fatalf("redirect: err %v, followed %d", err, redirected.Load())
	}
	if hits.Load() != 1 {
		t.Fatalf("5xx hits %d", hits.Load())
	}
}

// proxy forwards one request, for a front that fails only some methods.
func proxy(w http.ResponseWriter, r *http.Request, target string) {
	req, _ := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		w.Write(buf[:n])
		if err != nil {
			return
		}
	}
}

func TestHTTPSWithClient(t *testing.T) {
	f := &httpFake{state: &fakeState{mode: "modern"}, modern: true, pong: make(chan struct{}, 1)}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c, err := Start(context.Background(), Server{Name: "tls", URL: srv.URL + "/mcp", TLSClientConfig: &tls.Config{RootCAs: pool}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if tools, err := c.ListTools(context.Background()); err != nil || len(tools) != 4 || !c.Modern() {
		t.Fatalf("tools %v err %v", tools, err)
	}
	// Without the test CA, the certificate is refused before anything is sent.
	if _, err := Start(context.Background(), Server{Name: "tls", URL: srv.URL + "/mcp"}); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
}

func TestDeclareHeaderParams(t *testing.T) {
	for name, schemaJSON := range map[string]string{
		"on array":     `{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"},"x-mcp-header":"A"}}}`,
		"in items":     `{"type":"object","properties":{"a":{"type":"array","items":{"type":"string","x-mcp-header":"A"}}}}`,
		"in item prop": `{"type":"object","properties":{"a":{"type":"array","items":{"type":"object","properties":{"b":{"type":"string","x-mcp-header":"B"}}}}}}`,
		"duplicate":    `{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"Region"},"b":{"type":"string","x-mcp-header":"region"}}}`,
		"not a token":  `{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"Re gion"}}}`,
		"empty":        `{"type":"object","properties":{"a":{"type":"string","x-mcp-header":""}}}`,
	} {
		if _, err := Declare(ToolInfo{Name: "x", InputSchema: json.RawMessage(schemaJSON)}, DeclareOptions{Capability: "c"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tool, err := Declare(ToolInfo{Name: "x", InputSchema: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","x-mcp-header":"N"},"ok":{"type":"boolean","x-mcp-header":"Ok"}}}`)}, DeclareOptions{Capability: "c"})
	if err != nil || tool.HeaderParams["n"] != "N" || tool.HeaderParams["ok"] != "Ok" {
		t.Fatalf("%+v %v", tool, err)
	}
	if got := headerArguments(tool, json.RawMessage(`{"n":42,"ok":false}`)); got["N"] != "42" || got["Ok"] != "false" {
		t.Fatalf("header arguments %v", got)
	}
	// A mirrored integer must fit the JavaScript safe range.
	a, err := New(Config{Server: Server{Name: "s", URL: "https://mcp.example.com/mcp"}, Tools: map[string]Tool{"x": tool}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Prepare(request(t, tool, map[string]schema.Value{"n": schema.Int(1 << 53), "ok": schema.Bool(true)})); err == nil {
		t.Fatal("unsafe integer header prepared")
	}
	if _, err := a.Prepare(request(t, tool, map[string]schema.Value{"n": schema.Int(1<<53 - 1), "ok": schema.Bool(true)})); err != nil {
		t.Fatal(err)
	}
	// A hand-written HeaderParams entry must name a declared scalar.
	bad := tool
	bad.HeaderParams = map[string]string{"missing": "M"}
	if _, err := New(Config{Server: Server{Name: "s", URL: "https://mcp.example.com/mcp"}, Tools: map[string]Tool{"x": bad}}); err == nil {
		t.Fatal("undeclared header argument accepted")
	}
	_ = effects.NotCalledDisposition
}
