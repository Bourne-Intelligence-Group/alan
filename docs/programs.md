# Write a program without a model

An ALAN program does not need a model. This page is for a plain multi-step workflow, such as "book a seat, then send the confirmation", written directly with [`author.Definition`](../author/author.go). If you have not run an ALAN program yet, start with [Getting started](getting-started.md), which also shows how to create the store and the commands. For an agent whose model picks the steps, see [tool loops](tool-loop.md).

## A program with two calls

<!-- Tested by author/programs_doc_test.go, which also checks that the blocks match. -->
```go
var (
	order   = schema.Record{"event": {Kind: "string", MaxBytes: 64}, "email": {Kind: "string", MaxBytes: 128}}
	booking = schema.Record{"seat": {Kind: "string", MaxBytes: 16}}
	message = schema.Record{"email": {Kind: "string", MaxBytes: 128}, "seat": {Kind: "string", MaxBytes: 16}}
	receipt = schema.Record{"message_id": {Kind: "string", MaxBytes: 64}}
)

var bookSeat = author.Definition{
	Name:    "book-seat",
	Outputs: schema.Record{"seat": {Kind: "string", MaxBytes: 16}, "outcome": {Kind: "string", MaxBytes: 32}},
	Ports: map[string]author.Port{
		"orders": {Peer: "local", Local: true, Obligation: "order", Receive: order},
	},
	Effects: map[string]author.Effect{
		"book":    {Capability: "booking", Input: order, Output: booking},
		"confirm": {Capability: "mail", Input: message, Output: receipt},
	},
	Steps: []author.Step{
		author.Receive("orders", map[string]string{"event": "event", "email": "email"}),

		author.Request("booking-1", "book",
			map[string]author.Expr{"event": author.Var("event"), "email": author.Var("email")}, nil),
		author.Await("book", "booking-1",
			map[string]string{"seat": "seat", schema.ResultValid: "booked", schema.ResultDisposition: "why"}),
		author.IfEqual(author.Var("booked"), author.Boolean(false), []author.Step{
			author.IfEqual(author.Var("why"), author.String("sold_out"),
				[]author.Step{author.Set("outcome", author.String("sold out")), author.Success()},
				nil),
			author.IfEqual(author.Var("why"), author.String("released_unknown"),
				[]author.Step{author.Set("outcome", author.String("booking not confirmed"))},
				[]author.Step{author.Set("outcome", author.String("booking failed"))}),
			author.Failure(),
		}, nil),

		author.Request("mail-1", "confirm",
			map[string]author.Expr{"email": author.Var("email"), "seat": author.Var("seat")}, nil),
		author.Await("confirm", "mail-1", map[string]string{schema.ResultValid: "mailed"}),
		author.IfEqual(author.Var("mailed"), author.Boolean(true),
			[]author.Step{author.Set("outcome", author.String("booked and confirmed"))},
			[]author.Step{author.Set("outcome", author.String("booked, not confirmed"))}),
		author.Success(),
	},
}
```

`author.Compile` turns the definition into a program the store can keep, and `author.Application{"booker": {Artifact: program}}.Provision()` makes it a run, as in [Getting started](getting-started.md#2-declare-the-program).

| Part | What it is |
| --- | --- |
| `Outputs` | The variables that are the program's result. `Compile` refuses the program if a path reaches `Success` without having written every one of them (`output "seat" missing or wrong type`). `Failure` needs none. |
| `Ports` | Where inputs arrive. `Local: true` takes them from `Store.AdmitInput`, which the `admit` command calls. |
| `Effects` | The calls the program may make: the capability that serves each one, and the fields that go in and come out. |
| `Steps` | What to do, in order. Variables are created by the steps that write them, and strings are bounded by their schema. |
| `Request` | Commits the request and goes on. The first argument is a variable that remembers which request this was; the second names the effect. Nothing is sent before the commit. |
| `Await` | Waits for that request's result and copies result fields into variables, `field: variable`. |
| `IfEqual` | Compares two values and runs one of two lists of steps. After it, the program goes on with the next step, unless the branch ended with `Success` or `Failure`. |

Other steps, such as `Set`, `Add`, `Repeat`, `ForEach` and `Send`, are described in the package: `go doc github.com/Bourne-Intelligence-Group/alan/author`.

## Read a result

Besides the effect's own output fields, `Await` can bind two that the runtime adds:

- **`schema.ResultValid`** (`bool`): the adapter reported success and its fields match the declared output. **Branch on it before using any other field.** When it is false, the output fields hold empty values (`""`, `0`, `false`).
- **`schema.ResultDisposition`** (`string`): what happened, by name.

| Disposition | `valid` | Meaning |
| --- | --- | --- |
| `validated` | true | The call succeeded |
| a name of your own, from `effects.Known("sold_out")` | false | Your adapter knows that the call did not succeed, and why |
| `schema_invalid` | false | The adapter reported success, but its fields do not match the declared output. The call happened. |
| `not_called` | false | The run was stopped before `effects.Func` called your function |
| `grant_denied` | false | The store does not grant this call. It was not sent. |
| `released_unknown` | false | The outcome was lost, and a person let the program go on without it. The call may have happened. |
| `unresolved_duplicate` | false | The same call was released earlier in this run, so this one was not sent |

**A lost outcome is not a disposition.** If the process dies during a call, or your function returns an ordinary error, no result is recorded. `Await` then keeps waiting, the run stays open, and `status` shows the call as unresolved. The program continues only after a [release](tool-loop.md#releasing-an-unknown-call), which needs a store created with `Provision.UnknownRelease`.

So `valid=false` does not always mean "it did not happen". The program above treats `sold_out` as an answer, and `released_unknown` as something for a person to follow up.

## Call an HTTP service

```go
func book(url string) effects.ToolFunc {
	return func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
		body := strings.NewReader(r.Payload["event"].Text)
		req, err := http.NewRequestWithContext(ctx, "POST", url, body)
		if err != nil {
			return nil, effects.Known("bad_request") // nothing was sent
		}
		req.Header.Set("Idempotency-Key", r.Key)
		resp, err := httpcall.Do(req, httpcall.Options{})
		if httpcall.NotSent(err) {
			return nil, effects.Known("connect_failed") // no connection was made
		}
		if err != nil {
			return nil, err // unknown: the service may have booked the seat
		}
		switch resp.StatusCode {
		case http.StatusOK:
			seat := resp.Header.Get("Seat")
			if seat == "" {
				return nil, errors.New("200 without a seat") // unknown: not evidence of a booking
			}
			return map[string]schema.Value{"seat": schema.Text(seat)}, nil
		case http.StatusConflict:
			return nil, effects.Known("sold_out") // the service said no
		}
		return nil, fmt.Errorf("status %d", resp.StatusCode) // unknown
	}
}
```

Return `effects.Known` only when the service told you that nothing happened, or when nothing was sent. A timeout, a dropped connection or a `500` is an ordinary error, because the service may have acted. `r.Key` names this one request; whether a service refuses a second request with the same key is up to the service.

**Send with `httpcall`.** [`adapters/httpcall`](http-tools.md) (new in v0.5) sends at most one request for each call to `Do`. An ordinary Go client can repeat a request that carries an `Idempotency-Key` by itself, so its answer or its "connection refused" may be about the second copy.

**Check the answer, not only the status.** A `200` without the fields that show what happened is not evidence of success. `valid` compares types and sizes, and an empty string fits both, so without the check above the program would confirm a booking with no seat.

**Set the timeout.** `RunOptions.ExternalTimeout` ends a call's `ctx`. It is two seconds unless you set it, for example in `host.App.Options`. A call it cuts off is unresolved.

## What Ctrl-C and SIGTERM do to a call

With `host`, the first SIGINT or SIGTERM stops the run and **ends the `ctx` of every call in progress at once**. A request made with `http.NewRequestWithContext(ctx, …)`, as above, is cut off. The service may already have acted, so the call is left unresolved, exactly as if the process had been killed. The next `run` does not send it again.

Only a call that still returns an answer after its `ctx` has ended keeps its result, and it has about five seconds to do so. An HTTP request made with that `ctx` does not. So stop a process between runs when you can, and [expect unresolved calls](host.md#interrupts-and-crashes) when you cannot.

## Test it

- [`alantest.CheckRestarts`](testing.md) restarts the program after every step and compares the result. Run it once for each outcome your adapter can report.
- It does not cut off a call. To test that, cancel the context of `host.Run` from inside a test server, as [`author/programs_doc_test.go`](../author/programs_doc_test.go) does, or [kill the process](getting-started.md#6-pull-the-plug).
