// Package sendproof decides when a failed HTTP call proves that its request
// never left the host, so an adapter can report a known "connect_failed"
// instead of an unknown outcome.
//
// The rule is narrow on purpose. A request was not sent only when:
//   - the adapter used a fresh transport with keep-alives off and no body
//     rewind (so net/http cannot reuse or retry a connection), and
//   - client.Do failed with a dial error, and
//   - no dial on that transport ever returned a connection.
//
// With a proxy, the dial is to the proxy, so a refused proxy dial also
// proves nothing was sent. A failed CONNECT, a TLS failure, a reset after
// connecting and any timeout after connecting all leave the outcome unknown,
// because some request bytes may have reached a peer.
package sendproof

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

// ConnectFailed is the disposition an adapter reports when NotSent holds.
const ConnectFailed = "connect_failed"

// Dialer wraps net.Dialer and records whether any dial produced a
// connection. Use one Dialer per transport, and one transport per call.
type Dialer struct {
	mu        sync.Mutex
	connected bool
	dial      func(context.Context, string, string) (net.Conn, error)
}

// New returns a Dialer with net/http's default dial settings.
func New() *Dialer {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &Dialer{dial: d.DialContext}
}

// DialContext is the transport's dial function.
func (d *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := d.dial(ctx, network, address)
	if err == nil {
		d.mu.Lock()
		d.connected = true
		d.mu.Unlock()
	}
	return c, err
}

// NotSent reports whether err, returned by client.Do on this Dialer's
// transport, proves the request was not sent.
func (d *Dialer) NotSent(err error) bool {
	if err == nil {
		return false
	}
	d.mu.Lock()
	connected := d.connected
	d.mu.Unlock()
	var op *net.OpError
	return !connected && errors.As(err, &op) && op.Op == "dial"
}
