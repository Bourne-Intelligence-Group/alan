package httpguard

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// proxySeen counts requests reaching the environment proxy. net/http reads
// proxy variables once per process, so TestMain sets them before any test.
var proxySeen atomic.Int32
var proxyKey atomic.Value

func TestMain(m *testing.M) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxySeen.Add(1)
		proxyKey.Store(r.Header.Get("X-Api-Key"))
		w.WriteHeader(http.StatusTeapot)
	}))
	for _, k := range []string{"NO_PROXY", "no_proxy", "HTTPS_PROXY", "https_proxy", "REQUEST_METHOD"} {
		os.Unsetenv(k)
	}
	os.Setenv("HTTP_PROXY", proxy.URL)
	code := m.Run()
	proxy.Close()
	os.Exit(code)
}

func loopbackLookup(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

func post(t *testing.T, c *http.Client, endpoint string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, endpoint, bytes.NewBufferString(`{"secret":"body"}`))
	req.Header.Set("X-Api-Key", "proxy-secret-0001")
	req.GetBody = nil
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// Witness of the defect fixed here (anthropic adapter before this change): a
// transport with Proxy: http.ProxyFromEnvironment sends a request for
// http://LOCALHOST:port, key and body, in plaintext to HTTP_PROXY, because
// net/http's loopback exemption matches only the lower-case name. The proxy
// here is on loopback only so the test needs no network; a real one need not
// be.
func TestWitnessEnvironmentProxyTakesUpperCaseLocalhost(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	before := proxySeen.Load()
	old := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true}}
	post(t, old, strings.Replace(target.URL, "127.0.0.1", "LOCALHOST", 1)+"/v1/messages")
	if proxySeen.Load() != before+1 || proxyKey.Load() != "proxy-secret-0001" {
		t.Fatalf("witness no longer reproduces: proxy saw %d requests", proxySeen.Load()-before)
	}
}

// The guarded client never proxies a plaintext endpoint, in any spelling.
func TestPlaintextNeverProxied(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	for _, host := range []string{"LOCALHOST", "localhost", "LocalHost", "127.0.0.1", "[::ffff:127.0.0.1]"} {
		before := proxySeen.Load()
		c, _ := Client("http://x", Options{EnvironmentProxy: true, Lookup: loopbackLookup})
		if got := post(t, c, strings.Replace(target.URL, "127.0.0.1", host, 1)+"/v1/x"); got != http.StatusOK || proxySeen.Load() != before {
			t.Fatalf("%s: status %d, proxy saw %d", host, got, proxySeen.Load()-before)
		}
	}
}

// An https endpoint keeps an environment proxy only when asked; the proxy
// then carries a CONNECT tunnel, never plaintext.
func TestProxyOnlyForHTTPS(t *testing.T) {
	c, _ := Client("https://gateway.internal/v1/x", Options{EnvironmentProxy: true})
	p := c.Transport.(*http.Transport).Proxy
	if p == nil {
		t.Fatal("https proxy dropped")
	}
	req, _ := http.NewRequest(http.MethodPost, "http://gateway.internal/v1/x", nil)
	if u, _ := p(req); u != nil {
		t.Fatalf("plaintext request proxied via %v", u)
	}
	for _, o := range []Options{{}, {EnvironmentProxy: false}} {
		c, _ := Client("https://gateway.internal/v1/x", o)
		if c.Transport.(*http.Transport).Proxy != nil {
			t.Fatal("proxy without EnvironmentProxy")
		}
	}
	c, _ = Client("http://localhost:1/v1/x", Options{EnvironmentProxy: true})
	if c.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("plaintext endpoint has a proxy")
	}
}

// HTTPS to HTTP downgrade: a TLS endpoint that redirects to plaintext is not
// followed, and the plaintext destination receives nothing.
func TestNoDowngradeRedirect(t *testing.T) {
	var plain atomic.Int32
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { plain.Add(1) }))
	defer dest.Close()
	src := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+"/v1/x", http.StatusTemporaryRedirect)
	}))
	defer src.Close()
	c, _ := Client(src.URL, Options{})
	c.Transport.(*http.Transport).TLSClientConfig = src.Client().Transport.(*http.Transport).TLSClientConfig
	c.Timeout = 10 * time.Second
	if got := post(t, c, src.URL+"/v1/x"); got != http.StatusTemporaryRedirect || plain.Load() != 0 {
		t.Fatalf("status %d, plaintext destination saw %d", got, plain.Load())
	}
}

func TestCheckCredential(t *testing.T) {
	for _, k := range []string{"", "sk-abc_DEF.123~+/=", "a"} {
		if CheckCredential(k) != nil {
			t.Errorf("%q refused", k)
		}
	}
}
