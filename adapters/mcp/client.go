package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"time"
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

// Server describes an MCP server the client launches over stdio.
type Server struct {
	// Name identifies the server in retained requests (the prepared
	// endpoint is "mcp-stdio:" + Name). Command, arguments and environment
	// are not retained, so they may carry deployment secrets. Changing the
	// command behind a Name is the deployer's responsibility.
	Name    string
	Command string
	Args    []string
	// Env is the server's environment ("KEY=value"). Nil inherits this
	// process's environment.
	Env []string
	Dir string
	// Stderr receives the server's stderr. Nil discards it.
	Stderr io.Writer
	// ProbeTimeout bounds the server/discover probe before falling back to
	// the legacy handshake. Zero means 5 seconds.
	ProbeTimeout time.Duration
}

// RPCError is a JSON-RPC error response.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp: error %d: %s", e.Code, e.Message) }

// errNotSent reports that a request was not written at all.
var errNotSent = errors.New("mcp: request not sent")

// Client is a connection to one stdio MCP server process. It is safe for
// concurrent use. It never retries a request.
type Client struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	version string
	modern  bool

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan message
	closed  bool
	failure error
	done    chan struct{}
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Start launches the server and selects a protocol revision: it probes with
// server/discover and, when the server is not modern, falls back to the
// initialize handshake, as the stdio transport's backward-compatibility rules
// require.
func Start(ctx context.Context, s Server) (*Client, error) {
	if s.Name == "" || s.Command == "" {
		return nil, errors.New("mcp: server name and command required")
	}
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Env, cmd.Dir = s.Env, s.Dir
	cmd.Stderr = s.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %s: %w", s.Name, err)
	}
	c := &Client{cmd: cmd, stdin: stdin, pending: map[int64]chan message{}, done: make(chan struct{})}
	go c.read(stdout)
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
	raw, err := c.roundTrip(pctx, "server/discover", c.modernParams(ModernVersion, nil))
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
	if ctx.Err() != nil || c.dead() != nil {
		return fmt.Errorf("mcp: probe: %w", err)
	}
	// Legacy: any other error or no answer within the probe timeout.
	params, _ := json.Marshal(map[string]any{"protocolVersion": LegacyVersion, "capabilities": map[string]any{}, "clientInfo": clientInfo})
	raw, err = c.roundTrip(ctx, "initialize", params)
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
	return c.notify("notifications/initialized", nil)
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
		raw, err := c.roundTrip(ctx, "tools/list", c.params(p))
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

// callTool sends tools/call once. errNotSent means no byte was written.
func (c *Client) callTool(ctx context.Context, name string, arguments json.RawMessage) (json.RawMessage, error) {
	n, _ := json.Marshal(name)
	return c.roundTrip(ctx, "tools/call", c.params(map[string]json.RawMessage{"name": n, "arguments": arguments}))
}

// roundTrip writes one request and waits for its response. It returns
// errNotSent (wrapped) only if nothing was written.
func (c *Client) roundTrip(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", errNotSent, err)
	}
	c.mu.Lock()
	if c.closed || c.failure != nil {
		err := c.failure
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: connection closed: %v", errNotSent, err)
	}
	c.nextID++
	id := c.nextID
	ch := make(chan message, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	raw, _ := json.Marshal(message{JSONRPC: "2.0", ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: method, Params: params})
	if written, err := c.write(raw); err != nil {
		if written == 0 {
			return nil, fmt.Errorf("%w: %v", errNotSent, err)
		}
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, m.Error
		}
		if m.Result == nil {
			return nil, errors.New("mcp: response without result")
		}
		return m.Result, nil
	case <-ctx.Done():
		_ = c.notify("notifications/cancelled", map[string]any{"requestId": id, "reason": "client context ended"})
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("mcp: server exited: %v", c.dead())
	}
}

func (c *Client) notify(method string, params any) error {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if c.modern {
		var p map[string]json.RawMessage
		if params != nil {
			raw, _ := json.Marshal(params)
			_ = json.Unmarshal(raw, &p)
		}
		m["params"] = c.modernParams(c.version, p)
	} else if params != nil {
		m["params"] = params
	}
	raw, _ := json.Marshal(m)
	_, err := c.write(raw)
	return err
}

func (c *Client) write(raw []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.stdin.Write(append(raw, '\n'))
}

// read delivers responses to waiting requests. A legacy server may also send
// requests (ping, sampling, roots); ping is answered, the rest refused.
func (c *Client) read(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 64<<10)
	var err error
	for {
		var line []byte
		line, err = readLine(r)
		if err != nil {
			break
		}
		var m message
		if json.Unmarshal(line, &m) != nil || m.JSONRPC != "2.0" {
			continue
		}
		if m.Method != "" {
			if len(m.ID) > 0 {
				c.answerServerRequest(m)
			}
			continue
		}
		id, perr := strconv.ParseInt(string(m.ID), 10, 64)
		if perr != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
	c.mu.Lock()
	if c.failure == nil {
		c.failure = err
	}
	c.mu.Unlock()
	close(c.done)
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > MaxMessageBytes {
			return nil, errors.New("mcp: message over MaxMessageBytes")
		}
		if !isPrefix {
			return line, nil
		}
	}
}

func (c *Client) answerServerRequest(m message) {
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "ping" {
		reply["result"] = map[string]any{}
	} else {
		reply["error"] = RPCError{Code: codeMethodNotFound, Message: "alan-mcp client does not support " + m.Method}
	}
	raw, _ := json.Marshal(reply)
	_, _ = c.write(raw)
}

func (c *Client) dead() error {
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.failure == nil {
			return io.EOF
		}
		return c.failure
	default:
		return nil
	}
}

// Close closes the server's stdin, waits up to two seconds for it to exit,
// then kills it.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.stdin.Close()
	exited := make(chan error, 1)
	go func() { exited <- c.cmd.Wait() }()
	select {
	case err := <-exited:
		return ignoreExit(err)
	case <-time.After(2 * time.Second):
		_ = c.cmd.Process.Signal(os.Kill)
		return ignoreExit(<-exited)
	}
}

func ignoreExit(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil
	}
	return err
}
