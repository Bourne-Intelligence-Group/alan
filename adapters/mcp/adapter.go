package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Protocol is the prepared-request protocol of this adapter. The wire is the
// canonical JSON of {"name", "arguments"}; the protocol revision's metadata
// is added when the request is sent, because it depends on the server.
const Protocol = "alan/mcp/tools-call/v1"

// Dispositions the adapter returns for known outcomes.
const (
	// RejectedDisposition: the server answered with a JSON-RPC error that
	// says it did not process the request (invalid request, unknown method,
	// invalid params such as an unknown tool, or a protocol-version error).
	RejectedDisposition = "mcp_rejected"
	// ToolErrorDisposition: the tool returned isError and the deployer
	// marked its errors as known (Tool.KnownErrors).
	ToolErrorDisposition = "tool_error"
	// NotSentDisposition: the request was never written to the server, for
	// example because it could not be started or had exited.
	NotSentDisposition = "not_sent"
)

// Config configures an Adapter.
type Config struct {
	Server Server
	// Tools are the tools this adapter serves, keyed by effect name, which
	// must equal the tool's MCP name.
	Tools map[string]Tool
	// MaxResponseBytes bounds the retained tools/call result. Zero means
	// 64 KiB, within the runtime's default limit. A larger result leaves the
	// call unknown.
	MaxResponseBytes int
}

// Adapter calls MCP tools as ALAN effects. It starts the server on the first
// Execute and restarts it on a later Execute if it has exited; a request lost
// with a server is never resent.
type Adapter struct {
	config Config

	mu     sync.Mutex
	client *Client
}

// New validates the configuration. It does not start the server.
func New(c Config) (*Adapter, error) {
	if c.Server.Name == "" || c.Server.Command == "" {
		return nil, errors.New("mcp: server name and command required")
	}
	if !utf8.ValidString(c.Server.Name) || strings.ContainsAny(c.Server.Name, "\n\r") {
		return nil, errors.New("mcp: invalid server name")
	}
	if len(c.Tools) == 0 {
		return nil, errors.New("mcp: at least one tool required")
	}
	for effect, t := range c.Tools {
		if effect != t.Name {
			return nil, fmt.Errorf("mcp: effect %q must equal its tool name %q", effect, t.Name)
		}
		if t.Declaration.Output["text"].Kind != "string" || len(t.Declaration.Output) != 1 {
			return nil, fmt.Errorf("mcp: tool %q: output must be {\"text\": string}", effect)
		}
	}
	if c.MaxResponseBytes == 0 {
		c.MaxResponseBytes = 1 << 16
	}
	if c.MaxResponseBytes < 1 || c.MaxResponseBytes > effects.MaxWireBytes {
		return nil, errors.New("mcp: MaxResponseBytes out of range")
	}
	return &Adapter{config: c}, nil
}

func (a *Adapter) endpoint() string { return "mcp-stdio:" + a.config.Server.Name }

// Prepare builds the tools/call request. The payload must match the tool's
// declared input. Empty optional strings and lists are omitted, lists of
// scalars are sent as plain arrays, and every other field is sent as given.
func (a *Adapter) Prepare(r effects.Request) (effects.Prepared, error) {
	p := effects.Prepared{Request: effects.Copy(r), Protocol: Protocol, Endpoint: a.endpoint(), MaxResponseBytes: a.config.MaxResponseBytes}
	t, ok := a.config.Tools[r.Effect]
	if !ok {
		return p, fmt.Errorf("mcp: no tool for effect %q", r.Effect)
	}
	if err := r.Input.Check(); err != nil {
		return p, err
	}
	if err := r.Output.Check(); err != nil {
		return p, err
	}
	if out := r.Output.Record["text"]; out.Kind != "string" || len(r.Output.Record) != 1 {
		return p, errors.New("mcp: output must be {\"text\": string}")
	}
	if err := r.Input.Record.Validate(r.Payload); err != nil {
		return p, err
	}
	args := map[string]any{}
	for name, v := range r.Payload {
		optional := slices.Contains(t.Optional, name)
		switch v.Kind {
		case "string":
			if optional && v.Text == "" {
				continue
			}
			args[name] = v.Text
		case "int":
			args[name] = v.Number
		case "bool":
			args[name] = v.Flag
		case "list":
			rows, err := v.Records()
			if err != nil {
				return p, err
			}
			if optional && len(rows) == 0 {
				continue
			}
			if slices.Contains(t.ScalarLists, name) {
				out := make([]any, 0, len(rows))
				for _, row := range rows {
					out = append(out, scalar(row[ValueField]))
				}
				args[name] = out
				continue
			}
			out := make([]map[string]any, 0, len(rows))
			for _, row := range rows {
				obj := map[string]any{}
				for k, f := range row {
					obj[k] = scalar(f)
				}
				out = append(out, obj)
			}
			args[name] = out
		}
	}
	wire, err := json.Marshal(map[string]any{"name": t.Name, "arguments": args})
	if err != nil {
		return p, err
	}
	p.Wire = string(wire)
	p = effects.Freeze(p)
	return p, effects.CheckPrepared(p)
}

func scalar(v schema.Value) any {
	switch v.Kind {
	case "int":
		return v.Number
	case "bool":
		return v.Flag
	}
	return v.Text
}

// Execute sends the retained tools/call once. The outcome is:
//
//   - validated, with the result's text content, for a result without isError;
//   - ToolErrorDisposition for isError when the tool has KnownErrors, and
//     unknown otherwise, because a failed tool may already have acted;
//   - RejectedDisposition for a JSON-RPC error that says the request was not
//     processed; unknown for any other JSON-RPC error;
//   - effects.NotCalledDisposition when the context ended before sending, and
//     NotSentDisposition when the request could not be written at all;
//   - unknown for anything else: a write that may have been partial, a lost
//     server, a cancelled call, an oversized or malformed result, or a result
//     that asks for more input (resultType "input_required").
func (a *Adapter) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	if p.Protocol != Protocol || p.Endpoint != a.endpoint() || effects.CheckPrepared(p) != nil {
		return c
	}
	t, ok := a.config.Tools[p.Request.Effect]
	var wire struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if !ok || json.Unmarshal([]byte(p.Wire), &wire) != nil || wire.Name != t.Name {
		return c
	}
	if ctx.Err() != nil {
		c.Disposition = effects.NotCalledDisposition
		return c
	}
	client, err := a.connect(ctx)
	if err != nil {
		// Starting or negotiating sends no tools/call.
		c.Disposition = NotSentDisposition
		return c
	}
	raw, err := client.callTool(ctx, wire.Name, wire.Arguments)
	if err != nil {
		var rpc *RPCError
		switch {
		case errors.Is(err, errNotSent):
			c.Disposition = NotSentDisposition
			if ctx.Err() != nil {
				c.Disposition = effects.NotCalledDisposition
			}
		case errors.As(err, &rpc):
			c.Response = bounded(rpcText(rpc), p.MaxResponseBytes)
			switch rpc.Code {
			case codeInvalidRequest, codeMethodNotFound, codeInvalidParams, codeHeaderMismatch, codeMissingCapability, codeUnsupportedVersion:
				c.Disposition = RejectedDisposition
			}
		}
		return c
	}
	if len(raw) > p.MaxResponseBytes {
		c.Response = bounded(string(raw), p.MaxResponseBytes)
		return c
	}
	c.Response = string(raw)
	return decodeResult(p.Request.Output.Record["text"].MaxBytes, t.KnownErrors, c)
}

// decodeResult interprets a tools/call result retained in c.Response.
func decodeResult(textBytes int, knownErrors bool, c effects.Candidate) effects.Candidate {
	var r struct {
		ResultType        string            `json:"resultType"`
		Content           []json.RawMessage `json:"content"`
		StructuredContent json.RawMessage   `json:"structuredContent"`
		IsError           bool              `json:"isError"`
	}
	if !utf8.ValidString(c.Response) || json.Unmarshal([]byte(c.Response), &r) != nil {
		return c
	}
	if r.ResultType != "" && r.ResultType != "complete" {
		return c
	}
	if r.IsError {
		if knownErrors {
			c.Disposition = ToolErrorDisposition
		}
		return c
	}
	text := renderContent(r.Content)
	if text == "" && len(r.StructuredContent) > 0 && string(r.StructuredContent) != "null" {
		text = string(r.StructuredContent)
	}
	c.Payload = map[string]schema.Value{"text": schema.Text(bounded(text, textBytes))}
	c.Disposition = "validated"
	return c
}

// renderContent joins text blocks with newlines. Other blocks appear as a
// short marker, so the model knows they were returned.
func renderContent(blocks []json.RawMessage) string {
	var parts []string
	for _, raw := range blocks {
		var b struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			URI      string `json:"uri"`
			Resource struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"resource"`
		}
		if json.Unmarshal(raw, &b) != nil {
			continue
		}
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "resource":
			if b.Resource.Text != "" {
				parts = append(parts, b.Resource.Text)
			} else {
				parts = append(parts, "[resource "+b.Resource.URI+"]")
			}
		case "resource_link":
			parts = append(parts, "[resource_link "+b.URI+"]")
		default:
			parts = append(parts, "["+b.Type+"]")
		}
	}
	return strings.Join(parts, "\n")
}

func rpcText(e *RPCError) string {
	raw, _ := json.Marshal(e)
	return string(raw)
}

// connect returns a live client, starting the server if needed.
func (a *Adapter) connect(ctx context.Context) (*Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != nil && a.client.dead() == nil {
		return a.client, nil
	}
	if a.client != nil {
		_ = a.client.Close()
		a.client = nil
	}
	client, err := Start(ctx, a.config.Server)
	if err != nil {
		return nil, err
	}
	a.client = client
	return client, nil
}

// Close stops the server process, if one is running.
func (a *Adapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil {
		return nil
	}
	err := a.client.Close()
	a.client = nil
	return err
}

func bounded(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= max {
		return s
	}
	end := max
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
