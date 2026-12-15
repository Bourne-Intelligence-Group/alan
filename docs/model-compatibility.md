# Model server compatibility matrix

Matrix version 1, 2026-12-15, alan branch `claude/project-thread-3gf15r` (adapter protocols `openai/responses/v1` and `anthropic/messages/v1`, `anthropic-version: 2026-10-21`).

This matrix answers one question per server and protocol: does the server handle the subset of the protocol that ALAN's adapters send and read? That subset is described in [`adapters/internal/conformance`](../adapters/internal/conformance/conformance.go): one nonstreaming request with system instructions, one user turn (possibly a JSON record carrying a tool loop's transcript) and a strict JSON-schema output with string, integer, boolean, enum and list fields; a terminal status; refusal and incompleteness. ALAN does not use native tool calls, streaming, server-side conversation state (`previous_response_id`, `store`), prompt caching or retries, so a server is not marked down for lacking them.

A row describes one server version and one model on one date. It is not a claim that the server implements the whole protocol, and advertising a `/v1/responses` or `/v1/messages` path establishes nothing by itself. Speaking the OpenAI protocol says nothing about the Anthropic one.

## Classifications

- **Live verified**: all four required cases validated against the named server version and model, by `TestLiveConformance`, on the date shown.
- **Fixture verified**: the adapters' behavior was checked against fixture replies in that protocol's shape. Every row inherits this for its protocol; it says nothing about the server.
- **Documented, unverified**: the server's own documentation says it serves the path. Not run.
- **Partially compatible**: a live run validated some required cases and failed others, as recorded.
- **Incompatible**: a live run, or the server's documentation, shows a required feature is refused.
- **Unknown**: neither documentation nor a run settles it.

## Matrix

LIVE_RESULTS_PENDING

## Sources

Documentation was read on 2026-12-15 through a fetching tool; where the tool served a stored copy, its retrieval date is given. Read these again before relying on a row: they change often.

- Ollama OpenAI compatibility, `/v1/responses` "Added in Ollama v0.13.3", non-stateful only, `truncation` listed as not supported: <https://docs.ollama.com/api/openai-compatibility> (copy of 2026-10-27). Version history: <https://github.com/ollama/ollama/issues/13595>.
- Ollama Anthropic compatibility, `/v1/messages`, local server does not validate keys, `output_config` lists only `effort`: <https://docs.ollama.com/api/anthropic-compatibility>.
- vLLM online serving, lists `/v1/responses` and `/v1/messages` (stable docs dated 2026-12-01, examples at v0.35.0): <https://docs.vllm.ai/en/stable/serving/online_serving/>. Structured outputs: <https://docs.vllm.ai/en/stable/features/structured_outputs/>.
- LM Studio `/v1/responses` since 0.3.29: <https://www.lmstudio.ai/blog/lmstudio-v0.3.29>. Anthropic compatibility (`/v1/messages`, `x-api-key` or bearer when authentication is on): <https://lmstudio.ai/docs/developer/anthropic-compat>.
- OpenRouter Responses (`https://openrouter.ai/api/v1/responses`, stateless, `store: true` rejected with 400, bearer key): <https://openrouter.ai/docs/api/reference/responses/overview.md> (copy of 2026-11-05). Messages (`https://openrouter.ai/api/v1/messages`, `output_config.format` json_schema in the request schema): <https://www.openrouter.ai/docs/api/api-reference/anthropic-messages/create-a-message.md> (copy of 2026-10-28).
- Azure OpenAI v1 Responses (`https://<resource>.openai.azure.com/openai/v1/responses`, no `api-version` query, `api-key` header or Entra bearer token, structured output in `text.format`): <https://learn.microsoft.com/en-us/azure/foundry/openai/how-to/responses> (copy of 2026-12-12).
