# A research agent that chooses its own tools

Claude answers a question from a small document collection. On each turn it
proposes one tool, `search`, `read` or `note`, or it finishes with an answer.
The program is built with [`author.ToolLoop`](../../docs/tool-loop.md). It checks
every proposal and requests only a declared tool, with that tool's declared
arguments. The task, documents, transcript and every call live in SQLite, so any
process can be killed and a new one continues.

`search` and `read` work on the documents retained at `init`. `note` appends a
line to `STORE.notes`, a real side effect outside the store.

## Run it offline

Start the loopback Claude fixture in one terminal. It proposes a fixed tool for
each turn and never sees the store.

```sh
python3 examples/research-agent/testdata/messages.py
```

In a second terminal, run each command as its own process:

```sh
work=$(mktemp -d)
go build -o "$work/research-agent" ./examples/research-agent
"$work/research-agent" init   "$work/agent.sqlite" examples/research-agent/testdata/case.json
"$work/research-agent" run    "$work/agent.sqlite"
"$work/research-agent" status "$work/agent.sqlite"
"$work/research-agent" replay "$work/agent.sqlite"
```

`status` prints the transcript and the answer:

```text
status: succeeded
  turn 0 proposal search reading room reopens
  turn 0 result   search hours: The reading room reopens on Monday 4 January 2027 at 9:00.
  turn 1 proposal read   access
  turn 1 result   read   Access update The wheelchair ramp at the main entrance reopened on 15 December 2026. The side door remains staff only.
  turn 2 proposal note   Reopens Mon 4 Jan 2027 at 9:00. Main-entrance ramp open since 15 Dec.
  turn 2 result   note   saved
  turn 3 proposal finish The reading room reopens on Monday 4 January 2027 at 9:00. ...
answer: The reading room reopens on Monday 4 January 2027 at 9:00. ...
```

`replay` checks all 48 commits offline and makes no calls.

### Watch the run

Add `--events text` (or `--events json`) before the store to see each step and
call as it happens. Events go to stderr, so `run`'s own output is unchanged.
On a fresh store, showing only the calls (times removed):

```sh
"$work/research-agent" run --events text "$work/agent.sqlite" 2>&1 >/dev/null | grep call.finished
```

```text
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,3,0]" transport=adapter capability=model duration=6.822264ms disposition=validated input_tokens=40 output_tokens=20
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,11,0]" transport=adapter capability=corpus duration=6.507713ms disposition=validated
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,17,0]" transport=adapter capability=model duration=7.121244ms disposition=validated input_tokens=40 output_tokens=20
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,24,0]" transport=adapter capability=corpus duration=7.376766ms disposition=validated
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,30,0]" transport=adapter capability=model duration=8.898306ms disposition=validated input_tokens=40 output_tokens=20
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,36,0]" transport=adapter capability=notebook duration=6.311971ms disposition=validated
msg=call.finished subject=researcher generation=1 operation="[\"researcher\",1,42,0]" transport=adapter capability=model duration=9.508218ms disposition=validated input_tokens=40 output_tokens=20
```

The token counts come from the loopback fixture. The full stream also has
`run.started`, `call.started`, one `step.committed` per commit and
`run.finished steps=48 dispatches=7 quiescent=true`. [Watching a run](../../docs/observability.md)

## Use Claude

Edit a copy of `testdata/case.json` with your task and documents, initialize a
new store, and run with your key:

```sh
export ANTHROPIC_API_KEY=...
"$work/research-agent" init "$work/live.sqlite" my-case.json
"$work/research-agent" run  "$work/live.sqlite" --live --model claude-sonnet-5-5
```

To use OpenAI instead, set `OPENAI_API_KEY` and add `--provider openai` with an
OpenAI model ID. The loopback fixture speaks only the Claude protocol, so
`--provider openai` needs `--live`.

The model sees the instructions in `main.go`, the task and the transcript. Its
reply must name one declared tool or `finish`. Anything else is
`schema_invalid`, and the run fails before any tool is called. The agent has at
most six turns.

## What happens when a process dies

| When the process dies | What the next `run` does |
| --- | --- |
| Between commits | Continues from the last commit. Calls already made are not made again. |
| After a tool request is committed, before it is sent | Sends it once. |
| While a call is in flight (model or tool) | Nothing more. The call may or may not have happened, so it stays unresolved and is never sent again. `status` reports `unresolved: <effect> call ...`, and the loop cannot continue. |

The third row applies to the model call too: if the process is killed while
Claude is answering, or the fixture is not running, that turn stays unresolved.
Asking the model again would usually be harmless, but it would be a second paid
call, and ALAN does not resend paid calls automatically. Continuing a tool loop
after an unresolved call is open work.

The integration tests run each case as separate processes:
`TestResearchAgentProcesses`, `TestResearchAgentKilledDuringModelCall` (SIGKILL
while the model is answering) and `TestResearchAgentDiesAfterNoteWrite` (the note
is written, its result is not).

```sh
go test -tags integration ./examples/research-agent
```
