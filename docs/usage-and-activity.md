# Usage and activity

## Usage graphs

The **Usage** page graphs token totals and estimated API-equivalent cost for Today, Week, Month, 90d, YTD, Year or All time. Both graphs share the selected period. Hovering a point splits it into uncached input, cache reads, cache writes, output and reasoning. Dates use UTC, with hourly points for Today and monthly points for long histories.

The backend uses the SDK's non-overlapping token accounting. Daily totals are stored separately from the request log, so they outlive evicted requests. Hourly totals cover the last two days.

## Cost estimates

Each request is priced when it completes, using the [OpenAI](https://developers.openai.com/api/docs/pricing) and [Claude](https://platform.claude.com/docs/en/about-claude/pricing) public API price tables as checked on 11 November 2026, with GPT-6.2 Sol and Astra added on 10 December 2026 and GPT-6.3 Astra on 11 December 2026. A custom upstream's GPT models, including `openai/`-prefixed IDs, are estimated at OpenAI's price. The price version is stored with the request, and later price changes do not alter it. Long-context and supported service-tier rates apply. GPT-6.2 Ultrafast requests made through 28 February 2027, Pacific time, use the 3× promotional rate, and later ones 6×. GPT-6.3 Astra has no published Flex or Ultrafast price, so those requests stay unpriced. Codex auto-review requests are free and count as $0. So does model discovery, where a client lists the models it may use: Funnel answers it from its own catalog.

Unknown models and unclassified usage stay unpriced and are counted separately. Once a release adds a model's price, the next start prices that model's requests still in the request log and adds them to the totals. Unpriced requests already evicted from the log stay unpriced in the daily totals. The SDK usage record does not say which cache-write retention was used, so those estimates show a range between the short and long retention prices. Estimates exclude subscription fees and separate tool charges.

## Requests with no reported usage

A custom provider sometimes answers without a usage report. A Chat Completions stream does when the client did not ask for one, and so does a stream cut off before its last event. Such a request has no tokens to price, so it counts as unpriced.

Funnel records a rough estimate for it when it has something to go on. The estimate is the 90th percentile cost among the 20 most recent priced requests of the last 72 hours with the same client key, upstream key and model, and it needs at least three of them. The request may have cost nothing, and it may have cost more than the estimate.

Totals leave estimates out unless you ask for them. **Settings → Display → Estimate requests with no reported usage** counts each such request as a range from $0 to its estimate. The cost total, the key comparison, the upstream key table and Activity then show that range, and the request stops counting as unpriced. The graph still plots reported usage only. The switch is saved in the browser. Similar requests are looked up in the request log, which keeps the latest 10,000 requests, so a request with fewer than three of them there has no estimate.

## Per-key totals

The **API keys** page compares lifetime cost and tokens per key. These totals are stored independently of the request log and survive log eviction. Upgrading backfilled totals from the retained request history; requests evicted before that cannot be attributed to keys.

Each key's **Usage** tab graphs its own daily and hourly tokens and cost, stored the same way as the Usage page's totals. History from before per-key graphs existed starts at the oldest request still in the request log, so a key's All time graph can begin later than its lifetime total.

The **Usage** page also lists each custom provider's upstream keys with their requests, tokens and estimated cost. These are all-time totals, independent of the selected period, and survive request-log eviction. After upgrading, they start from the requests still in the log. The upstream may charge something other than the public API price.

## Activity

![Activity log listing requests with account, API key, model, tokens, speed and estimated cost](screenshots/activity.png)

**Activity** lists requests 50 per page with search, provider, account, key and model filters, an **Errors only** toggle, and a details view per request. **Columns** toggles the API key, speed and transport columns; the transport filter appears with its column.

Each record holds the account, key, model, reasoning effort, client and upstream transport, status, latency, time to first token, output speed, tokens and cost. Prompts, response text, raw upstream errors and bearer credentials are never stored.

The service keeps the latest 10,000 request records.

## Privacy mode

Account emails throughout the dashboard and upstream base URLs on the Connections cards are blurred by default. A custom provider left unnamed is named after its host, which stays visible; give it another name to keep the host out of view. The eye button in the header toggles this, and the choice is stored in the browser.
