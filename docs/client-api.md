# Client API

## Per-key base URL

**API keys → select a key → Setup** shows its stable URL: `/keys/<key-id>/v1`. Use that key's secret value in `Authorization: Bearer` or `x-api-key`; a different valid key cannot use the URL. The public key metadata also includes this relative path as `baseUrl`.

`GET /keys/<key-id>/v1/models` merges and sorts exact model IDs from the key's permitted, enabled connections with active permitted accounts. Duplicate IDs appear once; routing never removes provider prefixes or rewrites model IDs. Discovery does not consume daily request allowance or change last-used time, including on connection-specific URLs.

Requests use only connections serving the exact model and wire API, including the requested streaming mode. When several qualify, the service compares active requests divided by the connector's relative capacity and rotates equal-load candidates. In-flight load includes direct connection requests and is held through the response or stream. A connector's concurrent limit applies to both URL types. Daily request caps are shared across both URL types. A route that fails its final local authorization can be skipped before dispatch without a second request count; there are no cross-connection retries after dispatch.

Native routes are available under the same key: `/keys/<key-id>/v1/messages`, `/keys/<key-id>/v1/messages/count_tokens`, and `/keys/<key-id>/backend-api/codex/...`. Claude clients that append `/v1/messages` use `/keys/<key-id>` as their base. Codex clients may use `/keys/<key-id>/backend-api/codex`.

On compatible custom connections, stateful key-scoped HTTP requests with `previous_response_id` or `conversation` use the original connection and upstream account. Affinity references are isolated by client key and retained for 30 days. Unknown or expired references, revoked account grants, changed upstream URLs or replaced credentials return 409 rather than moving the conversation. If different upstream routes return the same reference ID, it is marked ambiguous and continuation returns 409. Only hashed reference IDs and routing metadata are stored. The observer reads bounded response headers/events; if an identifier is not captured, continuation fails closed. Keys with strict budgets still reject server-side history because its input cannot be bounded from the new request alone.

When several compatible connectors qualify for a key-scoped WebSocket, selection waits for a first `response.create` frame containing a model and pins the connector for that client socket. Custom Responses connectors must explicitly enable WebSockets. Every strict-budget turn gets its own durable reservation, UTC accounting period and upstream connection, while the client socket stays open. Native Codex and custom Responses both support self-contained text `response.create` turns; `response.append`, server-side history, tools and multimedia remain unsupported with strict budgets. Actual usage settles the reservation; a disconnect without final usage retains an unknown reserve. An exhausted budget produces a WebSocket `error` event with status 429 and the same quota fields as HTTP. If a budget is enabled on an existing unbudgeted socket, reconnect before the next turn.

Custom upstream rate limits and transport/availability failures trigger an account-and-model cooldown. Numeric or HTTP-date `Retry-After` values are honored, with bounded exponential backoff otherwise; a numeric delay is capped at 30 days. A cooled route admits one probe after its delay. Client payload errors do not poison route health, and discovery keeps permitted models visible. Native account cooldown remains managed by the embedded SDK.

## Token and cost budgets

Native Codex HTTP/SSE needs the complete input on each turn. The SDK removes `previous_response_id` from HTTP payloads. Funnel rejects non-null history references before execution (400 unsupported_parameter, or 409 for unknown key-scoped references). For incremental turns use the original native WebSocket with actual accounting. Keep reusable instructions and tool definitions stable. Funnel does not synthesize response IDs or retry a continuation as a new conversation.

The dashboard's per-key budgets response includes `cache` for retained successful, classified input receipts, grouped by client and upstream transport. Its time range follows Activity retention. The percentage is cached input divided by all input, including cache writes. Large misses are requests with more than 10,000 input tokens and no cache reads. Estimated savings compare read tokens at ordinary and cached rates and exclude write charges. Rows without comparable rates contribute tokens only. Clearing Activity affects this view independently of the durable budget ledger.

`budgetMode` is `strict` (the default for existing keys) or `actual`, configurable on create/PATCH and in key Settings. Actual mode preserves all daily/weekly/monthly caps but admits against recorded usage without upfront reservations, payload restrictions or the 8,192 output cap. Existing finite reservations from strict mode remain held and reduce available balance until reconciliation; they do not block the entire key while sufficient balance remains. At or above any cap (including zero), new turns return the normal 429 budget error. Concurrent work and retries already admitted can overshoot a cap. Recorded spending remains the API-equivalent cost estimate, not a provider invoice. When an HTTP, SSE or WebSocket turn ends without confirmed usage, actual mode holds a finite estimate per missing attempt. Each estimate uses the 90th percentile of confirmed usage across all keys and transports for the same connection, provider and model in retained Activity (up to 10,000 requests overall). Fewer than five samples use the lower median. Only missing metrics fall back to request size (one input token per three JSON bytes, capped at 128,000 input tokens, plus up to 1,024 output tokens). Late receipts replace holds. Estimates can overstate or understate the bill. On upgrade, existing actual-mode estimates are recalculated once using matching logs. For native WS turns without a receipt, the most recent preceding measured turn on the same socket, or otherwise the same key, supplies the model and connection. Unidentifiable holds retain their previous amounts. Other unbounded unknown completed usage blocks affected limits until reconciliation; active turns do not block each other. Native actual-mode WebSockets keep one upstream session for sequential `response.create`/`response.append` continuations and isolate usage by execution start time. Unsupported overlapping turns return 409. Switch modes on an existing socket by reconnecting. HTTP affinity rules still apply.

Keys can set `dailyTokenLimit`, `monthlyTokenLimit`, `dailyCostLimitUSD` and `monthlyCostLimitUSD`. Omit a PATCH field to preserve it, or send `null` to remove the limit. Zero is a zero allowance. Cost limits use USD with up to six decimal places; the budget ledger stores integer USD-micros and charges the upper bound of API-equivalent cost estimates. These are estimates of usage, not provider invoices.

All four limits apply across the key's own URL and connection-specific URLs. Admission reserves both day and month allowances before forwarding a generation. Discovery remains available. A local budget rejection releases its daily request slot. Exhaustion returns `429` with `error.code = key_budget_exceeded`, a `limits` array containing each blocking limit's `code`, `used`, `reserved`, `requested`, `limit`, `unit` and `resetsAt`, and `Retry-After` through the latest blocking reset. Monetary amounts in this response use `usd_micros`.

Strict-budget generation supports self-contained text requests over HTTP/SSE to Responses, Chat Completions and Messages, and per-turn budgets on supported Responses WebSockets. Output is capped at 8,192 tokens or a lower client limit. Compact, server-side conversation history, media/file input, built-in server-side tools and `n != 1` are rejected before forwarding because their usage cannot be bounded from this request. Input reservation uses JSON byte size and the most expensive applicable input/cache category. Provider tokenization, response tiers and actual usage can differ; this is not an absolute financial ceiling. Actual usage above the reservation is recorded in full.

Reservations belong to the UTC day/month of admission, including streams and SDK retries ending in another period. Each SDK retry reserves its own potential usage without another daily request slot. Reserves remain until the handler ends and all expected attempts report usage. Missing usage leaves a durable unresolved reservation, including after restart.

Newly recorded requests also retain unknown usage or prices while limits are disabled. If no finite reservation could be made, that portion is explicitly unknown rather than zero. Enabling an affected daily/weekly/monthly token or cost limit blocks new generation with `429`, `error.type = usage_limit_reached`, `error.code = spend_limit_reached`, `error.reason = key_budget_unresolved` and the affected limit names in `error.limits`, until settlement or a new applicable period. Known tokens with an unknown price block cost limits only. The dashboard labels these amounts **Unknown** and explains the block.

Dashboard-authenticated endpoints:

- `GET /api/keys/<id>/budgets` returns current budget state, tracking coverage, unresolved reservations and settlement audit without chart history.
- `GET /api/keys/<id>/usage` additionally returns daily/hourly chart history. Charts load directly inside the selected key's Usage tab.
- `POST /api/keys/<id>/budgets/<request-id>/settle` accepts `id` (idempotency operation ID), nonnegative integer `tokens` and `costMicros` for the unresolved portion, and a nonempty `reason`. Active requests cannot be settled. The final amounts are added to the original periods, existing known usage remains charged, and the remaining reserve is released. Repeating the same operation returns its audit result; conflicting operations return 409. Later callbacks cannot charge a finally settled request again.

Budget coverage identifies the earliest available period and marks partial migration history. Transport failures before an upstream connection is acquired, including rejected SOCKS authentication, release the reservation without creating unknown usage. Failures after acquiring the connection remain conservative because dispatch may have happened.

## Connection-specific URLs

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

| Provider | Endpoints                             | Transports                       |
| -------- | ------------------------------------- | -------------------------------- |
| Codex    | Responses, compact                    | HTTP, SSE, WebSockets end to end |
| Claude   | Messages, count_tokens                | HTTP, SSE                        |
| Custom   | Responses or Chat Completions, models | HTTP, SSE                        |

Codex WebSockets need `supports_websockets = true` in the Codex provider config. OpenAI-compatible clients on the `/v1` URL should keep WebSocket transport off.

A custom provider serves one API, Responses or Chat Completions, plus `/models`. Request and response bodies pass through unchanged, so there is no format translation and no retry on another key. Query strings and client headers other than `Accept` are not forwarded. A request that repeats its `model` or `stream` field, or spells one with capitals, is rejected. See [adding a custom provider](accounts-and-keys.md#adding-a-custom-provider).

Every WebSocket turn rechecks the key, model, daily cap, account access, routing and subscription policy. If a key edit or routing change excludes the socket's pinned account, further turns are rejected. Reconnect to select an account under the updated policy.

Use Claude Code for Claude subscription traffic. Current Claude model IDs work through the proxy; some legacy IDs in the SDK catalog fail or are remapped by the client. See [verification](verification.md) for the tested list.

## Compression

Provider requests accept gzip and zstd bodies, with a default limit of 50 MiB (52,428,800 bytes) on both the wire size and the decoded size. A body over either limit returns HTTP 413 before dispatch. The same limit applies when checking a Codex WebSocket turn's model access. Reverse proxies and upstream providers can impose lower limits. HTTP responses negotiate gzip or zstd through `Accept-Encoding`, including SSE with per-event flushing. Codex WebSockets negotiate permessage-deflate.

Each client key can set its own **Request size limit (MiB)** from 1 to 1024 under **API keys → Settings**, below or above the default. Empty inherits the 50 MiB server default. The limit applies to wire bytes and decoded JSON, is checked again on every WebSocket turn, and rejects oversized requests before upstream dispatch or daily-cap reservation. It does not raise another Funnel's or the upstream provider's limit.

Upstream, large Codex HTTP requests are sent with zstd and large Claude Messages requests with gzip. Claude Code only compresses requests sent to Anthropic's own hostname, so with a custom base URL it sends plain JSON to the proxy and the proxy compresses the provider hop.

## Request policy

Before dispatch, the service checks the key's providers, accounts, models, expiry, pause state and daily cap. The SDK selector limits every retry to the permitted provider and accounts, so a key can never borrow credentials from another provider or a larger account pool. A custom provider rotates through its active upstream keys, or only those the client key allows, and rejects models outside its list and request modes it has turned off before calling the upstream. Daily caps reserve requests atomically.

Raw CLIProxyAPI inference and management endpoints are blocked. SDK management calls run inside the process. The only management routes exposed are the scoped [T3 Code usage hub](accounts-and-keys.md#t3-code-usage-hub) endpoints.

## Client key quotas

`GET /keys/{key-id}/v1/usage/me` returns only the authenticated client key's configured limits and current usage. The same endpoint is available below provider URLs as `/v1/usage/me` or `/backend-api/codex/usage/me`. Use the client key as the bearer token; dashboard and other client keys cannot read a key-specific URL. Reading usage does not consume a request or call an upstream provider.

The `quotas` array lists each configured daily/weekly/monthly token or cost limit and daily request limit, with `unit`, `limit`, `used`, `reserved`, `remaining`, `usedPercent`, `reached`, `unresolved`, and Unix-second `resetsAt`. Cost entries use integer `usd_micros`. Remaining includes reservations; unresolved usage produces a null remaining amount and percentage. Unconfigured limits are omitted. These limits belong to the client key, not to its upstream accounts.

Key create/update/read responses include nullable `weeklyTokenLimit` and `weeklyCostLimitUSD`. Null disables a limit; zero blocks generation. Weekly budgets reset each Monday at 00:00 UTC and use persistent daily accounting, including prior usage in the current week. Reservations and settlements apply to their original admission week even across month/year boundaries. Weekly entries are `weekly_token_limit` and `weekly_cost_limit`; quota headers report a 10,080-minute window. Existing keys remain uncapped weekly until a weekly limit is explicitly configured.

The response also supplies Codex's `usage_periods` contract: one UTC monthly USD period with exact decimal-string `current_usage_amount` and `effective_usage_limit` (null when uncapped). Other quota types remain in `quotas`; they are not converted to fictitious USD limits. Set `usage_url` in the Codex provider configuration to the full usage endpoint URL. Existing configurations need this setting added to show monthly spend. Response headers carry exact `X-Funnel-Key-{quota-id}-Limit/Used/Reserved/Remaining/Reset-At` values and named `x-funnel-key-...-primary-*` percentage windows for compatible Codex clients.

An exhausted key budget or daily request cap returns HTTP 429 with `error.type: usage_limit_reached`, `error.code: spend_limit_reached`, the Funnel-specific `reason`, a descriptive message, `resets_at`, `resets_in_seconds`, and `Retry-After`. Budget errors retain their detailed `limits` and `resetsAt`. Temporary upstream rate limits retain their existing classification. Native and custom Responses WebSocket token/cost budgets support self-contained turns, using the same reservation policy as HTTP/SSE. The client's version and usage-display support determine which quota fields its interface displays.

### Budget error contract

HTTP failures use `{"error":{"message":"...","type":"...","code":"...","param":null}}` with the actual HTTP status. Responses WebSockets are already upgraded, so failures use `{"type":"error","status":400,"error":{...}}`; the `status` in this event describes the failed turn, not a new HTTP response. Both transports use the same budget error classification:

- `400 invalid_request_error / unsupported_parameter`: a parameter cannot be safely bounded, such as a hosted tool. `param` identifies the field, for example `tools[0].type`. Disable the unsupported tool or send self-contained text; this is not evidence of a spent limit.
- `400 invalid_request_error / invalid_value`, `invalid_type`, `invalid_json`, or `invalid_request`: malformed or ambiguous input. Fix the named field when `param` is present.
- `429 usage_limit_reached / spend_limit_reached`, with `reason: key_budget_unresolved`: prior usage is unknown. The `limits` list identifies affected budgets. Reconcile the unresolved requests before retrying; increasing a cap does not establish the missing usage. The message distinguishes unknown balance from confirmed spending. Reset metadata refers to when all currently affected periods expire, not a claim that missing usage has been recovered.

For Codex 0.177.1, HTTP 429 with `usage_limit_reached` becomes the app-server error `codexErrorInfo: usageLimitExceeded`; the inspected T3 adapter classifies that as `usage_limit`. `resets_at` also becomes Codex's reset-time message, which T3 can parse if no rate-limit snapshot is available. The same contract is sent inside a Responses WebSocket error event with `status: 429`. Unsupported request features remain HTTP 400 rather than being misrepresented as spent budgets.

- `422 invalid_request_error / model_price_unavailable`: a USD-limited key cannot use a model without verified pricing; `param` is `model`.
- `429 usage_limit_reached / spend_limit_reached`: the configured cap, including current reservations, does not allow the request. Quota responses retain reset metadata and HTTP `Retry-After`.
- `500 server_error / internal_error`: an internal budget-check failure, not invalid client input. Internal storage details are not exposed.

Unknown usage is tracked even before a limit is configured. A failed request without usage is not automatically free. Settle it as zero only after verifying that no additional upstream usage was billed. Finite unknown reservations can still permit generation within the remaining reserved budget; only unbounded unknown usage blocks an affected budget as unresolved.
