import { useState } from "react";
import { useHourCycle, usePreferences } from "./preferences.ts";
import { usageForDisplay } from "./usage-data.ts";
import {
  keyChartWindow,
  keyChartHistory,
  keyChartUsage,
  quotaLabel,
  quotaPercent,
  usageChartSeries,
  type KeyChartBudget,
  type KeyChartUsage,
} from "./key-chart-limits.ts";
import { Menu } from "@base-ui/react/menu";
import { HugeiconsIcon as Icon } from "@hugeicons/react";
import {
  ArrowDown01Icon,
  Tick02Icon,
  ViewIcon,
  ViewOffIcon,
} from "@hugeicons/core-free-icons";
import { Area, AreaChart, ReferenceLine, XAxis, YAxis } from "recharts";
import {
  providerNames,
  type DailyUsage,
  type Tokens,
  type Cost,
  type Provider,
  type PublicConnection,
  type UsageTotals,
} from "./types";
import { ProviderIcon } from "./ui.tsx";
import { ResetTimeline } from "./timeline.tsx";
import {
  Card,
  CardHeader,
  CardTitle,
  CardContent,
  CardAction,
} from "@/components/ui/card";
import {
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { toggleVariants } from "@/components/ui/toggle";
import { cn } from "@/lib/utils";
import { Input } from "@/components/ui/input";
import { Field, FieldLabel } from "@/components/ui/field";
import { Button } from "@/components/ui/button";

export const compact = (n: number) =>
  new Intl.NumberFormat(undefined, {
    notation: "compact",
    maximumFractionDigits: 2,
  }).format(n);
export const money = (n: number, precision?: number) =>
  n > 0 && n < 0.0001
    ? "<$0.0001"
    : new Intl.NumberFormat(undefined, {
        style: "currency",
        currency: "USD",
        maximumFractionDigits: precision ?? (n > 0 && n < 0.01 ? 4 : 2),
      }).format(n);
export function costLabel(c?: Cost) {
  if (!c?.priced) return "Unpriced";
  const prefix = c.estimated ? "≈" : "";
  if (c.max - c.min <= 0.00001) return `${prefix}${money(c.min)}`;
  let low = money(c.min),
    high = money(c.max);
  if (low === high) {
    low = money(c.min, 4);
    high = money(c.max, 4);
  }
  return `${prefix}${low} to ${high}`;
}
const summaryMoney = new Intl.NumberFormat(undefined, {
  style: "currency",
  currency: "USD",
  minimumFractionDigits: 2,
  maximumFractionDigits: 2,
});
export function costSummaryLabel(c?: Cost) {
  if (!c?.priced) return "Unpriced";
  const approximate = c.estimated || c.max - c.min > 0.00001;
  return `${approximate ? "≈" : ""}${summaryMoney.format((c.min + c.max) / 2)}`;
}
export function usageCostLabel(totals?: UsageTotals) {
  if (!totals) return money(0);
  if (totals.unpriced && totals.unpriced === totals.requests) return "Unpriced";
  return `${costSummaryLabel({ ...totals.cost, priced: true })}${totals.unpriced ? " +" : ""}`;
}
export const buckets = [
  "input",
  "cacheRead",
  "cacheWrite",
  "output",
  "reasoning",
  "unclassified",
] as const;
const labels = {
  input: "Input",
  cacheRead: "Cache read",
  cacheWrite: "Cache write",
  output: "Output",
  reasoning: "Reasoning",
  unclassified: "Unclassified",
};
const config: ChartConfig = Object.fromEntries(
  buckets.map((key, i) => [
    key,
    {
      label: labels[key],
      color: i < 5 ? `var(--chart-${i + 1})` : "var(--muted-foreground)",
    },
  ]),
);
const zeroTokens = (): Tokens => ({
  input: 0,
  cacheRead: 0,
  cacheWrite: 0,
  output: 0,
  reasoning: 0,
  unclassified: 0,
  total: 0,
});
const periods = {
  today: "Today",
  "7d": "Week",
  "30d": "Month",
  "90d": "90d",
  ytd: "YTD",
  year: "Year",
  all: "All time",
  range: "Date range",
} as const;
type Period = keyof typeof periods;
const primaryPeriods: Period[] = ["today", "7d", "30d"];

function usageRows(
  period: Period,
  daily: Record<string, DailyUsage> = {},
  hourly: Record<string, DailyUsage> = {},
  include: (provider: string) => boolean = () => true,
  range?: { from: string; to: string },
  includeEstimatedUsage = false,
  calendarStart?: Date,
) {
  const today = new Date();
  today.setUTCHours(0, 0, 0, 0);
  const start = new Date(today);
  const isHourly = period === "today" || !!calendarStart;
  if (period === "all") {
    const first = Object.values(daily ?? {})
      .map((v) => v.day)
      .filter((day) => day <= today.toISOString().slice(0, 10))
      .sort()[0];
    if (first) start.setTime(new Date(first).getTime());
  } else if (period === "ytd") {
    start.setUTCMonth(0, 1);
  } else if (!isHourly && period !== "range") {
    const days = period === "year" ? 365 : Number.parseInt(period);
    start.setUTCDate(start.getUTCDate() - days + 1);
  }
  const validDate = (value?: string) =>
    value &&
    /^\d{4}-\d{2}-\d{2}$/.test(value) &&
    value >= "1970-01-01" &&
    value <= today.toISOString().slice(0, 10)
      ? new Date(`${value}T00:00:00Z`)
      : null;
  const rangeStart = validDate(range?.from);
  const rangeEnd = validDate(range?.to);
  if (period === "range" && rangeStart && !Number.isNaN(rangeStart.getTime()))
    start.setTime(rangeStart.getTime());
  if (calendarStart) start.setTime(calendarStart.getTime());
  const end =
    period === "range" && rangeEnd && !Number.isNaN(rangeEnd.getTime())
      ? rangeEnd
      : isHourly
        ? new Date()
        : today;
  const monthly =
    period === "year" || end.getTime() - start.getTime() >= 90 * 86400000;
  const key = (date: Date) =>
    date.toISOString().slice(0, isHourly ? 13 : monthly ? 7 : 10);
  const rows = new Map<
    string,
    {
      at: number;
      tokens: Tokens;
      cost: Record<(typeof buckets)[number], number>;
      min: number;
      max: number;
      unpriced: number;
      estimated: number;
      requests: number;
    }
  >();
  for (const date = new Date(start); date <= end;) {
    rows.set(key(date), {
      at: date.getTime(),
      tokens: zeroTokens(),
      cost: {
        input: 0,
        cacheRead: 0,
        cacheWrite: 0,
        output: 0,
        reasoning: 0,
        unclassified: 0,
      },
      min: 0,
      max: 0,
      unpriced: 0,
      estimated: 0,
      requests: 0,
    });
    if (isHourly) date.setUTCHours(date.getUTCHours() + 1);
    else if (monthly) date.setUTCMonth(date.getUTCMonth() + 1, 1);
    else date.setUTCDate(date.getUTCDate() + 1);
  }
  const source = calendarStart
    ? keyChartHistory(daily, hourly, includeEstimatedUsage, end)
    : Object.values((isHourly ? hourly : daily) ?? {});
  for (const value of source) {
    if (!include(value.provider)) continue;
    const totals = usageForDisplay(value, includeEstimatedUsage);
    if (!totals) continue;
    const date = new Date(isHourly ? (value.hour ?? "") : value.day);
    if (Number.isNaN(date.getTime()) || date < start || date > end) continue;
    const row = rows.get(key(date));
    if (!row) continue;
    for (const k of [...buckets, "total"] as const)
      row.tokens[k] += totals.tokens[k];
    for (const k of buckets)
      if (k !== "unclassified") row.cost[k] += totals.cost[k];
    row.min += totals.cost.min;
    row.max += totals.cost.max;
    row.unpriced += totals.unpriced;
    row.estimated += totals.cost.estimated ? 1 : 0;
    row.requests += totals.requests;
  }
  const values = [...rows.values()];
  const last = values.at(-1);
  if (calendarStart && last && end.getTime() > last.at)
    values.push({
      ...last,
      at: end.getTime(),
      tokens: zeroTokens(),
      cost: {
        input: 0,
        cacheRead: 0,
        cacheWrite: 0,
        output: 0,
        reasoning: 0,
        unclassified: 0,
      },
      min: 0,
      max: 0,
      unpriced: 0,
      estimated: 0,
      requests: 0,
    });
  return { rows: values, isHourly, monthly };
}

export function TokenBreakdown({ tokens }: { tokens: Tokens }) {
  return (
    <div className="flex min-w-48 flex-col gap-2">
      {buckets
        .filter((k) => tokens[k] > 0)
        .map((k, i) => (
          <div
            key={k}
            className="flex items-center justify-between gap-8 text-xs"
          >
            <span className="flex items-center gap-2">
              <span
                className="size-2 rounded-full"
                style={{
                  background:
                    i < 5 ? config[k].color : "var(--muted-foreground)",
                }}
              />
              {labels[k]}
            </span>
            <span className="tabular-nums">
              {tokens[k].toLocaleString()}{" "}
              <span className="text-muted-foreground">
                {tokens.total
                  ? Math.round((tokens[k] / tokens.total) * 100)
                  : 0}
                %
              </span>
            </span>
          </div>
        ))}
      <div className="flex justify-between gap-8 border-t pt-2 text-xs">
        <span>Total</span>
        <span className="tabular-nums">{tokens.total.toLocaleString()}</span>
      </div>
    </div>
  );
}
export function UsageMetrics({
  daily,
  hourly,
  connections,
  resets = true,
  compactLayout = false,
  keyBudget,
  budgetUsage,
}: {
  daily?: Record<string, DailyUsage>;
  hourly?: Record<string, DailyUsage>;
  connections: PublicConnection[];
  // Reset times belong to accounts, so a single key's view leaves them out.
  resets?: boolean;
  compactLayout?: boolean;
  keyBudget?: KeyChartBudget;
  budgetUsage?: KeyChartUsage;
}) {
  const [period, setPeriod] = useState<Period>("7d");
  const [visibleLimits, setVisibleLimits] = useState({
    tokens: true,
    cost: true,
  });
  const budgetWindow = keyBudget ? keyChartWindow(period, keyBudget) : null;
  const [selected, setSelected] = useState<Provider[]>([]);
  const [from, setFrom] = useState(() =>
    new Date(Date.now() - 6 * 86400000).toISOString().slice(0, 10),
  );
  const [to, setTo] = useState(() => new Date().toISOString().slice(0, 10));
  const hourCycle = useHourCycle();
  const includeEstimatedUsage = usePreferences(
    (state) => state.includeEstimatedUsage,
  );
  const connected = [...new Set(connections.map((c) => c.provider))];
  // No provider selected means no filter.
  const active = selected.filter((p) => connected.includes(p));
  const shown = (provider: string) =>
    !active.length || active.includes(provider as Provider);
  const scope = [periods[period], ...active.map((p) => providerNames[p])].join(
    " · ",
  );
  return (
    <section
      aria-label="API usage summary"
      className={cn(
        "grid min-w-0 gap-3",
        compactLayout ? "@[40rem]/key-charts:grid-cols-2" : "sm:grid-cols-2",
      )}
    >
      <div className="col-span-full flex min-w-0 flex-wrap items-center justify-end gap-2">
        {period === "range" && (
          <div className="flex flex-wrap items-end gap-2">
            <Field>
              <FieldLabel htmlFor="usage-start-date">From (UTC)</FieldLabel>
              <Input
                id="usage-start-date"
                aria-label="Usage start date"
                type="date"
                value={from}
                min="1970-01-01"
                max={to}
                onChange={(event) => setFrom(event.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="usage-end-date">To (UTC)</FieldLabel>
              <Input
                id="usage-end-date"
                aria-label="Usage end date"
                type="date"
                value={to}
                min={from || "1970-01-01"}
                max={new Date().toISOString().slice(0, 10)}
                onChange={(event) => setTo(event.target.value)}
              />
            </Field>
          </div>
        )}
        {resets && (
          <ResetTimeline
            connections={connections.filter((c) => shown(c.provider))}
          />
        )}
        {connected.length > 1 && (
          <ToggleGroup
            aria-label="Providers"
            multiple
            value={active}
            onValueChange={(value) => setSelected(value as Provider[])}
            size="sm"
            spacing={0}
            className="rounded-full bg-muted/50 p-1"
          >
            {connected.map((provider) => (
              <ToggleGroupItem
                key={provider}
                value={provider}
                aria-label={providerNames[provider]}
                title={providerNames[provider]}
                className="w-8 px-0"
              >
                <ProviderIcon provider={provider} small />
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        )}
        <div
          role="group"
          aria-label="Usage period"
          className="flex items-center rounded-full bg-muted/50 p-1"
        >
          <ToggleGroup
            aria-label="Common periods"
            value={primaryPeriods.includes(period) ? [period] : []}
            onValueChange={(value) => {
              if (value[0]) setPeriod(value[0] as Period);
            }}
            size="sm"
            spacing={0}
          >
            {primaryPeriods.map((value) => (
              <ToggleGroupItem key={value} value={value}>
                {periods[value]}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          <Menu.Root modal={false}>
            <Menu.Trigger
              aria-label={
                primaryPeriods.includes(period)
                  ? "More periods"
                  : `More periods, ${periods[period]} selected`
              }
              aria-pressed={!primaryPeriods.includes(period)}
              className={cn(
                toggleVariants({ size: "sm" }),
                "gap-1 px-2 data-popup-open:bg-muted",
                !primaryPeriods.includes(period) && "pl-3",
              )}
            >
              {!primaryPeriods.includes(period) && periods[period]}
              <Icon icon={ArrowDown01Icon} size={16} />
            </Menu.Trigger>
            <Menu.Portal>
              <Menu.Positioner
                side="bottom"
                align="end"
                sideOffset={6}
                className="isolate z-50"
              >
                <Menu.Popup className="min-w-36 origin-(--transform-origin) rounded-3xl bg-popover p-1.5 text-popover-foreground shadow-lg ring-1 ring-foreground/5 outline-none data-closed:animate-out data-closed:fade-out-0 data-closed:zoom-out-95 data-open:animate-in data-open:fade-in-0 data-open:zoom-in-95 dark:ring-foreground/10">
                  <Menu.RadioGroup
                    value={period}
                    onValueChange={(value) => setPeriod(value as Period)}
                  >
                    {(Object.keys(periods) as Period[])
                      .filter((value) => !primaryPeriods.includes(value))
                      .map((value) => (
                        <Menu.RadioItem
                          key={value}
                          value={value}
                          closeOnClick
                          className="relative flex cursor-default items-center rounded-2xl py-2 pr-8 pl-3 text-sm font-medium outline-none select-none data-highlighted:bg-foreground/10"
                        >
                          {periods[value]}
                          <Menu.RadioItemIndicator className="absolute right-2.5 flex">
                            <Icon icon={Tick02Icon} size={16} />
                          </Menu.RadioItemIndicator>
                        </Menu.RadioItem>
                      ))}
                  </Menu.RadioGroup>
                </Menu.Popup>
              </Menu.Positioner>
            </Menu.Portal>
          </Menu.Root>
        </div>
      </div>
      {(["tokens", "cost"] as const).map((kind) => {
        const limit = budgetWindow?.[kind];
        const budget =
          budgetWindow && !active.length
            ? keyChartUsage(period, budgetUsage)
            : undefined;
        const budgetValue = (value: { tokens: number; costMicros: number }) =>
          kind === "tokens" ? value.tokens : value.costMicros / 1e6;
        const used = budget ? budgetValue(budget.used) : 0;
        const reserved = budget ? budgetValue(budget.reserved) : 0;
        const budgetEstimate = budget?.estimated
          ? budgetValue(budget.estimated)
          : 0;
        const unknown = budget ? budgetValue(budget.unknown) : 0;
        const committed = used + reserved;
        const formatAmount = kind === "tokens" ? compact : money;
        const { rows, isHourly, monthly } = usageRows(
          period,
          daily,
          hourly,
          shown,
          {
            from,
            to,
          },
          includeEstimatedUsage,
          budgetWindow?.start,
        );
        const dateLabel = (at: number, detailed = false) =>
          new Date(at).toLocaleString(undefined, {
            timeZone: "UTC",
            hourCycle,
            ...(isHourly
              ? hourCycle === "h12"
                ? {
                    hour: "numeric",
                    ...(period !== "today"
                      ? { month: "short", day: "numeric" }
                      : {}),
                  }
                : {
                    hour: "2-digit",
                    minute: "2-digit",
                    ...(period !== "today"
                      ? { month: "short", day: "numeric" }
                      : {}),
                  }
              : monthly
                ? { month: "short", ...(detailed ? { year: "numeric" } : {}) }
                : period === "7d" && !detailed
                  ? { weekday: "short" }
                  : { month: "short", day: "numeric" }),
          });
        const total = zeroTokens();
        let min = 0,
          max = 0,
          unpriced = 0,
          estimated = 0,
          requests = 0;
        for (const r of rows) {
          for (const k of [...buckets, "total"] as const)
            total[k] += r.tokens[k];
          min += r.min;
          max += r.max;
          unpriced += r.unpriced;
          estimated += r.estimated;
          requests += r.requests;
        }
        const cost: Cost = {
          min,
          max,
          priced: true,
          estimated: estimated > 0,
          input: 0,
          cacheRead: 0,
          cacheWrite: 0,
          output: 0,
          reasoning: 0,
        };
        for (const r of rows)
          for (const k of buckets)
            if (k !== "unclassified") cost[k] += r.cost[k];
        const historyAmount = kind === "tokens" ? total.total : max;
        const missingBudgetHistory =
          !!budget &&
          Math.abs(used - historyAmount) >
            Math.max(0.000001, Math.abs(used) * 1e-10);
        const showLimit = limit != null && visibleLimits[kind];
        const limitLabel = `${budgetWindow?.label} limit ${kind === "tokens" ? compact(limit ?? 0) : money(limit ?? 0)}`;
        const visibilityLabel = `${showLimit ? "Hide" : "Show"} ${kind === "tokens" ? "token" : "cost"} limit`;
        const series = usageChartSeries(
          rows.map((row) => ({
            at: row.at,
            ...row[kind === "tokens" ? "tokens" : "cost"],
          })),
          !!budgetWindow,
        );
        return (
          <Card
            key={kind}
            size="sm"
            className="gap-2 py-3"
            aria-label={
              kind === "tokens" ? "Token usage chart" : "Cost usage chart"
            }
          >
            <CardHeader>
              <CardTitle>
                {kind === "tokens" ? "Tokens" : "API-equivalent cost"}{" "}
                <span className="text-muted-foreground">· {scope}</span>
              </CardTitle>
              {limit != null && (
                <CardAction>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={visibilityLabel}
                    title={visibilityLabel}
                    aria-pressed={showLimit}
                    onClick={() =>
                      setVisibleLimits((current) => ({
                        ...current,
                        [kind]: !current[kind],
                      }))
                    }
                  >
                    <Icon icon={showLimit ? ViewIcon : ViewOffIcon} />
                  </Button>
                </CardAction>
              )}
            </CardHeader>
            <CardContent className="flex min-w-0 flex-col gap-3">
              <Tooltip>
                <TooltipTrigger
                  render={
                    <button
                      type="button"
                      className="w-fit text-left font-heading text-3xl font-semibold tracking-tight tabular-nums"
                      aria-label={
                        kind === "tokens" ? "Token breakdown" : "Cost breakdown"
                      }
                    />
                  }
                >
                  {budget
                    ? formatAmount(committed)
                    : kind === "tokens"
                      ? compact(total.total)
                      : requests === 0
                        ? money(0)
                        : unpriced === requests
                          ? "Unpriced"
                          : `${costSummaryLabel(cost)}${unpriced ? " +" : ""}`}
                </TooltipTrigger>
                <TooltipContent side="bottom" align="start">
                  {budgetWindow && (
                    <p className="mb-2 text-xs">
                      {budgetWindow.label} (UTC), from{" "}
                      {budgetWindow.start.toISOString().slice(0, 10)}.
                      Cumulative history.
                    </p>
                  )}
                  {budget && (
                    <p className="mb-2 text-xs">
                      Budget: recorded{" "}
                      {formatAmount(Math.max(0, used - budgetEstimate))}
                      {budgetEstimate > 0 &&
                        ` + estimated ${formatAmount(budgetEstimate)}`}{" "}
                      + reserved {formatAmount(reserved)}.
                      {unknown > 0 &&
                        ` Includes ${formatAmount(unknown)} with unknown final usage; not confirmed spend.`}
                      {(reserved > 0 || missingBudgetHistory) &&
                        " The dotted line shows used + reserved, not recorded spend."}
                    </p>
                  )}
                  {kind === "cost" && (
                    <p className="mb-2 text-xs">
                      {includeEstimatedUsage
                        ? "Including incomplete usage"
                        : "Reported usage only"}
                      {unpriced > 0 && `; ${unpriced} unpriced requests`}
                    </p>
                  )}
                  {kind === "tokens" ? (
                    <TokenBreakdown tokens={total} />
                  ) : (
                    <div className="flex max-w-80 flex-col gap-2">
                      <p>USD · API equivalent</p>
                      {buckets
                        .filter(
                          (k) =>
                            k !== "unclassified" &&
                            cost[k as Exclude<typeof k, "unclassified">] > 0,
                        )
                        .map((k) => (
                          <div key={k} className="flex justify-between gap-8">
                            <span>{labels[k]}</span>
                            <span>
                              {money(
                                cost[k as Exclude<typeof k, "unclassified">],
                              )}
                            </span>
                          </div>
                        ))}
                      {max > min && (
                        <>
                          <p>Calculation range: {costLabel(cost)}</p>
                          <p>
                            {estimated
                              ? "Includes rough ranges for requests without reported token usage. Actual cost may fall outside these ranges."
                              : "Cache writes: short-to-long retention range"}
                          </p>
                        </>
                      )}
                      <p className="text-muted-foreground">
                        Public API price estimates
                      </p>
                      <div className="flex gap-3">
                        <a
                          className="underline"
                          href="https://developers.openai.com/api/docs/pricing"
                          target="_blank"
                          rel="noreferrer"
                        >
                          OpenAI prices
                        </a>
                        <a
                          className="underline"
                          href="https://platform.claude.com/docs/en/about-claude/pricing"
                          target="_blank"
                          rel="noreferrer"
                        >
                          Claude prices
                        </a>
                      </div>
                    </div>
                  )}
                </TooltipContent>
              </Tooltip>
              {(reserved > 0 || showLimit) && (
                <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-xs text-muted-foreground">
                  <span>{reserved > 0 ? "Used + reserved" : ""}</span>
                  {showLimit && (
                    <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                      <span className="w-4 border-t-2 border-dashed border-[var(--chart-limit)]" />
                      <span>{limitLabel}</span>
                      {budget && limit != null && (
                        <span className="tabular-nums">
                          {quotaLabel(
                            budgetUsage?.unresolvedLimits?.includes(
                              `${budgetWindow?.label.toLowerCase()}_${kind === "tokens" ? "token" : "cost"}_limit`,
                            )
                              ? null
                              : quotaPercent(committed, limit),
                          )}
                        </span>
                      )}
                    </span>
                  )}
                </div>
              )}
              <ChartContainer
                config={config}
                className={cn(
                  "w-full aspect-auto",
                  budgetWindow ? "h-36" : "h-28",
                )}
              >
                <AreaChart
                  data={series}
                  margin={{ top: 12, right: 6, bottom: 0, left: 6 }}
                >
                  <YAxis hide domain={[0, "auto"]} />
                  <XAxis
                    dataKey="at"
                    tickFormatter={(at) => dateLabel(Number(at))}
                    tickLine={false}
                    axisLine={false}
                    tickMargin={8}
                    minTickGap={24}
                  />
                  <ChartTooltip
                    content={
                      <ChartTooltipContent
                        labelFormatter={(_, payload) =>
                          dateLabel(Number(payload[0]?.payload.at), true)
                        }
                        formatter={(value, name) => {
                          const k = name as keyof typeof labels;
                          return (
                            <div className="flex w-full justify-between gap-8">
                              <span>{labels[k]}</span>
                              <span className="font-mono">
                                {kind === "tokens"
                                  ? compact(Number(value))
                                  : money(Number(value))}
                              </span>
                            </div>
                          );
                        }}
                      />
                    }
                  />
                  {buckets
                    .filter((k) =>
                      rows.some(
                        (r) => r[kind === "tokens" ? "tokens" : "cost"][k] > 0,
                      ),
                    )
                    .map((k) => (
                      <Area
                        key={k}
                        dataKey={k}
                        stackId="total"
                        type="monotone"
                        stroke={`var(--color-${k})`}
                        strokeWidth={1.75}
                        fill={`var(--color-${k})`}
                        fillOpacity={0.15}
                        dot={rows.length === 1 ? { r: 3 } : false}
                        activeDot={{ r: 3 }}
                        isAnimationActive={false}
                      />
                    ))}
                  {showLimit && (
                    <ReferenceLine
                      y={limit}
                      stroke="var(--chart-limit)"
                      strokeWidth={2}
                      strokeDasharray="6 4"
                      ifOverflow="extendDomain"
                    />
                  )}
                  {budget && (reserved > 0 || missingBudgetHistory) && (
                    <ReferenceLine
                      y={committed}
                      stroke="var(--muted-foreground)"
                      strokeWidth={1.5}
                      strokeDasharray="3 3"
                      ifOverflow="extendDomain"
                      className="key-budget-reservation-line"
                    />
                  )}
                </AreaChart>
              </ChartContainer>
            </CardContent>
          </Card>
        );
      })}
    </section>
  );
}
