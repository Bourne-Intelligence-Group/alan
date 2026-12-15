# Using MCP server tools

Many tools already exist as [Model Context Protocol](https://modelcontextprotocol.io)
servers. [`adapters/mcp`](../adapters/mcp/doc.go) lets an
[`author.ToolLoop`](tool-loop.md) call them as ordinary ALAN effects. The
program still decides what is requested, and every call is retained, checked
and never resent.

## Declare the tools

List the server's tools once and turn the ones you want into declarations:

```go
server := mcp.Server{Name: "files", Command: "my-mcp-server", Args: []string{"--root", dir}}
client, err := mcp.Start(ctx, server)
if err != nil { return err }
infos, err := client.ListTools(ctx)
client.Close()

tools := map[string]mcp.Tool{}
loopTools := map[string]author.Tool{}
for _, info := range infos {
    if info.Name != "read_file" && info.Name != "search" {
        continue // declare only what the agent needs
    }
    t, err := mcp.Declare(info, mcp.DeclareOptions{Capability: "files", TextBytes: 4096})
    if err != nil { return err } // the error names the unsupported property
    tools[info.Name], loopTools[info.Name] = t, t.Declaration
}
d, err := author.ToolLoop(author.ToolLoopOptions{ /* ... */ Tools: loopTools})
```

At run time, register one adapter under the capability. It starts its own
server process (or, for a remote server, connects) on the first call:

```go
a, err := mcp.New(mcp.Config{Server: server, Tools: tools})
defer a.Close()
adapters := map[string]effects.Adapter{"model": model, "files": a}
```

The declaration is retained in the compiled artifact, like any other
declaration. If the server later changes a tool's schema, programs compiled
from the old declaration keep it. Declare again and compile a new artifact to
pick up the change. To pin a declaration, write the `mcp.Tool` value in Go
instead of calling `Declare` at startup.

## Remote servers (Streamable HTTP)

A server that runs elsewhere is reached over the
[Streamable HTTP transport](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http.md).
Give a `URL` instead of a `Command`, and the credentials the server expects in
`Header`:

```go
server := mcp.Server{
    Name:   "tickets",
    URL:    "https://mcp.example.com/mcp",
    Header: http.Header{"Authorization": {"Bearer " + os.Getenv("TICKETS_TOKEN")}},
}
```

Everything else is the same: `Start`, `ListTools`, `Declare` and `New` take
this `Server` as they take a stdio one.

- The URL must be https, or plain http to `localhost` or a loopback address.
  User info and fragments are refused. A query string is allowed. A plain
  http call never goes through a proxy, and the client connects only to a
  loopback address: `localhost` is resolved when the connection is made, and
  an answer that is not loopback is refused (the call is `not_sent`).
- The URL and headers are not retained. The prepared endpoint is
  `mcp-http:<name>`, so a token in `Header` or in the query stays out of the
  store. A request prepared for a stdio server is not sent to an HTTP one of
  the same name, or the reverse.
- `Header` may not set `Accept`, `Content-*`, `Host` or any `Mcp-*` header;
  the client sets those. For a private CA or a client certificate, set
  `TLSClientConfig`. For an https URL, a proxy comes from the environment (`HTTPS_PROXY`), with TLS running end to end through it. The
  client builds its own HTTP transport and takes no `http.Client`, so no
  retrying middleware can resend a call.
- Redirects are never followed, so a call cannot land on a URL you did not
  configure.
- Static credentials only. The client does not run an OAuth flow; obtain the
  token yourself and put it in `Header`. A server that refuses it during
  `Start` fails `Start` with the HTTP status.

The client handles both eras over HTTP. A 2026-07-28 server gets one stateless
POST per request, with the `MCP-Protocol-Version`, `Mcp-Method` and `Mcp-Name`
headers and, for arguments the tool's schema marks with `x-mcp-header`, an
`Mcp-Param-<name>` header (`Declare` records them in `Tool.HeaderParams`;
values that are not plain ASCII are base64-encoded as the specification
says). An older server that answers the `server/discover` probe with 400, 404
or 405 and no modern JSON-RPC error gets the `initialize` handshake. Its
session ID is sent with every request, a ping it sends on a response stream is
answered, and the session is ended with `DELETE` on `Close`. Responses may be
JSON or an SSE stream. Progress and log notifications on the stream are
skipped.

## What `Declare` accepts

| JSON Schema | ALAN field |
| --- | --- |
| `string`, with `maxLength` | `string`, `MaxBytes` = 4 × `maxLength` (characters can be 4 bytes) |
| `string` without `maxLength` | `string`, `MaxBytes` = `DeclareOptions.StringBytes` (default 1024) |
| `string` with `enum` | `string` with that `Enum` |
| `integer`, `boolean` | `int`, `bool` |
| `array` of objects with those properties | list of records, `MaxItems` from `maxItems` or `DeclareOptions.ListItems` (default 16), byte bound sized for the worst case |
| `array` of scalars | list of `{"value": x}` records, sent to the server as a plain array |

Anything else is refused with the property named: `number` (ALAN has no
floats), nested objects, nested arrays, unions such as `["string","null"]`,
and references. Write such a tool's declaration by hand, or skip it. The tool's
output has `text`, bounded by `DeclareOptions.TextBytes` (default 4096), and
with `DeclareOptions.StructuredOutput` also the fields of its `outputSchema`
(see [Structured output](#structured-output)).

The server's own validation still applies. A property the schema does not
require is listed in `Tool.Optional`. When it is an empty string or an empty
list, the adapter leaves it out of the call, so the server applies its
default. An optional integer or boolean is always sent, because 0 and `false`
can't be told apart from "not given". Every field of a list element is sent.

## Structured output

A tool that declares an `outputSchema` returns its result as JSON in
`structuredContent` too. With `DeclareOptions.StructuredOutput`, `Declare`
converts that schema's properties under the same rules as arguments and adds
them to the tool's output beside `text`. The model then sees them as
[structured results](tool-loop.md#structured-results): scalars as transcript
columns and lists as `result_<name>` histories. Without the option, or for a
tool without an `outputSchema`, the output is only `text`, as before.

- A property named `text`, `valid` or `disposition` is refused, because the
  adapter or the runtime owns that name. Declare such a tool by hand.
- A property the `outputSchema` does not require is listed in
  `Tool.OptionalResults`. When `structuredContent` leaves it out or sends
  `null`, the adapter fills its typed default.
- A required property that is missing, or any value of the wrong type (a
  quoted number for an integer, a fraction, an integer outside 64 bits, an
  array element that does not match), is left out of the payload. The runtime
  then finds the result invalid against the declared output and records
  `schema_invalid`: the call happened, and its result is not used. The same
  holds for a string over its byte bound, a value outside an enum or a list
  over `maxItems`. Properties the schema does not declare are ignored.
- Every field of a list element must be present. `required` inside array
  items is not read.
- `text` is filled as before, from the text blocks or else the JSON of
  `structuredContent`.

## Outcomes

The adapter sends each prepared `tools/call` once, over either transport. It
decides the outcome as follows:

| What happened | Result |
| --- | --- |
| A result without `isError` | validated. `text` is the result's text blocks joined by newlines. Other blocks appear as markers such as `[image]`. A result with only `structuredContent` gives its JSON. Text over the bound is cut at the bound, and the full response is retained as evidence. |
| `isError: true` | **unknown**, because a tool that failed may already have acted. If you set `Tool.KnownErrors`, you are asserting that this tool reports an error only when it did nothing, and the result is the known disposition `tool_error`, which the model sees. |
| A JSON-RPC error that says the request was not processed (invalid request, unknown method, invalid params such as an unknown tool, or a protocol-version error) | known disposition `mcp_rejected` |
| Any other JSON-RPC error, such as an internal error | unknown |
| Over HTTP: 401 (credentials refused), or 404 to a legacy session the server has ended | known disposition `mcp_rejected`. The next call starts a new session. |
| Over HTTP: any other status without a JSON-RPC error, such as a 5xx, a 429 or a redirect | unknown |
| The context ended before sending | known `not_called` |
| The server could not be started or reached, or the request could not be written at all (over HTTP: no byte of the request body was read by the HTTP transport, for example a refused connection or a failed TLS handshake) | known `not_sent` |
| The server exited, the connection broke or the context ended after the request was written, the response was over `MaxResponseBytes` (default 64 KiB) or malformed, an SSE stream ended without the response, or the server asked for more input (`resultType: "input_required"`) | unknown |

An unknown call stops the loop until an operator releases it, as for any tool
([releasing an unknown call](tool-loop.md#releasing-an-unknown-call)). If the
server exits, the next call starts a new process. The lost call is not resent.

Over HTTP, the HTTP transport itself never resends a call either: the request
body cannot be rewound, so `net/http` cannot replay it on a new connection or
follow a redirect with it. A call that reached the server and lost its answer
stays unknown, exactly as with a stdio server that died.

## Protocol versions

The client speaks the stdio transport (newline-delimited JSON-RPC) and the
Streamable HTTP transport without an SDK, so alan keeps its single dependency.
It supports both protocol eras, as the 2026-07-28 revision's
[stdio](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/stdio.md#backward-compatibility)
and [Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http.md#backward-compatibility)
backward-compatibility rules describe:

- It first sends `server/discover`. If the server lists `2026-07-28`, every
  request carries that version and the client identity in `_meta`. There is
  no session.
- If the server answers with an error other than a modern protocol error, or
  doesn't answer within `Server.ProbeTimeout` (default 5 s), it is a legacy
  server. Over HTTP, 401 and 403 are not taken as legacy: `Start` fails, so
  wrong credentials are reported as such. The client sends `initialize` for `2025-11-25` and accepts the
  2025-06-18, 2025-03-26 and 2024-11-05 revisions too.
- A modern server that does not support `2026-07-28` is an error. The client
  does not fall back.

The client declares no capabilities. It answers a legacy server's `ping` and
refuses sampling, roots and elicitation requests, on stdio and on an HTTP
response stream alike.

## Limits

- The deprecated HTTP+SSE transport of 2024-11-05 (a GET stream with an
  `endpoint` event) is not supported, nor are `subscriptions/listen` streams,
  resumable legacy streams (`Last-Event-ID`) or OAuth flows.
- The server is trusted deployment code, like any adapter. Its command,
  arguments and environment, or its URL and headers, are not retained: the
  prepared request names only `Server.Name` (endpoint `mcp-stdio:<name>` or
  `mcp-http:<name>`). Pass secrets in `Server.Env` or `Server.Header`. The retained response is whatever the tool returned, so a tool
  that echoes a secret puts it in the store.
- An MCP server is not bound by ALAN's replay. A tool that reads changing
  state can answer differently in a new process. ALAN retains the answer it
  got and never asks again for a committed call.
- Tool annotations such as `readOnlyHint` are hints from the server and are
  not used. Decide `KnownErrors` per tool yourself.
