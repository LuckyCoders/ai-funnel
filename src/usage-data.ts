import type { RequestLog, UsageTotals } from "./types.ts";

export function confirmedRequest(r: RequestLog) {
  return (
    !!r.tokens &&
    !!r.cost &&
    !r.cost.estimated &&
    r.cost.note !== "The upstream reported no token usage" &&
    r.tokens.unclassified === 0 &&
    r.status >= 200 &&
    r.status < 400 &&
    !r.errorCode
  );
}

export function requestCostForDisplay(
  r: RequestLog,
  includeEstimatedUsage = false,
) {
  if (!r.tokens || !r.cost) return undefined;
  if (confirmedRequest(r)) return r.cost;
  return includeEstimatedUsage ? { ...r.cost, estimated: true } : undefined;
}

// Select a saved view; never turn an inferred amount into a confirmed one by
// removing its marker. Old servers without a split can still show measured data.
export function usageForDisplay(
  totals: UsageTotals | undefined,
  includeEstimatedUsage = false,
): UsageTotals | undefined {
  if (!totals) return undefined;
  if (includeEstimatedUsage) {
    const incomplete = totals.confirmed
      ? totals.requests > totals.confirmed.requests
      : !!totals.estimatedRequests;
    return {
      ...totals,
      cost: {
        ...totals.cost,
        estimated: totals.cost.estimated || incomplete,
      },
    };
  }
  if (totals.confirmed) return totals.confirmed;
  return totals.cost.estimated || totals.estimatedRequests ? undefined : totals;
}
