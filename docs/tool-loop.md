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
    TaskBytes: 256, AnswerBytes: 256, TextBytes: 256, TranscriptBytes: 8192,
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
sends the task and the transcript as JSON in the user turn and the tool names as
an enum in the output schema.

## What each turn does

1. Request a proposal from effect `propose`. Its record has `tool` (an enum of
   the declared tools and `finish`), `text`, and one field for each tool
   argument. Two tools that share an argument name must declare it identically.
2. If the proposal is invalid (malformed, refused, over a bound or outside the
   enum), fail the run. No tool intent exists yet.
3. Append the proposal to the transcript. On `finish`, set `answer` to its
   `text` and succeed.
4. Compare `tool` with each declared name and request only the matching tool,
   with exactly its declared arguments.
5. Append the result. A tool's `text` is appended when valid. Otherwise its
   disposition is appended, such as `rejected` or `grant_denied` when the store
   holds no grant for that tool. The model sees it on the next turn.

After `Turns` turns without `finish`, the run fails. Each turn makes one model
request and at most one tool request.

## Limits

- **An unknown tool outcome stops the loop.** If a tool's result is missing after
  dispatch, the run stays open at that tool's result. A new owner neither resends
  it nor asks the model again, and the program cannot tell the model about it.
  The existing [continuation slot](continuations.md) admits only a one-effect
  successor, so it cannot continue a tool loop. Continuing past an unknown tool
  outcome is open research. The same holds for the model call itself: a model
  request that may have been sent and has no result stays unresolved and stops
  the loop.
- **A refused connection is known, not unknown.** Since v0.2.0 the Claude and
  OpenAI adapters report `connect_failed` when the dial to the endpoint (or to
  the proxy) never connected, because then no request byte left the host. The
  loop fails that turn with a retained result instead of stranding, and the
  application can start a new run. A TLS failure, a failed proxy `CONNECT`, a
  reset after connecting or any timeout after connecting stays unknown.
- The model is untrusted and the adapters are trusted deployment code. A tool
  adapter that ignores its declared input is outside these guarantees.
- Tool arguments and results are scalar. The transcript is bounded by `2 × Turns`
  rows and `TranscriptBytes`.
- Tests stop the owner between commits at every step boundary of a three-turn
  run and resume it in a new owner. Process kills during dispatch are covered by
  the runtime's general crash tests, not by tool-loop-specific ones.
