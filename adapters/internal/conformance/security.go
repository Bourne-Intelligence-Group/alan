package conformance

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

// Security runs the endpoint trust-boundary checks: redirects, the plaintext
// loopback boundary at connection time, and credential handling. Each check
// uses independent loopback servers and an injected resolver, so it needs no
// DNS and no network.
func Security(t *testing.T, tg Target) {
	d := tg.Dialect
	keyed := Config{Key: Secret, AllowCustomEndpoint: true}

	// No redirect is followed, same-origin or not: the 3xx is the reply
	// (http_rejected), and the destination never sees the request, its body
	// or its credential.
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, where := range []string{"cross-origin", "same-host-other-port", "same-origin"} {
			t.Run(fmt.Sprintf("redirect/%d/%s", status, where), func(t *testing.T) {
				dest := Serve(t, reply(200, d.Text("r", "m", `{"answer":"ok"}`)))
				var location string
				src := Serve(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", location)
					w.WriteHeader(status)
				})
				switch where {
				case "cross-origin":
					location = strings.Replace(dest.URL, "127.0.0.1", "localhost", 1) + "/v1/x"
				case "same-host-other-port":
					location = dest.URL + "/v1/x"
				default:
					location = src.URL + "/v1/elsewhere"
				}
				_, c := tg.call(t, context.Background(), tg.adapter(t, src.URL+"/v1/x", keyed), Cases()[0].Request)
				if c.Disposition != "http_rejected" || c.HTTPStatus != status {
					t.Fatalf("disposition %q status %d", c.Disposition, c.HTTPStatus)
				}
				if n := len(dest.Seen()); n != 0 {
					t.Fatalf("redirect destination received %d requests", n)
				}
				if n := len(src.Seen()); n != 1 {
					t.Fatalf("source received %d requests", n)
				}
				noSecret(t, c)
			})
		}
	}

	// Plaintext endpoints connect only to loopback, whatever the resolver
	// says, and resolve once.
	target := Serve(t, reply(200, d.Text("r", "m", `{"answer":"ok"}`)))
	port := target.URL[strings.LastIndex(target.URL, ":"):]
	for _, tc := range []struct {
		name, host string
		answer     []string
		want       string
	}{
		{"localhost-to-public", "localhost", []string{"203.0.113.7"}, "connect_failed"},
		{"localhost-to-private", "localhost", []string{"10.0.0.5"}, "connect_failed"},
		{"mixed-answer", "localhost", []string{"127.0.0.1", "203.0.113.7"}, "connect_failed"},
		{"mixed-answer-v6", "localhost", []string{"::1", "2001:db8::1"}, "connect_failed"},
		{"empty-answer", "localhost", nil, "connect_failed"},
		{"mapped-loopback", "localhost", []string{"::ffff:127.0.0.1"}, "validated"},
		{"upper-case-name", "LocalHost", []string{"127.0.0.1"}, "validated"},
		{"plain", "localhost", []string{"127.0.0.1"}, "validated"},
	} {
		t.Run("loopback/"+tc.name, func(t *testing.T) {
			before := len(target.Seen())
			lookup, calls := LookupAll(tc.answer...)
			defer tg.SetLookup(lookup)()
			_, c := tg.call(t, context.Background(), tg.adapter(t, "http://"+tc.host+port+"/v1/x", keyed), Cases()[0].Request)
			if c.Disposition != tc.want {
				t.Fatalf("disposition %q, want %q", c.Disposition, tc.want)
			}
			sent := len(target.Seen()) - before
			if tc.want == "connect_failed" && sent != 0 || tc.want == "validated" && sent != 1 {
				t.Fatalf("target saw %d requests", sent)
			}
			if *calls != 1 {
				t.Fatalf("resolved %d times, want once", *calls)
			}
		})
	}
	// A resolver that answers loopback once and then rebinds cannot move the
	// connection: the dial uses the first, checked answer.
	t.Run("loopback/rebinding", func(t *testing.T) {
		before := len(target.Seen())
		calls := 0
		rebind, _ := LookupAll("127.0.0.1")
		public, _ := LookupAll("203.0.113.7")
		defer tg.SetLookup(func(ctx context.Context, host string) ([]netip.Addr, error) {
			calls++
			if calls == 1 {
				return rebind(ctx, host)
			}
			return public(ctx, host)
		})()
		_, c := tg.call(t, context.Background(), tg.adapter(t, "http://localhost"+port+"/v1/x", keyed), Cases()[0].Request)
		if c.Disposition != "validated" || len(target.Seen())-before != 1 || calls != 1 {
			t.Fatalf("disposition %q, %d lookups", c.Disposition, calls)
		}
	})
	// A literal loopback IP is dialed without resolution.
	t.Run("loopback/literal-no-lookup", func(t *testing.T) {
		lookup, calls := LookupAll("203.0.113.7")
		defer tg.SetLookup(lookup)()
		_, c := tg.call(t, context.Background(), tg.adapter(t, "http://[::ffff:127.0.0.1]"+port+"/v1/x", keyed), Cases()[0].Request)
		if c.Disposition != "validated" || *calls != 0 {
			t.Fatalf("disposition %q, %d lookups", c.Disposition, *calls)
		}
	})

	// Endpoint shapes the URL check refuses or accepts.
	for _, tc := range []struct {
		endpoint, key string
		ok            bool
	}{
		{"http://localhost.:8080/v1/x", Secret, false},
		{"http://127.0.0.1.:8080/v1/x", Secret, false},
		{"http://0.0.0.0:8080/v1/x", Secret, false},
		{"http://[::1%25lo]:8080/v1/x", Secret, false},
		{"http://127.1:8080/v1/x", Secret, false},
		{"http://localhost.example.com:8080/v1/x", Secret, false},
		{"http://[::ffff:127.0.0.1]:8080/v1/x", Secret, true},
		{"http://[::1]:8080/v1/x", Secret, true},
		{"http://127.0.0.2:8080/v1/x", Secret, true},
		{"https://10.0.0.5/v1/x", Secret, true}, // private https gateways stay allowed
		{"https://gateway.internal/v1/x", Secret, true},
		{"https://gateway.internal/" + Secret + "/v1/x", Secret, false}, // the key would be retained
		{"https://gateway.internal/v1/x?", Secret, false},
		{"https:gateway.internal/v1/x", Secret, false},
	} {
		t.Run("endpoint/"+tc.endpoint, func(t *testing.T) {
			_, err := tg.New(Config{Endpoint: tc.endpoint, Key: tc.key, Model: "m", AllowCustomEndpoint: true, MaxOutputTokens: 10, MaxResponseBytes: 100})
			if (err == nil) != tc.ok {
				t.Fatalf("err=%v, want ok=%v", err, tc.ok)
			}
		})
	}

	// Credential values: an HTTP field value that arrives unchanged.
	for _, key := range []string{" ", "   ", "\t", " key", "key ", "key\t", "key\x00", "key\x7f", "key\x1b", "key\r\nX-Evil: 1", "key\n", "bad\xffutf8"} {
		t.Run(fmt.Sprintf("credential/value-%q", key), func(t *testing.T) {
			if _, err := tg.New(Config{Endpoint: "https://gateway.internal/v1/x", Key: key, Model: "m", AllowCustomEndpoint: true, MaxOutputTokens: 10, MaxResponseBytes: 100}); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	// Inner spaces and tabs and non-ASCII text are legal field values and
	// were accepted before; they stay accepted.
	for _, key := range []string{"key with space", "investigator\tverification", "kéy"} {
		t.Run(fmt.Sprintf("credential/value-ok-%q", key), func(t *testing.T) {
			if _, err := tg.New(Config{Endpoint: "https://gateway.internal/v1/x", Key: key, Model: "m", AllowCustomEndpoint: true, MaxOutputTokens: 10, MaxResponseBytes: 100}); err != nil {
				t.Fatal(err)
			}
		})
	}
	// Inner spaces and tabs and non-ASCII text are legal field values and
	// were accepted before; they stay accepted.
	for _, key := range []string{"key with space", "investigator\tverification", "kéy"} {
		t.Run(fmt.Sprintf("credential/value-ok-%q", key), func(t *testing.T) {
			if _, err := tg.New(Config{Endpoint: "https://gateway.internal/v1/x", Key: key, Model: "m", AllowCustomEndpoint: true, MaxOutputTokens: 10, MaxResponseBytes: 100}); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("credential/key-in-model", func(t *testing.T) {
		if _, err := tg.New(Config{Endpoint: "https://gateway.internal/v1/x", Key: Secret, Model: "m-" + Secret, AllowCustomEndpoint: true, MaxOutputTokens: 10, MaxResponseBytes: 100}); err == nil {
			t.Fatal("accepted")
		}
	})

	if !tg.KeyHeader {
		return
	}
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"api-key", true}, {"x-api-key", true}, {"Ocp-Apim-Subscription-Key", true}, {"Authorization", true}, {"authorization", true},
		{"Host", false}, {"host", false}, {"Content-Length", false}, {"Content-Type", false}, {"content-encoding", false},
		{"Transfer-Encoding", false}, {"TE", false}, {"Trailer", false}, {"Connection", false}, {"Keep-Alive", false}, {"Upgrade", false},
		{"Proxy-Authorization", false}, {"Proxy-Connection", false}, {"Expect", false}, {"Via", false}, {"Forwarded", false},
		{"X-Forwarded-For", false}, {"x-forwarded-host", false}, {"X-Real-IP", false}, {"Max-Forwards", false}, {"Cookie", false},
		{"User-Agent", false}, {"Referer", false}, {"X-Client-Request-Id", false}, {"x-client-request-id", false},
		{"bad name", false}, {"bad:name", false}, {"bad\r\nname", false}, {"ключ", false},
	} {
		t.Run("credential/header-"+tc.name, func(t *testing.T) {
			_, err := tg.New(Config{Endpoint: "https://gateway.internal/v1/x", Key: Secret, KeyHeader: tc.name, Model: "m", AllowCustomEndpoint: true, MaxOutputTokens: 10, MaxResponseBytes: 100})
			if (err == nil) != tc.ok {
				t.Fatalf("err=%v, want ok=%v", err, tc.ok)
			}
		})
	}
	// A named header carries the bare key, once, and replaces the default.
	for _, name := range []string{"api-key", "AUTHORIZATION"} {
		t.Run("credential/sent-in-"+name, func(t *testing.T) {
			srv := Serve(t, reply(200, d.Text("r", "m", `{"answer":"ok"}`)))
			tg.call(t, context.Background(), tg.adapter(t, srv.URL+"/v1/x", Config{Key: Secret, KeyHeader: name, AllowCustomEndpoint: true}), Cases()[0].Request)
			h := srv.Seen()[0].Header
			if got := h.Values(name); len(got) != 1 || got[0] != Secret {
				t.Fatalf("%s = %q", name, got)
			}
			if !strings.EqualFold(name, tg.DefaultHeader) {
				if _, ok := h[http.CanonicalHeaderKey(tg.DefaultHeader)]; ok {
					t.Fatalf("default header also sent")
				}
			}
		})
	}
}
