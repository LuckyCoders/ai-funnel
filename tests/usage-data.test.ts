import assert from "node:assert/strict";
import { test } from "node:test";
import {
  confirmedRequest,
  requestCostForDisplay,
  usageForDisplay,
} from "../src/usage-data.ts";
import type { Cost, Tokens, UsageTotals, RequestLog } from "../src/types.ts";

const tokens = (total: number): Tokens => ({
  input: total,
  output: 0,
  cacheRead: 0,
  cacheWrite: 0,
  reasoning: 0,
  unclassified: 0,
  total,
});
const cost = (min: number, max = min, estimated = false): Cost => ({
  min,
  max,
  input: min,
  output: 0,
  cacheRead: 0,
  cacheWrite: 0,
  reasoning: 0,
  priced: true,
  estimated,
});

test("confirmed usage is the default; opting in restores incomplete amounts", () => {
  const confirmed: UsageTotals = {
    tokens: tokens(100),
    cost: cost(10),
    requests: 1,
    unpriced: 0,
  };
  const all: UsageTotals = {
    tokens: tokens(150),
    cost: cost(15, 35, true),
    requests: 3,
    unpriced: 0,
    estimatedRequests: 1,
    confirmed,
  };
  const original = structuredClone(all);
  assert.equal(usageForDisplay(all), confirmed);
  const included = usageForDisplay(all, true)!;
  assert.equal(included.requests, 3);
  assert.equal(included.tokens.total, 150);
  assert.equal((included.cost.min + included.cost.max) / 2, 25);
  assert.equal(included.cost.estimated, true);
  assert.equal(usageForDisplay(all, false), confirmed);
  assert.deepEqual(all, original);
});

test("the opt-in marker follows uncertain data, not just the switch", () => {
  const confirmed: UsageTotals = {
    tokens: tokens(100),
    cost: cost(10),
    requests: 1,
    unpriced: 0,
  };
  const all = { ...confirmed, confirmed };
  assert.equal(usageForDisplay(all, true)!.cost.estimated, false);
  const interrupted = {
    ...all,
    requests: 2,
    tokens: tokens(120),
    cost: cost(12),
  };
  assert.equal(usageForDisplay(interrupted, true)!.cost.estimated, true);
  assert.equal(usageForDisplay(interrupted)!.cost.min, 10);
});

test("legacy guesses cannot become confirmed by hiding their marker", () => {
  const legacy: UsageTotals = {
    tokens: tokens(100),
    cost: cost(10, 20, true),
    requests: 2,
    unpriced: 0,
    estimatedRequests: 1,
  };
  assert.equal(usageForDisplay(legacy), undefined);
  assert.equal(usageForDisplay(legacy, true)!.cost.estimated, true);
  assert.equal(legacy.cost.estimated, true);
});

test("request details distinguish reported usage from interrupted or missing reports", () => {
  const measured: RequestLog = {
    id: "request",
    at: "2026-12-01T12:00:00Z",
    connectionId: "connection",
    keyId: "client",
    model: "model",
    status: 200,
    durationMs: 100,
    tokens: tokens(100),
    cost: cost(10),
  };
  assert.equal(confirmedRequest(measured), true);
  assert.equal(requestCostForDisplay(measured), measured.cost);
  assert.equal(requestCostForDisplay(measured, true), measured.cost);
  assert.equal(confirmedRequest({ ...measured, status: 499 }), false);
  assert.equal(confirmedRequest({ ...measured, status: 0 }), false);
  assert.equal(
    confirmedRequest({
      ...measured,
      cost: { ...cost(0), note: "The upstream reported no token usage" },
    }),
    false,
  );
  assert.equal(
    confirmedRequest({
      ...measured,
      tokens: { ...tokens(100), input: 0, unclassified: 100 },
    }),
    false,
  );
  const interrupted = { ...measured, status: 499 };
  assert.equal(requestCostForDisplay(interrupted), undefined);
  assert.equal(requestCostForDisplay(interrupted, true)?.estimated, true);
  assert.equal(measured.cost?.estimated, false);
  assert.equal(
    confirmedRequest({ ...measured, errorCode: "custom_upstream_interrupted" }),
    false,
  );
  assert.equal(
    confirmedRequest({ ...measured, cost: cost(0, 20, true) }),
    false,
  );
});
