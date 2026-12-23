package sendproof

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func post(t *testing.T, ctx context.Context, url string) (*Dialer, error) {
	t.Helper()
	d := New()
	transport := &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBufferString(`{"x":1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.GetBody = nil
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err == nil {
		resp.Body.Close()
	}
	return d, err
}

// A listener that was closed refuses the dial: nothing was sent.
func TestRefusedDialIsNotSent(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	d, err := post(t, t.Context(), "http://"+addr+"/")
	if err == nil || !d.NotSent(err) {
		t.Fatalf("refused dial: err=%v notSent=%v", err, d.NotSent(err))
	}
}

// The server reads the request and then resets the connection: unknown.
func TestResetAfterWriteIsUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			if tc, ok := conn.(*net.TCPConn); ok {
				tc.SetLinger(0)
			}
			conn.Close()
		}
	}))
	defer srv.Close()
	d, err := post(t, t.Context(), srv.URL)
	if err == nil || d.NotSent(err) {
		t.Fatalf("reset after write: err=%v notSent=%v", err, d.NotSent(err))
	}
}

// The server accepts and never answers; the call times out: unknown.
func TestTimeoutAfterConnectIsUnknown(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	d, err := post(t, ctx, srv.URL)
	if err == nil || d.NotSent(err) {
		t.Fatalf("timeout after connect: err=%v notSent=%v", err, d.NotSent(err))
	}
}

// A dial error after an earlier connection on the same transport is not
// proof, and a non-dial error before any connection is not proof either.
func TestProofNeedsBothConditions(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}
	d := &Dialer{connected: true}
	if d.NotSent(dialErr) {
		t.Fatal("dial error after a connection counted as not sent")
	}
	d = &Dialer{}
	if d.NotSent(context.Canceled) || d.NotSent(&net.OpError{Op: "read", Err: errors.New("x")}) || d.NotSent(nil) {
		t.Fatal("non-dial error counted as not sent")
	}
	if !d.NotSent(dialErr) {
		t.Fatal("dial error with no connection not counted")
	}
}

// net/http wraps a refused dial to a proxy in a "proxyconnect" error. The same
// wrapper around anything else, or after a connection, is not proof.
func TestRefusedProxyDialIsNotSent(t *testing.T) {
	wrap := func(err error) error { return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err} }
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}
	if d := (&Dialer{}); !d.NotSent(wrap(refused)) || d.NotSent(wrap(errors.New("bad gateway"))) {
		t.Fatal("proxyconnect misread before any connection")
	}
	if d := (&Dialer{connected: true}); d.NotSent(wrap(refused)) {
		t.Fatal("refused proxy dial after a connection counted as not sent")
	}
}
