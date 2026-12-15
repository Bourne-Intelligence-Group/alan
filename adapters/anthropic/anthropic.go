// Package anthropic implements one nonstreaming Claude Messages HTTP request
// per effect. It follows the design of package openai: the request body is
// built once by Prepare and retained, Execute sends exactly those bytes once
// with no retry, and every returned byte passes a credential scrub before it is
// retained. The adapter speaks the Messages wire protocol directly rather than
// through the Anthropic Go SDK, because the SDK retries, re-encodes requests and
// decodes responses before the caller can bound, scrub and retain them.
package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Protocol is the Prepared.Protocol value of every request this adapter makes.
const Protocol = "anthropic/messages/v1"

// OfficialEndpoint is the Messages URL that an empty Config.Endpoint selects.
const OfficialEndpoint = "https://api.anthropic.com/v1/messages"

// APIVersion is the anthropic-version header sent with every request. It is
// part of the adapter's protocol, not of the retained wire body.
const APIVersion = "2026-10-21"

// MaxOutputTokensLimit bounds Config.MaxOutputTokens. The API can refuse a
// nonstreaming request whose max_tokens implies a very long generation, and
// this adapter never streams.
const MaxOutputTokensLimit = 16384

// Config selects the provider and bounded call. New requires APIKey, Model,
// positive MaxOutputTokens and positive MaxResponseBytes. An empty Endpoint
// selects OfficialEndpoint. An empty Effort leaves the model's default effort;
// otherwise it is one of low, medium, high, xhigh or max. The zero
// configuration is invalid.
//
// MaxOutputTokens is sent as max_tokens, which covers the model's thinking as
// well as its answer. Current Claude models think adaptively, so a small value
// can end a request with stop_reason max_tokens before any answer is written.
//
// AllowCustomEndpoint opts in to another server that speaks the Messages API,
// such as a gateway or proxy: any https URL, or http to a loopback host
// (including the name localhost). Plain http to any other host stays refused.
// With a loopback endpoint, APIKey may be empty and no x-api-key header is
// sent. Every prepared request retains its endpoint.
type Config struct {
	APIKey, Model, Endpoint, Effort   string
	MaxOutputTokens, MaxResponseBytes int
	AllowCustomEndpoint               bool
}

// Adapter is an effects.Adapter for the Claude Messages API.
type Adapter struct{ config Config }

var efforts = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// New validates c. It performs no network I/O.
func New(c Config) (*Adapter, error) {
	if c.Endpoint == "" {
		c.Endpoint = OfficialEndpoint
	}
	loopback, err := checkEndpoint(c.Endpoint, OfficialEndpoint, c.AllowCustomEndpoint)
	if err != nil {
		return nil, err
	}
	keyless := c.APIKey == "" && c.AllowCustomEndpoint && loopback
	if c.APIKey == "" && !keyless || strings.ContainsAny(c.APIKey, "\r\n") || !utf8.ValidString(c.APIKey) || c.Model == "" || !utf8.ValidString(c.Model) || c.MaxOutputTokens < 1 || c.MaxOutputTokens > MaxOutputTokensLimit || c.MaxResponseBytes < 1 || c.MaxResponseBytes > effects.MaxWireBytes {
		return nil, errors.New("explicit model, runtime credential and bounded limits required")
	}
	if c.Effort != "" && !efforts[c.Effort] {
		return nil, errors.New("effort must be empty or one of low, medium, high, xhigh, max")
	}
	return &Adapter{config: c}, nil
}

// Prepare builds the exact Messages request body. The request's payload must
// hold an "instructions" string, sent as the system prompt, and at least one
// other field. A lone "input" string is sent as the user turn; any other fields
// are sent as one JSON object. A list field, such as a retained transcript, is
// sent as a JSON array of objects in that object. The output record becomes a
// closed JSON schema in output_config.format, and an enum field, such as the
// name of the next tool, restricts the model to its values. A list output
// field, such as a tool loop's list argument, is an array of closed objects;
// its item and byte bounds are checked on the reply, not sent.
// The adapter only returns the model's proposal; it never runs a tool.
func (a *Adapter) Prepare(r effects.Request) (effects.Prepared, error) {
	p := effects.Prepared{Request: effects.Copy(r), Protocol: Protocol, Endpoint: a.config.Endpoint, Model: a.config.Model, MaxOutputTokens: a.config.MaxOutputTokens, MaxResponseBytes: a.config.MaxResponseBytes}
	if e := r.Input.Check(); e != nil {
		return p, e
	}
	if e := r.Input.Record.Validate(r.Payload); e != nil {
		return p, e
	}
	instructions, ok := r.Payload["instructions"]
	if !ok || instructions.Kind != "string" || len(r.Payload) < 2 {
		return p, errors.New("messages adapter requires instructions string and at least one input field")
	}
	inputText := ""
	if input, ok := r.Payload["input"]; ok && len(r.Payload) == 2 && input.Kind == "string" {
		inputText = input.Text
	} else {
		record := map[string]any{}
		for name, value := range r.Payload {
			if name == "instructions" {
				continue
			}
			encoded, err := jsonValue(value)
			if err != nil {
				return p, err
			}
			record[name] = encoded
		}
		encoded, err := json.Marshal(record)
		if err != nil {
			return p, errors.New("record input encoding failed")
		}
		inputText = string(encoded)
	}
	if inputText == "" {
		// The API rejects an empty user turn; fail before reserving anything.
		return p, errors.New("messages adapter requires nonempty input")
	}
	if e := r.Output.Check(); e != nil {
		return p, e
	}
	props := map[string]any{}
	required := []string{}
	for k, f := range r.Output.Record {
		props[k] = outputProperty(f)
		required = append(required, k)
	}
	sort.Strings(required)
	output := map[string]any{"format": map[string]any{"type": "json_schema", "schema": map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}}}
	if a.config.Effort != "" {
		output["effort"] = a.config.Effort
	}
	body := map[string]any{"model": p.Model, "max_tokens": p.MaxOutputTokens, "system": instructions.Text, "messages": []map[string]string{{"role": "user", "content": inputText}}, "output_config": output}
	raw, e := json.Marshal(body)
	if e != nil {
		return p, errors.New("request encoding failed")
	}
	p.Wire = string(raw)
	if a.config.APIKey != "" && strings.Contains(p.Wire, a.config.APIKey) {
		return p, errors.New("credential occurs in retained request")
	}
	p = effects.Freeze(p)
	return p, effects.CheckPrepared(p)
}

// Execute sends the retained request once. It never retries, follows no
// redirect, and retains at most MaxResponseBytes of the scrubbed response.
func (a *Adapter) Execute(ctx context.Context, p effects.Prepared) (c effects.Candidate) {
	c = effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	sanitizer := evidenceSanitizer{secret: a.config.APIKey, bytesLeft: 8*p.MaxResponseBytes + 8192, nodesLeft: 65536}
	evidenceChanged := false
	cleanText := func(value string) string {
		clean, changed := sanitizer.text(value, 0)
		evidenceChanged = evidenceChanged || changed
		return clean
	}
	defer func() {
		if len(c.ResponseID) > 512 || len(c.ReturnedModel) > 512 {
			c.Disposition = "protocol_invalid"
			c.Payload = nil
		}
		c.RequestID = bounded(cleanText(c.RequestID), 512)
		c.ResponseID = bounded(cleanText(c.ResponseID), 512)
		c.ReturnedModel = bounded(cleanText(c.ReturnedModel), 512)
		c.Response = bounded(c.Response, p.MaxResponseBytes) // already passed the same sanitizer before decoding
		for key, value := range c.Payload {
			_ = cleanText(key)
			eachText(value, func(text string) { _ = cleanText(text) })
		}
		if c.Usage != nil && c.Usage.Details != nil {
			details := cleanText(string(c.Usage.Details))
			if json.Valid([]byte(details)) {
				c.Usage.Details = json.RawMessage(details)
			} else {
				c.Usage.Details = nil
			}
		}
		if evidenceChanged {
			c.Payload = nil
			if c.Disposition == "validated" {
				c.Disposition = "credential_redacted"
			}
		}
	}()
	// Reconstructing from retained bytes prevents configuration from changing model/input.
	if p.Protocol != Protocol || p.Endpoint != a.config.Endpoint || effects.CheckPrepared(p) != nil {
		return c
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewBufferString(p.Wire))
	if e != nil {
		return c
	}
	req.Header.Set("Content-Type", "application/json")
	if a.config.APIKey != "" {
		req.Header.Set("X-Api-Key", a.config.APIKey)
	}
	req.Header.Set("Anthropic-Version", APIVersion)
	// A fresh transport and non-rewindable body disable net/http's connection retry path.
	req.GetBody = nil
	dialer := sendproof.New()
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: dialer.DialContext, DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, e := client.Do(req)
	if e != nil {
		// Only a dial that never connected proves no byte left the host.
		// Every later failure stays unknown.
		if dialer.NotSent(e) {
			c.Disposition = sendproof.ConnectFailed
		}
		return c
	}
	defer response.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(response.Body, int64(p.MaxResponseBytes)+1))
	if e != nil {
		return c
	}
	c.HTTPStatus = response.StatusCode
	c.RequestID = response.Header.Get("request-id")
	if len(raw) > p.MaxResponseBytes {
		raw = raw[:p.MaxResponseBytes]
		c.Response = cleanText(string(raw))
		c.Disposition = "response_limit"
		return c
	}
	c.Response = cleanText(string(raw))
	c = decodeResponse(p.Request.Output.Record, c)
	if c.Disposition == "validated" && string(raw) != c.Response {
		c.Payload = nil
		c.Disposition = "credential_redacted"
	}
	return c
}

// decodeResponse interprets the body after the adapter's initial credential scrub.
// The transport and the offline verifier share all protocol and output-schema checks.
//
// Dispositions: a non-2xx status is http_rejected; stop_reason refusal is
// refusal; max_tokens, model_context_window_exceeded and pause_turn are
// incomplete; end_turn with exactly one text block (thinking blocks aside) is
// parsed against the output schema. Anything else is protocol_invalid.
func decodeResponse(output schema.Record, c effects.Candidate) effects.Candidate {
	if !utf8.ValidString(c.Response) {
		c.Response = strings.ToValidUTF8(c.Response, "�")
		c.Disposition = "protocol_invalid"
		return c
	}
	if c.HTTPStatus < 200 || c.HTTPStatus >= 300 {
		c.Disposition = "http_rejected"
		return c
	}
	var body struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Role       string `json:"role"`
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage *struct {
			Input  *int64 `json:"input_tokens"`
			Output *int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if uniqueJSON([]byte(c.Response)) != nil || exactProtocolKeys([]byte(c.Response)) != nil || json.Unmarshal([]byte(c.Response), &body) != nil {
		c.Disposition = "protocol_invalid"
		return c
	}
	c.ResponseID = body.ID
	c.ReturnedModel = body.Model
	if body.Usage != nil {
		var full map[string]json.RawMessage
		_ = json.Unmarshal([]byte(c.Response), &full)
		// The Messages API reports no total; one is not invented here.
		c.Usage = &effects.Usage{InputTokens: body.Usage.Input, OutputTokens: body.Usage.Output, Details: full["usage"]}
	}
	if body.Type == "error" {
		c.Disposition = "provider_failed"
		return c
	}
	if body.Type != "message" || body.Role != "assistant" {
		c.Disposition = "protocol_invalid"
		return c
	}
	switch body.StopReason {
	case "refusal":
		c.Disposition = "refusal"
		return c
	case "max_tokens", "model_context_window_exceeded", "pause_turn":
		c.Disposition = "incomplete"
		return c
	case "end_turn":
	default:
		c.Disposition = "protocol_invalid"
		return c
	}
	var texts []string
	for _, block := range body.Content {
		switch block.Type {
		case "thinking", "redacted_thinking":
		case "text":
			texts = append(texts, block.Text)
		default:
			c.Disposition = "protocol_invalid"
			return c
		}
	}
	if len(texts) != 1 {
		c.Disposition = "protocol_invalid"
		return c
	}
	payload, e := parsePayload(texts[0], output)
	if e != nil {
		c.Disposition = "schema_invalid"
		return c
	}
	c.Payload = payload
	c.Disposition = "validated"
	return c
}

func parsePayload(text string, record schema.Record) (map[string]schema.Value, error) {
	var raw map[string]json.RawMessage
	if uniqueJSON([]byte(text)) != nil || json.Unmarshal([]byte(text), &raw) != nil || len(raw) != len(record) {
		return nil, errors.New("invalid output")
	}
	values := map[string]schema.Value{}
	for k, f := range record {
		b, ok := raw[k]
		if !ok || string(b) == "null" {
			return nil, errors.New("missing output field")
		}
		v, e := decodeField(b, f)
		if e != nil {
			return nil, e
		}
		values[k] = v
	}
	return values, record.Validate(values)
}

// outputProperty is the JSON schema of one output field. A scalar field keeps
// the form it had before list output was accepted, so a scalar request's wire
// bytes are unchanged. A list field is an array of closed objects; its item
// and byte bounds are not sent, because the runtime checks them on the reply
// whatever the provider enforces, and a reply outside them is schema_invalid.
func outputProperty(f schema.Field) map[string]any {
	if f.Kind == "list" {
		props := map[string]any{}
		required := []string{}
		for k, element := range f.Element {
			props[k] = outputProperty(element)
			required = append(required, k)
		}
		sort.Strings(required)
		return map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}}
	}
	prop := map[string]any{"type": map[string]string{"string": "string", "int": "integer", "bool": "boolean"}[f.Kind]}
	if len(f.Enum) > 0 {
		prop["enum"] = f.Enum
	}
	return prop
}

// decodeField decodes one reply field. A list must be an array of objects
// with exactly the element's keys; record.Validate checks the bounds after.
func decodeField(b json.RawMessage, f schema.Field) (schema.Value, error) {
	v := schema.Value{Kind: f.Kind}
	var e error
	switch f.Kind {
	case "string":
		e = json.Unmarshal(b, &v.Text)
	case "int":
		e = json.Unmarshal(b, &v.Number)
	case "bool":
		e = json.Unmarshal(b, &v.Flag)
	case "list":
		var rows []map[string]json.RawMessage
		if e = json.Unmarshal(b, &rows); e != nil || rows == nil {
			return v, errors.New("list output must be an array")
		}
		if len(rows) > f.MaxItems {
			return v, errors.New("list item bound")
		}
		records := make([]map[string]schema.Value, 0, len(rows))
		for _, row := range rows {
			if row == nil || len(row) != len(f.Element) {
				return v, errors.New("list element fields differ")
			}
			record := map[string]schema.Value{}
			for k, element := range f.Element {
				raw, ok := row[k]
				if !ok || string(raw) == "null" || element.Kind == "list" {
					return v, errors.New("list element field missing")
				}
				if record[k], e = decodeField(raw, element); e != nil {
					return v, e
				}
			}
			records = append(records, record)
		}
		return schema.List(records...), nil
	default:
		e = errors.New("unsupported output kind")
	}
	return v, e
}

// eachText calls fn with every string in v, including those in list rows.
func eachText(v schema.Value, fn func(string)) {
	switch v.Kind {
	case "string":
		fn(v.Text)
	case "list":
		rows, _ := v.Records()
		for _, row := range rows {
			for key, field := range row {
				fn(key)
				eachText(field, fn)
			}
		}
	}
}

// jsonValue maps a validated payload value to its JSON form. Lists become arrays
// of objects in their retained row order; an empty list is an empty array.
func jsonValue(v schema.Value) (any, error) {
	switch v.Kind {
	case "string":
		return v.Text, nil
	case "int":
		return v.Number, nil
	case "bool":
		return v.Flag, nil
	case "list":
		rows, err := v.Records()
		if err != nil {
			return nil, errors.New("record input encoding failed")
		}
		out := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			obj := make(map[string]any, len(row))
			for name, field := range row {
				encoded, err := jsonValue(field)
				if err != nil {
					return nil, err
				}
				obj[name] = encoded
			}
			out = append(out, obj)
		}
		return out, nil
	}
	return nil, errors.New("record input encoding failed")
}

func bounded(s string, max int) string {
	if max < 0 {
		return ""
	}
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

// checkEndpoint accepts the official URL, a literal loopback IP over http,
// and, when custom is set, any https URL or http to localhost. It reports
// whether the endpoint is loopback (where a key may be omitted).
func checkEndpoint(endpoint, official string, custom bool) (loopback bool, err error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == "" {
		return false, errors.New("invalid provider endpoint")
	}
	if endpoint == official {
		return false, nil
	}
	ip := net.ParseIP(u.Hostname())
	loopback = ip != nil && ip.IsLoopback() || custom && strings.EqualFold(u.Hostname(), "localhost")
	switch {
	case u.Scheme == "http" && loopback:
		return true, nil
	case custom && u.Scheme == "https":
		return loopback, nil
	case custom:
		return false, errors.New("custom endpoint must be https, or http to a loopback host")
	}
	return false, errors.New("provider requires official HTTPS or literal loopback test endpoint; set AllowCustomEndpoint for another endpoint")
}
