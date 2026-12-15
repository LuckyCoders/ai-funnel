import type { DailyUsage, PublicKey } from "../../../src/types.ts";

export function keyChartFixture(now = new Date()) {
  const today = new Date(now);
  today.setUTCHours(0, 0, 0, 0);
  const clientKey: PublicKey = {
    id: "chart-preview",
    name: "diagnostic",
    prefix: "local-demo",
    enabled: true,
    expiresAt: null,
    dailyLimit: 500,
    dailyTokenLimit: 100000,
    weeklyTokenLimit: 200000,
    monthlyTokenLimit: 300000,
    dailyCostLimitUSD: 1.25,
    weeklyCostLimitUSD: 2.5,
    monthlyCostLimitUSD: 5,
    imported: false,
    createdAt: "2026-12-01T00:00:00Z",
    lastUsedAt: now.toISOString(),
    requestsToday: 16,
    grants: [
      { connectionId: "preview-upstream", accountIds: null, models: null },
    ],
  };
  function row(
    day: string,
    tokens: number,
    amount: number,
    hour?: string,
  ): DailyUsage {
    return {
      day,
      hour,
      provider: "custom",
      connectionId: "preview-upstream",
      requests: 16,
      unpriced: 0,
      tokens: {
        input: tokens * 0.5,
        cacheRead: tokens * 0.3,
        cacheWrite: 0,
        output: tokens * 0.2,
        reasoning: 0,
        unclassified: 0,
        total: tokens,
      },
      cost: {
        min: amount,
        max: amount,
        priced: true,
        input: amount * 0.6,
        cacheRead: amount * 0.1,
        cacheWrite: 0,
        output: amount * 0.3,
        reasoning: 0,
      },
    };
  }
  const daily: Record<string, DailyUsage> = {};
  for (let day = 1; day <= today.getUTCDate(); day++) {
    const date = new Date(today);
    date.setUTCDate(day);
    const stamp = date.toISOString().slice(0, 10);
    daily[stamp] = row(
      stamp,
      6500 + (day % 5) * 1500,
      0.11 + (day % 5) * 0.025,
    );
  }
  const hourly: Record<string, DailyUsage> = {};
  const hours = now.getUTCHours() + 1;
  const stamp = today.toISOString().slice(0, 10);
  daily[stamp].requests = hours * 16;
  for (let hour = 0; hour < hours; hour++) {
    const at = new Date(today);
    at.setUTCHours(hour);
    hourly[at.toISOString()] = row(
      stamp,
      daily[stamp].tokens.total / hours,
      daily[stamp].cost.max / hours,
      at.toISOString(),
    );
  }
  const week = new Date(today);
  week.setUTCDate(week.getUTCDate() - ((week.getUTCDay() + 6) % 7));
  function budget(since: Date) {
    const included = Object.values(daily).filter(
      (value) => new Date(value.day) >= since,
    );
    return {
      used: {
        tokens: included.reduce((sum, value) => sum + value.tokens.total, 0),
        costMicros: Math.round(
          included.reduce((sum, value) => sum + value.cost.max * 1e6, 0),
        ),
      },
      reserved: { tokens: 0, costMicros: 0 },
      unknown: { tokens: 0, costMicros: 0 },
    };
  }
  const month = new Date(today);
  month.setUTCDate(1);
  const usage = {
    daily,
    hourly,
    pending: [],
    settlements: [],
    budgets: {
      day: budget(today),
      week: budget(week),
      month: budget(month),
      unresolvedLimits: [],
      dayResetsAt: new Date(+today + 86400000).toISOString(),
      weekResetsAt: new Date(+week + 7 * 86400000).toISOString(),
      monthResetsAt: new Date(
        Date.UTC(today.getUTCFullYear(), today.getUTCMonth() + 1, 1),
      ).toISOString(),
    },
  };
  const state = {
    connections: [
      {
        id: "preview-upstream",
        provider: "custom",
        name: "Local demo upstream",
        enabled: true,
        accounts: [],
        models: ["demo-model"],
        baseUrl: "https://example.invalid/v1",
        wireApi: "responses",
      },
    ],
    keys: [clientKey],
    requests: [],
    daily: {},
    hourly: {},
    keyUsage: {},
    accountUsage: {},
    settings: { autoUseResets: false, hasHubKey: false },
  };
  return { state, usage, clientKey };
}
