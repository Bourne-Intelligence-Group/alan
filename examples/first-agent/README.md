# First agent

The program built in [Your first durable agent](../../docs/first-agent.md): a
support agent in which a model looks up an order and may refund it. The refund
appends a line to `STORE.refunds`, a real side effect outside the store.

```sh
work=$(mktemp -d)
go build -o "$work/first-agent" ./examples/first-agent
"$work/first-agent" init   "$work/agent.sqlite" "My order A-17 arrived broken. Can I get a refund?"
"$work/first-agent" run    "$work/agent.sqlite" --offline
"$work/first-agent" status "$work/agent.sqlite"
"$work/first-agent" replay "$work/agent.sqlite"
```

`--offline` answers with a scripted model. With `ANTHROPIC_API_KEY` set, pass
`--model MODEL_ID` to `run` instead to use Claude, or with `OPENAI_API_KEY` set,
`--provider openai --model MODEL_ID` to use OpenAI. `go test ./examples/first-agent`
restarts the agent after every committed step and checks that the tutorial
matches this program.
