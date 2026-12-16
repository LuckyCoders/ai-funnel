import assert from "node:assert/strict";
import { test } from "node:test";
import {
  keyChartWindow,
  closestQuota,
  quotaLabel,
  quotaPercent,
  keyChartHistory,
  keyChartUsage,
  usageChartSeries,
} from "../src/key-chart-limits.ts";
import type { DailyUsage, PublicKey } from "../src/types.ts";

const key = {
  dailyTokenLimit: 0,
  weeklyTokenLimit: 200000,
  monthlyTokenLimit: 300000,
  dailyCostLimitUSD: 1.25,
  weeklyCostLimitUSD: 2.5,
  monthlyCostLimitUSD: 5,
} as PublicKey;

test("key chart budgets use UTC calendar boundaries and preserve zero limits", () => {
  const now = new Date("2026-12-20T23:30:00-08:00");
  assert.equal(
    keyChartWindow("today", key, now)?.start.toISOString(),
    "2026-12-21T00:00:00.000Z",
  );
  assert.equal(keyChartWindow("today", key, now)?.tokens, 0);
  assert.equal(
    keyChartWindow("7d", key, now)?.start.toISOString(),
    "2026-12-21T00:00:00.000Z",
  );
  assert.equal(
    keyChartWindow(
      "7d",
      key,
      new Date("2026-12-20T12:00:00Z"),
    )?.start.toISOString(),
    "2026-12-14T00:00:00.000Z",
  );
  assert.equal(
    keyChartWindow("30d", key, now)?.start.toISOString(),
    "2026-12-01T00:00:00.000Z",
  );
  assert.equal(keyChartWindow("range", key, now), null);
  assert.equal(keyChartWindow("7d", {} as PublicKey, now), null);
});

test("cumulative chart series accumulate each stack without mutating source data", () => {
  const rows = [
    { at: 1, input: 10, output: 5 },
    { at: 2, input: 20, output: 7 },
  ];
  assert.deepEqual(usageChartSeries(rows, true), [
    { at: 1, input: 10, output: 5 },
    { at: 2, input: 30, output: 12 },
  ]);
  assert.equal(rows[1].input, 20);
  assert.equal(usageChartSeries(rows, false), rows);
});

function historyRow(day: string, tokens: number, hour?: string): DailyUsage {
  return {
    day,
    hour,
    provider: "custom",
    requests: tokens,
    tokens: {
      input: tokens,
      output: 0,
      cacheRead: 0,
      cacheWrite: 0,
      reasoning: 0,
      unclassified: 0,
      total: tokens,
    },
    cost: {
      min: tokens / 10,
      max: tokens / 10,
      input: tokens / 10,
      output: 0,
      cacheRead: 0,
      cacheWrite: 0,
      reasoning: 0,
      priced: true,
    },
    unpriced: 0,
  };
}

test("budget history uses complete hourly detail and keeps daily fallback without double counting", () => {
  const old = historyRow("2026-12-14", 20);
  const recent = historyRow("2026-12-15", 10);
  const first = historyRow(recent.day, 4, "2026-12-15T00:00:00Z");
  const second = historyRow(recent.day, 6, "2026-12-15T01:00:00Z");
  const now = new Date("2026-12-15T02:30:00Z");
  const result = keyChartHistory(
    { old, recent },
    { first, second },
    false,
    now,
  );
  assert.equal(result.length, 3);
  assert.equal(result[0].hour, "2026-12-14T23:00:00.000Z");
  assert.equal(
    result.reduce((sum, row) => sum + row.tokens.total, 0),
    30,
  );
  assert.deepEqual(result.slice(1), [first, second]);
  const partial = keyChartHistory({ recent }, { first }, false, now);
  assert.equal(partial.length, 1);
  assert.equal(partial[0].tokens.total, 10);
  assert.equal(partial[0].hour, now.toISOString());
  assert.equal(recent.hour, undefined);
});

test("hourly completeness respects confirmed usage and never converts estimates into confirmed usage", () => {
  const daily = historyRow("2026-12-15", 10);
  const confirmed = historyRow(daily.day, 4);
  daily.confirmed = confirmed;
  const hour = { ...confirmed, hour: "2026-12-15T00:00:00Z" };
  assert.deepEqual(keyChartHistory({ daily }, { hour }), [hour]);
  const included = keyChartHistory(
    { daily },
    { hour },
    true,
    new Date("2026-12-15T01:00:00Z"),
  );
  assert.equal(included.length, 1);
  assert.equal(included[0].tokens.total, 10);
  assert.equal(included[0].confirmed?.tokens.total, 4);
});

test("budget snapshots select the matching calendar period without adding unknown reservations twice", () => {
  const week = {
    used: { tokens: 0, costMicros: 0 },
    reserved: { tokens: 40000000, costMicros: 32920125 },
    unknown: { tokens: 40000000, costMicros: 32920125 },
  };
  assert.equal(keyChartUsage("7d", { week }), week);
  assert.equal(keyChartUsage("today", { week }), undefined);
  assert.equal(week.used.costMicros + week.reserved.costMicros, 32920125);
});

test("quota summary uses the closest cap, never a sum or an average", () => {
  assert.equal(closestQuota([]), undefined);
  const tokens = { id: "daily_token_limit", usedPercent: 30 };
  const cost = { id: "weekly_cost_limit", usedPercent: 85 };
  const unknown = { id: "monthly_cost_limit", usedPercent: null };
  assert.equal(closestQuota([tokens]), tokens);
  assert.equal(closestQuota([tokens, cost]), cost);
  assert.equal(closestQuota([unknown, cost]), unknown);
  assert.equal(quotaLabel(null), "Unknown");
  assert.equal(quotaLabel(quotaPercent(0, 0)), "100%");
  assert.equal(quotaLabel(quotaPercent(101, 100)), "100%");
  assert.equal(quotaLabel(quotaPercent(9999, 10000)), ">99.9%");
});
