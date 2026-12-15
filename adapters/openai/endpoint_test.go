package openai_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ALN-100: another endpoint is accepted only with AllowCustomEndpoint, and
// plain http only to a loopback host.
func TestCustomEndpointPolicy(t *testing.T) {
	for _, tc := range []struct {
		endpoint, key string
		custom, ok    bool
	}{
		{"", "k", false, true},
		{"http://127.0.0.1:8080/v1/x", "k", false, true},
		{"http://127.0.0.1:8080/v1/x", "", false, false},
		{"https://gateway.example.com/v1/x", "k", false, false},
		{"https://gateway.example.com/v1/x", "k", true, true},
		{"https://gateway.example.com/v1/x", "", true, false},
		{"http://localhost:11434/v1/x", "k", false, false},
		{"http://localhost:11434/v1/x", "", true, true},
		{"http://127.0.0.1:11434/v1/x", "", true, true},
		{"http://10.0.0.5:8000/v1/x", "k", true, false},
		{"http://gpu.example.com/v1/x", "k", true, false},
		{"https://user:pw@gateway.example.com/v1/x", "k", true, false},
		{"https://gateway.example.com/v1/x?key=k", "k", true, false},
		{"ftp://gateway.example.com/v1/x", "k", true, false},
	} {
		_, err := openai.New(openai.Config{APIKey: tc.key, Model: "m", Endpoint: tc.endpoint, MaxOutputTokens: 10, MaxResponseBytes: 1000, AllowCustomEndpoint: tc.custom})
		if (err == nil) != tc.ok {
			t.Errorf("%s key=%q custom=%v: err=%v, want ok=%v", tc.endpoint, tc.key, tc.custom, err, tc.ok)
		}
	}
}

func endpointRequest(t *testing.T) effects.Request {
	t.Helper()
	in, _ := schema.Record{"instructions": {Kind: "string", MaxBytes: 64}, "input": {Kind: "string", MaxBytes: 64}}.Retain()
	out, _ := schema.Record{"answer": {Kind: "string", MaxBytes: 64}}.Retain()
	return effects.Request{ID: "op", Key: "k", Effect: "ask", Input: in, Output: out, Payload: map[string]schema.Value{"instructions": schema.Text("be brief"), "input": schema.Text("hi")}}
}

// recordHeaders runs one call against a loopback server named by host and
// returns the request headers it saw.
func recordHeaders(t *testing.T, c openai.Config, host string) http.Header {
	t.Helper()
	var seen http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer server.Close()
	c.Endpoint = strings.Replace(server.URL, "127.0.0.1", host, 1) + "/v1/x"
	c.Model, c.MaxOutputTokens, c.MaxResponseBytes = "m", 10, 1000
	a, err := openai.New(c)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Prepare(endpointRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Endpoint != c.Endpoint {
		t.Fatalf("prepared endpoint %q", p.Endpoint)
	}
	if got := a.Execute(context.Background(), p); got.Disposition != "http_rejected" {
		t.Fatalf("disposition %q (%s)", got.Disposition, got.Response)
	}
	return seen
}

func TestCustomEndpointHeaders(t *testing.T) {
	h := recordHeaders(t, openai.Config{AllowCustomEndpoint: true}, "localhost")
	if h.Get("Authorization") != "" {
		t.Fatalf("keyless call sent Authorization %q", h.Get("Authorization"))
	}
	h = recordHeaders(t, openai.Config{APIKey: "secret-1", AllowCustomEndpoint: true, APIKeyHeader: "api-key"}, "127.0.0.1")
	if h.Get("Api-Key") != "secret-1" || h.Get("Authorization") != "" {
		t.Fatalf("api-key header: %v", h)
	}
	h = recordHeaders(t, openai.Config{APIKey: "secret-2"}, "127.0.0.1")
	if h.Get("Authorization") != "Bearer secret-2" {
		t.Fatalf("default header: %v", h)
	}
	for _, name := range []string{"Content-Type", "bad header", "x\r\ny"} {
		if _, err := openai.New(openai.Config{APIKey: "k", Model: "m", MaxOutputTokens: 1, MaxResponseBytes: 1, APIKeyHeader: name}); err == nil {
			t.Errorf("header %q accepted", name)
		}
	}
}
