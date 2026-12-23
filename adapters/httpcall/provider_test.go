package httpcall_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// provider is a raw TCP HTTP server that counts what it received, so a test
// never has to infer transmission from what the client returned.
type provider struct {
	t       *testing.T
	l       net.Listener
	mu      sync.Mutex
	conns   int
	bytes   int64
	bodies  []string      // the body of each request received in full
	headers []http.Header // and its header
	handled sync.WaitGroup
}

// reply is what the provider does with the n-th complete request (from 1).
// Returning false drops the connection.
type reply func(p *provider, c net.Conn, n int) bool

func answer(status, header, body string) reply {
	return func(_ *provider, c net.Conn, _ int) bool {
		fmt.Fprintf(c, "HTTP/1.1 %s\r\nContent-Length: %d\r\n%s\r\n%s", status, len(body), header, body)
		return true
	}
}

type countingReader struct {
	p *provider
	r io.Reader
}

func (r countingReader) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	r.p.mu.Lock()
	r.p.bytes += int64(n)
	r.p.mu.Unlock()
	return n, err
}

// startRaw serves each connection with serve.
func startRaw(t *testing.T, serve func(*provider, net.Conn)) *provider {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serveOn(t, l, serve)
}

func serveOn(t *testing.T, l net.Listener, serve func(*provider, net.Conn)) *provider {
	p := &provider{t: t, l: l}
	p.handled.Add(1)
	go func() {
		defer p.handled.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.conns++
			p.mu.Unlock()
			p.handled.Add(1)
			go func() {
				defer p.handled.Done()
				defer c.Close()
				serve(p, c)
			}()
		}
	}()
	t.Cleanup(func() { l.Close() })
	return p
}

// start serves complete HTTP requests and lets r answer each of them.
func start(t *testing.T, r reply) *provider {
	t.Helper()
	return startRaw(t, func(p *provider, c net.Conn) {
		br := bufio.NewReader(countingReader{p, c})
		for {
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return
			}
			p.mu.Lock()
			p.bodies = append(p.bodies, string(body))
			p.headers = append(p.headers, req.Header)
			n := len(p.bodies)
			p.mu.Unlock()
			if !r(p, c, n) {
				return
			}
		}
	})
}

func (p *provider) url() string { return "http://" + p.l.Addr().String() }

// received returns how many complete requests arrived.
func (p *provider) received() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.bodies)
}

// settled closes the provider, waits until it has read everything that was
// sent, and returns the complete requests, connections and bytes it received.
func (p *provider) settled() (requests, conns int, bytes int64) {
	p.t.Helper()
	p.l.Close()
	done := make(chan struct{})
	go func() { p.handled.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		p.t.Fatal("provider still has an open connection")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.bodies), p.conns, p.bytes
}

// refusing returns a URL on which every connection is refused.
func refusing(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return "http://" + l.Addr().String()
}
