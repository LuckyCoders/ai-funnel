# Usage and activity

## Usage graphs

The **Usage** page graphs token totals and estimated API-equivalent cost for Today, Week, Month, 90d, YTD, Year, All time or a custom date range. Both graphs share the selected period. Hovering a point splits it into uncached input, cache reads, cache writes, output and reasoning. Dates use UTC, with hourly points for Today and monthly points for long histories.

The backend uses the SDK's non-overlapping token accounting. Daily totals are stored separately from the request log, so they outlive evicted requests. Hourly totals cover the last two days.

## Cost estimates

Gemini models from a custom upstream, such as `gemini-3.8-flash` or `google/gemini-3.8-flash`, are estimated at the endpoint prices of [OpenRouter](https://openrouter.ai/google/gemini-3.8-flash), loaded from its public model list at startup only when `OPENROUTER_PRICES=1` is set. The default does not contact OpenRouter. Model IDs are matched case-insensitively by the name after the final slash, so `gemini/gemini-3.8-flash` and `models/gemini-3.8-flash` use the same price. The `-latest` suffix and parenthesized annotations are accepted. A `:batch` suffix selects batch pricing. Standard, batch, flex and priority rates apply. Requests use the prices loaded at startup. Context-cache storage is not estimated. Other Gemini models stay unpriced until their rates are added.

Each request is priced when it completes, using the [OpenAI](https://developers.openai.com/api/docs/pricing) and [Claude](https://platform.claude.com/docs/en/about-claude/pricing) public API price tables as checked on 11 November 2026, with GPT-6.2 Sol and Astra added on 10 December 2026 and GPT-6.3 Astra on 11 December 2026. A custom upstream's GPT models, including `openai/`-prefixed IDs, are estimated at OpenAI's price. The price version is stored with the request, and later price changes do not alter it. Long-context and supported service-tier rates apply. GPT-6.2 Ultrafast requests made through 28 February 2027, Pacific time, use the 3× promotional rate, and later ones 6×. GPT-6.3 Astra has no published Flex or Ultrafast price, so those requests stay unpriced. Codex auto-review requests are free and count as $0.

Unknown models and unclassified usage stay unpriced and are counted separately. Once a release adds a model's price, the next start prices that model's requests still in the request log and adds them to the totals. Unpriced requests already evicted from the log stay unpriced in the daily totals. The SDK usage record does not say which cache-write retention was used, so those estimates show a range between the short and long retention prices. Estimates exclude subscription fees and separate tool charges.

## Per-key totals

The **API keys** page compares lifetime cost and tokens per key. These totals are stored independently of the request log and survive log eviction. Upgrading backfilled totals from the retained request history; requests evicted before that cannot be attributed to keys.

Each key's **Usage** tab loads its charts inline. A daily, weekly or monthly limit on either metric aligns both charts to the corresponding UTC calendar period. Each eye toggles only the yellow line for its own metric. Without a matching limit, charts use the rolling range. The figure includes recorded usage plus reservations; the curve uses available history, not an invented timeline for outstanding reservations. History from before per-key graphs existed starts at the oldest request still in the request log, so a key's All time graph can begin later than its lifetime total.

When token or cost limits are set, the key's Usage tab also shows current daily, weekly and monthly budgets with used, reserved and unresolved amounts. The budget ledger is stored separately from Activity and analytical backfill. It records usage even while limits are disabled, uses `Tokens.Total` and the upper cost estimate rounded up to USD-micros, and retains event IDs and price versions across restart. Repricing old analytical records does not rewrite previously recorded budget spending. Missing upstream usage keeps the reservation unresolved; it is not treated as zero consumption.

SDK retries each reserve their own potential usage before execution, share the original client's UTC day/month and consume one client request allowance in total. The reservation stays until all expected attempts report usage and the handler finishes. Late authoritative usage can reconcile an unknown attempt once. **Settle usage** provides a final administrative resolution for the unresolved portion with an idempotent operation ID and reason; its audit survives Activity cleanup and restart. The budget summary also identifies the start of available tracking and partial historical backfill.

Unknown usage recorded while limits are disabled remains unknown when a limit is enabled later. Where no finite estimate exists, the dashboard shows **Unknown**, and generation under the affected current-period limit is blocked until reconciliation or period reset. Unknown prices do not erase known tokens. An interrupted unlimited request also becomes unresolved on restart. Pre-upgrade history remains limited to the coverage shown by the migration.

The **Usage** page also lists each custom provider's upstream keys with their requests, tokens and estimated cost. These are all-time totals, independent of the selected period, and survive request-log eviction. After upgrading, they start from the requests still in the log. The upstream may charge something other than the public API price.

## Per-connection graphs

Open a connection's **Manage → Usage** tab for Tokens and API-equivalent cost charts limited to that connection, including native providers. Presets and date ranges work like the global/key charts. The dashboard endpoint is `GET /api/connections/<id>/usage`; it requires dashboard authentication and returns `daily`, `hourly` and `trackingAt`.

Connection aggregates are persisted independently of retained request logs. Upgrading backfills available history from retained requests; already evicted requests cannot be recovered. The recorded-since date makes that boundary visible. Hourly retention is two days, like the other charts.

## Activity

![Activity log listing requests with account, API key, model, tokens, speed and estimated cost](screenshots/activity.png)

**Activity** lists requests 50 per page with search, provider, account, key and model filters, an **Errors only** toggle, and a details view per request. **Columns** toggles the API key, speed and transport columns; the transport filter appears with its column.

Each record holds the account, key, model, reasoning effort, client and upstream transport, status, latency, time to first token, output speed, tokens and cost. Prompts, response text, raw upstream errors and bearer credentials are never stored.

The service keeps the latest 10,000 request records.

## Privacy mode

Account emails throughout the dashboard and upstream base URLs on the Connections cards are blurred by default. A custom provider left unnamed is named after its host, which stays visible; give it another name to keep the host out of view. The eye button in the header toggles this, and the choice is stored in the browser.
