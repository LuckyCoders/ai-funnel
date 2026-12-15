# Accounts and keys

## Adding accounts

Open **Connections**, choose **Add account** on the Codex or Claude card, then pick an account source:

- **OAuth** opens the provider's sign-in. If it ends at an unreachable localhost page, paste that complete callback URL into the dashboard.
- **Auth token** accepts an OAuth access token or a Claude setup token. Codex normally reads the account ID from the token, and you can enter it when needed. A token without refresh credentials works until it expires, then needs replacing.
- **JSON file** imports Codex's `~/.codex/auth.json`, a flat CLIProxyAPI credential file, or Claude Code's `.credentials.json`. Refresh tokens and expiry are kept. Subscription credentials work; API-key-only Codex files are rejected.

Imports go straight into the encrypted store and are usable without a restart. Re-importing or signing in again to a known account keeps its ID, key assignments and pause state. The app never modifies your source file or saves a plaintext copy. Token validity is checked by provider requests, not by parsing the file.

Gemini, Vertex AI, Grok and the other CLIProxyAPI providers appear under **Unsupported** and cannot be connected.

### Adding a custom provider

**Connections → Add custom provider** connects an OpenAI-compatible service. Only the base URL is required. Add the service's upstream keys afterward as accounts under **Manage → Upstream keys**. Adding the first account attempts to read the service's `/models` endpoint; if it has none, list models under **Advanced settings** or retry the refresh button on the card. Without active accounts, the connection cannot serve requests.

To use another Funnel as an upstream, enter the base URL its **Manage → Setup** tab shows and a client key from that Funnel. Both Codex URLs work, `/providers/codex/codex/v1` and `/providers/codex/codex/backend-api/codex`, as does another custom provider's URL. Only the model list is read from it. That Funnel's accounts, quotas and limits do not appear here.

**Advanced settings** also choose the API the connection serves (Responses or Chat Completions), turn off streaming or non-streaming requests the service rejects, and set the values used in the generated client configs.

**Manage → Upstream keys** adds, pauses, edits and removes accounts, including the last one. **Edit key** changes the account name or replaces its secret without changing its ID, client-key grants or usage history. An empty replacement keeps the saved secret. Requests rotate through active keys, and a client key can be limited to some of them. Upstream secrets are stored only in encrypted state and are never returned by the dashboard API. Custom providers have no subscription quotas or sign-in.

**Advanced settings → SOCKS5 proxy** accepts `socks5://` or `socks5h://` URLs, optionally with username/password. An account's proxy overrides the connection's; clearing the account setting restores inheritance. Blank edit fields preserve saved settings. Discovery, HTTP and SSE use remote DNS through SOCKS; a failed proxy never silently falls back to a direct connection. This setting currently applies to custom providers, not native OAuth providers.

Estimated cost uses OpenAI's published price when the model ID is a GPT model, including `openai/`-prefixed IDs, and OpenRouter's endpoint price for `gemini-3.8-flash`, including `google/`-prefixed IDs. The service may charge something else. Other models are recorded as unpriced, and so is a request whose response reports no token usage. Chat Completions streams only report usage when the client sends `stream_options.include_usage`.

Activity lists a streamed response as an error when it fails or stops early, even though the client already received a 200. `custom upstream error` means the service reported a failure in the stream. `custom upstream interrupted` means the stream stopped before the service finished it. If the client disconnected first, the status is 499 and the error is `client closed request`. A response cut short by its output limit still counts as a success.

## Quotas

**Manage** on a connection opens **Accounts** (or **Upstream keys**), **Setup** and **Usage** tabs. **Accounts** lists its accounts and lets you pause, resume or archive each one. **Setup** shows the connection-specific URL and client configuration. **Usage** charts the connection's tokens and API-equivalent cost with time presets and an arbitrary UTC date range. **Refresh** reads quotas from each native provider, and background reads run every two minutes. Quotas the provider does not report stay unknown. A failed read keeps the previous value with its timestamp. The dashboard reloads cached metadata every 30 seconds.

Account rows show plan multipliers and any status other than healthy. Paused and signed-out accounts stay listed but are left out of pool projections, since no requests are routed to them.

The refresh button on an account row in **Manage → Accounts** reads that account's quotas again.

### Archiving accounts

The archive button on an account row pauses the account and moves it under **Archived accounts** at the bottom of the tab. Archived accounts leave the dashboard, pool projections, monthly totals, key editors and the usage hub, and their quotas are no longer read in the background. Their payment cycle, quota history and request history are kept. **Restore** brings an account back paused, so resume it or sign in again when you want it used. Anything that resumes an archived account also takes it out of the archive, so a hidden account never serves requests.

### Signing in again

An account is marked **Signed out** when the provider rejects its credentials. That happens after a revoked or reused refresh token, or a 401 from the quota check. The connection card shows how many accounts are signed out, and the row offers **Sign in again**. Sign in with the same provider account, using any source. Funnel matches the login to the existing account by provider account ID and email, not by credential name, so the account keeps its ID, key assignments, payment cycle and history even after a plan change. A manual pause is kept. An account the SDK disabled because it was signed out is enabled again.

## Payment cycles

![Codex Manage dialog on the Accounts tab with each account's payment cycle, the next payment and the monthly total](screenshots/codex-accounts.png)

Under **Manage → Accounts**, **Set payment** records an account's subscription price, currency, monthly or yearly interval, and one charge date (past or upcoming). The row shows the next payment, repeating from that date and moving to the month's last day when needed (Jan 31 → Feb 28). The tab and the connection card show the total per month, with yearly plans divided by 12 and each currency summed separately. Funnel only displays these values. Removing the account deletes its payment cycle, and re-importing keeps it.

## Banked resets

**Use reset** redeems the displayed banked credit, with its expiry shown underneath. It works for Codex and Claude and is independent of automatic redemption. Claude banks different kinds of reset (5-hour, weekly, Fable and full), so a Claude account gets one button per kind it holds. Each uses that kind's soonest-expiring grant.

**Settings → Use expiring banked resets** redeems Codex and Claude credits during their final five minutes. It is off by default and the setting is stored on the server. While the service runs, the scheduler checks every 15 seconds, refreshes credit status before redeeming, and retries temporary failures or `nothing_to_reset` every 30 seconds until expiry.

Claude grants must be usable, and grants without an expiry are shown but never redeemed automatically. Codex uses T3 Code's deterministic request ID. Claude stores one request ID per redemption, reuses it for unconfirmed requests after restarts, and waits for the remaining count to drop before using another reset from the same grant. A successful redemption clears the account's local cooldown. The banked-reset badge shows counts and expiry details.

Claude lists resets only for its own CLI, and can require a recent version. Account requests identify as the Claude Code CLI at the newest version a connected Claude client has used, so keeping clients updated keeps resets visible. When Claude wants a newer version than that, the banked-reset badge says so.

## API keys

![API keys page with the key editor and lifetime cost and token totals per key](screenshots/api-keys.png)

**API keys → Add key** creates a shared key (`sk-af-...`) or registers an existing device key value. Select its providers, accounts and models. Nothing is inherited from another service. Key values are shown once and stored as SHA-256 hashes.

Selecting a key opens **Usage** with inline token and cost charts. Hover or focus the amount for a breakdown of recorded and reserved usage. Its **Settings** tab holds the editor. You can change the name, providers, accounts, models, daily request cap, request size limit and expiry. The key value and usage history stay the same, and changes apply to the next request or WebSocket turn.

The **Setup** tab shows this key's own permanent `base_url`, `/keys/<key-id>/v1`, and its native-client root URL. Switching permitted connections or upstream accounts does not change it. Only this key's secret can authenticate at that address. The model list merges the permitted connections. See [Client API](client-api.md#per-key-base-url) for routing and current continuation/WebSocket limitations.

**Request size limit (MiB)** accepts a whole number from 1 to 1024, below or above the default. Leave it empty to inherit the server default of 50 MiB. Both compressed and decoded request bodies must fit. Oversized requests return 413 before dispatch and do not consume the key's daily request allowance. This setting cannot increase a reverse proxy's or upstream service's limit. The API field is `maxRequestBodyMiB`; omit it in a patch to preserve the saved value, or send `null` to restore the default.

**Custom routing** on a provider grant replaces the routing from **Settings** for this key, for example a priority order of a main account followed by backups. On the key's own base URL, a provider grant's routing also limits the accounts considered during native model discovery. See [Routing](routing.md).

Model access uses the same provider catalog as native model discovery. **All models** allows every model, including future ones. Turn it off to pick models from the searchable list.

Daily caps reserve authorized model-bearing POST requests and WebSocket turns, including attempts that fail after authorization, and reset at midnight UTC. Discovery, authentication failures and invalid/oversized bodies do not consume allowance. The same cap applies across the key's own URL and all direct connection URLs.

**Daily, weekly and monthly token and API-equivalent cost limits** add independent budgets. Empty removes a budget; zero prevents spending. The Usage tab shows the current UTC periods, spent and reserved amounts, and unresolved reservations. Both URL types share the same budgets. Limits enabled later include available usage already recorded this period, and deleting Activity does not reset spending. Historical backfill is limited to the available per-key daily aggregates.

Strict mode reserves usage for self-contained text over HTTP, SSE and supported Responses WebSockets, with a maximum output of 8,192 tokens or a lower requested cap. **Account for actual usage** checks recorded usage before dispatch instead; concurrent or final requests can exceed the limit. Reconnect open sockets after changing modes. Estimated cost uses the upper bound of the existing API-equivalent estimate, not a provider invoice. Missing usage keeps an unresolved reservation after interruption or restart. Under **Unresolved usage**, **Settle usage** records verified amounts for the unresolved portion and a reason, releases the reservation and retains an audit record. Known usage stays charged. This final decision takes precedence over later callbacks for that request. See [budget behavior and errors](client-api.md#token-and-cost-budgets).

### Subscription only

**Codex → Subscription only** uses an account only while its live subscription windows have allowance left, including accounts that also have purchased credits. Funnel checks before each execution, retry and WebSocket turn, skips exhausted or unverifiable accounts, and returns 429 when none qualify.

This is a subscription cutoff, not a spending cap. Requests already in flight and delayed provider usage reporting can still spend some purchased credits near the limit.

### Archive

**Archive** revokes a key's access and keeps its settings and lifetime usage. Archived keys are listed under **Archived** and can be restored. A restored key stays paused until you enable it.

## Read-only usage widget

Open a key's **Settings** and find **Usage widget** below **Usage hub**. **Create widget link** issues a separate read-only link; **Regenerate widget link** immediately invalidates the previous link. **Revoke link** disables it without changing the client API key or hub key. Copy the link when it is generated: only its hash is stored, so it cannot be recovered later.

The address has the form `/widget/<key-id>#<widget-secret>`. Keep the complete address, including the fragment, when sharing it or adding an OBS browser source. The fragment is not sent in the page request or HTTP referrer; the widget sends its capability as a bearer only to its own read-only data endpoint. Anyone with the link can see this key's name, budgets, usage totals and recent model names, but not credentials, account identities, prompts or response text. A widget capability cannot generate requests or manage the service.

A widget-only domain needs to proxy only `/widget/*` to Funnel, preserving the path and the Authorization header. HTML, JavaScript, lazy-loaded chunks, CSS, fonts, favicon and data are all served under this prefix; the dashboard routes `/assets/*` and `/api/*` do not need to be exposed. No dashboard login or cross-origin access is needed. Updates currently use polling at the selected interval, not WebSocket push.

- **Normal** shows all configured remaining budgets, reset times, token and cost history charts, recorded spend, output speed, a five-minute sparkline and recent requests. Each history chart has its own top-right eye button to hide or show the yellow horizontal limit line. If either token or cost has a matching configured limit, both charts show cumulative usage in the same current UTC calendar day, week (Monday start) or month, with an explicit start date. Without either matching limit, both charts keep hourly usage for Today and daily usage for the last 7 or 30 days. Only a chart with its own matching limit shows a line and eye button. Hiding a limit line never changes either chart period. Earlier usage is available through Date range or All time.
- Calendar budget charts use hourly history where complete, falling back to daily totals when hourly history has expired or is partial. They never add daily and hourly totals twice. In key details, chart summaries use the same period's budget accounting, explicitly separating recorded usage, reservations and unknown final usage. A dotted accounting line shows the current used + reserved total when reservations or missing history make it differ from the recorded history curve; it is not a reconstructed spending timeline. Charts reload when dashboard key data or budget settlements change.
- **Mini** shows one compact card with used + reserved / limit figures for configured budgets, without charts, header or footer. Multiple budgets appear as rows in the same card. Unknown usage stays Unknown; keys without budgets show total recorded cost / No limit. Layout and refresh controls appear on hover or keyboard focus.
- **OBS** provides a transparent page background and an overlay with large, bold budget and session figures. Layout controls appear on hover or keyboard focus.
- Refresh intervals are 5, 10, 30 or 60 seconds. The latency indicator measures the widget update round trip, not upstream model latency. Layout and refresh are saved in the URL, for example `?mode=obs&refresh=10` before the fragment.
- Remaining budgets use the same accounting as key enforcement, including reservations and unresolved usage. No configured budget means **No limit**, not a fabricated prepaid balance. Unknown prior usage stays **Unknown** and is shown as blocked rather than spent.
- Time remaining is an estimate using retained successful request records over the last ten minutes, ignoring future budget resets. Output speed requires measured first-token and completion timing. Evicted records and unreported usage cannot contribute to these estimates.
- **Reset session** resets only the counters in the current view, not billing or key budgets. Reloading starts a new local session.

Widget reads never contact upstream providers. Links continue to display usage while the key is paused, stop working on expiration, and are cleared on archive. A new link is required after restoring an archived key. A revoked or expired link clears the displayed data on its next update.

## T3 Code usage hub

In **Settings**, generate a hub key. In T3 Code, add a CLIProxyAPI hub with the service's root URL and that management key. Replacing the key invalidates the old one.

To share usage for one client key only, open the key under **API keys** and choose **Generate hub key** in its **Usage hub** section. A per-key hub key:

- lists only the accounts assigned by the key's grants, under opaque IDs, and skips paused accounts;
- labels accounts as `Codex account 1a2b3c` unless **Show account emails** is on, and never shares ChatGPT workspace IDs;
- lists and redeems banked Codex and Claude resets only with **Allow reset redemption** on, while the key and its connection are active;
- keeps showing usage while the key is paused, stops working when the key expires or is archived, and is cleared on archive.

The global hub key in **Settings** sees every account and can redeem resets on any running connection.

Both kinds of hub key read usage from the funnel's own background refresh, reduced to the quota windows T3 Code reads, so hub reads never call the providers. Claude rate limits its usage endpoint, and T3 Code hides an account whose read fails, so a failed refresh keeps serving the last reading. Usage reads as unavailable once that reading is more than 10 minutes old or the account is signed out.

The hub exposes `/v0/management/auth-files`, `/v0/management/reset-quota` and a scoped `/v0/management/api-call` for the official Codex and Claude usage endpoints and their reset operations. It does not expose raw SDK management, credentials or arbitrary outbound requests.

Claude resets use Claude's own endpoints through `api-call`, so a hub client can list them, choose one and redeem it:

- `GET https://api.anthropic.com/api/oauth/usage?cedar_ember=1&skip_spend=1` returns usage with the `cedar_ember` reset listing. A bearer that may not redeem gets usage without it.
- `POST https://api.anthropic.com/api/organizations/{organization}/reset_rate_limits` with `{"program":"cedar_ember","grant_id":"…","request_id":"…"}` redeems the chosen grant and answers `{"result":"reset"}`, `already_used`, `not_limited` or `ineligible`. Any organization value works, because the funnel uses the account's own. Repeating a `request_id` returns the first answer without redeeming again.
