// Package httpcall sends one HTTP request for an effect and reports, when that
// can be established, that the request was not sent.
//
// It is for a tool that calls an HTTP service. Such a tool must tell the
// runtime whether a failed call is known to have had no effect or has an
// unknown outcome, and an error from an ordinary http.Client cannot answer
// that. Go's client repeats a request that carries an Idempotency-Key or
// X-Idempotency-Key header by itself when a reused connection breaks, and it
// follows redirects. "Connection refused" may then describe a second request,
// sent after the provider acted on the first.
//
// [Do] sends each request at most once, on a connection of its own, and
// follows no redirect. [NotSent] reports whether its error is evidence:
//
//	resp, err := httpcall.Do(req, httpcall.Options{})
//	if httpcall.NotSent(err) {
//		return nil, effects.Known("connect_failed")
//	}
//	if err != nil {
//		return nil, err // unknown: the provider may have acted
//	}
//	// Check resp.StatusCode and every field the program relies on.
//
// # What NotSent claims
//
// NotSent is a statement about this process and one dispatch attempt: no
// connection was made for any Do call of the attempt, so no byte of a request
// left through this package. It says nothing about an earlier attempt, and
// nothing about what a provider did. Its opposite is not "sent" but "unknown".
//
// NotSent is false for a failed TLS handshake or proxy tunnel, a reset, a lost
// or incomplete response, a context that ended after Do began to connect,
// and any error whose cause this package cannot establish. It is also false
// once another Do call of the same attempt may have sent something, or while
// one is running, even for an error that was evidence before.
//
// An answer is not evidence of success either. Do returns every complete
// response, whatever its status, and does not interpret it.
//
// # Requirements and limits
//
//   - Build the request with the context that the tool received, or one derived
//     from it. The runtime marks that context as one attempt. An error from a
//     call with any other context is never evidence.
//   - A request that the tool sends with another client, or with another
//     context, is invisible to the attempt. If the tool sends one, NotSent is
//     not evidence about the call.
//   - The provider must say where its response ends, with Content-Length or
//     chunked encoding. Otherwise a cut-off response would look complete, so Do
//     returns ErrUnframedResponse.
//   - A local proxy or sidecar that accepts the connection counts as a peer, so
//     a refusal behind it is unknown.
//   - The connection uses HTTP/1.1. A caller cannot supply a client or a
//     transport, because either could undo these rules.
//   - Do never retries. At-most-once sending is not exactly-once execution: an
//     unknown call stays unknown until something else settles it.
package httpcall

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"

	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/httpguard"
	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"
	"github.com/Bourne-Intelligence-Group/alan/internal/sendscope"
)

// DefaultMaxResponseBytes is the response bound when Options sets none.
const DefaultMaxResponseBytes = 1 << 20

var (
	// ErrPlaintext refuses an http URL whose host is not a loopback address.
	ErrPlaintext = sendproof.ErrNotLoopback
	// ErrResponseTooLarge means the provider answered with a body over the
	// bound. The outcome is unknown.
	ErrResponseTooLarge = errors.New("httpcall: response body is over MaxResponseBytes")
	// ErrUnframedResponse means the body had neither a Content-Length nor
	// chunked encoding, so it ends where the connection ends and a lost part
	// cannot be noticed. The outcome is unknown.
	ErrUnframedResponse = errors.New("httpcall: response body does not say where it ends")
)

// Options configures one call. The zero value is ready to use.
type Options struct {
	// MaxResponseBytes bounds the response body. Zero selects
	// DefaultMaxResponseBytes.
	MaxResponseBytes int
	// TLS configures an https connection, for example with a private root or a
	// client certificate. Do copies it and ignores NextProtos.
	TLS *tls.Config
	// EnvironmentProxy sends https requests through the proxy that the
	// environment names, if any. An http request never uses a proxy.
	EnvironmentProxy bool
	// AllowPlaintext permits http to a host that is not a loopback address.
	// The request, its credentials and its key then travel unencrypted.
	AllowPlaintext bool
}

// Response is a complete response. Body holds the bytes as the provider sent
// them: Do neither asks for compression nor undoes it.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// callError is an error of Do with the evidence that belongs to it.
type callError struct {
	err     error
	notSent bool
	scope   *sendscope.Scope
}

func (e *callError) Error() string { return e.err.Error() }
func (e *callError) Unwrap() error { return e.err }

// NotSent reports whether err, an error from Do, shows that nothing was sent
// in the dispatch attempt it belongs to. The package documentation states the
// claim and its limits. False means unknown.
func NotSent(err error) bool {
	var e *callError
	return errors.As(err, &e) && e.notSent && e.scope != nil && e.scope.NothingSent()
}

// Do sends req at most once and returns the complete response. The request
// arrives as the caller built it, and req itself is not modified, but its body
// is consumed. A redirect is returned as the response.
//
// Do returns an error when it has no complete response. Unless [NotSent]
// reports otherwise, the provider may have received the request and acted.
func Do(req *http.Request, o Options) (resp *Response, err error) {
	ctx := req.Context()
	scope := sendscope.From(ctx)
	notSent := false
	if scope != nil {
		scope.Begin()
	}
	defer func() {
		if scope != nil {
			scope.End(notSent)
		}
		if err != nil {
			err = &callError{err, notSent, scope}
		}
	}()
	if err := check(ctx, req, &o); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		notSent = true
		return nil, err
	}
	once := req.Clone(ctx)
	once.GetBody = nil // without it net/http cannot send the body again
	client, dialer := httpguard.Client(req.URL.Scheme+"://", httpguard.Options{EnvironmentProxy: o.EnvironmentProxy, TLS: o.TLS, AllowPlaintext: o.AllowPlaintext})
	// Otherwise net/http unpacks gzip and hides how the body was framed.
	client.Transport.(*http.Transport).DisableCompression = true
	r, err := client.Do(once)
	if err != nil {
		notSent = dialer.NotSent(err)
		return nil, err
	}
	defer r.Body.Close()
	if r.ContentLength < 0 && len(r.TransferEncoding) == 0 && req.Method != http.MethodHead {
		return nil, ErrUnframedResponse
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(o.MaxResponseBytes)+1))
	if err != nil {
		return nil, fmt.Errorf("httpcall: response with status %d is incomplete: %w", r.StatusCode, err)
	}
	if len(body) > o.MaxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return &Response{StatusCode: r.StatusCode, Header: r.Header, Body: body}, nil
}

// check refuses a call before anything is sent, and fills in the defaults.
func check(ctx context.Context, req *http.Request, o *Options) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("httpcall: not started: %w", err)
	}
	if req.URL == nil || req.URL.Scheme != "http" && req.URL.Scheme != "https" || req.URL.Hostname() == "" {
		return errors.New("httpcall: the request needs an absolute http or https URL")
	}
	if o.MaxResponseBytes < 0 || o.MaxResponseBytes == math.MaxInt {
		return errors.New("httpcall: MaxResponseBytes is out of range")
	}
	if o.MaxResponseBytes == 0 {
		o.MaxResponseBytes = DefaultMaxResponseBytes
	}
	return nil
}
