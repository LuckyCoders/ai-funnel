import { useEffect, useState } from "react";
import { useLocation, useNavigate, useParams } from "react-router";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { cn } from "@/lib/utils";
import { UsageMetrics } from "./metrics";
import { widgetChartBudget } from "./widget-data";
import {
  quotaLabel,
  quotaValue,
  widgetDuration,
  widgetEstimate,
  widgetMoney,
  widgetNumber,
  type WidgetSnapshot,
  type WidgetTotals,
} from "./widget-data";

type Mode = "normal" | "mini" | "obs";

function useWidget(keyId: string | undefined, secret: string, refresh: number) {
  const [state, setState] = useState<{
    data: WidgetSnapshot | null;
    error: string;
    latency: number | null;
    updated: number;
  }>({ data: null, error: "", latency: null, updated: 0 });
  useEffect(() => {
    setState({ data: null, error: "", latency: null, updated: 0 });
    if (!keyId || !/^sw-[a-f0-9]{64}$/.test(secret)) {
      setState({
        data: null,
        error: "Invalid widget link. Ask the key owner for a new link.",
        latency: null,
        updated: 0,
      });
      return;
    }
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    let controller: AbortController;
    async function poll() {
      controller = new AbortController();
      const timeout = setTimeout(() => controller.abort(), 10000);
      let terminal = false;
      const started = performance.now();
      try {
        const response = await fetch(
          `/widget/${encodeURIComponent(keyId!)}/data`,
          {
            headers: { Authorization: `Bearer ${secret}` },
            credentials: "omit",
            cache: "no-store",
            signal: controller.signal,
            redirect: "error",
          },
        );
        if (response.status === 401) {
          terminal = true;
          if (active)
            setState({
              data: null,
              error:
                "This link has expired or been revoked. Ask the key owner for a new link.",
              latency: null,
              updated: 0,
            });
          return;
        }
        if (!response.ok) throw new Error("Update failed");
        const data = (await response.json()) as WidgetSnapshot;
        if (active)
          setState({
            data,
            error: "",
            latency: Math.round(performance.now() - started),
            updated: Date.now(),
          });
      } catch {
        if (active)
          setState((previous) => ({
            ...previous,
            error:
              "Connection lost. Displayed usage may be outdated. Retrying...",
          }));
      } finally {
        clearTimeout(timeout);
        if (active && !terminal)
          timer = setTimeout(() => void poll(), refresh * 1000);
      }
    }
    void poll();
    return () => {
      active = false;
      clearTimeout(timer);
      controller?.abort();
    };
  }, [keyId, secret, refresh]);
  return state;
}

function Budget({ data, compact }: { data: WidgetSnapshot; compact: boolean }) {
  return (
    <div className={compact ? "widget-budgets compact" : "widget-budgets"}>
      {!data.quotas.length && (
        <div className="widget-budget">
          <span className="widget-label">Remaining budget</span>
          <strong>No limit</strong>
          <small>No budgets configured for this key</small>
        </div>
      )}
      {data.quotas.map((quota) => (
        <div className="widget-budget" key={quota.id}>
          <span className="widget-label">
            {quotaLabel(quota.id)}{" "}
            {quota.unit === "usd_micros" ? "cost" : quota.unit} remaining
          </span>
          <strong className={quota.reached ? "text-destructive" : ""}>
            {quota.remaining === null ? (
              "Unknown"
            ) : quota.unit === "usd_micros" ? (
              quotaValue(quota.remaining, quota.unit)
            ) : (
              <>
                {widgetNumber(quota.remaining)} <em>{quota.unit}</em>
              </>
            )}
          </strong>
          <small>
            of {quotaValue(quota.limit, quota.unit)}
            {quota.reserved > 0
              ? ` / ${quotaValue(quota.reserved, quota.unit)} reserved`
              : ""}
          </small>
          <div
            role="progressbar"
            aria-label={`${quotaLabel(quota.id)} ${quota.unit} used`}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={quota.usedPercent ?? undefined}
            aria-valuetext={
              quota.unresolved
                ? "Unknown prior usage"
                : `${Math.round(quota.usedPercent ?? 0)}% used`
            }
            className="widget-progress"
          >
            <span
              style={{
                width: `${Math.min(100, Math.max(0, quota.usedPercent ?? 0))}%`,
              }}
            />
          </div>
          {!compact && (
            <small>
              Resets {new Date(quota.resetsAt * 1000).toLocaleString()}
            </small>
          )}
        </div>
      ))}
    </div>
  );
}

export default function KeyWidget() {
  const { keyId } = useParams();
  const location = useLocation();
  const navigate = useNavigate();
  const query = new URLSearchParams(location.search);
  const requestedMode = query.get("mode");
  const mode: Mode =
    requestedMode === "mini" || requestedMode === "obs"
      ? requestedMode
      : "normal";
  const requestedRefresh = Number(query.get("refresh"));
  const refresh = [5, 10, 30, 60].includes(requestedRefresh)
    ? requestedRefresh
    : 5;
  const secret = location.hash.slice(1);
  const { data, error, latency, updated } = useWidget(keyId, secret, refresh);
  const [baseline, setBaseline] = useState<{
    identity: string;
    totals: WidgetTotals;
    at: number;
  } | null>(null);
  const [clock, setClock] = useState(Date.now());
  const identity = `${keyId}:${secret}`;
  useEffect(() => {
    document.documentElement.dataset.widgetMode = mode;
    return () => {
      delete document.documentElement.dataset.widgetMode;
    };
  }, [mode]);
  useEffect(() => {
    const title = document.title;
    const wasDark = document.documentElement.classList.contains("dark");
    document.documentElement.classList.add("dark");
    document.title = "Usage widget | AI Funnel";
    return () => {
      document.title = title;
      if (!wasDark) document.documentElement.classList.remove("dark");
    };
  }, []);
  useEffect(() => {
    const timer = setInterval(() => setClock(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  useEffect(() => {
    if (data)
      setBaseline((previous) =>
        previous?.identity === identity
          ? previous
          : { identity, totals: data.totals, at: Date.now() },
      );
  }, [data, identity]);
  function configure(name: string, value: string) {
    const next = new URLSearchParams(location.search);
    next.set(name, value);
    void navigate(
      { pathname: location.pathname, search: `?${next}`, hash: location.hash },
      { replace: true },
    );
  }
  const session =
    data && baseline?.identity === identity
      ? {
          tokens: Math.max(0, data.totals.tokens - baseline.totals.tokens),
          costUSD: Math.max(0, data.totals.costUSD - baseline.totals.costUSD),
          requests: Math.max(
            0,
            data.totals.requests - baseline.totals.requests,
          ),
        }
      : null;
  const estimate = data ? widgetEstimate(data) : null;
  const unresolved = data?.quotas.some(
    (quota) => quota.unresolved || quota.remaining === null,
  );
  const blocked = data?.quotas.some((quota) => quota.reached);
  const compact = mode !== "normal";
  const series = data?.series ?? [];
  const peak = Math.max(1, ...series.map((point) => point.tokensPerSecond));
  const points = series
    .map(
      (point, index) =>
        `${(index / Math.max(1, series.length - 1)) * 600},${72 - (point.tokensPerSecond / peak) * 60}`,
    )
    .join(" ");
  return (
    <main className={cn("dark usage-widget", `widget-${mode}`)}>
      <article className="widget-card">
        <header className="widget-header">
          <div className="min-w-0">
            <p className="widget-brand">
              AI <span className="widget-brand-accent">FUNNEL</span>{" "}
              <span>/ LIVE USAGE</span>
            </p>
            <h1>{data?.name ?? "Usage widget"}</h1>
          </div>
          <span
            className={cn("widget-live", error && "offline")}
            title="Round-trip time to refresh this widget, not model response latency"
          >
            {error
              ? "Offline"
              : latency === null
                ? "Connecting"
                : `${latency} ms`}
          </span>
        </header>
        <div className="widget-controls">
          <ToggleGroup
            size="sm"
            value={[mode]}
            onValueChange={(values) => {
              if (values[0]) configure("mode", values[0]);
            }}
            aria-label="Widget layout"
          >
            {(["normal", "mini", "obs"] as const).map((value) => (
              <ToggleGroupItem key={value} value={value}>
                {value === "obs" ? "OBS" : value === "mini" ? "Mini" : "Normal"}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          <div className="widget-refresh">
            Refresh{" "}
            <Select
              value={String(refresh)}
              onValueChange={(value) => {
                if (value) configure("refresh", value);
              }}
            >
              <SelectTrigger size="sm" aria-label="Refresh interval">
                <SelectValue>{refresh}s</SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {[5, 10, 30, 60].map((seconds) => (
                    <SelectItem value={String(seconds)} key={seconds}>
                      {seconds}s
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          </div>
        </div>
        {error && (
          <div className="mx-4 mb-4">
            <Alert variant="destructive">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          </div>
        )}
        {!data && !error && (
          <div aria-label="Loading usage" className="flex flex-col gap-4 p-5">
            <Skeleton className="h-20 w-full" />
            <Skeleton className="h-28 w-full" />
          </div>
        )}
        {data && (
          <>
            {(!data.enabled || unresolved || blocked) && (
              <div className="mx-4 mb-4">
                <Alert role="status">
                  <AlertDescription>
                    {!data.enabled
                      ? "Key paused. New requests are disabled."
                      : unresolved
                        ? "Unknown prior usage. New generations are blocked until the owner settles usage."
                        : "Budget reached. New generations are blocked until reset or a budget change."}
                  </AlertDescription>
                </Alert>
              </div>
            )}
            {mode === "mini" && (
              <section className="widget-mini-values" aria-label="Budget usage">
                {!data.quotas.length && (
                  <div aria-label="Total recorded cost, no configured limit">
                    <strong>{widgetMoney(data.totals.costUSD)}</strong>
                    <span> / No limit</span>
                  </div>
                )}
                {data.quotas.map((quota) => (
                  <div
                    key={quota.id}
                    aria-label={`${quotaLabel(quota.id)} ${quota.unit} used plus reserved / limit`}
                    title={`${quotaLabel(quota.id)}: used + reserved / limit${quota.reserved > 0 ? ` (${quotaValue(quota.reserved, quota.unit)} reserved)` : ""}`}
                    className={quota.reached ? "text-destructive" : ""}
                  >
                    {data.quotas.length > 1 && (
                      <small>{quotaLabel(quota.id)}</small>
                    )}
                    <strong>
                      {quota.unresolved || quota.remaining === null
                        ? "Unknown"
                        : quotaValue(quota.used + quota.reserved, quota.unit)}
                    </strong>
                    <span> / {quotaValue(quota.limit, quota.unit)}</span>
                  </div>
                ))}
              </section>
            )}
            {mode !== "mini" && (
              <>
                <Budget data={data} compact={compact} />
                <div className="widget-stats">
                  <div>
                    <span className="widget-label">Estimated time left</span>
                    <strong>
                      {!data.enabled || unresolved
                        ? "Blocked"
                        : estimate === null
                          ? "Not enough data"
                          : widgetDuration(estimate)}
                    </strong>
                    <small>Recorded 10m rate; ignores resets</small>
                  </div>
                  <div>
                    <span className="widget-label">Spend rate / 5m</span>
                    <strong>
                      {widgetNumber(data.tokensPerSecond)} <em>tok/s</em>
                    </strong>
                    <small>All recorded tokens</small>
                  </div>
                  <div>
                    <span className="widget-label">Output speed / 5m</span>
                    <strong>
                      {data.outputTokensPerSecond === null
                        ? "--"
                        : widgetNumber(data.outputTokensPerSecond)}{" "}
                      <em>tok/s</em>
                    </strong>
                    <small>Response-time weighted</small>
                  </div>
                </div>
                <section className="widget-session" aria-label="Local session">
                  <div className="flex items-center justify-between gap-3">
                    <span className="widget-label">
                      Local session{" "}
                      <span className="tabular-nums">
                        {baseline?.identity === identity
                          ? widgetDuration((clock - baseline.at) / 1000)
                          : "0s"}
                      </span>
                    </span>
                    <Button
                      size="xs"
                      variant="ghost"
                      onClick={() =>
                        setBaseline({
                          identity,
                          totals: data.totals,
                          at: Date.now(),
                        })
                      }
                    >
                      Reset session
                    </Button>
                  </div>
                  <div className="widget-session-values">
                    <strong>
                      {mode === "obs" ? (
                        <>
                          {widgetNumber(session?.tokens ?? 0)} <em>tok.</em>
                        </>
                      ) : (
                        widgetMoney(session?.costUSD ?? 0)
                      )}
                    </strong>
                    <span>
                      {mode === "obs"
                        ? widgetMoney(session?.costUSD ?? 0)
                        : `${widgetNumber(session?.tokens ?? 0)} tokens`}
                    </span>
                    <span>{widgetNumber(session?.requests ?? 0)} requests</span>
                  </div>
                  {!compact && (
                    <small>
                      Since opening or resetting this view. Does not reset key
                      usage or billing.
                    </small>
                  )}
                </section>
              </>
            )}
            {mode === "normal" && (
              <section
                className="widget-history @container/key-charts"
                aria-label="Usage history charts"
              >
                <UsageMetrics
                  daily={Object.fromEntries(
                    data.daily.map((row, index) => [String(index), row]),
                  )}
                  hourly={Object.fromEntries(
                    data.hourly.map((row, index) => [String(index), row]),
                  )}
                  connections={[]}
                  resets={false}
                  compactLayout
                  keyBudget={widgetChartBudget(data.quotas)}
                />
              </section>
            )}
            {!compact && (
              <>
                <section
                  className="widget-chart"
                  aria-label="Recorded token spend over the last five minutes"
                >
                  <div className="flex justify-between">
                    <span className="widget-label">Token spend</span>
                    <small>5 minutes / 30s buckets</small>
                  </div>
                  <svg
                    viewBox="0 0 600 80"
                    role="img"
                    aria-label="Token spend in tokens per second"
                    preserveAspectRatio="none"
                  >
                    <path d="M0 73 H600" stroke="var(--border)" fill="none" />
                    <polyline
                      points={points}
                      fill="none"
                      stroke="var(--widget-accent)"
                      strokeWidth="2.5"
                      vectorEffect="non-scaling-stroke"
                    />
                  </svg>
                  <div className="flex justify-between">
                    <small>-5m</small>
                    <small>Now</small>
                  </div>
                </section>
                <section className="widget-recent">
                  <h2 className="widget-label">Recent requests</h2>
                  {!data.recent.length ? (
                    <p className="text-sm text-muted-foreground">
                      No recorded requests yet.
                    </p>
                  ) : (
                    <ul>
                      {data.recent.map((request, index) => (
                        <li key={`${request.at}:${index}`}>
                          <time dateTime={request.at}>
                            {new Date(request.at).toLocaleTimeString()}
                          </time>
                          <span className="truncate">
                            {request.model || "Unknown model"}
                          </span>
                          <span>
                            {request.tokens === null
                              ? "Unknown usage"
                              : `${widgetNumber(request.tokens)} tok`}
                          </span>
                          <span
                            className={
                              request.status >= 400
                                ? "text-destructive"
                                : "text-muted-foreground"
                            }
                          >
                            {request.status}
                          </span>
                        </li>
                      ))}
                    </ul>
                  )}
                </section>
              </>
            )}
            {mode !== "mini" && (
              <footer className="widget-footer">
                <span>Read-only / API-equivalent cost</span>
                <time
                  dateTime={new Date(updated).toISOString()}
                  title="Last successful update"
                >
                  Updated {Math.max(0, Math.floor((clock - updated) / 1000))}s
                  ago
                </time>
              </footer>
            )}
          </>
        )}
      </article>
    </main>
  );
}
