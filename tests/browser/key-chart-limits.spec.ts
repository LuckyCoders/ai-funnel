import { expect, test } from "@playwright/test";
import { keyChartFixture } from "./fixtures/key-chart-limits.ts";

test("sidebar quota badges change tint at each threshold", async ({ page }) => {
  const fixture = keyChartFixture();
  const cases = [
    [49.9, "bg-success/15"],
    [50, "bg-sky-500/15"],
    [80, "bg-warning/15"],
    [100, "bg-destructive/10"],
    [null, "bg-destructive/10"],
  ] as const;
  const keys = cases.map(([usedPercent], index) => ({
    ...fixture.clientKey,
    id: `key-${index}`,
    name: `Key ${index}`,
    quotas: [{ id: "weekly_token_limit", usedPercent }],
  }));
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    await route.fulfill({
      json: path.endsWith("/session")
        ? { authenticated: true }
        : path.endsWith("/usage") || path.endsWith("/budgets")
          ? fixture.usage
          : { ...fixture.state, keys },
    });
  });
  await page.goto("/keys");
  for (const [percent, tint] of cases) {
    const label = percent === null ? "Unknown" : `${percent}%`;
    const badge = page.locator(
      `button span[title="weekly token limit: ${label} including reservations"]`,
    );
    await expect(badge).toContainClass(tint);
    await expect(badge).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
  }
});

for (const [name, timestamp, period] of [
  ["Monday", "2026-12-14T12:00:00Z", "Week"],
  ["first day of month", "2026-12-01T12:00:00Z", "Month"],
] as const) {
  test(`either metric limit aligns both charts to the calendar on ${name}`, async ({
    page,
  }) => {
    const now = new Date(timestamp);
    await page.clock.setFixedTime(now);
    const yesterday = new Date(now.getTime() - 86400000);
    const fixture = keyChartFixture(yesterday);
    const stamp = yesterday.toISOString().slice(0, 10);
    fixture.usage.daily = { [stamp]: fixture.usage.daily[stamp] };
    fixture.usage.hourly = {};
    for (const name of ["day", "week", "month"] as const)
      fixture.usage.budgets[name].used = { tokens: 0, costMicros: 0 };
    fixture.clientKey.weeklyTokenLimit = null;
    fixture.clientKey.monthlyTokenLimit = null;
    await page.route("**/api/**", async (route) => {
      const path = new URL(route.request().url()).pathname;
      await route.fulfill({
        json: path.endsWith("/session")
          ? { authenticated: true }
          : path.endsWith("/usage") || path.endsWith("/budgets")
            ? fixture.usage
            : fixture.state,
      });
    });
    const charts = page.getByRole("region", { name: "API usage summary" });
    const tokens = charts.getByRole("button", {
      name: "Token breakdown",
      exact: true,
    });
    const cost = charts.getByRole("button", {
      name: "Cost breakdown",
      exact: true,
    });
    async function openCharts() {
      await page.goto("/keys");
      await charts.getByRole("button", { name: period, exact: true }).click();
    }
    await openCharts();
    await expect(tokens).toHaveText("0");
    await expect(cost).toHaveText("$0.00");
    await expect(
      charts.getByRole("button", { name: /^(Hide|Show) token limit$/ }),
    ).toHaveCount(0);
    await expect(
      charts.getByText(/No usage in this budget period/),
    ).toHaveCount(0);
    await cost.hover();
    await expect(page.getByRole("tooltip")).toContainText(
      `from ${timestamp.slice(0, 10)}`,
    );
    await charts.getByRole("button", { name: "Hide cost limit" }).click();
    await expect(cost).toHaveText("$0.00");
    await expect(tokens).toHaveText("0");
    fixture.clientKey.weeklyTokenLimit = 200000;
    fixture.clientKey.monthlyTokenLimit = 300000;
    await openCharts();
    await expect(tokens).toHaveText("0");
    await expect(cost).toHaveText("$0.00");
    fixture.clientKey.weeklyCostLimitUSD = null;
    fixture.clientKey.monthlyCostLimitUSD = null;
    await openCharts();
    await expect(tokens).toHaveText("0");
    await expect(cost).toHaveText("$0.00");
    fixture.clientKey.weeklyTokenLimit = null;
    fixture.clientKey.monthlyTokenLimit = null;
    await openCharts();
    await expect(tokens).not.toHaveText("0");
    await expect(cost).not.toHaveText("$0.00");
    await expect(
      charts.getByRole("button", { name: /^(Hide|Show) (token|cost) limit$/ }),
    ).toHaveCount(0);
    await expect(
      charts.getByText(/No usage in this budget period/),
    ).toHaveCount(0);
  });
}

test("key charts show matching budget references and independent eye controls", async ({
  page,
}) => {
  const fixture = keyChartFixture();
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    return route.fulfill({
      json: path.endsWith("/session")
        ? { authenticated: true }
        : path.endsWith("/usage") || path.endsWith("/budgets")
          ? fixture.usage
          : fixture.state,
    });
  });
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto("/keys");
  const charts = page.getByRole("region", { name: "API usage summary" });
  await charts.getByRole("button", { name: "Month", exact: true }).click();
  await expect(charts.getByText("Monthly limit 300K")).toBeVisible();
  await expect(charts.getByText("Monthly limit $5.00")).toBeVisible();
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(2);
  await charts.getByRole("button", { name: "Hide token limit" }).click();
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(1);
  await expect(
    charts.getByRole("button", { name: "Show token limit" }),
  ).toHaveAttribute("aria-pressed", "false");
  await charts.getByRole("button", { name: "Show token limit" }).click();
  await charts.getByRole("button", { name: "Today", exact: true }).click();
  await expect(charts.getByText("Daily limit 100K")).toBeVisible();
  await expect(charts.getByText("Daily limit $1.25")).toBeVisible();
  fixture.clientKey.weeklyTokenLimit = 0;
  fixture.clientKey.weeklyCostLimitUSD = null;
  await page.reload();
  await expect(charts.getByText("Weekly limit 0")).toBeVisible();
  await expect(
    charts.getByRole("button", { name: "Hide cost limit" }),
  ).toHaveCount(0);
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(1);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(
    charts.getByRole("button", { name: "Hide token limit" }),
  ).toBeVisible();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  Object.assign(fixture.clientKey, {
    dailyTokenLimit: null,
    weeklyTokenLimit: null,
    monthlyTokenLimit: null,
    dailyCostLimitUSD: null,
    weeklyCostLimitUSD: null,
    monthlyCostLimitUSD: null,
  });
  await page.reload();
  await expect(
    charts.getByText("API-equivalent cost", { exact: false }),
  ).toBeVisible();
  await expect(
    charts.getByRole("button", { name: /^(Hide|Show) (token|cost) limit$/ }),
  ).toHaveCount(0);
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(0);
});

test("key charts show reserved budget totals without inventing confirmed spend and refresh with the key", async ({
  page,
}) => {
  const now = new Date("2026-12-15T12:30:00Z");
  await page.clock.install({ time: now });
  const fixture = keyChartFixture(now);
  fixture.clientKey.name = "Example project";
  fixture.clientKey.weeklyCostLimitUSD = 200;
  fixture.clientKey.weeklyTokenLimit = null;
  fixture.usage.daily = {};
  fixture.usage.hourly = {};
  fixture.usage.budgets.week = {
    used: { tokens: 0, costMicros: 0 },
    reserved: { tokens: 40218678, costMicros: 32920125 },
    unknown: { tokens: 40218678, costMicros: 32920125 },
  };
  let requests = 0;
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith("/usage")) requests++;
    await route.fulfill({
      json: path.endsWith("/session")
        ? { authenticated: true }
        : path.endsWith("/usage") || path.endsWith("/budgets")
          ? fixture.usage
          : fixture.state,
    });
  });
  await page.goto("/keys");
  const charts = page.getByRole("region", { name: "API usage summary" });
  const cost = charts.getByRole("button", {
    name: "Cost breakdown",
    exact: true,
  });
  await expect(cost).toHaveText("$32.92");
  await expect(
    charts.getByText("Used + reserved", { exact: true }),
  ).toHaveCount(2);
  await expect(charts.getByText(/unknown final usage/)).toHaveCount(0);
  await cost.focus();
  const accounting = page.getByRole("tooltip");
  await expect(accounting).toContainText("recorded $0.00 + reserved $32.92");
  await expect(accounting).toContainText(
    "unknown final usage; not confirmed spend",
  );
  await cost.blur();
  await expect(charts.locator(".key-budget-reservation-line")).toHaveCount(2);
  await expect(charts.getByText(/No usage in this budget period/)).toHaveCount(
    0,
  );
  await charts.getByRole("button", { name: "Hide cost limit" }).click();
  await expect(cost).toHaveText("$32.92");
  const count = requests;
  fixture.usage.budgets.week.reserved.costMicros = 34000000;
  fixture.usage.budgets.week.unknown.costMicros = 34000000;
  await page.clock.fastForward(31000);
  await expect(cost).toHaveText("$34.00");
  expect(requests).toBeGreaterThan(count);
});

test("calendar charts render smooth hourly curves and retain daily fallback", async ({
  page,
}) => {
  const now = new Date("2026-12-15T12:30:00Z");
  await page.clock.setFixedTime(now);
  const fixture = keyChartFixture(now);
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    await route.fulfill({
      json: path.endsWith("/session")
        ? { authenticated: true }
        : path.endsWith("/usage") || path.endsWith("/budgets")
          ? fixture.usage
          : fixture.state,
    });
  });
  await page.goto("/keys");
  const charts = page.getByRole("region", { name: "API usage summary" });
  const curve = charts.locator(".recharts-area-curve").first();
  await expect(curve).toHaveAttribute("d", /C/);
  const points = (await curve.getAttribute("d"))!.match(/C/g)!.length;
  expect(points).toBeGreaterThan(24);
  await expect(
    charts.getByText(
      "Hourly where available; older history uses daily totals.",
    ),
  ).toHaveCount(0);
  await expect(
    charts.getByText(/Cumulative, current|Dotted line:/),
  ).toHaveCount(0);
});
