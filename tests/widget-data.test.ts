import assert from "node:assert/strict";
import test from "node:test";
import {
  quotaValue,
  widgetDuration,
  widgetEstimate,
  widgetMoney,
  type WidgetQuota,
  type WidgetSnapshot,
  widgetChartBudget,
} from "../src/widget-data.ts";

const quota = (overrides: Partial<WidgetQuota> = {}): WidgetQuota => ({
  id: "weekly_token_limit",
  unit: "tokens",
  limit: 1000,
  used: 200,
  reserved: 100,
  remaining: 700,
  usedPercent: 30,
  reached: false,
  unresolved: false,
  resetsAt: 1800000000,
  ...overrides,
});
const snapshot = (quotas: WidgetQuota[]): WidgetSnapshot => ({
  daily: [],
  hourly: [],
  name: "Test key",
  enabled: true,
  generatedAt: new Date().toISOString(),
  quotas,
  totals: { tokens: 200, costUSD: 0.1, requests: 2 },
  tokensPerSecond: 1,
  tokensPerSecond10m: 2,
  costPerSecond10m: 0.01,
  requestsPerSecond10m: 0.02,
  outputTokensPerSecond: null,
  series: [],
  recent: [],
});

test("widget chart limits preserve each period and zero caps", () => {
  assert.deepEqual(
    widgetChartBudget([
      quota({ limit: 0 }),
      quota({ id: "daily_cost_limit", unit: "usd_micros", limit: 1250000 }),
      quota({ id: "daily_request_limit", unit: "requests", limit: 500 }),
    ]),
    { weeklyTokenLimit: 0, dailyCostLimitUSD: 1.25 },
  );
});

test("widget estimate uses the constraining budget and its own unit", () => {
  assert.equal(widgetEstimate(snapshot([quota()])), 350);
  assert.equal(
    widgetEstimate(
      snapshot([quota(), quota({ unit: "usd_micros", remaining: 1000000 })]),
    ),
    100,
  );
  assert.equal(
    widgetEstimate(snapshot([quota({ unit: "requests", remaining: 1 })])),
    50,
  );
  assert.equal(
    widgetEstimate(snapshot([quota({ reached: true, remaining: 0 })])),
    0,
  );
});
test("widget never invents balance or remaining time for unknown usage", () => {
  assert.equal(widgetEstimate(snapshot([])), null);
  assert.equal(
    widgetEstimate(snapshot([quota({ unresolved: true, remaining: null })])),
    null,
  );
  const idle = snapshot([quota()]);
  idle.tokensPerSecond10m = 0;
  assert.equal(widgetEstimate(idle), null);
  idle.enabled = false;
  idle.tokensPerSecond10m = 2;
  assert.equal(widgetEstimate(idle), null);
});
test("widget currency is readable without hiding tiny nonzero spend", () => {
  assert.equal(widgetMoney(200), "$200.00");
  assert.equal(widgetMoney(0), "$0.00");
  assert.equal(widgetMoney(0.000123), "$0.000123");
  assert.equal(quotaValue(200000000, "usd_micros"), "$200.00");
  assert.equal(widgetDuration(3660), "1h 1m");
});
