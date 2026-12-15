package mcp

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Protocol versions. The client prefers ModernVersion and falls back to the
// initialize handshake of the legacy revisions when the server is older.
const (
	ModernVersion = "2026-07-28"
	LegacyVersion = "2025-11-25"
)

// legacyVersions are the handshake revisions whose tools/list and tools/call
// shapes this client reads. A legacy server may answer initialize with any of
// them.
var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// JSON-RPC and MCP error codes the adapter interprets.
const (
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeHeaderMismatch     = -32020
	codeMissingCapability  = -32021
	codeUnsupportedVersion = -32022
)

// MaxMessageBytes bounds one line the server writes to stdout.
const MaxMessageBytes = 1 << 22

// Server describes an MCP server: a process the client launches over stdio
// (Command), or a remote server it reaches over Streamable HTTP (URL). Set
// exactly one of Command and URL.
type Server struct {
	// Name identifies the server in retained requests (the prepared
	// endpoint is "mcp-stdio:" + Name, or "mcp-http:" + Name for a URL).
	// Neither the command, arguments and environment nor the URL and
	// headers are retained, so they may carry deployment secrets. Changing
	// what stands behind a Name is the deployer's responsibility.
	Name string

	// Command, Args, Env, Dir and Stderr launch a stdio server.
	Command string
	Args    []string
	// Env is the server's environment ("KEY=value"). Nil inherits this
	// process's environment.
	Env []string
	Dir string
	// Stderr receives the server's stderr. Nil discards it.
	Stderr io.Writer

	// URL is a Streamable HTTP MCP endpoint: any https URL, or http to
	// localhost or a loopback IP address. User info and fragments are
	// refused. Redirects are not followed.
	URL string
	// Header is sent with every HTTP request, for example an
	// Authorization bearer token or an API key header. It may not set
	// Accept, Content-*, Host or Mcp-* headers, which the client owns.
	Header http.Header
	// TLSClientConfig, if set, configures TLS for a URL server, for
	// example a private CA or a client certificate. The client builds its
	// own HTTP transport (proxy from the environment, no redirects), so no
	// caller-supplied transport can retry a call.
	TLSClientConfig *tls.Config

	// ProbeTimeout bounds the server/discover probe before falling back to
	// the legacy handshake. Zero means 5 seconds.
	ProbeTimeout time.Duration
}

// check validates the server's transport settings.
func (s Server) check() error {
	if s.Name == "" {
		return errors.New("mcp: server name required")
	}
	if !utf8.ValidString(s.Name) || strings.ContainsAny(s.Name, "\n\r") {
		return errors.New("mcp: invalid server name")
	}
	switch {
	case s.Command != "" && s.URL != "":
		return errors.New("mcp: set Command or URL, not both")
	case s.Command != "":
		if s.Header != nil || s.TLSClientConfig != nil {
			return errors.New("mcp: Header and TLSClientConfig apply only to a URL server")
		}
		return nil
	case s.URL != "":
		return checkHTTPServer(s)
	}
	return errors.New("mcp: server command or URL required")
}

// RPCError is a JSON-RPC error response.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp: error %d: %s", e.Code, e.Message) }

// errNotSent reports that the server cannot have received a request: no
// byte of it was written to a stdio server, or no byte of its body to an
// HTTP server.
var errNotSent = errors.New("mcp: request not sent")

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Client is a connection to one MCP server. It is safe for concurrent use.
// It never retries a request.
type Client struct {
	conn    conn
	version string
	modern  bool
}

// conn is one transport binding.
type conn interface {
	// call sends one request and waits for its response. An error that
	// wraps errNotSent means the server cannot have received the request.
	call(ctx context.Context, out outgoing) (json.RawMessage, error)
	// notify sends a notification. version is the negotiated revision, or
	// "" during the handshake.
	notify(method string, params json.RawMessage, version string) error
	// dead is non-nil once the connection can carry no more requests.
	dead() error
	close() error
}

// outgoing is a request and the transport metadata it needs.
type outgoing struct {
	method string
	params json.RawMessage
	// version is the protocol revision to state outside the body (the HTTP
	// MCP-Protocol-Version header); "" states none.
	version string
	// modern adds the 2026-07-28 HTTP request headers (Mcp-Method, and for
	// tools/call Mcp-Name and the Mcp-Param-* headers in paramHeaders).
	modern       bool
	name         string
	paramHeaders map[string]string
}

// errTransport marks an HTTP request that got no HTTP answer (a refused or
// broken connection, a TLS failure), as opposed to an answer from the server.
var errTransport = errors.New("mcp: transport")

// Start connects to the server and selects a protocol revision: it probes
// with server/discover and, when the server is not modern, falls back to the
// initialize handshake, as both transports' backward-compatibility rules
// describe. For a Command it launches the process; for a URL it sends HTTP
// requests to the endpoint.
func Start(ctx context.Context, s Server) (*Client, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	c := &Client{}
	if s.URL != "" {
		h, err := newHTTPConn(s)
		if err != nil {
			return nil, err
		}
		h.cancelParams = c.cancelParams
		c.conn = h
	} else {
		sc, err := startStdio(s)
		if err != nil {
			return nil, err
		}
		sc.cancelParams = c.cancelParams
		c.conn = sc
	}
	if err := c.negotiate(ctx, s.ProbeTimeout); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// Version is the negotiated protocol revision.
func (c *Client) Version() string { return c.version }

// Modern reports whether the server speaks a stateless (2026-07-28 or later)
// revision.
func (c *Client) Modern() bool { return c.modern }

func (c *Client) negotiate(ctx context.Context, probe time.Duration) error {
	if probe <= 0 {
		probe = 5 * time.Second
	}
	pctx, cancel := context.WithTimeout(ctx, probe)
	raw, err := c.conn.call(pctx, outgoing{method: "server/discover", params: c.modernParams(ModernVersion, nil), version: ModernVersion, modern: true})
	probeExpired := pctx.Err() != nil
	cancel()
	if err == nil {
		var r struct {
			Supported []string `json:"supportedVersions"`
		}
		if json.Unmarshal(raw, &r) == nil && slices.Contains(r.Supported, ModernVersion) {
			c.version, c.modern = ModernVersion, true
			return nil
		}
		return fmt.Errorf("mcp: server supports %v, not %s", r.Supported, ModernVersion)
	}
	var rpc *RPCError
	if errors.As(err, &rpc) && rpc.Code == codeUnsupportedVersion {
		// A modern server without our version: do not fall back.
		return fmt.Errorf("mcp: modern server does not support %s: %s", ModernVersion, rpc.Data)
	}
	if errors.As(err, &rpc) && (rpc.Code == codeHeaderMismatch || rpc.Code == codeMissingCapability) {
		// Other modern protocol errors: a modern server refused the probe.
		return fmt.Errorf("mcp: probe: %w", err)
	}
	var status *HTTPStatusError
	if errors.As(err, &status) && (status.StatusCode == http.StatusUnauthorized || status.StatusCode == http.StatusForbidden) {
		return fmt.Errorf("mcp: probe: %w (check Server.Header credentials)", err)
	}
	// A server that cannot be reached is an error, not a legacy server.
	unreachable := errors.Is(err, errNotSent) || (errors.Is(err, errTransport) && !probeExpired)
	if ctx.Err() != nil || c.conn.dead() != nil || unreachable {
		return fmt.Errorf("mcp: probe: %w", err)
	}
	// Legacy: any other error or no answer within the probe timeout. Over
	// HTTP that includes a 400, 404 or 405 without a modern JSON-RPC error.
	params, _ := json.Marshal(map[string]any{"protocolVersion": LegacyVersion, "capabilities": map[string]any{}, "clientInfo": clientInfo})
	raw, err = c.conn.call(ctx, outgoing{method: "initialize", params: params})
	if err != nil {
		return fmt.Errorf("mcp: initialize: %w", err)
	}
	var r struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(raw, &r) != nil || !slices.Contains(legacyVersions, r.ProtocolVersion) {
		return fmt.Errorf("mcp: unsupported legacy protocol version %q", r.ProtocolVersion)
	}
	c.version = r.ProtocolVersion
	return c.conn.notify("notifications/initialized", nil, c.version)
}

var clientInfo = map[string]string{"name": "alan-mcp", "version": "0.3.0"}

// modernParams adds the per-request metadata of a modern revision to params.
func (c *Client) modernParams(version string, params map[string]json.RawMessage) json.RawMessage {
	if params == nil {
		params = map[string]json.RawMessage{}
	}
	meta, _ := json.Marshal(map[string]any{
		"io.modelcontextprotocol/protocolVersion":    version,
		"io.modelcontextprotocol/clientInfo":         clientInfo,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	})
	params["_meta"] = meta
	raw, _ := json.Marshal(params)
	return raw
}

// params returns the request params for this connection's revision.
func (c *Client) params(params map[string]json.RawMessage) json.RawMessage {
	if c.modern {
		return c.modernParams(c.version, params)
	}
	if params == nil {
		return json.RawMessage(`{}`)
	}
	raw, _ := json.Marshal(params)
	return raw
}

// ToolInfo is one entry of tools/list.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
	// OutputSchema is the schema of the tool's structuredContent, if the
	// server declares one. Declare reads it with StructuredOutput.
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
}

// ListTools returns every tool the server lists, following pagination.
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	var out []ToolInfo
	cursor := ""
	for page := 0; page < 1000; page++ {
		var p map[string]json.RawMessage
		if cursor != "" {
			raw, _ := json.Marshal(cursor)
			p = map[string]json.RawMessage{"cursor": raw}
		}
		raw, err := c.send(ctx, "tools/list", c.params(p), "", nil)
		if err != nil {
			return nil, err
		}
		var r struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("mcp: tools/list: %w", err)
		}
		out = append(out, r.Tools...)
		if r.NextCursor == "" {
			return out, nil
		}
		cursor = r.NextCursor
	}
	return nil, errors.New("mcp: tools/list: too many pages")
}

// callTool sends tools/call once. errNotSent means the server cannot have
// received it. headers are the tool's x-mcp-header values, already encoded.
func (c *Client) callTool(ctx context.Context, name string, arguments json.RawMessage, headers map[string]string) (json.RawMessage, error) {
	n, _ := json.Marshal(name)
	return c.send(ctx, "tools/call", c.params(map[string]json.RawMessage{"name": n, "arguments": arguments}), name, headers)
}

// send issues one request under the negotiated revision.
func (c *Client) send(ctx context.Context, method string, params json.RawMessage, name string, headers map[string]string) (json.RawMessage, error) {
	return c.conn.call(ctx, outgoing{method: method, params: params, version: c.version, modern: c.modern, name: name, paramHeaders: headers})
}

// cancelParams is the params of notifications/cancelled for request id.
func (c *Client) cancelParams(id int64) json.RawMessage {
	raw, _ := json.Marshal(id)
	reason, _ := json.Marshal("client context ended")
	p := map[string]json.RawMessage{"requestId": raw, "reason": reason}
	if c.modern {
		return c.modernParams(c.version, p)
	}
	out, _ := json.Marshal(p)
	return out
}

func (c *Client) dead() error { return c.conn.dead() }

// outcome returns a response's result, or its JSON-RPC error.
func (m message) outcome() (json.RawMessage, error) {
	if m.Error != nil {
		return nil, m.Error
	}
	if m.Result == nil {
		return nil, errors.New("mcp: response without result")
	}
	return m.Result, nil
}

// answerServerRequest answers a request from a legacy server: ping is
// answered, everything else (sampling, roots, elicitation) refused.
func answerServerRequest(m message) map[string]any {
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "ping" {
		reply["result"] = map[string]any{}
	} else {
		reply["error"] = RPCError{Code: codeMethodNotFound, Message: "alan-mcp client does not support " + m.Method}
	}
	return reply
}

// Close ends the connection. A stdio server's stdin is closed, and the
// process is killed if it has not exited within two seconds. A legacy HTTP
// session is ended with DELETE.
func (c *Client) Close() error { return c.conn.close() }
