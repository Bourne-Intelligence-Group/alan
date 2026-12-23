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
	"net/netip"
	"sync"
	"syscall"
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
	if connected {
		return false
	}
	var op *net.OpError
	for errors.As(err, &op) {
		if op.Op == "dial" {
			return true
		}
		if op.Op != "proxyconnect" { // net/http's wrapper of a dial to a proxy
			return false
		}
		err = op.Err
	}
	return false
}

// ErrNotLoopback is the dial error of a loopback-only Dialer asked to connect
// anywhere else. Nothing was sent, so NotSent holds for it.
var ErrNotLoopback = errors.New("plaintext endpoint must connect only to loopback addresses")

// Lookup resolves a host name to addresses. A nil Lookup selects
// net.DefaultResolver. Tests inject one so they need no DNS.
type Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

// NewLoopback returns a Dialer that connects only to loopback addresses. The
// check is made at connection establishment, not on the URL: a host name is
// resolved once, every answer must be loopback (a mixed answer is refused),
// and the dial then goes to those literal addresses, so a second resolution
// cannot substitute another address. The socket's own remote address is
// checked again before connect. Use it for every plaintext endpoint.
func NewLoopback(lookup Lookup) *Dialer {
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !ap.Addr().Unmap().IsLoopback() {
			return ErrNotLoopback
		}
		return nil
	}}
	return &Dialer{dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		refuse := func(err error) error { return &net.OpError{Op: "dial", Net: network, Err: err} }
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, refuse(err)
		}
		var addrs []netip.Addr
		if a, err := netip.ParseAddr(host); err == nil {
			addrs = []netip.Addr{a}
		} else if addrs, err = lookup(ctx, host); err != nil {
			return nil, refuse(errors.New("loopback endpoint did not resolve"))
		}
		if len(addrs) == 0 {
			return nil, refuse(ErrNotLoopback)
		}
		for _, a := range addrs {
			if !a.Unmap().IsLoopback() {
				return nil, refuse(ErrNotLoopback)
			}
		}
		var last error
		for _, a := range addrs {
			c, err := d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}}
}
