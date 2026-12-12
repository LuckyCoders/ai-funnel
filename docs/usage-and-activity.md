# Usage and activity

## Usage graphs

The **Usage** page graphs token totals and estimated API-equivalent cost for Today, Week, Month, 90d, YTD, Year or All time. Both graphs share the selected period. Hovering a point splits it into uncached input, cache reads, cache writes, output and reasoning. Dates use UTC, with hourly points for Today and monthly points for long histories.

The backend uses the SDK's non-overlapping token accounting. Daily totals are stored separately from the request log, so they outlive evicted requests. Hourly totals cover the last two days.

Statistics use completed requests with reported, classified token usage by default. **Settings → Usage statistics → Include incomplete and estimated usage** adds interrupted requests and estimates for missing usage. The switch is off by default and saved in the current browser. It applies to charts, key comparisons, custom upstream-key totals and cost visibility in Activity. A cost that includes incomplete or inferred usage is marked `≈`; enabling the switch does not mark fully reported amounts as approximate.

The two sets of totals are saved independently, so switching views does not rebuild or double-count requests. On upgrade, only completed requests still in the retained log can establish the confirmed history. Older aggregate history remains in the combined view because its completion outcomes cannot be verified. After migration, confirmed totals survive log eviction and restarts.

## Cost estimates

Each request is priced when it completes, using the [OpenAI](https://developers.openai.com/api/docs/pricing) and [Claude](https://platform.claude.com/docs/en/about-claude/pricing) public API price tables as checked on 11 November 2026, with GPT-6.2 Sol and Astra added on 10 December 2026 and GPT-6.3 Astra on 11 December 2026. A custom upstream's GPT models, including `openai/`-prefixed IDs, are estimated at OpenAI's price. The price version is stored with the request, and later price changes do not alter it. Long-context and supported service-tier rates apply. GPT-6.2 Ultrafast requests made through 28 February 2027, Pacific time, use the 3× promotional rate, and later ones 6×. GPT-6.3 Astra has no published Flex or Ultrafast price, so those requests stay unpriced. Codex auto-review requests are free and count as $0.

Unknown models and unclassified usage stay unpriced and are counted separately. Once a release adds a model's price, the next start prices that model's requests still in the request log and adds them to the totals. Unpriced requests already evicted from the log stay unpriced in the daily totals. The SDK usage record does not say which cache-write retention was used, so those estimates show a range between the short and long retention prices. Estimates exclude subscription fees and separate tool charges.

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

## Requests without a usage report

If a custom upstream closes a response without token usage, Funnel shows a rough cost range when it has at least three measured requests for the same client key, connection, upstream key and model. It prefers the same transport and uses up to 20 nearest requests within 72 hours. The range starts at zero and ends at their 90th-percentile recorded cost. Actual cost can fall outside this reference range.

With incomplete usage enabled, summaries show one amount: the range midpoint rounded to cents, with `≈` for approximate costs. The full range is available in the cost breakdown and request details. These requests are counted as rough estimates; they do not add invented token counts or change request outcomes. Retained requests are backfilled on restart; estimates already saved stay unchanged. With insufficient reference data, a request remains unpriced.

Reported token counts are not a provider invoice. Cache-write retention can leave a price range even with reported usage; actual charges depend on the upstream's tariff and billing records.
