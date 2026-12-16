import { test, expect } from "@playwright/test";
import type { BudgetSettlement, PendingBudget } from "../../src/key-budgets";

test("key budgets preserve zero, remove limits and show unresolved reservations", async ({
  page,
}) => {
  const clientKey = {
    id: "client",
    name: "Budgeted client",
    quotas: [
      { id: "daily_token_limit", usedPercent: 30 },
      { id: "daily_cost_limit", usedPercent: null },
    ],
    prefix: "fixture",
    enabled: true,
    expiresAt: null,
    dailyLimit: null,
    maxRequestBodyMiB: null,
    dailyTokenLimit: 1000 as number | null,
    monthlyTokenLimit: 5000 as number | null,
    weeklyTokenLimit: 2000 as number | null,
    weeklyCostLimitUSD: 0.02 as number | null,
    dailyCostLimitUSD: 0.01 as number | null,
    monthlyCostLimitUSD: 200 as number | null,
    grants: [{ connectionId: "example", accountIds: null, models: null }],
    imported: false,
    createdAt: "2026-01-01T00:00:00Z",
    lastUsedAt: null,
    requestsToday: 0,
  };
  const state = {
    connections: [
      {
        id: "example",
        provider: "custom",
        name: "Example upstream",
        enabled: true,
        accounts: [],
        models: ["fixture-model"],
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
  const period = {
    used: { tokens: 100, costMicros: 1000 },
    estimated: { tokens: 42, costMicros: 200 },
    reserved: { tokens: 200, costMicros: 2000 },
    unknown: { tokens: 50, costMicros: 500 },
  };
  const updates: unknown[] = [];
  let chartReads = 0;
  let pending: PendingBudget[] = [
    {
      id: "request-unknown",
      at: "2026-12-14T00:00:00Z",
      day: "2026-12-14",
      month: "2026-12",
      tokens: 50,
      costMicros: 500,
      unboundedCost: true,
    },
  ];
  const settlements: BudgetSettlement[] = [];
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/api/session")
      return route.fulfill({ json: { authenticated: true } });
    if (path === "/api/connections/example/models")
      return route.fulfill({ json: { data: [{ id: "fixture-model" }] } });
    if (path === "/api/keys/client/budgets/request-unknown/settle") {
      const input = route.request().postDataJSON();
      expect(input).toMatchObject({
        tokens: 25,
        costMicros: 10,
        reason: "Verified upstream report",
      });
      settlements.push({
        ...input,
        requestId: "request-unknown",
        at: new Date().toISOString(),
      });
      pending = [];
      return route.fulfill({ json: settlements[0] });
    }
    if (path === "/api/keys/client" && route.request().method() === "PATCH") {
      const settings = route.request().postDataJSON();
      updates.push(settings);
      Object.assign(clientKey, settings);
      return route.fulfill({ json: clientKey });
    }
    if (path.endsWith("/usage") || path.endsWith("/budgets")) {
      if (path.endsWith("/usage")) chartReads++;
      return route.fulfill({
        json: {
          daily: {},
          hourly: {},
          pending,
          settlements,
          cache: {
            since: "2026-12-14T20:00:00Z",
            until: "2026-12-14T21:00:00Z",
            routes: {
              "SSE → HTTP": {
                input: 40000,
                cached: 12000,
                hits: 2,
                requests: 4,
                largeMisses: 1,
                savedUSD: 0.0123,
                missingPrice: 0,
              },
            },
          },
          budgets: {
            unresolvedLimits: pending.length ? ["daily_cost_limit"] : [],
            day: period,
            month: {
              used: { tokens: 0, costMicros: 0 },
              reserved: { tokens: 0, costMicros: 0 },
              unknown: { tokens: 0, costMicros: 0 },
            },
            week: period,
            weekResetsAt: "2026-12-21T00:00:00Z",
            dayResetsAt: new Date(Date.now() + 86400000).toISOString(),
            monthResetsAt: new Date(Date.now() + 2592000000).toISOString(),
          },
        },
      });
    }
    return route.fulfill({ json: state });
  });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/keys");
  const budgets = page.getByRole("region", { name: "Current key budgets" });
  const cache = page.getByRole("region", { name: "Prompt cache" });
  await expect(cache).toContainText("30.0% cached");
  await expect(cache).toContainText("2 of 4 requests with cache reads");
  await expect(cache).toContainText("estimated read savings");
  await expect(
    page.getByText("Quota \u00b7 Unknown", { exact: true }),
  ).toBeVisible();
  await expect(
    budgets.getByText("Includes 42 estimated").first(),
  ).toBeVisible();
  await expect(budgets.getByText("30%", { exact: true })).toBeVisible();
  await expect(budgets.getByText("15%", { exact: true })).toHaveCount(2);
  await expect(budgets).toContainText("300 / 1,000");
  await expect(budgets).toContainText("Includes 200 reserved");
  await expect(budgets).toContainText("50 unresolved after interruption");
  await expect(budgets).toContainText(
    "Remaining unknown, blocked by unresolved usage",
  );
  await expect(budgets).toContainText("$0.003 / $0.01");
  await expect(budgets).toContainText("$0.00 / $200.00");
  await expect(budgets).toContainText("Remaining $200.00");
  await expect(budgets).not.toContainText("$200.000000");
  await expect(
    page.getByRole("status").filter({ hasText: "unknown prior usage" }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Budget reconciliation", exact: true })
      .getByRole("cell", { name: "Unknown", exact: true }),
  ).toBeVisible();
  const charts = page.getByRole("region", {
    name: "Usage charts · Budgeted client",
    exact: true,
  });
  await expect(
    charts.getByRole("button", { name: "Token breakdown", exact: true }),
  ).toBeVisible();
  expect(chartReads).toBe(1);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await charts.screenshot({
    path: test.info().outputPath("key-usage-popup-mobile.png"),
  });
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await page.getByRole("tab", { name: "Settings", exact: true }).click();
  const dailyTokens = page.getByRole("textbox", {
    name: "Tokens per day",
    exact: true,
  });
  const monthlyTokens = page.getByRole("textbox", {
    name: "Tokens per month",
    exact: true,
  });
  const weeklyTokens = page.getByRole("textbox", {
    name: "Tokens per week",
    exact: true,
  });
  const weeklyCost = page.getByRole("textbox", {
    name: "Estimated cost per week (USD)",
    exact: true,
  });
  const dailyCost = page.getByRole("textbox", {
    name: "Estimated cost per day (USD)",
    exact: true,
  });
  const monthlyCost = page.getByRole("textbox", {
    name: "Estimated cost per month (USD)",
    exact: true,
  });
  const save = page.getByRole("button", { name: "Save changes", exact: true });
  await expect(dailyTokens).toHaveValue("1000");
  await expect(weeklyTokens).toHaveValue("2000");
  await expect(weeklyCost).toHaveValue("0.02");
  await weeklyTokens.fill("12B");
  await expect(page.getByText("12,000,000,000", { exact: true })).toBeVisible();
  await weeklyTokens.fill("20000000");
  await expect(page.getByText("20M", { exact: true })).toBeVisible();
  await weeklyTokens.fill("10x");
  await expect(weeklyTokens).toHaveAttribute("aria-invalid", "true");
  await weeklyTokens.fill("0");
  await weeklyCost.fill("");
  await dailyTokens.fill("0");
  await monthlyTokens.fill("");
  await dailyCost.fill("0.000001");
  await monthlyCost.fill("");
  await save.click();
  await expect(save).toBeDisabled();
  expect(updates[0]).toMatchObject({
    dailyTokenLimit: 0,
    monthlyTokenLimit: null,
    dailyCostLimitUSD: 0.000001,
    monthlyCostLimitUSD: null,
    weeklyTokenLimit: 0,
    weeklyCostLimitUSD: null,
  });
  await page.reload();
  await page.getByRole("tab", { name: "Settings", exact: true }).click();
  await expect(dailyTokens).toHaveValue("0");
  await expect(monthlyTokens).toHaveValue("");
  await expect(dailyCost).toHaveValue("0.000001");
  await expect(monthlyCost).toHaveValue("");
  await expect(weeklyTokens).toHaveValue("0");
  await expect(weeklyCost).toHaveValue("");
  await weeklyTokens.fill("12b");
  await dailyTokens.fill("10K");
  await monthlyTokens.fill("1.5M");
  await save.click();
  await expect(save).toBeDisabled();
  expect(updates[1]).toMatchObject({
    dailyTokenLimit: 10000,
    weeklyTokenLimit: 12000000000,
    monthlyTokenLimit: 1500000,
  });
  expect(chartReads).toBe(2); // Inline charts load on each Usage mount, including reload.
  await page.getByRole("tab", { name: "Usage", exact: true }).click();
  await page.getByRole("button", { name: "Settle usage", exact: true }).click();
  const settlement = page.getByRole("dialog", {
    name: "Settle unresolved usage",
    exact: true,
  });
  await settlement
    .getByLabel("Unresolved tokens to charge", { exact: true })
    .fill("25");
  await settlement
    .getByLabel("Unresolved estimated cost to charge (USD)", { exact: true })
    .fill("0.000010");
  await settlement
    .getByLabel("Reason and verification", { exact: true })
    .fill("Verified upstream report");
  await settlement
    .getByRole("button", { name: "Record final usage", exact: true })
    .click();
  await expect(settlement).toBeHidden();
  await expect(
    page.getByRole("status").filter({ hasText: "unknown prior usage" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Settle usage", exact: true }),
  ).toHaveCount(0);
  await page.getByText("Settlement history (1)", { exact: true }).click();
  await expect(budgets).not.toContainText("Remaining unknown");
  await expect(
    page.getByRole("region", { name: "Budget reconciliation", exact: true }),
  ).toContainText("Verified upstream report");
  await page.screenshot({
    path: test.info().outputPath("budget-settlement-mobile.png"),
    fullPage: true,
  });
});

test("connector routing limits persist and fit a narrow screen", async ({
  page,
}) => {
  await page.request.post("/api/session", {
    data: { token: "browser-test-dashboard-key" },
  });
  const response = await page.request.post("/api/connections", {
    data: {
      provider: "custom",
      name: "Routing fixture",
      baseUrl: "http://127.0.0.1:9/v1",
      models: ["fixture"],
    },
  });
  expect(response.status()).toBe(201);
  const connection = await response.json();
  await page.setViewportSize({ width: 390, height: 844 });
  const openRouting = async () => {
    await page.goto("/connections");
    await page
      .getByRole("region", { name: "Routing fixture connection", exact: true })
      .getByRole("button", { name: "Manage", exact: true })
      .click();
    await page.getByRole("tab", { name: "Routing", exact: true }).click();
  };
  await openRouting();
  const weight = page.getByLabel("Relative capacity", { exact: true });
  const limit = page.getByLabel("Maximum concurrent requests", { exact: true });
  await expect(weight).toHaveValue("1");
  await weight.fill("4");
  await limit.fill("2");
  await page.getByRole("button", { name: "Save routing", exact: true }).click();
  await expect
    .poll(async () => {
      const state = await (await page.request.get("/api/state")).json();
      return state.connections.find(
        (item: { id: string }) => item.id === connection.id,
      ).connectorRouting;
    })
    .toEqual({ weight: 4, maxConcurrentRequests: 2 });
  await openRouting();
  await expect(weight).toHaveValue("4");
  await expect(limit).toHaveValue("2");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await page.request.delete(`/api/connections/${connection.id}`);
});
