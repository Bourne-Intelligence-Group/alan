# A model that chooses tools

`author.ToolLoop` builds a program in which a model proposes the next tool call
and the retained program decides whether to make it. The construction and its
evidence come from [alan-research Phase 4A](https://github.com/Bourne-Intelligence-Group/alan-research/blob/a7c2dbd88d1b7bc8866d8092731b5fabc0383d6d/docs/foundational/phase4a/00-contract.md).
It uses ordinary steps and store formats.

```go
d, err := author.ToolLoop(author.ToolLoopOptions{
    Name:            "researcher",
    Turns:           4,
    Instructions:    "Choose the next tool. Finish with the answer.",
    ModelCapability: "model",
    TaskBytes: 256, AnswerBytes: 256, TextBytes: 256, // TranscriptBytes 0: sized for the worst case
    Tools: map[string]author.Tool{
        "search": {Capability: "corpus", Input: schema.Record{"query": {Kind: "string", MaxBytes: 128}},
            Output: schema.Record{"text": {Kind: "string", MaxBytes: 256}}},
    },
})
artifact, err := author.Compile(d)
```

The [research agent example](../examples/research-agent/README.md) is a complete application built this way.

Provision the artifact with an input `task` and register adapters for the model
capability and each tool capability. The [Claude Messages adapter](../adapters/anthropic/anthropic.go)
and, since v0.3.0, the [OpenAI Responses adapter](../adapters/openai/openai.go)
send the task and the transcript as JSON in the user turn and the tool names as
an enum in the output schema. For tests, [`alantest.Model`](testing.md) is a
scripted model.

## Writing a tool

A tool is an adapter registered under the tool's capability. For most tools,
`effects.Func` builds one from a Go function per effect:

```go
corpus := effects.Func("myapp/corpus/v1", map[string]effects.ToolFunc{
    "search": func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
        line, ok := index.Best(r.Payload["query"].Text)
        if !ok {
            return nil, effects.Known("no_match") // a known outcome the model sees
        }
        return map[string]schema.Value{"text": schema.Text(line)}, nil
    },
})
options := runtime.RunOptions{Adapters: map[string]effects.Adapter{"model": claude, "corpus": corpus}}
```

`Prepare` refuses an effect that has no function and a payload that does not
match the tool's declared input, before any attempt is reserved. `Execute` calls
the function once per committed request, and its error decides what is
retained:

| The function returns | The store retains |
| --- | --- |
| fields and a nil error | a validated result, after the runtime checks the fields against the declared output (`schema_invalid` otherwise) |
| `effects.Known("d")`, possibly wrapped | the known disposition `d`, with `valid=false`. Use it only when the function knows what happened. The names the runtime assigns itself (`grant_denied`, `unresolved_duplicate`, `released_unknown`, `peer_not_applied`, and `withdrawn` in a loop with timeouts) are retained as `protocol_invalid`. |
| any other error, including a context error | an unknown outcome: the function may have acted, so the call is never sent again and the loop waits for a release |
| (not called, because the context had already ended) | the known disposition `not_called` |

A panic in the function is contained by the runtime and leaves the call
unknown. Write the function so that an error after a side effect is a plain
error, not `Known`: the [research agent's notebook](../examples/research-agent/main.go)
returns the file error as unknown because the note may already be written.
[Writing an adapter](writing-adapters.md) shows how to check a provider's
answer and why a success status, a refused connection or a failed lookup is not
always evidence.

A tool that calls an HTTP service should send the request with
[`adapters/httpcall`](http-tools.md). An ordinary Go client repeats a request
that carries an `Idempotency-Key` by itself when a reused connection breaks, so
its "connection refused" does not show that nothing was sent.

An adapter that needs its own wire bytes, endpoint or token usage, such as a model
adapter, implements `effects.Adapter` directly.

To use tools that already exist as MCP servers, see [Using MCP server
tools](mcp.md).

## What each turn does

1. Request a proposal from effect `propose`. Its record has `tool` (an enum of
   the declared tools and `finish`), `text`, and one field for each tool
   argument. Two tools that share an argument name must declare it identically.
2. If the proposal is invalid (malformed, refused, over a bound or outside the
   enum), fail the run. No tool intent exists yet.
3. Append the proposal to the transcript, and each element of each list
   argument to that list's history (see below). On `finish`, set `answer` to
   its `text` and succeed.
4. Compare `tool` with each declared name and request only the matching tool,
   with exactly its declared arguments.
5. Append the result. A tool's `text` is appended when valid. Otherwise its
   disposition is appended, such as `rejected` or `grant_denied` when the store
   holds no grant for that tool. The model sees it on the next turn. Any other
   result fields go into the row or a result history (see
   [Structured results](#structured-results)).

After `Turns` turns without `finish`, the run fails. Each turn makes one model
request and at most one tool request.

## List arguments

A tool argument may be a bounded list of flat records, such as the lines of an
order (port of alan-research Phase 4L, [port note](research-ports/structured-tool-arguments.md)):

```go
lines := schema.Field{Kind: "list", MaxItems: 10, MaxBytes: 2048,
    Element: schema.Record{"sku": {Kind: "string", MaxBytes: 16}, "qty": {Kind: "int"}}}
tools := map[string]author.Tool{
    "order": {Capability: "shop", Input: schema.Record{"lines": lines},
        Output: schema.Record{"text": {Kind: "string", MaxBytes: 256}}},
}
```

- The proposal record gets a `lines` field. The Claude and OpenAI adapters
  declare it to the model as an array of closed objects. The runtime checks the
  reply against `MaxItems`, `MaxBytes` and every element bound, whatever the
  provider enforces, and a reply outside them is `schema_invalid`: the run
  fails before any tool intent exists.
- The tool receives the list exactly as proposed, in order. A function tool
  reads it with `r.Payload["lines"].Records()`.
- A transcript row is flat, so it does not hold the list. The loop keeps a
  history per list argument, `history_lines`, whose element is the list's
  element plus `turn`. After each proposal it appends every proposed element.
  The model receives every history beside the transcript, so it sees what it
  ordered on earlier turns. The histories are outputs of the definition.
- A history holds `Turns × MaxItems` rows and its byte bound is the worst case,
  as for the transcript (`author.ToolLoopHistory` returns them). A loop whose
  history would pass the list limits (10,000 rows or 1 MiB) is refused; lower
  `Turns`, `MaxItems` or the element's bounds.
- Every proposal carries every list argument, so on a turn that calls another
  tool the model sends an empty list (the scripted `alantest.Model` does this
  for arguments a proposal leaves out). Anything the model puts there is
  still copied into the history. Say in the instructions to leave unused
  arguments empty.
- Each history element costs a loop iteration and an append, so a turn with a
  full list commits more steps. Raise `RunOptions.MaxSteps` if you set it.
- Element fields may not be named `turn`. Lists cannot nest.

## Structured results

A tool's output may hold fields beside `text`: scalars, and bounded lists of
flat records (port of alan-research Phase 4M, [port note](research-ports/structured-tool-results.md)):

```go
lots := schema.Field{Kind: "list", MaxItems: 4, MaxBytes: 512,
    Element: schema.Record{"lot": {Kind: "string", MaxBytes: 8}, "qty": {Kind: "int"}}}
tools := map[string]author.Tool{
    "inventory": {Capability: "stock", Input: schema.Record{"sku": {Kind: "string", MaxBytes: 16}},
        Output: schema.Record{
            "text":  {Kind: "string", MaxBytes: 256},
            "stock": {Kind: "int"},
            "level": {Kind: "string", MaxBytes: 4, Enum: []string{"ok", "low"}},
            "lots":  lots,
        }},
}
```

- Each scalar result is a column of the transcript row. On a valid result of
  the tool that returns it, the column holds the returned value. Everywhere
  else it holds the typed default (`0`, `false` or `""`): on proposal rows, on
  rows of other tools, and on a result that is invalid or a known failure. A
  row never shows an earlier call's value, because the loop resets every
  result to its default at the start of each turn.
- A defaulted column looks like a real `0` or `""`. Read `text` first: on an
  invalid or failed result it holds the disposition, such as `schema_invalid`,
  so the model can tell "the tool said 0" from "the tool failed". A string
  result with an enum gets a column without the enum, because `""` is not one
  of its values.
- Each list result has a history, `result_lots`, built like an argument
  history: the list's element plus `turn`, `Turns × MaxItems` rows, the
  worst-case byte bound. Only a valid result of the tool that returned the
  list adds to it. The model receives it beside the transcript.
- Two tools that return the same field name must declare it identically. A
  result may not share a name with an argument or use a name the loop
  reserves (`tool`, `turn`, `kind`, `valid`, `disposition`), and a list
  result's element may not have a field named `turn`.
- `ToolLoopTranscriptBytes` counts the result columns, so a row costs more
  with each scalar result. A result history over the list limits is refused,
  as for argument histories.
- A function tool returns the fields in its map. A result that misses a
  declared field, or breaks a bound, is `schema_invalid`: the call happened
  and its result is not used. The [MCP adapter](mcp.md#structured-output) maps
  a server's `outputSchema` and `structuredContent` to these fields.

## Limits

- **An unknown tool outcome stops the loop until an operator releases it.** If
  a tool's result is missing after dispatch, the run stays open at that tool's
  result. A new owner neither resends it nor asks the model again. In a store
  created with `Provision.UnknownRelease`, an operator can release the wait (see
  [Releasing an unknown call](#releasing-an-unknown-call)). Otherwise the run
  stays open. The same holds for the model call itself: a model request that
  may have been sent and has no result stays unresolved until it is released.
  A [timeout](#timeouts) lets the loop go on instead, with the outcome still
  unknown.
- **A refused connection is known, not unknown.** Since v0.2.0 the Claude and
  OpenAI adapters report `connect_failed` when the dial to the endpoint (or to
  the proxy) never connected, because then no request byte left the host. The
  loop fails that turn with a retained result instead of stranding, and the
  application can start a new run. A TLS failure, a failed proxy `CONNECT`, a
  reset after connecting or any timeout after connecting stays unknown.
- **The release fence is exact.** After a release, the run refuses a call that
  repeats the released one byte for byte. A rephrased call with the same effect
  is sent. The fence is not business-level deduplication, and an adapter whose
  endpoint cannot tolerate a second similar call needs its own idempotency key.
- The model is untrusted and the adapters are trusted deployment code. A tool
  adapter that ignores its declared input is outside these guarantees.
- Arguments and results are scalars or lists of flat records. Nothing nests.
  The transcript is bounded by `2 × Turns` rows and `TranscriptBytes`.
- **The transcript bound covers the worst case.** The model writes the
  transcript's rows, so a bound sized for typical replies lets a model reply
  that is long or full of characters JSON escapes (`<` counts six bytes) fail
  an append. That stops the run's progress for good: it stays open and every
  later `Run` fails at the same step. `ToolLoop` therefore refuses a
  `TranscriptBytes` below `ToolLoopTranscriptBytes(o)`, the size of `2 × Turns`
  worst-case rows, and uses that size when the field is 0. The error names the
  required value. `schema.WorstListBytes` gives the same bound for any list you
  declare yourself. The worst case is large (about six times the string bounds
  per row), so lower `Turns` or `TextBytes` rather than the transcript bound
  when it is too big.
- **Model requests grow quadratically with the turns; storage does not by
  default.** Each model request carries the transcript and the
  `history_<name>` and `result_<name>` lists so far, so the requests of one run
  total up to `Turns` times their combined bounds. Since v0.5 a new store keeps
  each list once, in list segments (formats 136–173), so retained bytes grow
  about linearly with the turns ([list segments](list-segments.md)). A store
  created with `Provision.WithoutListSegments`, without the admission log, on
  a line without a log form, or before v0.5 keeps a copy of the whole
  projection on every committed step instead. A turn takes about a dozen
  steps, so its retained bytes are about `steps × projection bytes`, roughly
  `12 × Turns × TranscriptBytes` at worst, plus the same factor on each list.
  Measured with 1 KiB tool results
  ([evidence](evidence/toolloop-storage/README.md)): 64 turns left a 62 MB store
  for a 106 KB transcript, against 5.0 MB with list segments. `Replay` and
  `Open` took about 16–18 seconds each in both forms, because both re-run every
  step. Since v0.3.0 the runner and `Replay` no
  longer add a further factor: a run's own time grows about quadratically and
  `Replay` holds one history row at a time. The transcript's list bound (1 MiB)
  limits `Turns` to about 79 with 1 KiB results, 8 with 10 KiB and 429 with
  128 bytes. Nothing is truncated or summarized to stay under it: plan for
  fewer turns per run, or a new run per task.
- Tests stop the owner between commits at every step boundary of a three-turn
  run and resume it in a new owner. Process kills during dispatch are covered by
  the runtime's general crash tests, not by tool-loop-specific ones.

## Approving a call

A tool with `Approval: true` is never called on the model's word alone. Before
each call of it, the run stops and waits for a person's decision on that call,
retained in the store like everything else:

```go
"refund": {Capability: "payments", Input: schema.Record{"order": text(16)},
    Output: schema.Record{"text": text(256)}, Approval: true},
```

1. The model proposes the call. The proposal row is appended, and the run
   waits at a local input with obligation `tool-approval`. Nothing is sent,
   and the process can exit; the wait can last as long as the person needs.
2. `author.PendingToolCall(snapshot, run)` returns the waiting call: its turn,
   tool, scalar arguments, and `Proposal`, the identity of the model request
   whose reply proposed it.
3. `call.Decide(approved, note)` returns the `runtime.Input` that records the
   decision; admit it with `Store.AdmitInput`. The next `Run` continues.
   A `host.App` with `Approvals: true` offers the same as the
   [`approve` and `deny` commands](host.md#commands).
4. If the decision approves, the tool is requested as usual and its result row
   carries the note in the `approval_note` column. If it denies, no request is
   made, the result row says `approval_denied` with the note, and the model
   chooses again on its next turn.

What a decision approves:

- **Exactly one proposed call.** A decision carries the turn and tool, and a
  run proposes once per turn and retains the proposal, so the pair names one
  call with its arguments. The run uses the next decision it is given; one
  for another turn or tool is used up without any call and recorded as
  `approval_mismatch`, and the model chooses again. (With an
  [`ApprovalTimeout`](#timeouts) it is passed over instead.) A decision can therefore
  never make a call it did not name.
- **The first decision is final.** The input's transport ID is derived from
  `Proposal`, so repeating a decision is a duplicate and admitting a different
  one for the same call fails with `runtime.ErrConflict`. `Proposal` exists only
  after the proposal is retained, so take the `ToolCall` from
  `PendingToolCall` rather than writing one ahead of time; a hand-written
  decision gets its own identity and, at worst, is spent as a mismatch.
- **Who decides is the application's job.** Anyone who can admit input to the
  store can decide, as with every local input. ALAN records what was decided,
  not who the person was.
- In tests, `alantest.Agent.Decide` answers for the person
  ([testing an agent](testing.md#tool-calls-that-need-approval)).

A loop without a gated tool compiles to the same program as before, and a
gated loop needs no new store format: the decision is an ordinary retained
input, and `Replay` checks it like any other.

## Timeouts

By default the loop waits as long as it takes for its model, its tools and an
operator. Three options bound the waits:

```go
o.ModelTimeout, o.ModelAttempts = time.Minute, 2
o.Tools["search"] = author.Tool{Capability: "corpus", Input: query, Output: result, Timeout: 30 * time.Second}
o.Tools["refund"] = author.Tool{Capability: "payments", Input: order, Output: result, Approval: true, ApprovalTimeout: 48 * time.Hour}
```

| Option | When it passes |
| --- | --- |
| `Tool.Timeout` | The result row says `timed_out` if the call had been sent, or `withdrawn` if it had not and never will be. The model chooses again |
| `ToolLoopOptions.ModelTimeout` | The loop asks the model again, up to `ModelAttempts` requests per turn (default 1), and then fails the run |
| `Tool.ApprovalTimeout` | The call is not made, and the row says `approval_timed_out` |

- **`timed_out` does not mean that the call failed.** It may have taken effect,
  or may still do so. Say this in `Instructions`, because a model that reads it
  as a failure will try something else that has the same effect. For example:
  "`timed_out` means that the outcome is unknown. Do not repeat the action.
  Tell the user that it needs to be checked."
- **An exact repeat is refused.** If the model proposes the same call again
  after `timed_out`, it is not sent and the row says `unresolved_duplicate`. A
  call with any different argument is sent.
- **The model never sees a late result.** It is retained, and
  [inspection](inspection.md) shows it.
- **Both model requests may be charged for.** The first can still be answered
  after the loop has asked again. To make the second a request of its own, a
  loop with a `ModelTimeout` adds an integer field `attempt` to the model's
  input, counted from 1.
- **A late decision decides nothing.** In a loop where any tool has an
  `ApprovalTimeout`, a decision counts only for the turn and tool it names, so
  one that comes too late stays unused instead of giving `approval_mismatch` on
  a later call. Between the deadline and the next run, `host approve` still
  accepts a decision, but it is too late.
- **Something has to run the agent** when a deadline passes, and timeouts are
  measured by the host's clock. [Sleeps and deadlines](deadlines.md)
- **Not with sub-agents.** A loop with an `Agent` tool, or built by
  `ToolLoopAgent`, refuses these options.

A loop without them compiles to the same program as before.

## Handing a task to a sub-agent

A tool can be another agent. Set `Tool.Agent` to a template instead of a
capability, and a call to that tool starts the template as a child run in the
same store, with the call's arguments as its input. The child's response is
the tool's result. `author.ToolLoopAgent` builds such a template from another
tool loop, so one model-driven agent can delegate a subtask to another:

```go
researcher, err := author.ToolLoopAgent(author.ToolLoopOptions{
    Name: "researcher", Turns: 4, Instructions: "Search the notes, then finish.",
    ModelCapability: "researcher-model", TaskBytes: 128, AnswerBytes: 256, TextBytes: 256,
    Tools: map[string]author.Tool{"search": {Capability: "notes", /* ... */}},
})
lead, err := author.ToolLoop(author.ToolLoopOptions{
    Name: "lead", Turns: 4, Instructions: "Delegate research, then answer.",
    ModelCapability: "lead-model", TaskBytes: 128, AnswerBytes: 256, TextBytes: 256,
    Tools: map[string]author.Tool{"research": {Agent: researcher}},
})
```

The [sub-agent example](../examples/sub-agent/main.go) runs this offline.

- **The child's contract.** A `ToolLoopAgent` receives `{"task"}` on its entry
  port `ToolLoopAgentPort` and, on a finish proposal, sends `{"text": answer}`
  before it succeeds. So the lead's tool takes the argument `task` and returns
  `text`. Any template whose response has a plain string field `text` can be
  a tool; leave `Input` and `Output` nil to use the template's, or declare
  them identically. The child's `AnswerBytes` must fit the lead's
  `TextBytes`.
- **Outcomes.** A child that sends its response gives a valid result row. A
  child that ends without one gives a known result whose text is its status:
  `failed` (for a tool loop, an invalid proposal or `Turns` without a
  finish), `cancelled`, `abandoned`, or `rejected` when the root refused to
  start it. The lead's model sees that row and can choose again. A child that
  stays open, for example at a tool call whose outcome is unknown, keeps the
  lead waiting at that call, as an unknown adapter outcome does: nothing is
  sent again and the lead's model is not asked again. The child's run is in
  the store; `runtime.InspectExecution` shows it and what it waits for, and
  the [`host`](host.md) `status` command names it after the lead and the tool:

  ```text
  lead/1 open waiting for sub-agent research
  lead/1 > research open waiting for adapter define
    dictionary define: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again (in lead/1 > research)
  ```
- **The resource root.** The store must be a composition with a resource root
  for the lead. `Application.Root` derives it from the lead's artifact: every
  template the lead may start, at any depth, in `Templates`, and in
  `Capabilities` every capability the lead and those templates use (a child
  that needs an unlisted one is `rejected`). You choose the `Limits`, which
  bound what the lead may start: `MaxInvocations` and `MaxCreatedRuns` count
  children, `MaxEffects` counts every model and tool call under the root, and
  `MaxDepth` how deep children may nest.

  ```go
  app := author.Application{"lead": {Artifact: artifact, Inputs: inputs}}
  p, err := app.Provision()
  root, err := app.Root("lead", runtime.ResourceLimits{MaxInvocations: 3, MaxCreatedRuns: 3, MaxDepth: 1, MaxEffects: 20, MaxInFlight: 1})
  p.Composition.Roots = []runtime.ResourceRoot{root}
  ```
- **Separate models.** Each agent's model and tools go to the adapters
  registered for their capabilities. Give the child its own `ModelCapability`
  when its model should differ from the lead's, as `alantest.Model` scripts
  must.
- **No approval in the child.** A template has no operator port, so
  `ToolLoopAgent` refuses a tool with `Approval`. A tool in the lead may still
  need approval, including an agent tool.
- **Restarts.** `alantest.CheckRestarts` covers the lead and its children: runs
  created at run time are matched between its two stores by program and
  projection, since their IDs differ from store to store.

## Releasing an unknown call

A store created with `Provision.UnknownRelease` (format 146, or 148 with
assets; 47 or 49 before v0.5) lets an operator continue a run past one adapter call whose outcome is
unknown. The call is never resent, and no result is invented: the Await
receives `valid=false` with the disposition `released_unknown`, and the tool
loop appends that text, so the model sees on its next turn that the call's
outcome is unknown.

```go
owner, err := runtime.Open(ctx, path, runtime.DefaultLimits())
// ...
bases, err := owner.UnknownBases(ctx) // gated calls with no result
// Decide, outside ALAN, that the run may go on without knowing the outcome.
release, err := owner.ReleaseUnknown(ctx, bases[0], "search timed out; the query has no side effects")
```

- **Only a later owner can release.** The owner that gated the call may still
  be sending it, even after its transport ended. `ReleaseUnknown` returns
  `ErrReleaseRefused` with `gate_owner_current` until the store has been closed
  and opened again. The epoch that counts is the one of the owner that gated
  the call, not the one that authorized it.
- **The basis is rechecked.** If a result arrived after `UnknownBases` read the
  basis, the release returns `ErrStale` and the run consumes the real result.
  The run must be waiting at that call's Await (`not_awaiting` otherwise), and
  its subject must still be current and open.
- **A late result is kept, not used.** A result recorded after the release is
  retained and marked late in `Inspection.Releases`, and the run never consumes
  it.
- **The fence.** Later in the same run, a call identical to the released one
  (same capability, obligation and arguments) is refused before any send with
  the disposition `unresolved_duplicate`, which the model also sees.
- **Deadlines.** A loop with a `Timeout` or `ModelTimeout` runs in a store that
  allows releases (format 170 or 172). Once such a wait has timed out, or is
  due to, a release of its call is refused with the reason `timed_out`.
- Replay and Inspect check every release against its gate. Repeating a
  committed release with the same basis and reason returns the original
  release.

The contract is research's [Phase 4E](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase4e/00-contract.md).
The port is described in [docs/research-ports/unknown-release.md](research-ports/unknown-release.md).

## Settling a send between two stores

A release only lets the run go on without knowing. When the unknown call sent
a message into another ALAN store B, under the call's external key, B knows
the answer, and the sender can adopt B's statement instead of releasing.

Create B first. A then names B as the only store that can settle the calls of
its capability `mailer`:

```go
p.PeerSettlement = true
p.PeerRoutes = map[string]runtime.PeerRoute{
	"mailer": {Namespace: b.Namespace(), Subject: "bob", Obligation: "mail"},
}
```

A's adapter delivers with the call's key and attempt:

```go
func (m mailer) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	result, err := m.b.AdmitInput(ctx, runtime.Input{
		TransportID: p.Request.Key,
		LogicalID:   p.Request.Key,
		Target:      "bob",
		Obligation:  "mail",
		Payload:     p.Request.Payload,
		Attempt:     effects.Attempt(ctx),
	})
	// ...
}
```

When the reply is lost, a later owner of A settles the call:

```go
// At B: answer for the key. If B holds nothing under it, fence it first, in
// the same transaction, so that the message can never arrive later.
statement, err := b.FenceStatement(ctx, key) // admitted, refused or fenced

// At A, as a later owner:
adoption, err := a.AdoptStatement(ctx, basis, statement)
```

- **`admitted`** becomes the call's validated result. Its fields are the
  payload B admitted, so the effect's output schema must describe that
  payload. **`refused`** and **`fenced`** become a known not-applied result
  (`valid=false`, disposition `peer_not_applied`). The program decides what to
  do next; a retry, even a byte-identical one, is a new send, which a release
  would refuse.
- **Only a statement about exactly this call settles it.** A checks the key,
  the issuer, subject and obligation against its route, the attempt against
  the one it dispatched, and the payload against the output schema. A
  statement that fails is refused with `ErrAdoptionRefused`, which also
  matches `fs.ErrInvalid`, and nothing is recorded. A capability without a
  route can never be settled this way.
- **B never answers "absent".** A message still in flight could land after
  that answer. A fenced key refuses every later `AdmitInput` with
  `ErrInputFenced`.
- **The first adopted statement wins.** A different statement later returns
  `ErrAdoptionConflict` and is kept (at most 16 per call). The call is then
  *contested*, as it is when a late result contradicts the adoption.
  `Inspection.PeerAdoptions` and `ReplayReport.Contested` show it. ALAN never
  resolves a contest: it means that some evidence was wrong, and a person has
  to look.
- **Same gate as a release.** Only a later owner can adopt, and the call must
  be awaited with no result. A call is released or adopted, never both. A
  result that arrives after an adoption is kept and never used.
- **Release is a separate option.** `PeerSettlement` does not enable
  `ReleaseUnknown`. Set `UnknownRelease` too if an operator must be able to
  give up on a peer.
- **One direction only.** A store with a route to B refuses to answer for B's
  own calls: `FenceInput` and `FenceStatement` return `ErrFenceRefused` for a
  key in B's namespace. If B must also settle calls it sends to A, that needs
  a protocol ALAN does not have yet. Ordinary messages from B to A still work.
- **Assumptions.** The caller vouches that the statement really came from B,
  for example by calling B in the same process or over an authenticated
  channel. B tells the truth and is never restored from an older backup: a
  restored B can fence a key it had already admitted. ALAN cannot check
  either. Fences and adoptions are kept for the life of their stores.

B needs a store in formats 136–173 (the default since v0.5) to record the
attempt; an older B refuses one with `ErrVersion`, and its admissions cannot be
adopted by statement. Stores created with `PeerSettlement` by v0.3 or v0.4
(formats 51–54) keep working as they were: they adopt an answer with
`Store.AdoptPeerAnswer`, which checks only the key and the payload, they can
also release, and they refuse `AdoptStatement` with `ErrVersion`.

The protocol is alan-protocol 0.1.0; the contract behind it is research's Phase
4I, and the port is described in
[docs/research-ports/peer-settlement.md](research-ports/peer-settlement.md).
