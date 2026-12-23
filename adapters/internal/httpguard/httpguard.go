// Package httpguard holds the endpoint trust rules that the model adapters
// share: which endpoints are accepted, which credential values and header
// names may be sent, and how the one-shot HTTP client is built so that no
// redirect, proxy or name resolution can move a request or its credential
// somewhere the endpoint check did not accept.
//
// The rules are protocol-neutral. They depend on HTTP and on the endpoint
// URL, never on which company runs the server.
package httpguard

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"
)

// CheckEndpoint accepts the official URL, a literal loopback IP over http,
// and, when custom is set, any https URL or http to a loopback host,
// including the name localhost in any letter case. It reports whether the
// endpoint names a loopback host (where a key may be omitted).
//
// The answer is syntactic. For http, Client enforces loopback again when the
// connection is made, so a resolver that answers with another address cannot
// move the plaintext request.
func CheckEndpoint(endpoint, official string, custom bool) (loopback bool, err error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" || u.Opaque != "" {
		return false, errors.New("invalid provider endpoint")
	}
	if endpoint == official {
		return false, nil
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	loopback = ipErr == nil && ip.Zone() == "" && ip.Unmap().IsLoopback() || custom && strings.EqualFold(host, "localhost")
	switch {
	case u.Scheme == "http" && loopback:
		return true, nil
	case custom && u.Scheme == "https":
		return loopback, nil
	case custom:
		return false, errors.New("custom endpoint must be https, or http to a loopback host")
	}
	return false, errors.New("provider requires official HTTPS or literal loopback test endpoint; set AllowCustomEndpoint for another endpoint")
}

// CheckCredential accepts an empty key (the caller decides whether keyless
// use is allowed) or a key that is a valid HTTP field value (RFC 9110 section
// 5.5) and arrives at the server unchanged: no control character other than
// an inner horizontal tab, so no CR, LF or NUL, and no leading or trailing
// space or tab, which HTTP parsers strip. A key of only whitespace is refused
// by the same rule; it would also make the evidence scrub redact every space
// of a reply. Bytes above 0x7F (obs-text) stay allowed as before.
func CheckCredential(key string) error {
	if !utf8.ValidString(key) {
		return errors.New("credential must be valid UTF-8")
	}
	for i := 0; i < len(key); i++ {
		if b := key[i]; b < 0x20 && b != '\t' || b == 0x7f {
			return errors.New("credential contains a control character")
		}
	}
	if key != strings.Trim(key, " \t") {
		return errors.New("credential has leading or trailing whitespace")
	}
	return nil
}

// CheckRetained refuses a configuration that would put the key into retained
// evidence: an endpoint or model name that contains it.
func CheckRetained(key string, retained ...string) error {
	if key == "" {
		return nil
	}
	for _, s := range retained {
		if strings.Contains(s, key) {
			return errors.New("credential occurs in a retained endpoint or model")
		}
	}
	return nil
}

// reserved are header names a credential may not travel in, folded to lower
// case. Each falls in a category HTTP itself defines, not a vendor list:
// connection control and hop-by-hop fields (RFC 9110 section 7.6.1, with the
// legacy Keep-Alive and Proxy-Connection), message framing (RFC 9112 sections
// 6 and 7, Expect from RFC 9110 section 10.1.1), routing and forwarding (Host,
// Via, Max-Forwards, Forwarded from RFC 7239 and the de facto X-Forwarded-*
// and X-Real-IP), state (Cookie), and fields an intermediary commonly logs
// (User-Agent, Referer). Names beginning Proxy- or Content- and X-Forwarded-
// are refused as families, below. Headers the adapter sets are added by the
// caller.
var reserved = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-connection": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"expect": true, "host": true, "via": true, "max-forwards": true, "forwarded": true, "x-real-ip": true,
	"cookie": true, "user-agent": true, "referer": true,
}

// CheckCredentialHeader accepts an RFC 9110 token naming a header in which a
// credential may travel: Authorization, or an extension field such as
// api-key or x-api-key. It refuses the categories documented on reserved and
// any name in own, the headers the adapter sets itself.
func CheckCredentialHeader(name string, own ...string) error {
	if name == "" {
		return errors.New("empty credential header name")
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return errors.New("credential header name is not an HTTP token")
		}
	}
	lower := strings.ToLower(name)
	if reserved[lower] || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "content-") || strings.HasPrefix(lower, "x-forwarded-") {
		return errors.New("credential header name has a meaning in HTTP itself")
	}
	for _, o := range own {
		if strings.EqualFold(name, o) {
			return errors.New("credential header name is one the adapter sets")
		}
	}
	return nil
}

// Options are the parts of Client a caller may vary. EnvironmentProxy keeps a
// proxy from the environment for https endpoints, where the TLS session runs
// end to end through a CONNECT tunnel. Lookup replaces name resolution for
// plaintext endpoints (tests only). The model adapters leave the other two
// unset: TLS is the client's TLS configuration, which Client copies, and
// AllowPlaintext lets an http endpoint be on another host.
type Options struct {
	EnvironmentProxy bool
	Lookup           sendproof.Lookup
	TLS              *tls.Config
	AllowPlaintext   bool
}

// Client builds the one-shot client for one request to endpoint:
//   - a fresh transport with keep-alives off, so net/http cannot reuse or
//     retry a connection (the sendproof contract);
//   - no redirect is followed: a 3xx reply is returned as the response, so a
//     Location header can never carry the request, its body or its
//     credential to another scheme, host or port;
//   - for an http endpoint, no proxy at all and a loopback-only dialer, so the
//     plaintext request reaches a loopback address or is not sent
//     (o.AllowPlaintext lifts the loopback rule, never the proxy rule);
//   - for https, a proxy only when o.EnvironmentProxy is set;
//   - HTTP/1.1 only, because net/http's HTTP/2 client retries by itself.
//
// There is no caller-supplied client or transport: the adapters build this
// one per request, so a caller cannot weaken these rules.
func Client(endpoint string, o Options) (*http.Client, *sendproof.Dialer) {
	plaintext := strings.HasPrefix(endpoint, "http://")
	dialer := sendproof.New()
	if plaintext && !o.AllowPlaintext {
		dialer = sendproof.NewLoopback(o.Lookup)
	}
	transport := &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second}
	if o.TLS != nil {
		transport.TLSClientConfig = o.TLS.Clone()
		transport.TLSClientConfig.NextProtos = nil
	}
	if o.EnvironmentProxy && !plaintext {
		transport.Proxy = func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme != "https" {
				return nil, nil
			}
			return http.ProxyFromEnvironment(r)
		}
	}
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, dialer
}
