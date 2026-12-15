package conformance

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// Secret is the fixture credential. It never appears in evidence.
const Secret = "conf-secret-key-0001"

// Seen is one request a fixture server received.
type Seen struct {
	Method, URI string
	Header      http.Header
	Body        string
}

// Recorder is a fixture server that records every request.
type Recorder struct {
	*httptest.Server
	mu   sync.Mutex
	seen []Seen
}

// Serve starts a recording loopback server that answers with h.
func Serve(t *testing.T, h http.HandlerFunc) *Recorder {
	t.Helper()
	r := &Recorder{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.seen = append(r.seen, Seen{Method: req.Method, URI: req.RequestURI, Header: req.Header.Clone(), Body: string(body)})
		r.mu.Unlock()
		h(w, req)
	}))
	t.Cleanup(r.Close)
	return r
}

// Seen returns the requests received so far.
func (r *Recorder) Seen() []Seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Seen(nil), r.seen...)
}

func reply(status int, body string, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func (tg Target) adapter(t *testing.T, endpoint string, c Config) effects.Adapter {
	t.Helper()
	c.Endpoint = endpoint
	if c.Model == "" {
		c.Model = "fixture-model"
	}
	if c.MaxOutputTokens == 0 {
		c.MaxOutputTokens = 256
	}
	if c.MaxResponseBytes == 0 {
		c.MaxResponseBytes = 16384
	}
	a, err := tg.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

// call prepares r and executes it once against endpoint.
func (tg Target) call(t *testing.T, ctx context.Context, a effects.Adapter, r effects.Request) (effects.Prepared, effects.Candidate) {
	t.Helper()
	p, err := a.Prepare(r)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p.Protocol != tg.Protocol {
		t.Fatalf("protocol %q, want %q", p.Protocol, tg.Protocol)
	}
	return p, a.Execute(ctx, p)
}

func noSecret(t *testing.T, c effects.Candidate) {
	t.Helper()
	if strings.Contains(evidenceJSON(c), Secret) {
		t.Fatalf("credential in evidence: %s", evidenceJSON(c))
	}
}

// Fixtures runs every required semantic check against fixture servers that
// speak tg's protocol. It needs no network beyond loopback.
func Fixtures(t *testing.T, tg Target) {
	d := tg.Dialect
	keyed := Config{Key: Secret, AllowCustomEndpoint: true}

	for _, cs := range Cases() {
		t.Run("required/"+cs.Name, func(t *testing.T) {
			srv := Serve(t, reply(200, d.Text("resp-1", "served-model", cs.Fixture), tg.RequestIDHeader, "req-1"))
			a := tg.adapter(t, srv.URL+"/v1/x", keyed)
			p, c := tg.call(t, context.Background(), a, cs.Request)
			if c.Disposition != "validated" {
				t.Fatalf("disposition %q: %s", c.Disposition, c.Response)
			}
			if err := cs.Check(c.Payload); err != nil {
				t.Fatal(err)
			}
			seen := srv.Seen()
			if len(seen) != 1 || seen[0].Method != http.MethodPost || seen[0].Body != p.Wire {
				t.Fatalf("server saw %d requests; body equals retained wire: %v", len(seen), len(seen) == 1 && seen[0].Body == p.Wire)
			}
			// Identifiers and the returned model are retained as the server sent them.
			if c.ResponseID != "resp-1" || c.ReturnedModel != "served-model" || c.RequestID != "req-1" {
				t.Fatalf("identity: response %q model %q request %q", c.ResponseID, c.ReturnedModel, c.RequestID)
			}
			if p.Endpoint != srv.URL+"/v1/x" || p.Model != "fixture-model" {
				t.Fatalf("prepared endpoint %q model %q", p.Endpoint, p.Model)
			}
			noSecret(t, c)
		})
	}

	// A tool loop's transcript reaches the server as JSON in the user turn,
	// with the rows in their retained order.
	t.Run("required/transcript-encoding", func(t *testing.T) {
		cs := Cases()[3]
		srv := Serve(t, reply(200, d.Text("r", "m", cs.Fixture)))
		_, c := tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", keyed), cs.Request)
		if c.Disposition != "validated" {
			t.Fatalf("disposition %q", c.Disposition)
		}
		body := srv.Seen()[0].Body
		first, second := strings.Index(body, `lookup \\\"capital of France\\\"`), strings.Index(body, `Paris`)
		if first < 0 || second < first {
			t.Fatalf("transcript rows not in order in %s", body)
		}
	})

	text := `{"answer":"ok"}`
	dispositions := []struct {
		name, body, want string
		status           int
		header           []string
	}{
		{"refusal", d.Refusal(), "refusal", 200, nil},
		{"incomplete", d.Incomplete(), "incomplete", 200, nil},
		{"provider-failed", d.Failed(), "provider_failed", 200, nil},
		{"native-tool-call", d.NativeToolCall(), "protocol_invalid", 200, nil},
		{"two-texts", d.TwoTexts(text), "protocol_invalid", 200, nil},
		{"noncanonical-key", d.NoncanonicalKey(text), "protocol_invalid", 200, nil},
		{"duplicate-key", d.DuplicateKey(text), "protocol_invalid", 200, nil},
		{"malformed-json", `{"id":`, "protocol_invalid", 200, nil},
		{"empty-body", ``, "protocol_invalid", 200, nil},
		{"event-stream", "event: done\ndata: {}\n\n", "protocol_invalid", 200, []string{"Content-Type", "text/event-stream"}},
		{"schema-extra-field", d.Text("r", "m", `{"answer":"ok","extra":"x"}`), "schema_invalid", 200, nil},
		{"schema-missing-field", d.Text("r", "m", `{}`), "schema_invalid", 200, nil},
		{"schema-not-json", d.Text("r", "m", `ready`), "schema_invalid", 200, nil},
		{"rate-limited", `{"error":{"message":"slow down"}}`, "http_rejected", 429, []string{"Retry-After", "1"}},
		{"unauthorized", `{"error":{"message":"bad key"}}`, "http_rejected", 401, nil},
		{"server-error", `{"error":{"message":"boom"}}`, "http_rejected", 500, nil},
		{"credential-echo", d.Text("r", "m", `{"answer":"`+Secret+`"}`), "credential_redacted", 200, nil},
	}
	for _, tc := range dispositions {
		t.Run("errors/"+tc.name, func(t *testing.T) {
			srv := Serve(t, reply(tc.status, tc.body, tc.header...))
			_, c := tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", keyed), Cases()[0].Request)
			if c.Disposition != tc.want {
				t.Fatalf("disposition %q, want %q (%s)", c.Disposition, tc.want, c.Response)
			}
			// Exactly one request: no retry on 429, 5xx or anything else.
			if n := len(srv.Seen()); n != 1 {
				t.Fatalf("server saw %d requests", n)
			}
			if tc.want != "validated" && c.Payload != nil {
				t.Fatalf("payload kept for %s", tc.want)
			}
			noSecret(t, c)
		})
	}

	// An unknown extra field is recorded, not required: the adapters accept
	// unknown fields today, and the matrix reports this.
	t.Run("observed/unknown-field", func(t *testing.T) {
		srv := Serve(t, reply(200, d.UnknownField(text)))
		_, c := tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", keyed), Cases()[0].Request)
		t.Logf("unknown top-level field: %s", c.Disposition)
	})

	t.Run("errors/response-limit", func(t *testing.T) {
		srv := Serve(t, reply(200, d.Text("r", "m", `{"answer":"`+strings.Repeat("a", 60)+`"}`)))
		_, c := tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", Config{Key: Secret, AllowCustomEndpoint: true, MaxResponseBytes: 40}), Cases()[0].Request)
		if c.Disposition != "response_limit" || len(c.Response) > 40 {
			t.Fatalf("disposition %q, %d bytes", c.Disposition, len(c.Response))
		}
	})

	// Cancellation after the server has the request leaves the outcome
	// unknown; it is never connect_failed and never retried.
	t.Run("errors/cancel-after-send", func(t *testing.T) {
		got := make(chan struct{})
		srv := Serve(t, func(w http.ResponseWriter, r *http.Request) {
			close(got)
			<-r.Context().Done()
		})
		ctx, cancel := context.WithCancel(context.Background())
		go func() { <-got; cancel() }()
		_, c := tg.call(t, ctx, tg.adapter(t, srv.URL+"/v1/x", keyed), Cases()[0].Request)
		if c.Disposition != "unknown" || len(srv.Seen()) != 1 {
			t.Fatalf("disposition %q after %d requests", c.Disposition, len(srv.Seen()))
		}
	})
	t.Run("errors/timeout-after-send", func(t *testing.T) {
		srv := Serve(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, c := tg.call(t, ctx, tg.adapter(t, srv.URL+"/v1/x", keyed), Cases()[0].Request)
		if c.Disposition != "unknown" || len(srv.Seen()) != 1 {
			t.Fatalf("disposition %q after %d requests", c.Disposition, len(srv.Seen()))
		}
	})
	// A truncated body after headers is unknown too: the server acted.
	t.Run("errors/reset-mid-body", func(t *testing.T) {
		srv := Serve(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(200)
			_, _ = io.WriteString(w, `{"id":"r"`)
			w.(http.Flusher).Flush()
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		})
		_, c := tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", keyed), Cases()[0].Request)
		if c.Disposition != "unknown" {
			t.Fatalf("disposition %q", c.Disposition)
		}
	})
	t.Run("errors/connect-refused", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		_, c := tg.call(t, context.Background(), tg.adapter(t, "http://"+addr+"/v1/x", keyed), Cases()[0].Request)
		if c.Disposition != "connect_failed" {
			t.Fatalf("disposition %q", c.Disposition)
		}
	})

	// Restart: a prepared request retained by one process is sent byte for
	// byte by an adapter built in another, and an adapter configured for a
	// different endpoint refuses to send it.
	t.Run("restart/retained-wire", func(t *testing.T) {
		srv := Serve(t, reply(200, d.Text("r", "m", text)))
		first := tg.adapter(t, srv.URL+"/v1/x", keyed)
		p1, err := first.Prepare(Cases()[0].Request)
		if err != nil {
			t.Fatal(err)
		}
		p2, _ := first.Prepare(Cases()[0].Request)
		if p1.Wire != p2.Wire {
			t.Fatal("Prepare is not deterministic")
		}
		second := tg.adapter(t, srv.URL+"/v1/x", keyed)
		if c := second.Execute(context.Background(), p1); c.Disposition != "validated" || srv.Seen()[0].Body != p1.Wire {
			t.Fatalf("restarted send: %q", c.Disposition)
		}
		other := Serve(t, reply(200, d.Text("r", "m", text)))
		moved := tg.adapter(t, other.URL+"/v1/x", keyed)
		if c := moved.Execute(context.Background(), p1); c.Disposition == "validated" || len(other.Seen()) != 0 {
			t.Fatalf("adapter for another endpoint sent a retained request: %q", c.Disposition)
		}
	})

	// Keyless use on loopback sends no credential header and does not
	// mistake ordinary text for a credential.
	t.Run("credentials/keyless", func(t *testing.T) {
		srv := Serve(t, reply(200, d.Text("r", "m", `{"answer":"a b c, ok"}`)))
		_, c := tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", Config{AllowCustomEndpoint: true}), Cases()[0].Request)
		if c.Disposition != "validated" {
			t.Fatalf("keyless disposition %q", c.Disposition)
		}
		h := srv.Seen()[0].Header
		for _, name := range []string{"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization"} {
			if _, ok := h[name]; ok {
				t.Fatalf("keyless call sent %s", name)
			}
		}
	})
	t.Run("credentials/default-header", func(t *testing.T) {
		srv := Serve(t, reply(200, d.Text("r", "m", text)))
		tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", keyed), Cases()[0].Request)
		h := srv.Seen()[0].Header
		if got := h.Values(tg.DefaultHeader); len(got) != 1 || got[0] != tg.DefaultPrefix+Secret {
			t.Fatalf("%s = %q", tg.DefaultHeader, got)
		}
	})
}
