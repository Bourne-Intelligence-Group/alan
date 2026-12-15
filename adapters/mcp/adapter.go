package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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
	// invalid params such as an unknown tool, or a protocol-version error),
	// or, over HTTP, refused its credentials (401) or answered 404 to a
	// legacy session it had ended.
	RejectedDisposition = "mcp_rejected"
	// ToolErrorDisposition: the tool returned isError and the deployer
	// marked its errors as known (Tool.KnownErrors).
	ToolErrorDisposition = "tool_error"
	// NotSentDisposition: the server cannot have received the request, for
	// example because it could not be started or reached, or had exited.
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
	if err := c.Server.check(); err != nil {
		return nil, err
	}
	if len(c.Tools) == 0 {
		return nil, errors.New("mcp: at least one tool required")
	}
	for effect, t := range c.Tools {
		if effect != t.Name {
			return nil, fmt.Errorf("mcp: effect %q must equal its tool name %q", effect, t.Name)
		}
		if t.Declaration.Output["text"].Kind != "string" {
			return nil, fmt.Errorf("mcp: tool %q: output needs a string field \"text\"", effect)
		}
		if err := checkHeaderParams(t); err != nil {
			return nil, fmt.Errorf("mcp: tool %q: %v", effect, err)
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

func (a *Adapter) endpoint() string {
	if a.config.Server.URL != "" {
		return "mcp-http:" + a.config.Server.Name
	}
	return "mcp-stdio:" + a.config.Server.Name
}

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
	if out := r.Output.Record["text"]; out.Kind != "string" {
		return p, errors.New("mcp: output needs a string field \"text\"")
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
			if _, mirrored := t.HeaderParams[name]; mirrored && (v.Number > maxSafeInteger || v.Number < -maxSafeInteger) {
				return p, fmt.Errorf("mcp: argument %q is mirrored into a header and must be within ±(2^53-1)", name)
			}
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
//   - RejectedDisposition, over HTTP, for 401 or a 404 to an ended legacy
//     session; unknown for any other HTTP status without a JSON-RPC answer;
//   - effects.NotCalledDisposition when the context ended before sending, and
//     NotSentDisposition when the server cannot have received the request
//     (nothing was written to a stdio server, or no byte of the body to an
//     HTTP server);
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
	raw, err := client.callTool(ctx, wire.Name, wire.Arguments, headerArguments(t, wire.Arguments))
	if err != nil {
		var rpc *RPCError
		var status *HTTPStatusError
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
		case errors.As(err, &status):
			// Without a JSON-RPC answer, only two statuses say the call was
			// not processed: refused credentials, and a legacy session the
			// server had ended. Anything else (a 5xx, a 429 from a proxy, a
			// redirect) leaves it unknown.
			c.Response = bounded(status.Error(), p.MaxResponseBytes)
			if status.StatusCode == http.StatusUnauthorized || status.SessionEnded {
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
	return decodeResult(p.Request.Output.Record, t, c)
}

// decodeResult interprets a tools/call result retained in c.Response.
func decodeResult(output schema.Record, t Tool, c effects.Candidate) effects.Candidate {
	textBytes, knownErrors := output["text"].MaxBytes, t.KnownErrors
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
	if len(output) > 1 {
		structuredFields(output, t, r.StructuredContent, c.Payload)
	}
	c.Disposition = "validated"
	return c
}

// structuredFields copies the declared result fields from structuredContent
// into payload. An optional field that is absent gets its typed default. A
// field that is absent but required, or does not convert, is left out, so the
// runtime finds the payload invalid against the declared output and records
// schema_invalid: the call happened, and its result is not used.
func structuredFields(output schema.Record, t Tool, raw json.RawMessage, payload map[string]schema.Value) {
	var obj map[string]json.RawMessage
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	_ = d.Decode(&obj)
	for name, f := range output {
		if name == "text" {
			continue
		}
		v, present := obj[name]
		if !present || string(v) == "null" {
			if slices.Contains(t.OptionalResults, name) {
				payload[name] = schema.Default(f)
			}
			continue
		}
		if value, ok := jsonValue(f, v, slices.Contains(t.ScalarResultLists, name)); ok {
			payload[name] = value
		}
	}
}

// jsonValue converts one JSON value to a value of field f.
func jsonValue(f schema.Field, raw json.RawMessage, scalarList bool) (schema.Value, bool) {
	if f.Kind != "list" {
		return jsonScalar(f, raw)
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return schema.Value{}, false
	}
	rows := make([]map[string]schema.Value, 0, len(items))
	for _, item := range items {
		row := map[string]schema.Value{}
		if scalarList {
			v, ok := jsonScalar(f.Element[ValueField], item)
			if !ok {
				return schema.Value{}, false
			}
			row[ValueField] = v
		} else {
			var obj map[string]json.RawMessage
			if json.Unmarshal(item, &obj) != nil {
				return schema.Value{}, false
			}
			for k, ef := range f.Element {
				v, ok := jsonScalar(ef, obj[k])
				if !ok {
					return schema.Value{}, false
				}
				row[k] = v
			}
		}
		rows = append(rows, row)
	}
	return schema.List(rows...), true
}

func jsonScalar(f schema.Field, raw json.RawMessage) (schema.Value, bool) {
	switch f.Kind {
	case "string":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return schema.Value{}, false
		}
		return schema.Text(s), true
	case "int":
		// json.Number would also accept a quoted number; an int must be a
		// bare JSON number.
		if t := bytes.TrimSpace(raw); len(t) == 0 || (t[0] != '-' && (t[0] < '0' || t[0] > '9')) {
			return schema.Value{}, false
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var num json.Number
		if d.Decode(&num) != nil {
			return schema.Value{}, false
		}
		n, err := num.Int64()
		if err != nil {
			return schema.Value{}, false
		}
		return schema.Int(n), true
	case "bool":
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return schema.Value{}, false
		}
		return schema.Bool(b), true
	}
	return schema.Value{}, false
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

// headerArguments returns the values of the tool's x-mcp-header arguments
// present in the call, as header strings.
func headerArguments(t Tool, arguments json.RawMessage) map[string]string {
	if len(t.HeaderParams) == 0 {
		return nil
	}
	var args map[string]json.RawMessage
	_ = json.Unmarshal(arguments, &args)
	out := map[string]string{}
	for arg, header := range t.HeaderParams {
		raw, ok := args[arg]
		if !ok {
			continue
		}
		var v any
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.UseNumber()
		if d.Decode(&v) != nil {
			continue
		}
		switch x := v.(type) {
		case string:
			out[header] = x
		case json.Number:
			out[header] = x.String()
		case bool:
			out[header] = strconv.FormatBool(x)
		}
	}
	return out
}

// maxSafeInteger is the largest integer a header-mirrored argument may hold.
const maxSafeInteger = 1<<53 - 1

// checkHeaderParams checks Tool.HeaderParams against the declaration.
func checkHeaderParams(t Tool) error {
	seen := map[string]bool{}
	for arg, header := range t.HeaderParams {
		if !isToken(header) {
			return fmt.Errorf("x-mcp-header %q is not a header name", header)
		}
		if seen[strings.ToLower(header)] {
			return fmt.Errorf("x-mcp-header %q is used twice", header)
		}
		seen[strings.ToLower(header)] = true
		switch t.Declaration.Input[arg].Kind {
		case "string", "int", "bool":
		default:
			return fmt.Errorf("x-mcp-header argument %q must be a declared string, int or bool", arg)
		}
	}
	return nil
}

// Close ends the connection: it stops a stdio server process, or ends a
// legacy HTTP session.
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
