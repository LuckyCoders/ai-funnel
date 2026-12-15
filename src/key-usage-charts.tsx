import { useEffect, useState } from "react";
import { api } from "./api";
import type { DailyUsage, PublicConnection, PublicKey } from "./types";
import { UsageMetrics } from "./metrics";
import { ErrorMessage } from "./ui";
import { Skeleton } from "@/components/ui/skeleton";
import type { KeyChartUsage } from "./key-chart-limits";

export default function KeyUsageCharts({
  keyId,
  connections,
  clientKey,
  revision,
}: {
  keyId: string;
  connections: PublicConnection[];
  clientKey: PublicKey;
  revision: number;
}) {
  const [usage, setUsage] = useState<{
    daily: Record<string, DailyUsage>;
    hourly: Record<string, DailyUsage>;
    budgets?: KeyChartUsage;
  }>();
  const [error, setError] = useState("");
  useEffect(() => {
    let current = true;
    const controller = new AbortController();
    setError("");
    api<NonNullable<typeof usage>>(
      `/keys/${keyId}/usage`,
      "GET",
      undefined,
      controller.signal,
    )
      .then((value) => {
        if (current) setUsage(value);
      })
      .catch((failure: Error) => {
        if (current) setError(failure.message);
      });
    return () => {
      current = false;
      controller.abort();
    };
  }, [keyId, clientKey, revision]);
  if (error) return <ErrorMessage>{error}</ErrorMessage>;
  if (!usage) return <Skeleton className="h-80 w-full" />;
  return (
    <UsageMetrics
      daily={usage.daily}
      hourly={usage.hourly}
      connections={connections}
      resets={false}
      compactLayout
      keyBudget={clientKey}
      budgetUsage={usage.budgets}
    />
  );
}
