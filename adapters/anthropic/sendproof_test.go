//go:build integration

package anthropic_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

func executeAt(t *testing.T, ctx context.Context, endpoint string) (effects.Prepared, effects.Candidate) {
	t.Helper()
	a, err := anthropic.New(anthropic.Config{APIKey: "runtime-secret", Model: "m", Endpoint: endpoint, MaxOutputTokens: 64, MaxResponseBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Prepare(request(t))
	if err != nil {
		t.Fatal(err)
	}
	return p, a.Execute(ctx, p)
}

// ALN-54. Only a dial that never connected is reported as connect_failed.
// A reset after the request was written and a timeout after connecting stay
// unknown, because the provider may have received the request.
func TestTransportFailureClassification(t *testing.T) {
	t.Run("dial refused", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		endpoint := "http://" + l.Addr().String() + "/v1"
		l.Close()
		p, c := executeAt(t, t.Context(), endpoint)
		if c.Disposition != "connect_failed" || c.HTTPStatus != 0 || c.Response != "" || c.Payload != nil {
			t.Fatalf("candidate %+v", c)
		}
		if err := anthropic.VerifyResponseEvidence(p, c); err != nil {
			t.Fatal(err)
		}
		c.HTTPStatus = 502
		if err := anthropic.VerifyResponseEvidence(p, c); err == nil {
			t.Fatal("connect_failed with an HTTP status verified")
		}
	})
	t.Run("reset after write", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				if tc, ok := conn.(*net.TCPConn); ok {
					tc.SetLinger(0)
				}
				conn.Close()
			}
		}))
		defer srv.Close()
		if _, c := executeAt(t, t.Context(), srv.URL); c.Disposition != "unknown" {
			t.Fatalf("candidate %+v", c)
		}
	})
	t.Run("timeout after connect", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		defer srv.Close()
		defer close(release)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, c := executeAt(t, ctx, srv.URL); c.Disposition != "unknown" {
			t.Fatalf("candidate %+v", c)
		}
	})
}
