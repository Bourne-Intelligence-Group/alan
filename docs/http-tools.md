# Calling an HTTP service from a tool

A tool that calls an HTTP service must tell ALAN what a failed call means. `effects.Known` says that the outcome is known. Any other error says that it is unknown, and ALAN then never sends the call again by itself. The [`adapters/httpcall`](../adapters/httpcall/httpcall.go) package sends one request and reports when a failure can be known as "not sent". The [seat booker](../examples/seatbooker/services.go) is a complete example.

## Why a refused connection is not enough

It is tempting to report `connect_failed` when an ordinary Go client returns "connection refused". That error can describe a different request from the one the provider received:

- **Go repeats keyed requests by itself.** When a reused connection breaks before an answer arrives, `net/http` sends the request again if its body can be read again and its method is idempotent or it carries an `Idempotency-Key` or `X-Idempotency-Key` header. So a `POST` with the header that asks a provider to refuse duplicates is a `POST` that Go may duplicate. If the provider acted on the first copy and then went down, the second copy is refused, and the caller sees only that.
- **A redirect is another request.** The provider can act, answer `303` or `307`, and point to a host that is down.

Both are recorded as tests in [`counterexample_test.go`](../adapters/httpcall/counterexample_test.go), with the requests counted at the provider. If your tool uses its own `http.Client`, set `DisableKeepAlives` on its transport, clear `Request.GetBody`, stop redirects with `http.ErrUseLastResponse`, and treat every error as unknown.

## Using httpcall

```go
req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
if err != nil {
    return nil, err
}
req.Header.Set("Idempotency-Key", r.Key)
resp, err := httpcall.Do(req, httpcall.Options{})
if httpcall.NotSent(err) {
    return nil, effects.Known("connect_failed")
}
if err != nil {
    return nil, err // unknown
}
// Check resp.StatusCode and every field the program relies on.
```

`Do` makes a new HTTP/1.1 connection for each call, sends the request at most once, never follows a redirect and never retries. A caller cannot supply a client or transport. It returns every complete response, whatever its status.

| What happened | `Do` returns | `NotSent` |
| --- | --- | --- |
| Connection refused, or the host name did not resolve | an error | true |
| Refused before connecting: the context had ended, the URL is not usable, plain `http` to another host | an error | true |
| The connection to the environment's proxy was refused | an error | true |
| TLS handshake or proxy tunnel failed | an error | false |
| Reset, or the context ended, after `Do` began to connect | an error | false |
| No connection within 30 seconds, while the context still runs | an error | true |
| Request sent in part, or in full without an answer | an error | false |
| Response cut off, over `MaxResponseBytes`, or with neither `Content-Length` nor chunked encoding | an error | false |
| Another `Do` call with the same attempt's context may have sent something, or is still running | an error | false |
| Any complete response, including `3xx`, `4xx` and `5xx` | the response | does not apply |

## What NotSent claims

`NotSent(err)` means that no connection was made for any `Do` call of this dispatch attempt, so no byte of a request left through this package. False means unknown, not "sent".

It is an observation about the transport. It does not say:

- **what the provider did.** Only the provider's answer, or its records, can.
- **anything about an earlier attempt.** The evidence covers one dispatch of one call.
- **that a call happens exactly once.** ALAN dispatches an ordinary call at most once by itself, and `Do` sends at most one request for it. Whether the provider acted, once or at all, is still unknown when the answer is lost.

## Assumptions and limits

- Build the request with the context that the tool received, or one derived from it. The runtime marks that context as one attempt. An error from a call with any other context is never evidence. A test can make one with `effects.WithAttempt`.
- A request that the tool sends with another client, or with a context that is not the attempt's, is invisible to the attempt. If the tool sends one, `NotSent` is not evidence about the call.
- The provider must say where its response ends, with `Content-Length` or chunked encoding. Without either, a response that was cut off looks complete, so `Do` returns `ErrUnframedResponse` and the outcome is unknown. Some HTTP/1.0 servers answer this way and cannot be used.
- Evidence is about the first peer. A sidecar or local proxy that accepts the connection is a peer, so a refusal behind it is unknown.
- A host that drops packets instead of refusing usually outlasts the call's timeout (`RunOptions.ExternalTimeout`, 2 seconds by default), which is unknown.
- After one successful request in a tool, such as fetching a token, a refused second request is unknown, because the first one was sent. Give each request that matters its own effect.
- Plain `http` reaches only loopback addresses unless `Options.AllowPlaintext` is set, and never uses a proxy. `https` uses the environment's proxy only with `Options.EnvironmentProxy`. `Options.TLS` sets private roots or client certificates.

## Checking the answer

A `200` is not a confirmation. JSON decoding accepts `{}` and leaves every field empty, and an empty string satisfies a declared `string` output. Before a tool returns fields:

1. Check for the exact status codes that the provider documents as success.
2. Require the value with which the provider affirms the outcome, such as `"status":"confirmed"`. `pending` and `202` are not affirmations.
3. Require every field that the program uses, non-empty and within its declared bound.
4. Report a known failure only for the provider's own documented refusal, such as `409` with `"error":"sold_out"`. A bare `409` or a `5xx` can come from a gateway, or follow a completed action.

Return a plain error for anything else, so the outcome stays unknown. The run then waits, and an operator who has checked the provider's records can [release the call](tool-loop.md#releasing-an-unknown-call) if the store was created with `Provision.UnknownRelease`.
