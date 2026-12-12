# Client API

Each provider keeps its native request and response format. Paths are relative to `PUBLIC_URL`:

| Client            | Base URL                                   |
| ----------------- | ------------------------------------------ |
| Codex             | `/providers/codex/codex/backend-api/codex` |
| OpenAI compatible | `/providers/codex/codex/v1`                |
| Claude Code       | `/providers/claude/claude`                 |

A custom provider uses `/providers/custom/<connection-id>/v1`. Its **Manage → Setup** tab shows the full URL.

Authenticate with `Authorization: Bearer <client key>` or `x-api-key: <client key>`. **Manage → Setup** on each connection shows the full URLs and a client snippet.

![Codex Manage dialog on the Setup tab with the base URL and config.toml snippet](screenshots/codex-setup.png)

## Endpoints and transports

| Provider | Endpoints                             | Transports                                   |
| -------- | ------------------------------------- | -------------------------------------------- |
| Codex    | Responses, compact                    | HTTP, SSE, WebSockets end to end             |
| Claude   | Messages, count_tokens                | HTTP, SSE                                    |
| Custom   | Responses or Chat Completions, models | HTTP, SSE; Responses WebSockets when enabled |

Codex WebSockets need `supports_websockets = true` in the Codex provider config. For custom Responses connections, first enable **Advanced settings → WebSockets** after confirming that the upstream supports the transport. The Setup snippet then includes the correct flag. Custom Chat Completions connections use HTTP/SSE.

A custom provider serves one API, Responses or Chat Completions, plus `/models`. Request and response bodies pass through unchanged, so there is no format translation and no retry on another key. Query strings and client headers other than `Accept` are not forwarded. A request that repeats its `model` or `stream` field, or spells one with capitals, is rejected. See [adding a custom provider](accounts-and-keys.md#adding-a-custom-provider).

A custom Responses WebSocket connects to the upstream's `/responses` with one upstream key and stays on that key. It accepts `response.create` and `response.append` and passes tool calls, incremental input and upstream events through unchanged. A message that leaves out its model gets the model of the turn before it. One turn runs at a time, so wait for its final event before sending the next. Each turn counts against the daily cap and is recorded with its own token usage. That includes the warm-up message Codex sends when it opens a session. A message over the key's request size limit, as it was when the socket opened, closes the socket. When the client disconnects, the upstream socket closes too, and nothing is retried on another key or over HTTP. After a change to the connection's base URL, reconnect. `OpenAI-Beta` and `User-Agent` are the only client headers forwarded on the handshake.

Every WebSocket turn rechecks the key, model, daily cap, account access, routing and subscription policy. If a key edit or routing change excludes the socket's pinned account, further turns are rejected. Reconnect to select an account under the updated policy.

Use Claude Code for Claude subscription traffic. Current Claude model IDs work through the proxy; some legacy IDs in the SDK catalog fail or are remapped by the client. See [verification](verification.md) for the tested list.

## Compression

Provider requests accept gzip and zstd bodies. The body has to fit the key's request size limit both as sent and after decompression. The limit is 50 MiB unless the key sets [its own](accounts-and-keys.md#api-keys). A larger body returns 413 with the limit in the message. So does a turn on a Codex WebSocket whose message is larger once decoded. HTTP responses negotiate gzip or zstd through `Accept-Encoding`, including SSE with per-event flushing. Codex WebSockets negotiate permessage-deflate.

Upstream, large Codex HTTP requests are sent with zstd and large Claude Messages requests with gzip. Claude Code only compresses requests sent to Anthropic's own hostname, so with a custom base URL it sends plain JSON to the proxy and the proxy compresses the provider hop.

## Request policy

Before dispatch, the service checks the key's providers, accounts, models, expiry, pause state and daily cap. The SDK selector limits every retry to the permitted provider and accounts, so a key can never borrow credentials from another provider or a larger account pool. A custom provider rotates through its active upstream keys, or only those the client key allows, and rejects models outside its list and request modes it has turned off before calling the upstream. Daily caps reserve requests atomically.

Raw CLIProxyAPI inference and management endpoints are blocked. SDK management calls run inside the process. The only management routes exposed are the scoped [T3 Code usage hub](accounts-and-keys.md#t3-code-usage-hub) endpoints.
