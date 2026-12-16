import type { DailyUsage, KeyBudgetPeriod, PublicKey } from "./types.ts";
import { usageForDisplay } from "./usage-data.ts";

export type KeyChartUsage = Partial<
  Record<"day" | "week" | "month", KeyBudgetPeriod>
> & { unresolvedLimits?: string[] };

export function quotaPercent(amount: number, limit: number) {
  return limit === 0 ? 100 : Math.min(100, (amount / limit) * 100);
}

export function quotaLabel(percent: number | null) {
  if (percent === null) return "Unknown";
  if (percent > 0 && percent < 0.1) return "<0.1%";
  if (percent > 99.9 && percent < 100) return ">99.9%";
  return `${Number(percent.toFixed(1))}%`;
}

export function closestQuota(quotas: PublicKey["quotas"]) {
  if (!quotas?.length) return undefined;
  return quotas.reduce((closest, quota) =>
    (quota.usedPercent ?? Infinity) > (closest.usedPercent ?? Infinity)
      ? quota
      : closest,
  );
}

export function keyChartUsage(period: string, usage?: KeyChartUsage) {
  return usage?.[
    period === "today" ? "day" : period === "7d" ? "week" : "month"
  ];
}

export function keyChartHistory(
  daily: Record<string, DailyUsage>,
  hourly: Record<string, DailyUsage>,
  includeEstimatedUsage = false,
  now = new Date(),
) {
  const group = (row: DailyUsage) =>
    `${row.day}/${row.provider}/${row.connectionId ?? ""}`;
  const hours = new Map<string, DailyUsage[]>();
  for (const row of Object.values(hourly)) {
    if (!row.hour || !Number.isFinite(Date.parse(row.hour))) continue;
    const id = group(row);
    hours.set(id, [...(hours.get(id) ?? []), row]);
  }
  const result: DailyUsage[] = [];
  for (const row of Object.values(daily)) {
    const id = group(row);
    const detailed = hours.get(id) ?? [];
    hours.delete(id);
    const totals = usageForDisplay(row, includeEstimatedUsage);
    const parts = detailed.map((value) =>
      usageForDisplay(value, includeEstimatedUsage),
    );
    const fields = (value: typeof totals) => [
      value?.requests ?? 0,
      value?.tokens.total ?? 0,
      value?.cost.min ?? 0,
      value?.cost.max ?? 0,
    ];
    const complete =
      detailed.length > 0 &&
      fields(totals).every((value, index) => {
        const sum = parts.reduce(
          (total, part) => total + fields(part)[index],
          0,
        );
        return Math.abs(value - sum) <= Math.max(1e-8, Math.abs(value) * 1e-10);
      });
    if (complete) result.push(...detailed);
    else {
      const end = Math.min(Date.parse(`${row.day}T23:00:00Z`), +now);
      if (Number.isFinite(end))
        result.push({ ...row, hour: new Date(end).toISOString() });
    }
  }
  for (const detailed of hours.values()) result.push(...detailed);
  return result;
}

export type KeyChartBudget = Pick<
  PublicKey,
  | "dailyTokenLimit"
  | "weeklyTokenLimit"
  | "monthlyTokenLimit"
  | "dailyCostLimitUSD"
  | "weeklyCostLimitUSD"
  | "monthlyCostLimitUSD"
>;

export function keyChartWindow(
  period: string,
  key: KeyChartBudget,
  now = new Date(),
) {
  const start = new Date(now);
  start.setUTCHours(0, 0, 0, 0);
  if (period === "7d")
    start.setUTCDate(start.getUTCDate() - ((start.getUTCDay() + 6) % 7));
  else if (period === "30d") start.setUTCDate(1);
  else if (period !== "today") return null;
  const prefix =
    period === "today" ? "daily" : period === "7d" ? "weekly" : "monthly";
  const tokens = key[`${prefix}TokenLimit`];
  const cost = key[`${prefix}CostLimitUSD`];
  if (tokens == null && cost == null) return null;
  return {
    start,
    tokens,
    cost,
    label:
      period === "today" ? "Daily" : period === "7d" ? "Weekly" : "Monthly",
  };
}

export function usageChartSeries(
  rows: Record<string, number>[],
  cumulative: boolean,
) {
  if (!cumulative) return rows;
  const totals: Record<string, number> = {};
  return rows.map((row) =>
    Object.fromEntries(
      Object.entries(row).map(([name, value]) => {
        if (name === "at") return [name, value];
        totals[name] = (totals[name] ?? 0) + value;
        return [name, totals[name]];
      }),
    ),
  );
}
