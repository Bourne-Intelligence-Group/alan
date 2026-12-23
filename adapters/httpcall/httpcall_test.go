package httpcall_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/adapters/httpcall"
	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// net/http reads the proxy variables once per process, so TestMain names the
// proxy that TestFailedProxyTunnelIsUnknown serves. No other test uses it:
// their endpoints are loopback, which Go never sends through a proxy.
var proxyAddr string

func TestMain(m *testing.M) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	proxyAddr = l.Addr().String()
	l.Close()
	for _, k := range []string{"NO_PROXY", "no_proxy", "https_proxy", "REQUEST_METHOD"} {
		os.Unsetenv(k)
	}
	os.Setenv("HTTPS_PROXY", "http://"+proxyAddr)
	os.Exit(m.Run())
}

// attempt is the context of one Execute call, as the runtime makes it.
func attempt(t *testing.T) context.Context { return effects.WithAttempt(t.Context(), 1) }

func keyed(t *testing.T, ctx context.Context, url, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "k1")
	return req
}

func do(t *testing.T, ctx context.Context, url string) (*httpcall.Response, error) {
	t.Helper()
	return httpcall.Do(keyed(t, ctx, url, `{"seat":1}`), httpcall.Options{})
}

func wantUnknown(t *testing.T, err error) {
	t.Helper()
	if err == nil || httpcall.NotSent(err) {
		t.Fatalf("err=%v NotSent=%v, want an error that is not proof", err, httpcall.NotSent(err))
	}
}

func wantReceived(t *testing.T, p *provider, requests, conns int) {
	t.Helper()
	if n, c, _ := p.settled(); n != requests || c != conns {
		t.Fatalf("provider received %d requests on %d connections, want %d on %d", n, c, requests, conns)
	}
}

// Case 1: a keyed POST never travels on a reused connection.
func TestEachCallHasItsOwnConnection(t *testing.T) {
	p := start(t, answer("200 OK", "", "{}"))
	for range 3 {
		if _, err := do(t, attempt(t), p.url()); err != nil {
			t.Fatal(err)
		}
	}
	wantReceived(t, p, 3, 3)
}

// Case 2: the provider received the request and disconnected unanswered.
func TestDisconnectBeforeAnswerIsUnknown(t *testing.T) {
	p := start(t, func(*provider, net.Conn, int) bool { return false })
	_, err := do(t, attempt(t), p.url())
	wantUnknown(t, err)
	wantReceived(t, p, 1, 1)
}

// Case 3: where the ordinary client repeats the request, Do sends it once.
func TestNoHiddenResend(t *testing.T) {
	p := start(t, dropSecond(false))
	if _, err := do(t, attempt(t), p.url()); err != nil {
		t.Fatal(err)
	}
	_, err := do(t, attempt(t), p.url())
	wantUnknown(t, err)
	wantReceived(t, p, 2, 2)
}

// Case 4: the provider goes away after receiving the request.
func TestProviderGoneAfterDeliveryIsUnknown(t *testing.T) {
	p := start(t, dropSecond(true))
	if _, err := do(t, attempt(t), p.url()); err != nil {
		t.Fatal(err)
	}
	_, err := do(t, attempt(t), p.url())
	wantUnknown(t, err)
	wantReceived(t, p, 2, 2)
}

// Case 4 again, with the tool itself making the later call: a refused
// connection cannot vouch for an earlier send of the same attempt.
func TestLaterRefusalKeepsEarlierUncertainty(t *testing.T) {
	p, dead := start(t, func(*provider, net.Conn, int) bool { return false }), refusing(t)
	ctx := attempt(t)
	_, before := do(t, ctx, dead)
	if !httpcall.NotSent(before) {
		t.Fatalf("first refused call is not proof: %v", before)
	}
	_, lost := do(t, ctx, p.url())
	wantUnknown(t, lost)
	_, after := do(t, ctx, dead)
	wantUnknown(t, after)
	wantUnknown(t, before) // the evidence is about the attempt, not one error
	wantUnknown(t, errors.Join(lost, after))
	wantReceived(t, p, 1, 1)

	// Another attempt starts clean.
	if _, err := do(t, attempt(t), dead); !httpcall.NotSent(err) {
		t.Fatalf("a new attempt inherited the uncertainty: %v", err)
	}
}

// An answered call is a transmission too.
func TestRefusalAfterAnAnsweredCallIsUnknown(t *testing.T) {
	p := start(t, answer("200 OK", "", "{}"))
	ctx := attempt(t)
	if _, err := do(t, ctx, p.url()); err != nil {
		t.Fatal(err)
	}
	_, err := do(t, ctx, refusing(t))
	wantUnknown(t, err)
}

// A refused call proves nothing while another call of the attempt is running.
func TestRefusalDuringAnotherCallIsUnknown(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	p := start(t, func(p *provider, c net.Conn, n int) bool {
		close(arrived)
		<-release
		return answer("200 OK", "", "{}")(p, c, n)
	})
	ctx, done := attempt(t), make(chan error)
	go func() { _, err := do(t, ctx, p.url()); done <- err }()
	<-arrived
	_, err := do(t, ctx, refusing(t))
	wantUnknown(t, err)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Case 5: a redirect is an answer. It is returned and not followed.
func TestRedirectIsReturnedNotFollowed(t *testing.T) {
	for _, status := range []string{"301 Moved Permanently", "303 See Other", "307 Temporary Redirect", "308 Permanent Redirect"} {
		target := start(t, answer("200 OK", "", "{}"))
		for _, location := range []string{refusing(t), target.url()} {
			p := start(t, answer(status, "Location: "+location+"/receipt\r\n", ""))
			resp, err := do(t, attempt(t), p.url())
			if err != nil || resp.StatusCode/100 != 3 || resp.Header.Get("Location") != location+"/receipt" {
				t.Fatalf("%s: %+v %v", status, resp, err)
			}
			wantReceived(t, p, 1, 1)
		}
		wantReceived(t, target, 0, 0)
	}
}

// Case 6: a refused fresh connection is proof.
func TestFreshRefusalIsNotSent(t *testing.T) {
	_, err := do(t, attempt(t), refusing(t))
	if !httpcall.NotSent(err) {
		t.Fatalf("NotSent(%v) = false", err)
	}
}

// Case 7: the provider got part of the request.
func TestPartialTransmissionIsUnknown(t *testing.T) {
	p := startRaw(t, func(p *provider, c net.Conn) {
		io.ReadFull(countingReader{p, c}, make([]byte, 4096))
		c.(*net.TCPConn).SetLinger(0) // reset with the rest unread
	})
	_, err := httpcall.Do(keyed(t, attempt(t), p.url(), strings.Repeat("x", 32<<20)), httpcall.Options{})
	wantUnknown(t, err)
	if n, conns, b := p.settled(); n != 0 || conns != 1 || b == 0 {
		t.Fatalf("complete=%d connections=%d bytes=%d, want 0, 1 and some", n, conns, b)
	}
}

// Case 8: cancellation and timeout while the body is being written.
func TestStoppedDuringTransmissionIsUnknown(t *testing.T) {
	for _, name := range []string{"cancel", "timeout"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(attempt(t))
			if name == "timeout" {
				ctx, cancel = context.WithTimeout(attempt(t), 200*time.Millisecond)
			}
			defer cancel()
			stopped := make(chan struct{})
			p := startRaw(t, func(p *provider, c net.Conn) {
				// Read the start, then stall so that the client's write blocks.
				io.ReadFull(countingReader{p, c}, make([]byte, 4096))
				if name == "cancel" {
					cancel()
				}
				<-stopped
			})
			_, err := httpcall.Do(keyed(t, ctx, p.url(), strings.Repeat("x", 32<<20)), httpcall.Options{})
			close(stopped)
			wantUnknown(t, err)
			if n, conns, b := p.settled(); n != 0 || conns != 1 || b == 0 {
				t.Fatalf("complete=%d connections=%d bytes=%d, want 0, 1 and some", n, conns, b)
			}
		})
	}
}

// Case 9: the provider acted and its answer was lost on the way.
func TestLostResponseIsUnknown(t *testing.T) {
	for name, partial := range map[string]string{
		"status line":  "HTTP/1.1 2",
		"headers only": "HTTP/1.1 200 OK\r\nContent-Length: 50\r\n\r\n",
		"half a body":  "HTTP/1.1 200 OK\r\nContent-Length: 50\r\n\r\n{\"booking_id\":",
		"no framing":   "HTTP/1.1 200 OK\r\n\r\n{\"booking_id\":",
		"empty gzip":   "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\n\r\n",
		"gzip member":  "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\n\r\n" + zipped("{}"),
		"HTTP/1.0":     "HTTP/1.0 200 OK\r\n\r\nbooking-12",
		"open chunk":   "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t, func(_ *provider, c net.Conn, _ int) bool { io.WriteString(c, partial); return false })
			resp, err := do(t, attempt(t), p.url())
			wantUnknown(t, err)
			if resp != nil {
				t.Fatalf("incomplete response returned: %+v", resp)
			}
			wantReceived(t, p, 1, 1)
		})
	}
}

// Nothing is sent once the context has ended.
func TestEndedContextSendsNothing(t *testing.T) {
	p := start(t, answer("200 OK", "", "{}"))
	ctx, cancel := context.WithCancel(attempt(t))
	cancel()
	_, err := do(t, ctx, p.url())
	if !httpcall.NotSent(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("NotSent(%v) = false", err)
	}
	wantReceived(t, p, 0, 0)
}

// Without the runtime's context there is nothing to scope the evidence to.
func TestNoAttemptMeansNoProof(t *testing.T) {
	_, err := do(t, t.Context(), refusing(t))
	wantUnknown(t, err)
	if httpcall.NotSent(nil) || httpcall.NotSent(errors.New("connection refused")) {
		t.Fatal("an error Do did not make counted as proof")
	}
}

// The request arrives as built, and the caller's request is not modified.
func TestRequestAndResponseAreUnchanged(t *testing.T) {
	p := start(t, answer("422 Unprocessable Entity", "X-Reason: full\r\n", `{"error":"sold_out"}`))
	body := "{ \"exact\" : \"bytes\\u00e9\"}\n"
	req := keyed(t, attempt(t), p.url(), body)
	resp, err := httpcall.Do(req, httpcall.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 422 || resp.Header.Get("X-Reason") != "full" || string(resp.Body) != `{"error":"sold_out"}` {
		t.Fatalf("response changed: %+v", resp)
	}
	if req.GetBody == nil {
		t.Fatal("Do modified the caller's request")
	}
	wantReceived(t, p, 1, 1)
	if p.bodies[0] != body || p.headers[0].Get("Idempotency-Key") != "k1" {
		t.Fatalf("request changed: %q %v", p.bodies[0], p.headers[0])
	}
}

func TestResponseBound(t *testing.T) {
	p := start(t, answer("200 OK", "", "12345678"))
	for limit, ok := range map[int]bool{8: true, 7: false} {
		_, err := httpcall.Do(keyed(t, attempt(t), p.url(), "{}"), httpcall.Options{MaxResponseBytes: limit})
		if ok != (err == nil) {
			t.Fatalf("limit %d: %v", limit, err)
		}
		if !ok {
			wantUnknown(t, err)
			if !errors.Is(err, httpcall.ErrResponseTooLarge) {
				t.Fatal(err)
			}
		}
	}
	for _, limit := range []int{-1, math.MaxInt} {
		_, err := httpcall.Do(keyed(t, attempt(t), p.url(), "{}"), httpcall.Options{MaxResponseBytes: limit})
		if !httpcall.NotSent(err) {
			t.Fatalf("bound %d: %v", limit, err)
		}
	}
	wantReceived(t, p, 2, 2)
}

// Plain http leaves the host only when the caller asks for it.
func TestPlaintextNeedsOptIn(t *testing.T) {
	// 192.0.2.0/24 is reserved for documentation, so nothing answers there.
	ctx, cancel := context.WithTimeout(attempt(t), 200*time.Millisecond)
	defer cancel()
	_, err := do(t, ctx, "http://192.0.2.1:9")
	if !errors.Is(err, httpcall.ErrPlaintext) || !httpcall.NotSent(err) {
		t.Fatalf("plaintext to another host: %v", err)
	}
	_, err = httpcall.Do(keyed(t, ctx, "http://192.0.2.1:9", "{}"), httpcall.Options{AllowPlaintext: true})
	if err == nil || errors.Is(err, httpcall.ErrPlaintext) {
		t.Fatalf("AllowPlaintext still refused: %v", err)
	}
	for _, url := range []string{"ftp://127.0.0.1/", "http:///x"} {
		if _, err := do(t, attempt(t), url); err == nil || !httpcall.NotSent(err) {
			t.Fatalf("%s: %v", url, err)
		}
	}
}

func TestTLS(t *testing.T) {
	var protos []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { protos = append(protos, r.Proto) }))
	srv.EnableHTTP2 = true
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()

	// A failed handshake already exchanged bytes with a peer.
	_, err := do(t, attempt(t), srv.URL)
	wantUnknown(t, err)

	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	config := &tls.Config{RootCAs: roots, NextProtos: []string{"h2", "http/1.1"}}
	if _, err := httpcall.Do(keyed(t, attempt(t), srv.URL, "{}"), httpcall.Options{TLS: config}); err != nil {
		t.Fatal(err)
	}
	// HTTP/2 has its own hidden retries, so it is never negotiated.
	if len(protos) != 1 || protos[0] != "HTTP/1.1" {
		t.Fatalf("protocols %v", protos)
	}
}

// A proxy is a peer: once it is connected, a failed tunnel proves nothing.
func TestFailedProxyTunnelIsUnknown(t *testing.T) {
	l, err := net.Listen("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	proxy := serveOn(t, l, func(p *provider, c net.Conn) {
		if _, err := http.ReadRequest(bufio.NewReader(countingReader{p, c})); err == nil {
			io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		}
	})
	req := keyed(t, attempt(t), "https://provider.example/", "{}")
	_, err = httpcall.Do(req, httpcall.Options{EnvironmentProxy: true})
	wantUnknown(t, err)
	if _, conns, b := proxy.settled(); conns != 1 || b == 0 {
		t.Fatalf("proxy saw %d connections and %d bytes", conns, b)
	}
	req = keyed(t, attempt(t), "https://provider.example/", "{}")
	if _, err = httpcall.Do(req, httpcall.Options{EnvironmentProxy: true}); !httpcall.NotSent(err) {
		t.Fatalf("refused proxy: %v", err)
	}
}

// A body that fails while it is read leaves a partial request behind.
func TestFailingBodyIsUnknown(t *testing.T) {
	p := start(t, answer("200 OK", "", "{}"))
	body := io.MultiReader(bytes.NewReader(make([]byte, 64<<10)), failingReader{})
	req, _ := http.NewRequestWithContext(attempt(t), http.MethodPost, p.url(), body)
	_, err := httpcall.Do(req, httpcall.Options{})
	wantUnknown(t, err)
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk error") }

// RFC 6761 reserves .invalid, so the name never resolves.
func TestUnresolvedHostIsNotSent(t *testing.T) {
	req := keyed(t, attempt(t), "http://provider.invalid/", "{}")
	if _, err := httpcall.Do(req, httpcall.Options{AllowPlaintext: true}); !httpcall.NotSent(err) {
		t.Fatalf("NotSent(%v) = false", err)
	}
}

func zipped(s string) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	io.WriteString(z, s)
	z.Close()
	return b.String()
}

// Complete answers that carry no Content-Length are still accepted.
func TestCompleteWithoutContentLength(t *testing.T) {
	z := zipped("{}")
	for name, c := range map[string]struct{ method, raw, body string }{
		"chunked":    {"POST", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n", "{}"},
		"gzip":       {"POST", fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", len(z), z), z},
		"no content": {"POST", "HTTP/1.1 204 No Content\r\n\r\n", ""},
		"HEAD":       {"HEAD", "HTTP/1.1 200 OK\r\n\r\n", ""},
	} {
		p := start(t, func(_ *provider, c2 net.Conn, _ int) bool { io.WriteString(c2, c.raw); return false })
		req, _ := http.NewRequestWithContext(attempt(t), c.method, p.url(), nil)
		resp, err := httpcall.Do(req, httpcall.Options{})
		if err != nil || string(resp.Body) != c.body {
			t.Errorf("%s: %+v %v", name, resp, err)
		}
	}
}
