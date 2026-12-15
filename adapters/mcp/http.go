package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"
)

// HTTPStatusError is an HTTP answer without a JSON-RPC response in it.
type HTTPStatusError struct {
	StatusCode int
	// Body is the start of the response body, for diagnosis.
	Body string
	// SessionEnded reports a 404 to a request that carried a legacy
	// session ID: the server ended the session and did not process the
	// request. The next connection starts a new session.
	SessionEnded bool
}

func (e *HTTPStatusError) Error() string {
	if e.SessionEnded {
		return "mcp: HTTP 404: session ended"
	}
	return fmt.Sprintf("mcp: HTTP %d: %s", e.StatusCode, e.Body)
}

// httpConn is the Streamable HTTP binding: every message is its own POST to
// the MCP endpoint, answered with JSON or a request-scoped SSE stream. A
// legacy (2025-11-25 and earlier) server may also assign a session ID at
// initialize and send requests on the stream; a modern one does neither.
type httpConn struct {
	url    string
	header http.Header
	client http.Client
	// cancelParams builds notifications/cancelled for a legacy server,
	// for which a closed stream is not a cancellation.
	cancelParams func(id int64) json.RawMessage

	nextID atomic.Int64

	mu      sync.Mutex
	session string
	version string
	closed  bool
	lost    error
}

func checkHTTPServer(s Server) error {
	u, err := url.Parse(s.URL)
	if err != nil {
		return fmt.Errorf("mcp: URL: %w", err)
	}
	if u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Host == "" {
		return errors.New("mcp: URL must be absolute, without user info or fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return errors.New("mcp: plain http is allowed only to localhost or a loopback address; use https")
		}
	default:
		return fmt.Errorf("mcp: URL scheme %q is not http or https", u.Scheme)
	}
	for name, values := range s.Header {
		if !isToken(name) {
			return fmt.Errorf("mcp: invalid header name %q", name)
		}
		c := http.CanonicalHeaderKey(name)
		if c == "Accept" || c == "Host" || c == "Connection" || c == "Transfer-Encoding" || strings.HasPrefix(c, "Content-") || strings.HasPrefix(c, "Mcp-") {
			return fmt.Errorf("mcp: header %q is set by the client", c)
		}
		for _, v := range values {
			if strings.ContainsAny(v, "\r\n\x00") {
				return fmt.Errorf("mcp: header %q has an invalid value", c)
			}
		}
	}
	return nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isToken reports whether s is an HTTP field name (RFC 9110 token).
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return true
}

func newHTTPConn(s Server) (*httpConn, error) {
	h := &httpConn{url: s.URL, header: s.Header.Clone()}
	// net/http's own transport resends a request only while its body is
	// unread (bodyWatch has no GetBody), so it cannot duplicate a call.
	t := &http.Transport{
		TLSClientConfig:     s.TLSClientConfig.Clone(),
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	}
	if strings.HasPrefix(strings.ToLower(s.URL), "https://") {
		// Through a proxy, TLS still runs end to end in a CONNECT tunnel.
		t.Proxy = http.ProxyFromEnvironment
	} else {
		// A plaintext request goes to no proxy, and only to a loopback
		// address: localhost is resolved once at dial time and every answer
		// must be loopback (the rule adapters/internal/httpguard applies to
		// the model adapters). Go's proxy exemption matches only lower-case
		// "localhost", so with a proxy http://LOCALHOST would send the call
		// and Server.Header in plaintext to the proxy.
		t.DialContext = sendproof.NewLoopback(httpLookup).DialContext
	}
	h.client.Transport = t
	// A followed redirect would send the call to a URL nobody configured.
	h.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return h, nil
}

// bodyWatch reports whether the transport has read any of the request body.
// Until it has, the server cannot have received the JSON-RPC message. Being
// a plain reader, it also leaves Request.GetBody unset, so net/http never
// resends the body on another connection.
type bodyWatch struct {
	r    io.Reader
	read atomic.Bool
}

func (b *bodyWatch) Read(p []byte) (int, error) {
	b.read.Store(true)
	return b.r.Read(p)
}

func (h *httpConn) call(ctx context.Context, out outgoing) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", errNotSent, err)
	}
	if err := h.dead(); err != nil {
		return nil, fmt.Errorf("%w: %v", errNotSent, err)
	}
	id := h.nextID.Add(1)
	body, _ := json.Marshal(message{JSONRPC: "2.0", ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: out.method, Params: out.params})
	h.mu.Lock()
	session := h.session
	if out.version != "" {
		h.version = out.version
	}
	h.mu.Unlock()
	resp, sent, err := h.post(ctx, body, out, session)
	if err != nil {
		if !sent {
			return nil, fmt.Errorf("%w: %w: %v", errNotSent, errTransport, err)
		}
		h.cancelLegacy(ctx, out, id)
		return nil, fmt.Errorf("%w: %v", errTransport, err)
	}
	defer resp.Body.Close()
	if out.method == "initialize" && resp.StatusCode/100 == 2 {
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			if !visibleASCII(sid) {
				return nil, errors.New("mcp: invalid session ID")
			}
			h.mu.Lock()
			h.session = sid
			h.mu.Unlock()
		}
	}
	m, raw, err := h.readResponse(ctx, resp, id, out)
	if m != nil {
		return m.outcome()
	}
	if ctx.Err() != nil {
		h.cancelLegacy(ctx, out, id)
		return nil, ctx.Err()
	}
	if resp.StatusCode == http.StatusNotFound && session != "" {
		h.mu.Lock()
		h.lost = errors.New("mcp: session ended by server")
		h.mu.Unlock()
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, SessionEnded: true}
	}
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Body: bounded(string(raw), 512)}
	}
	if err == nil {
		err = fmt.Errorf("mcp: HTTP %d without a JSON-RPC response", resp.StatusCode)
	}
	return nil, err
}

// cancelLegacy tells a legacy server that the client gave up on a request.
// A modern server treats the closed stream itself as the cancellation.
func (h *httpConn) cancelLegacy(ctx context.Context, out outgoing, id int64) {
	if out.modern || ctx.Err() == nil || h.cancelParams == nil {
		return
	}
	go func() { _ = h.notify("notifications/cancelled", h.cancelParams(id), out.version) }()
}

func (h *httpConn) post(ctx context.Context, body []byte, out outgoing, session string) (*http.Response, bool, error) {
	watch := &bodyWatch{r: bytes.NewReader(body)}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, watch)
	if err != nil {
		return nil, false, err
	}
	req.ContentLength = int64(len(body))
	for k, vs := range h.header {
		req.Header[k] = slices.Clone(vs)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if out.version != "" {
		req.Header.Set("MCP-Protocol-Version", out.version)
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	if out.modern {
		req.Header.Set("Mcp-Method", out.method)
		if out.name != "" {
			req.Header.Set("Mcp-Name", headerValue(out.name))
		}
		for name, v := range out.paramHeaders {
			req.Header.Set("Mcp-Param-"+name, headerValue(v))
		}
	}
	resp, err := h.client.Do(req)
	return resp, watch.read.Load(), err
}

// readResponse finds the response to request id in a JSON body or an SSE
// stream. It returns the raw body (a prefix of it) when there is none.
func (h *httpConn) readResponse(ctx context.Context, resp *http.Response, id int64, out outgoing) (*message, []byte, error) {
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if media == "text/event-stream" && resp.StatusCode/100 == 2 {
		var found *message
		err := readSSE(resp.Body, func(data []byte) bool {
			var m message
			if json.Unmarshal(data, &m) != nil || m.JSONRPC != "2.0" {
				return false
			}
			if m.Method != "" {
				// A legacy server may ask something mid-call; notifications
				// (progress, logging) are not needed.
				if len(m.ID) > 0 && !out.modern {
					h.answer(ctx, m, out.version)
				}
				return false
			}
			if string(m.ID) == strconv.FormatInt(id, 10) {
				found = &m
				return true
			}
			return false
		})
		return found, nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxMessageBytes+1))
	if err != nil {
		return nil, raw, err
	}
	if len(raw) > MaxMessageBytes {
		return nil, raw[:512], errors.New("mcp: message over MaxMessageBytes")
	}
	if media != "application/json" {
		return nil, raw, nil
	}
	var m message
	if json.Unmarshal(raw, &m) != nil || m.JSONRPC != "2.0" || m.Method != "" {
		return nil, raw, errors.New("mcp: malformed JSON-RPC response")
	}
	id0 := string(m.ID)
	if id0 == strconv.FormatInt(id, 10) || (m.Error != nil && (id0 == "" || id0 == "null")) {
		return &m, raw, nil
	}
	return nil, raw, errors.New("mcp: response for another request")
}

// readSSE calls each with the data of every event until it returns true.
func readSSE(r io.Reader, each func(data []byte) bool) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var data []byte
	has := false
	for {
		line, err := readLine(br)
		if err == io.EOF {
			return errors.New("mcp: event stream ended without a response")
		}
		if err != nil {
			return err
		}
		if len(line) == 0 {
			if has && each(data) {
				return nil
			}
			data, has = nil, false
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		if string(field) != "data" {
			continue
		}
		if has {
			data = append(data, '\n')
		}
		data = append(data, bytes.TrimPrefix(value, []byte(" "))...)
		has = true
		if len(data) > MaxMessageBytes {
			return errors.New("mcp: event over MaxMessageBytes")
		}
	}
}

// answer replies to a legacy server's request by POSTing the response.
func (h *httpConn) answer(ctx context.Context, m message, version string) {
	raw, _ := json.Marshal(answerServerRequest(m))
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = h.postNoReply(actx, raw, version)
}

func (h *httpConn) notify(method string, params json.RawMessage, version string) error {
	raw, _ := json.Marshal(message{JSONRPC: "2.0", Method: method, Params: params})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return h.postNoReply(ctx, raw, version)
}

// postNoReply sends a notification or a response, which the server
// acknowledges with 202 Accepted.
func (h *httpConn) postNoReply(ctx context.Context, body []byte, version string) error {
	h.mu.Lock()
	session := h.session
	h.mu.Unlock()
	resp, _, err := h.post(ctx, body, outgoing{version: version}, session)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return &HTTPStatusError{StatusCode: resp.StatusCode}
	}
	return nil
}

func (h *httpConn) dead() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("mcp: connection closed")
	}
	return h.lost
}

// close ends a legacy session with DELETE, as the 2025-11-25 transport asks.
// A server may answer 405; either way the client is done with it.
func (h *httpConn) close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	session, version := h.session, h.version
	h.mu.Unlock()
	if session != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, h.url, nil); err == nil {
			for k, vs := range h.header {
				req.Header[k] = slices.Clone(vs)
			}
			req.Header.Set("Mcp-Session-Id", session)
			if version != "" {
				req.Header.Set("MCP-Protocol-Version", version)
			}
			if resp, err := h.client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}
	}
	h.client.CloseIdleConnections()
	return nil
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return s != ""
}

// headerValue encodes a header value as the 2026-07-28 Streamable HTTP
// transport requires: plain when it is visible ASCII (with inner spaces or
// tabs), and "=?base64?...?=" otherwise, or when it looks like that form.
func headerValue(s string) string {
	safe := !strings.HasPrefix(s, " ") && !strings.HasPrefix(s, "\t") && !strings.HasSuffix(s, " ") && !strings.HasSuffix(s, "\t")
	for i := 0; safe && i < len(s); i++ {
		b := s[i]
		safe = b == '\t' || (b >= 0x20 && b <= 0x7e)
	}
	if safe && !(strings.HasPrefix(s, "=?base64?") && strings.HasSuffix(s, "?=")) {
		return s
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

// httpLookup resolves the host of a plaintext endpoint; nil selects the
// default resolver. Tests replace it.
var httpLookup sendproof.Lookup
