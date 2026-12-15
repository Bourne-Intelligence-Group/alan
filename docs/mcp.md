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
server process on the first call:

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
output is always `{"text": string}`, bounded by `DeclareOptions.TextBytes`
(default 4096).

The server's own validation still applies. A property the schema does not
require is listed in `Tool.Optional`. When it is an empty string or an empty
list, the adapter leaves it out of the call, so the server applies its
default. An optional integer or boolean is always sent, because 0 and `false`
can't be told apart from "not given". Every field of a list element is sent.

## Outcomes

The adapter sends each prepared `tools/call` once. It decides the outcome as
follows:

| What happened | Result |
| --- | --- |
| A result without `isError` | validated. `text` is the result's text blocks joined by newlines. Other blocks appear as markers such as `[image]`. A result with only `structuredContent` gives its JSON. Text over the bound is cut at the bound, and the full response is retained as evidence. |
| `isError: true` | **unknown**, because a tool that failed may already have acted. If you set `Tool.KnownErrors`, you are asserting that this tool reports an error only when it did nothing, and the result is the known disposition `tool_error`, which the model sees. |
| A JSON-RPC error that says the request was not processed (invalid request, unknown method, invalid params such as an unknown tool, or a protocol-version error) | known disposition `mcp_rejected` |
| Any other JSON-RPC error, such as an internal error | unknown |
| The context ended before sending | known `not_called` |
| The server could not be started, or the request could not be written at all | known `not_sent` |
| The server exited or the context ended after the request was written, the response was over `MaxResponseBytes` (default 64 KiB) or malformed, or the server asked for more input (`resultType: "input_required"`) | unknown |

An unknown call stops the loop until an operator releases it, as for any tool
([releasing an unknown call](tool-loop.md#releasing-an-unknown-call)). If the
server exits, the next call starts a new process. The lost call is not resent.

## Protocol versions

The client speaks the stdio transport (newline-delimited JSON-RPC) without an
SDK, so alan keeps its single dependency. It supports both protocol eras, as
the 2026-07-28 revision's
[stdio backward-compatibility rules](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/stdio.md#backward-compatibility)
describe:

- It first sends `server/discover`. If the server lists `2026-07-28`, every
  request carries that version and the client identity in `_meta`. There is
  no session.
- If the server answers with an error other than a modern protocol error, or
  doesn't answer within `Server.ProbeTimeout` (default 5 s), it is a legacy
  server. The client sends `initialize` for `2025-11-25` and accepts the
  2025-06-18, 2025-03-26 and 2024-11-05 revisions too.
- A modern server that does not support `2026-07-28` is an error. The client
  does not fall back.

The client declares no capabilities. It answers a legacy server's `ping` and
refuses sampling, roots and elicitation requests.

## Limits

- Only stdio. Streamable HTTP servers are not supported yet.
- The server process is trusted deployment code, like any adapter. Its
  command, arguments and environment are not retained: the prepared request
  names only `Server.Name` (endpoint `mcp-stdio:<name>`). Pass secrets in
  `Server.Env`. The retained response is whatever the tool returned, so a tool
  that echoes a secret puts it in the store.
- An MCP server is not bound by ALAN's replay. A tool that reads changing
  state can answer differently in a new process. ALAN retains the answer it
  got and never asks again for a committed call.
- Tool annotations such as `readOnlyHint` are hints from the server and are
  not used. Decide `KnownErrors` per tool yourself.
