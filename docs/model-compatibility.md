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

### OpenAI Responses (`adapters/openai`)

| Server | Version and model | Endpoint and auth | Classification | Evidence and deviations |
| --- | --- | --- | --- | --- |
| OpenAI (official) | not yet run | `https://api.openai.com/v1/responses`, `Authorization: Bearer` | Fixture verified (live run pending) | Reference protocol. A live run is pending the owner's authorization of paid calls. |
| Ollama | 0.40.22, `qwen3.5:9b` (9.7B, Q4_K_M) and `gemma4:e4b` (8.0B, Q4_K_M), thinking on by default | `http://localhost:11434/v1/responses`, no key | **Partially compatible** | Live run 2026-12-15 (alan `b47ac68`): qwen 2 of 4 (text, tool-loop turn), gemma 2 of 4 (structured, tool-loop turn). The strict `text.format` schema is not reliably enforced: gemma answered the text case with the bare word `ready`. When qwen spent all 1024 output tokens on hidden reasoning, the server returned `status: completed` with an empty `output_text` and `incomplete_details: null`, so ALAN reports `schema_invalid`, not `incomplete`. Both list failures were 64-byte bounds in the first version of the list case, not protocol faults (the case was loosened afterwards and not rerun live). `store: false` and `truncation: "disabled"` were accepted with HTTP 200, although the documentation lists `truncation` as unsupported. No request-id header. |
| vLLM | docs at v0.35.0 | `/v1/responses`, optional `--api-key` bearer | Documented, unverified | Path documented; whether `text.format` strict schemas are enforced on this path is not stated on the serving page. |
| LM Studio | 0.3.29 or later | `/v1/responses` | Documented, unverified | Path documented; `text.format` not mentioned. |
| OpenRouter | as of 2026-11-05 | `https://openrouter.ai/api/v1/responses`, bearer | Documented, unverified | Stateless; rejects `store: true` (ALAN sends `false`). Structured output on this path not mentioned. Upstream model and routing vary per request. |
| Azure OpenAI | v1 API | `https://<resource>.openai.azure.com/openai/v1/responses`, `APIKeyHeader: "api-key"` or Entra bearer | Documented, unverified | `text.format` structured output documented. No `api-version` query is needed, which matters because the adapters refuse endpoint URLs with a query. |
| Other gateways | | | Unknown | Run `TestLiveConformance`. |

### Anthropic Messages (`adapters/anthropic`)

| Server | Version and model | Endpoint and auth | Classification | Evidence and deviations |
| --- | --- | --- | --- | --- |
| Anthropic (official) | not yet run | `https://api.anthropic.com/v1/messages`, `x-api-key` | Fixture verified (live run pending) | Reference protocol. A live run is pending the owner's authorization of paid calls. |
| Ollama | 0.40.22, `qwen3.5:9b` and `gemma4:e4b` | `http://localhost:11434/v1/messages`, no key | **Incompatible** | Live run 2026-12-15: 0 of 8. Every reply was prose with `stop_reason: end_turn` (for example `color: Blue\ncount: 12...`), never JSON: the server does not apply `output_config.format`, which its documentation confirms by listing only `output_config.effort`. Structured output is required by ALAN, so no model can pass on this server version. |
| vLLM | docs at v0.35.0 | `/v1/messages` | Documented, unverified | Path documented; `output_config.format` not mentioned. |
| LM Studio | | `/v1/messages`, `x-api-key` or bearer | Unknown | Path documented; structured output not mentioned, so the required feature is unknown. |
| OpenRouter | as of 2026-10-28 | `https://openrouter.ai/api/v1/messages` | Documented, unverified | Request schema includes `output_config.format` (json_schema). Which header carries the key was not visible in the documentation read. |
| Azure OpenAI | | | Unknown | No Messages endpoint documented in the pages read. |
| Other gateways | | | Unknown | Run `TestLiveConformance`. |

Every row is also fixture-verified for its protocol: `go test ./adapters/openai ./adapters/anthropic` checks the adapter against replies in that protocol's shape.

## What the live runs showed about ALAN itself

- **Bounds are not sent.** The adapters declare types, enums and closed objects to the server but not `maxLength` or `maxItems`; bounds are checked on the reply. A model that writes more than a field allows fails `schema_invalid` without having been told the limit. Sending the bounds would change the wire bytes of retained requests and is left for a separate decision.
- **No repair.** A server that reports `completed` with no answer, or ignores the output schema, gets `schema_invalid` or `protocol_invalid`. The adapters do not retry, reinterpret or extract JSON from prose, by design.
- **Thinking models need output-token headroom.** `MaxOutputTokens` covers hidden reasoning on both protocols; 1024 was not enough for qwen3.5:9b on two cases.
- **Request identifiers.** Ollama sends no request-id header, so `Candidate.RequestID` stays empty; response IDs, usage and the returned model were present on every call.


## Sources

Documentation was read on 2026-12-15 through a fetching tool; where the tool served a stored copy, its retrieval date is given. Read these again before relying on a row: they change often.

- Ollama OpenAI compatibility, `/v1/responses` "Added in Ollama v0.13.3", non-stateful only, `truncation` listed as not supported: <https://docs.ollama.com/api/openai-compatibility> (copy of 2026-10-27). Version history: <https://github.com/ollama/ollama/issues/13595>.
- Ollama Anthropic compatibility, `/v1/messages`, local server does not validate keys, `output_config` lists only `effort`: <https://docs.ollama.com/api/anthropic-compatibility>.
- vLLM online serving, lists `/v1/responses` and `/v1/messages` (stable docs dated 2026-12-01, examples at v0.35.0): <https://docs.vllm.ai/en/stable/serving/online_serving/>. Structured outputs: <https://docs.vllm.ai/en/stable/features/structured_outputs/>.
- LM Studio `/v1/responses` since 0.3.29: <https://www.lmstudio.ai/blog/lmstudio-v0.3.29>. Anthropic compatibility (`/v1/messages`, `x-api-key` or bearer when authentication is on): <https://lmstudio.ai/docs/developer/anthropic-compat>.
- OpenRouter Responses (`https://openrouter.ai/api/v1/responses`, stateless, `store: true` rejected with 400, bearer key): <https://openrouter.ai/docs/api/reference/responses/overview.md> (copy of 2026-11-05). Messages (`https://openrouter.ai/api/v1/messages`, `output_config.format` json_schema in the request schema): <https://www.openrouter.ai/docs/api/api-reference/anthropic-messages/create-a-message.md> (copy of 2026-10-28).
- Azure OpenAI v1 Responses (`https://<resource>.openai.azure.com/openai/v1/responses`, no `api-version` query, `api-key` header or Entra bearer token, structured output in `text.format`): <https://learn.microsoft.com/en-us/azure/foundry/openai/how-to/responses> (copy of 2026-12-12).
