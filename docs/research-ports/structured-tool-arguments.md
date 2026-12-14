# List arguments in a tool loop, and worst-case list sizing

The runtime ports alan-research Phase 4L (ALN-96) as ALN-98, and fixes the
defect it found as ALN-97. The source is ALAN Research
`a0478b6272a6a5fa18091ea70a9941a5aee4e2d7` (branch
`claude/project-thread-ps0wtx`, research PR #118), based on runtime main
`549828d`. The contract is research's
[Phase 4L](https://github.com/Bourne-Intelligence-Group/alan-research/blob/a0478b6272a6a5fa18091ea70a9941a5aee4e2d7/docs/foundational/phase4l/00-contract.md)
and the witnesses are
[`research/structuredtools`](https://github.com/Bourne-Intelligence-Group/alan-research/blob/a0478b6272a6a5fa18091ea70a9941a5aee4e2d7/research/structuredtools/structuredtools_test.go).

## Runtime behavior

- **ALN-97, every tool loop.** A list's byte bound counts the canonical
  encoding of each row, with HTML escaping, so a model reply full of `<` costs
  six bytes a byte. When an `Append` passed the item bound but not the byte
  bound, the step failed and the run stayed open, with every later `Run`
  failing at the same step (research S5 and S7). `schema.WorstListBytes`
  computes `2 + n·w + (n − 1)` for `n` worst rows of width `w`, and
  `author.ToolLoop` refuses a `TranscriptBytes` below it for `2 × Turns` rows,
  naming the required value. 0 selects it.
- **ALN-98, list arguments.** A `Tool.Input` field may be a list of flat
  records. The proposal carries it, the runtime validates the reply against
  every bound, and the tool receives it unchanged. Two tools sharing a list
  argument must declare it identically, element included. For each list
  argument the loop keeps `history_<name>` (the element plus `turn`,
  `Turns × MaxItems` rows, worst-case bytes), appends each proposed element
  after the proposal row, sends every history to the model, and outputs it.
  This is research design D2.
- **Adapters.** `adapters/anthropic` and `adapters/openai` declare a list
  output field as an array of closed objects and decode the reply's arrays,
  refusing extra, missing or null keys and nested lists. Item and byte bounds
  are not sent; the runtime checks them. A request with a scalar output
  produces the same wire bytes as before, pinned by the existing tests.

## Differences from the research witness

- The history is named `history_<name>`, not `arg_<name>`: the generated
  program already binds proposal arguments to `arg_<name>` variables.
- The witness hand-built one loop with one tool. The port adds list support to
  `author.ToolLoop` generally, so the transcript row holds only scalar
  arguments, and a turn that calls another tool still copies whatever list the
  model sent into the history.
- The research sizing rule's first draft left out the 2 bracket bytes; the
  research PR corrects it, and `schema.WorstListBytes` is tested exactly (one
  byte less overflows with rows that reach the worst width).

## Regression cases

| Research | Runtime test |
| --- | --- |
| S1, S2, S4 | `author.TestToolLoopListArgumentReachesToolAndModel` (with `alantest.CheckRestarts`) |
| S3 | `author.TestToolLoopOverlongListFailsTheRun` |
| S5, S6 | `author.TestToolLoopWorstCaseHistoryCannotStrand`, `schema.TestWorstListBytesIsExactForWorstRows` |
| S7 | `author.TestToolLoopRefusesUndersizedTranscript`, `author.TestToolLoopWorstCaseTranscriptCannotStrand` |
| adapters | `author.TestToolLoopListThroughMessagesAdapter`, `TestListOutputSchemaAndDecode` in both model adapters |

No store format changes. Artifacts compiled before keep their declarations.
