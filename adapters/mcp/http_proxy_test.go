package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"
)

// proxyChild runs in a fresh process, so net/http reads HTTP_PROXY from the
// environment the parent set: it starts a client against target and makes
// one call. Exit 0 means the call succeeded.
func proxyChild(target string) {
	s := Server{Name: "fake", URL: target, Header: http.Header{"Authorization": {"Bearer secret-token"}}, ProbeTimeout: 2 * time.Second}
	c, err := Start(context.Background(), s)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start:", err)
		os.Exit(1)
	}
	if _, err := c.ListTools(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "list:", err)
		os.Exit(1)
	}
	_ = c.Close()
	os.Exit(0)
}

// A plaintext endpoint never goes through a proxy. Go's proxy exemption
// matches only the lower-case name localhost, so before this fix
// http://LOCALHOST:port, which the URL check accepts, sent the request and
// its Authorization header in plaintext to HTTP_PROXY.
func TestHTTPPlaintextNeverUsesProxy(t *testing.T) {
	var proxied atomic.Int32
	var leaked atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
		http.Error(w, "proxy", http.StatusBadGateway)
	}))
	defer proxy.Close()
	_, srv, _ := newHTTPFake(t, "modern", false)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	for _, host := range []string{"LOCALHOST", "LocalHost", "localhost", "127.0.0.1"} {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^$")
		cmd.Env = append(os.Environ(), "ALAN_MCP_PROXY_CHILD=http://"+host+":"+port+"/mcp",
			"HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=", "REQUEST_METHOD=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%s: child failed: %v\n%s", host, err, out)
		}
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("%d plaintext requests went to the proxy (Authorization leaked: %v)", n, leaked.Load())
	}
}

// localhost is checked at connection time: a resolver that answers with a
// non-loopback address cannot move the plaintext request.
func TestHTTPPlaintextDialsOnlyLoopback(t *testing.T) {
	defer func(old sendproof.Lookup) { httpLookup = old }(httpLookup)
	httpLookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
	}
	_, srv, _ := newHTTPFake(t, "modern", false)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	_, err := Start(context.Background(), Server{Name: "fake", URL: "http://localhost:" + port + "/mcp", ProbeTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback answer for localhost: %v", err)
	}
}
