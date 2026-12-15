import type { DailyUsage } from "./types.ts";
import type { KeyChartBudget } from "./key-chart-limits.ts";

export interface WidgetQuota {
  id: string;
  unit: "tokens" | "usd_micros" | "requests";
  limit: number;
  used: number;
  reserved: number;
  remaining: number | null;
  usedPercent: number | null;
  reached: boolean;
  unresolved: boolean;
  resetsAt: number;
}
export interface WidgetTotals {
  tokens: number;
  costUSD: number;
  requests: number;
}
export interface WidgetSnapshot {
  daily: DailyUsage[];
  hourly: DailyUsage[];
  name: string;
  enabled: boolean;
  generatedAt: string;
  quotas: WidgetQuota[];
  totals: WidgetTotals;
  tokensPerSecond: number;
  tokensPerSecond10m: number;
  costPerSecond10m: number;
  requestsPerSecond10m: number;
  outputTokensPerSecond: number | null;
  series: { at: string; tokensPerSecond: number }[];
  recent: {
    at: string;
    model: string;
    tokens: number | null;
    status: number;
  }[];
}

export function widgetChartBudget(quotas: WidgetQuota[]): KeyChartBudget {
  const budget: KeyChartBudget = {};
  for (const quota of quotas) {
    const period = quota.id.startsWith("daily_")
      ? "daily"
      : quota.id.startsWith("weekly_")
        ? "weekly"
        : quota.id.startsWith("monthly_")
          ? "monthly"
          : null;
    if (!period) continue;
    if (quota.unit === "tokens") budget[`${period}TokenLimit`] = quota.limit;
    if (quota.unit === "usd_micros")
      budget[`${period}CostLimitUSD`] = quota.limit / 1e6;
  }
  return budget;
}
export const widgetNumber = (value: number) =>
  new Intl.NumberFormat("en-US", {
    maximumFractionDigits: 1,
    notation: value >= 10000 ? "compact" : "standard",
  }).format(value);
export const widgetMoney = (value: number) =>
  new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: value !== 0 && Math.abs(value) < 0.01 ? 6 : 2,
  }).format(value);
export function quotaValue(value: number, unit: WidgetQuota["unit"]) {
  return unit === "usd_micros"
    ? widgetMoney(value / 1e6)
    : `${widgetNumber(value)} ${unit}`;
}
export function quotaLabel(id: string) {
  return id.startsWith("daily_")
    ? "Daily"
    : id.startsWith("weekly_")
      ? "Weekly"
      : "Monthly";
}
export function widgetEstimate(data: WidgetSnapshot): number | null {
  if (
    !data.enabled ||
    data.quotas.some((quota) => quota.remaining === null || quota.unresolved)
  )
    return null;
  const estimates = data.quotas.flatMap((quota) => {
    if (quota.reached || quota.remaining === 0) return [0];
    const rate =
      quota.unit === "tokens"
        ? data.tokensPerSecond10m
        : quota.unit === "usd_micros"
          ? data.costPerSecond10m * 1e6
          : data.requestsPerSecond10m;
    return rate > 0 && quota.remaining !== null ? [quota.remaining / rate] : [];
  });
  return estimates.length ? Math.min(...estimates) : null;
}
export function widgetDuration(seconds: number) {
  if (seconds < 60) return `${Math.floor(Math.max(0, seconds))}s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m`;
  if (seconds < 86400)
    return `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;
  return `${Math.floor(seconds / 86400)}d ${Math.floor((seconds % 86400) / 3600)}h`;
}
