package httpcall_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
)

// These tests record the behavior of Go's ordinary client that makes
// "connection refused" worthless as evidence. They use no ALAN code. The
// tests in httpcall_test.go put Do in the same situations.

// ordinary sends a keyed POST the way the first outside consumer did, and
// classifies the error the way it did.
func ordinary(t *testing.T, c *http.Client, url string) (status int, saysNotSent bool) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(`{"seat":1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "k1")
	resp, err := c.Do(req)
	if err != nil {
		return 0, errors.Is(err, syscall.ECONNREFUSED)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, false
}

func ordinaryClient(t *testing.T) *http.Client {
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// dropSecond answers every request except the second, which it receives in
// full and then drops. With dies set it also stops listening first.
func dropSecond(dies bool) reply {
	return func(p *provider, c net.Conn, n int) bool {
		if n == 2 {
			if dies {
				p.l.Close()
			}
			return false
		}
		return answer("200 OK", "", "{}")(p, c, n)
	}
}

// Two calls, three requests: the client repeated the second one by itself.
func TestOrdinaryClientResendsAKeyedPost(t *testing.T) {
	p, c := start(t, dropSecond(false)), ordinaryClient(t)
	ordinary(t, c, p.url())
	status, _ := ordinary(t, c, p.url())
	if n := p.received(); status != 200 || n != 3 {
		t.Fatalf("status=%d received=%d, want 200 and 3", status, n)
	}
}

// The provider received the second call, but its hidden repeat was refused, so
// the caller sees only "connection refused".
func TestOrdinaryClientReportsRefusedAfterDelivery(t *testing.T) {
	p, c := start(t, dropSecond(true)), ordinaryClient(t)
	ordinary(t, c, p.url())
	_, notSent := ordinary(t, c, p.url())
	if n := p.received(); !notSent || n != 2 {
		t.Fatalf("saysNotSent=%v received=%d, want true and 2", notSent, n)
	}
}

// The provider acted and redirected to a host that is down.
func TestOrdinaryClientReportsRefusedAfterRedirect(t *testing.T) {
	for _, status := range []string{"303 See Other", "307 Temporary Redirect"} {
		p := start(t, answer(status, "Location: "+refusing(t)+"/receipt\r\n", ""))
		_, notSent := ordinary(t, ordinaryClient(t), p.url())
		if n := p.received(); !notSent || n != 1 {
			t.Fatalf("%s: saysNotSent=%v received=%d, want true and 1", status, notSent, n)
		}
	}
}
