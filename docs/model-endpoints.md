# Model endpoints: trust boundary, credentials and provenance

`adapters/openai` speaks the OpenAI Responses protocol and `adapters/anthropic` the Anthropic Messages protocol. Each sends one nonstreaming request per effect to the official endpoint, or, with `Config.AllowCustomEndpoint`, to another server that speaks the same protocol. An adapter implements a protocol. It knows nothing about who runs the server, and nothing in this page depends on a vendor.

This page states what the adapters guarantee about where a request and its credential can go, what they retain as evidence, and what they do not establish. It records the follow-up audit of the ALN-100 endpoint change. Which servers have been checked against the protocol subset ALAN uses is in the [compatibility matrix](model-compatibility.md).

## Endpoints the adapters accept

| Endpoint | Without `AllowCustomEndpoint` | With it | Key may be empty |
| --- | --- | --- | --- |
| The official URL (empty `Endpoint`) | yes | yes | no |
| `http://` to a literal loopback IP (`127.0.0.0/8`, `[::1]`, `[::ffff:127.x.y.z]`) | yes | yes | only with the option |
| `http://localhost` (any letter case) | no | yes | yes |
| any other `https://` URL, including private addresses and internal names | no | yes | no (yes if the host is loopback) |
| `http://` to anything else, `localhost.` with a trailing dot, `0.0.0.0`, `127.1`, a zoned IPv6 address | no | no | |

A URL with user information, a query (even an empty `?`), a fragment or an opaque form is refused, and so is a configuration whose key occurs in the endpoint or the model name, because both are retained in every prepared request.

## Guarantees enforced when the request is sent

The adapters build a fresh client for every request. There is no caller-supplied `http.Client`, transport, dialer or redirect policy, so a caller cannot replace these rules. (Adding such an option later would transfer the guarantees below to the caller and needs its own review.)

- **No redirect is followed.** A 3xx reply, same-origin or not, is the reply: the candidate is `http_rejected` with that status. The `Location` target never receives the request, its body or its credential, so neither a cross-origin redirect nor an https-to-http downgrade can move a credential. The 3xx body is scrubbed and retained like any other reply; the `Location` header is not retained.
- **Plaintext goes to loopback or nowhere.** For an `http://` endpoint the adapter resolves the host once and refuses unless every answer is a loopback address (a mixed answer is refused). It then dials those literal addresses, so a second lookup cannot substitute another address (DNS rebinding), and checks the socket's remote address again before connecting. A refusal happens before any byte is sent and is reported as the known disposition `connect_failed`. A literal loopback IP is dialed without resolution.
- **No proxy for plaintext.** An `http://` endpoint is never sent through a proxy. For `https://`, `adapters/anthropic` honours `HTTPS_PROXY`/`NO_PROXY` from the environment, as it did before (the proxy carries a CONNECT tunnel and TLS runs end to end); `adapters/openai` uses no proxy, as before.
- **One attempt.** Nothing is retried, including after `429` with `Retry-After` or a `5xx`. After the connection is made, any failure (cancellation, timeout, reset, truncated body) leaves the outcome `unknown`.

### Defect fixed in this change

Before this change, `adapters/anthropic` used `http.ProxyFromEnvironment` for every endpoint. Go exempts loopback from the environment proxy only for the lower-case name `localhost` and literal loopback IPs, so `Endpoint: "http://LOCALHOST:11434/v1/messages"` with `HTTP_PROXY` set (and `NO_PROXY` not covering it) sent the request, including `x-api-key` and the prompt, in plaintext to the proxy, which can be on another host. This was demonstrated in this repository, and `TestWitnessEnvironmentProxyTakesUpperCaseLocalhost` in [`adapters/internal/httpguard`](../adapters/internal/httpguard/httpguard_test.go) keeps the witness. `adapters/openai` was not affected (it sets no proxy).

Separately, both adapters trusted the system resolver for `http://localhost`. Go resolves `localhost` through `/etc/hosts` and DNS, so a missing hosts entry, a search domain or a hostile resolver could send the plaintext request off the host. That was a conditional risk, not demonstrated against a real resolver; the dial-time check above removes it.

## Credential headers

`adapters/anthropic` sends the key in `x-api-key`. `adapters/openai` sends `Authorization: Bearer <key>`, or the bare key in the header named by `Config.APIKeyHeader`, such as Azure's `api-key` or a gateway's `x-api-key`. A keyless configuration sends no credential header at all.

The header name must be an HTTP token and must not be a field that HTTP itself gives a meaning that would change how the request is framed, routed, proxied or logged:

- connection control and hop-by-hop fields: `Connection`, `Keep-Alive`, `Proxy-Connection`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade` (RFC 9110 section 7.6.1);
- framing and content metadata: `Content-*`, `Expect` (RFC 9112 sections 6 and 7, RFC 9110 section 10.1.1);
- routing and forwarding: `Host`, `Via`, `Max-Forwards`, `Forwarded` (RFC 7239), `X-Forwarded-*`, `X-Real-IP`;
- proxy credentials: `Proxy-*`;
- state and fields intermediaries commonly log: `Cookie`, `User-Agent`, `Referer`;
- headers the adapter sets itself: `X-Client-Request-Id`.

`Authorization` (any case) is allowed and carries the bare key. Names are compared case-insensitively; the key is set once, so there is never a duplicate credential header. The rule is by category, not a list of vendor exceptions, and needs no change to support a new gateway.

The key must be a valid HTTP field value that reaches the server unchanged (RFC 9110 section 5.5): no control character other than an inner tab, so no CR, LF, NUL or DEL, and no leading or trailing space or tab, which HTTP parsers strip. A key of only whitespace is refused by the same rule. Earlier, only CR and LF were refused, so a key with another control character failed at send time as an `unknown` outcome, and a key of spaces made the evidence scrub redact every space in every reply. Inner spaces and tabs and non-ASCII bytes stay accepted, as before.

### Credential exposure

The key can reach evidence only through text the server returns, and every returned string (body, identifiers, returned model, usage details, response headers that are kept) passes the existing scrub, which turns a validated result into `credential_redacted` when the key appears. An empty key is never searched for. Errors from the HTTP client are not retained. A very short key can still match ordinary reply text and cause a false `credential_redacted`; that fails safe (the payload is dropped) and is a limitation, not a leak.

## Provenance: what a store records about the server

| Property | Recorded | Where |
| --- | --- | --- |
| Protocol identity | yes | `Prepared.Protocol` (`openai/responses/v1`, `anthropic/messages/v1`) |
| Configured endpoint | yes | `Prepared.Endpoint`, the exact URL |
| Requested model | yes | `Prepared.Model` and the retained wire body |
| Responding origin | implied | No redirect is followed and plaintext never goes through a proxy, so the responding origin is the endpoint's scheme, host and port. For https the TLS certificate authenticated that host name. The resolved IP address is not recorded. |
| Returned model | when sent | `Candidate.ReturnedModel` |
| Server request and response identifiers | when sent | `Candidate.RequestID`, `Candidate.ResponseID` |
| Server implementation or version | no | Neither protocol carries it in a field the adapters read. |

Provenance is descriptive. A returned model name is whatever the server wrote, an endpoint host name says who answered the TLS handshake, not which software or weights produced the text, and a loopback endpoint says nothing at all about what runs behind it. Nothing here authenticates model identity, and the adapters never infer an implementation from a model name or host name.

Two computations made through different endpoints are distinguishable in a store by `Prepared.Endpoint`. Two made through the same URL served by different software at different times (Ollama replaced by vLLM on the same port, or a gateway that changes its upstream) are not, except through `ReturnedModel` where the server reports something different. Closing that gap would need a new retained field, such as the `Server` response header, which is an evidence-schema change and is left for a separate review; the live conformance report records the server version out of band.

The existing evidence and restart guarantees are unchanged: the endpoint is part of the prepared request, `Execute` refuses a prepared request whose endpoint differs from its configuration (so a restarted program cannot send a retained request elsewhere), and replay sends nothing.

## Testing an endpoint

`adapters/internal/conformance` checks the protocol subset ALAN uses, the same way for both adapters. `go test ./adapters/openai ./adapters/anthropic` runs it offline against fixture servers, together with the adversarial endpoint tests, using only loopback and an injected resolver. To check a real server, set the variables documented on `conformance.Live` and run `TestLiveConformance`; it is skipped otherwise, so ordinary CI never makes a network call. For example, against a local Ollama:

```sh
ALAN_CONFORMANCE_PROTOCOL=openai \
ALAN_CONFORMANCE_ENDPOINT=http://localhost:11434/v1/responses \
ALAN_CONFORMANCE_MODEL=qwen3:4b ALAN_CONFORMANCE_SERVER="ollama 0.x.y" \
ALAN_CONFORMANCE_REPORT=live.jsonl \
go test -count=1 -run TestLiveConformance -v ./adapters/openai
```

For a server that needs a key, put the key in an environment variable and name the variable in `ALAN_CONFORMANCE_KEY_ENV`; the key never appears on the command line or in the report.
