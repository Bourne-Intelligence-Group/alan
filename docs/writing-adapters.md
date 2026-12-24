# Writing an adapter

An adapter is the only part of an ALAN application that sees the outside world, and **ALAN believes what it says**. The runtime checks the shape of a result and keeps it forever. It cannot check that the result is true. This page is about saying only what you know.

It uses [`effects.Func`](tool-loop.md#writing-a-tool), which builds an adapter from a Go function. The same rules hold for a type that implements `effects.Adapter`.

## Three things you can say

| Return | What you claim | What the program sees |
| --- | --- | --- |
| fields and `nil` | It happened, and here is the evidence. | `valid=true` |
| `effects.Known("sold_out")` | I know how it ended, and it did not succeed. | `valid=false` and your name for it |
| any other error | **I do not know.** It may have happened. | Nothing yet. The run waits, `status` shows the call as unresolved, and it is never sent again automatically. |

**When in doubt, return an ordinary error.** An unresolved call costs somebody a look at the provider's records. A wrong `Known` can lead the program to book a second time, and a wrong success can confirm a booking that does not exist. Neither shows up later: the history is consistent, and `replay` accepts it.

## An example

This service answers `200` with a booking, or `409` with `{"error":"sold_out"}` when it has booked nothing.

```go
var (
	bookingInput  = schema.Record{"seat": {Kind: "string", MaxBytes: 8}}
	bookingOutput = schema.Record{"ref": {Kind: "string", MaxBytes: 32}}
)

func bookSeat(client *http.Client, url string) effects.ToolFunc {
	return func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
		seat := r.Payload["seat"].Text
		body, err := json.Marshal(map[string]string{"seat": seat})
		if err != nil {
			return nil, effects.Known("bad_request") // nothing was sent
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, effects.Known("bad_request") // nothing was sent
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err // unknown: the request may have arrived
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			return nil, err // unknown: the answer was cut off
		}
		var answer struct{ Ref, Seat, State, Error string }
		if err := json.Unmarshal(raw, &answer); err != nil {
			return nil, fmt.Errorf("HTTP %d without a readable answer: %w", resp.StatusCode, err) // unknown
		}
		switch {
		case resp.StatusCode == http.StatusConflict && answer.Error == "sold_out":
			return nil, effects.Known("sold_out") // this service documents that it booked nothing
		case resp.StatusCode == http.StatusOK && answer.State == "confirmed" && answer.Ref != "" && answer.Seat == seat:
			return map[string]schema.Value{"ref": schema.Text(answer.Ref)}, nil
		}
		return nil, fmt.Errorf("HTTP %d does not say whether seat %s is booked", resp.StatusCode, seat) // unknown
	}
}
```

| The service answers | Retained as |
| --- | --- |
| `200` `{"ref":"BK-1","seat":"1A","state":"confirmed"}` | success |
| `409` `{"error":"sold_out"}` | `sold_out` |
| `200` `{"error":"overloaded"}` | unknown |
| `200` `{}`, or an empty body | unknown |
| `200`, with no reference, state `pending`, or another seat | unknown |
| `500`, or `409` for another reason | unknown |
| nothing: a timeout, a lost connection, a cancelled run | unknown |

Everything that is not a clear yes or a clear no falls through to unknown. Write the function in that order: name the answers you can vouch for, and let the rest be an error.

## What does not prove what

### HTTP success is not business success

A `200` says that the server produced a response. Many services put a failure, a queue position or a partial result inside one. Read the body, and require the field that says the thing was done.

### An empty answer may not be evidence

Decoding `{}` into a Go struct succeeds and leaves every field at its zero value. The declared output does not catch it: a string field has a maximum length and no minimum, so an empty reference is valid. Check for it in the function. Also check that the answer is about your request, for example that the seat is the one you asked for.

When the provider reports a state, you can declare it as an output field with an `Enum` of the acceptable values. Any other value then becomes `schema_invalid`, even if the function forgets to look.

### A result that fits the schema is not a true result

The declared output says which fields there are, their kinds and their sizes. It cannot say that seat 1A is really booked.

### A result that does not fit is not a call that did not happen

If the function returns fields that break the declared output, the store retains `schema_invalid` with `valid=false`, and the fields are lost to the program. The call was made. A booking whose reference is longer than you declared is still a booking. So:

- a program must not repeat an action because it saw `schema_invalid`;
- declare the longest value the provider documents, and return an ordinary error if you cannot represent what it sent.

Text that is not valid UTF-8 is treated the same way, because JSON cannot keep it: ALAN records `schema_invalid` instead of a changed copy. If a provider can send other encodings, convert them in the function.

### A result can be too large to keep

A result is retained twice, as the adapter sent it and as the program sees it, in JSON, and the whole record must fit `Limits.MaxObservationBytes` (1 MiB by default). That leaves about 512 KiB for plain text, and about 85 KiB for text that JSON writes in six bytes for each byte, such as `<` or a control character. Multibyte characters take their UTF-8 size.

A result over the bound is not cut short and not recorded. `Run` returns an error that names the effect and the sizes, and **the call stays unresolved although it was made**. To avoid that:

- declare output fields no longer than you need, and keep large documents outside the store with a reference in the result;
- in a test, call `runtime.OversizedResults(provision, limits)`. It lists the effects whose declared output could exceed the bound. It is advice, and `Create` accepts such a program;
- or raise `MaxObservationBytes`, for every call that creates, opens, inspects or replays the store.

### Cancellation is not proof

When `ctx` ends, because of `RunOptions.ExternalTimeout` or an interrupt, your side stops waiting. The provider does not know, and may finish the work. Return the context error as it is.

### A connection error is not proof

"Connection refused" and similar errors describe the last connection that was tried. Go's `net/http` can send a request again by itself when a reused connection breaks: it does so for a `GET`, and for a `POST` that carries an `Idempotency-Key` header. A redirect also makes a second request. The error can then come from the second attempt, after the first one arrived. Leave every error from an ordinary `client.Do` unknown.

If the program should continue when nothing was sent, send the request with [`adapters/httpcall`](http-tools.md) instead of your own client. It makes one connection for each call, sends the request at most once and follows no redirect, so it can sometimes tell:

```go
resp, err := httpcall.Do(req, httpcall.Options{}) // req uses the ctx the function received
if httpcall.NotSent(err) {
	return nil, effects.Known("connect_failed")
}
if err != nil {
	return nil, err // unknown
}
```

`NotSent` is true only when no connection was made for any `Do` call of this attempt. It says nothing about an earlier attempt or what the provider did, and it cannot see a request that you send with another client. False means unknown, not "sent". The answer still needs the checks above. [Calling an HTTP service from a tool](http-tools.md) has the full claim and its limits, and the [seat booker](../examples/seatbooker/services.go) is a complete example.

### A negative lookup is not proof

After a lost answer you can ask the provider whether the booking exists. A yes, with a reference that is certainly yours, is evidence. A no often is not: the request may still be queued, the lookup may read an older copy, or the request may still be on its way. Treat "not found" as a known failure only when the provider guarantees that the request can no longer take effect.

The same holds for a person who checks by hand before [releasing an unknown call](tool-loop.md#releasing-an-unknown-call).

### A clean replay is not proof

`replay` shows that the recorded steps follow from the recorded results. If an adapter recorded something false, `replay` confirms that the program acted on it correctly.

## A few more rules

- **One call, one attempt.** No retry loop inside the function. ALAN counts it as one call, and the provider sees several.
- **`Prepare` has no side effects.** It can run more than once, and before anything is recorded. `effects.Func` handles this for you.
- **Keep no state in the adapter's memory.** The next `run` is a new process.
- **`r.Key` names one request in one store.** Send it to a provider that supports idempotency keys. It is not a business key: another store, or a [retry in a new generation](supervision.md), has a different one, and [a copied store repeats it](store-operations.md#why-a-copy-is-a-problem).

The behavior on this page is tested in [`effects/writing_adapters_test.go`](../effects/writing_adapters_test.go).
