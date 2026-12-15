# Structured tool results in a tool loop

The runtime ports alan-research Phase 4M (ALN-102) as ALN-103. The source is
ALAN Research `f35abf9f` (branch `claude/project-thread-ps0wtx`, research PR
#120), based on runtime main `69091c19`. The contract is research's
[Phase 4M](https://github.com/Bourne-Intelligence-Group/alan-research/blob/f35abf9f/docs/foundational/phase4m/00-contract.md)
and the witnesses are
[`research/structuredresults`](https://github.com/Bourne-Intelligence-Group/alan-research/blob/f35abf9f/research/structuredresults/structuredresults_test.go).

## Runtime behavior

- **Results beside `text`.** A `Tool.Output` may hold scalar fields and lists
  of flat records beside the string `text`. `author.ToolLoop` awaits every
  output field. Scalars become columns of the transcript row and lists are
  copied into `result_<name>` histories (the element plus `turn`,
  `Turns × MaxItems` rows, worst-case bytes), which the model receives and the
  definition outputs.
- **Design R.** Phase 4M's counterexample M2 shows that a naive construction
  shows the model stale data: result variables keep the previous call's
  values, so a later row of another tool, and the next proposal row, carry
  them, and a list is copied into its history again. The loop therefore resets
  every result variable to its typed default at the start of each turn and
  copies a list only in the branch of the tool that returned it.
- **Declarations.** A result name may not equal an argument name or a name the
  loop reserves. Tools sharing a result name must declare it identically. A
  string result with an enum gets a column without the enum, because the
  default `""` is not one of its values. `ToolLoopTranscriptBytes` counts the
  result columns.
- **MCP.** `mcp.DeclareOptions.StructuredOutput` declares a tool's
  `outputSchema` properties as result fields, and the adapter fills them from
  `structuredContent`. An optional property that is absent gets its default; a
  missing required property or a value of the wrong type is left out, so the
  runtime records `schema_invalid`. `mcp.New` and `Prepare` now accept outputs
  with fields beside `text`.

## Differences from the research witness

- The witness hand-built one loop with two tools. The port adds result fields
  to `author.ToolLoop` generally; result variables are named `out_<name>` in
  the generated program.
- The runtime has no test of the naive construction (M2): the loop cannot be
  built without the reset. `TestToolLoopStructuredResultReachesModel` checks
  the reset's effect (M3) and fails when the reset steps are removed.
- M7 (an undersized result history strands the loop) cannot arise through
  `ToolLoop`, which always sizes a history for the worst case and refuses a
  loop whose history would pass the list limits
  (`TestToolLoopRejectsAmbiguousDeclarations`).

## Regression cases

| Research | Runtime test |
| --- | --- |
| M1, M3, M5 | `author.TestToolLoopStructuredResultReachesModel` (with `alantest.CheckRestarts`) |
| M4 | `author.TestToolLoopInvalidResultsCarryDefaults` |
| M6 | `author.TestToolLoopWorstCaseResultsCannotStrand` |
| declarations | `author.TestToolLoopResultDeclaration`, refusal cases in `author.TestToolLoopRejectsAmbiguousDeclarations` |
| adapters | `author.TestToolLoopResultsThroughMessagesAdapter`; `mcp.TestDeclareStructuredOutput`, `mcp.TestDecodeStructuredResult`, `mcp.TestStructuredResultsThroughToolLoop` |

No store format changes. Artifacts compiled before keep their declarations.
