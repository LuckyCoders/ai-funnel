import { expect, test } from "@playwright/test";
import { mkdir } from "node:fs/promises";
import type { WidgetSnapshot } from "../../src/widget-data";
import { keyChartFixture } from "./fixtures/key-chart-limits";

const secret = `sw-${"a".repeat(64)}`;
function widgetFixture(): WidgetSnapshot {
  const history = keyChartFixture();
  return {
    daily: Object.values(history.usage.daily),
    hourly: Object.values(history.usage.hourly),
    name: "Example client",
    enabled: true,
    generatedAt: new Date().toISOString(),
    quotas: [
      {
        id: "weekly_token_limit",
        unit: "tokens",
        limit: 200000,
        used: 42000,
        reserved: 0,
        remaining: 158000,
        usedPercent: 21,
        reached: false,
        unresolved: false,
        resetsAt: Date.now() / 1000 + 86400 * 4,
      },
      {
        id: "weekly_cost_limit",
        unit: "usd_micros",
        limit: 200000000,
        used: 48120000,
        reserved: 240000,
        remaining: 151640000,
        usedPercent: 24.18,
        reached: false,
        unresolved: false,
        resetsAt: Date.now() / 1000 + 86400 * 4,
      },
    ],
    totals: { tokens: 827604, costUSD: 48.12, requests: 248 },
    tokensPerSecond: 42.8,
    tokensPerSecond10m: 38,
    costPerSecond10m: 0.002,
    requestsPerSecond10m: 0.02,
    outputTokensPerSecond: 76.4,
    series: [6, 12, 8, 26, 17, 40, 22, 31, 20, 35].map(
      (tokensPerSecond, index) => ({
        at: new Date(Date.now() - (9 - index) * 30000).toISOString(),
        tokensPerSecond,
      }),
    ),
    recent: ["gpt-5.2-codex", "claude-sonnet-4-5", "gpt-5.2"].map(
      (model, index) => ({
        at: new Date(Date.now() - index * 30000).toISOString(),
        model,
        tokens: 8432 - index * 1200,
        status: 200,
      }),
    ),
  };
}

test("widget-only proxy loads scripts, styles, chunks and fonts under its prefix", async ({
  page,
}) => {
  const outside: string[] = [];
  const assets: string[] = [];
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.route("**/*", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (!path.startsWith("/widget/")) {
      outside.push(path);
      await route.fulfill({ status: 404, body: "" });
      return;
    }
    if (path.startsWith("/widget/assets/")) assets.push(path);
    await route.continue();
  });
  await page.route("**/widget/demo/data", async (route) => {
    await route.fulfill({ json: widgetFixture() });
  });
  await page.goto(`/widget/demo#${secret}`);
  await expect(
    page.getByRole("heading", { name: "Example client" }),
  ).toBeVisible();
  await expect(page.getByText("$151.64", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Mini", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Budget usage" }),
  ).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  expect(assets.some((path) => path.endsWith(".js"))).toBe(true);
  expect(assets.some((path) => /widget-.*\.js$/.test(path))).toBe(true);
  expect(assets.some((path) => path.endsWith(".css"))).toBe(true);
  expect(assets.some((path) => path.endsWith(".woff2"))).toBe(true);
  expect(outside).toEqual([]);
  expect(errors).toEqual([]);
});

test("public widget modes, transparent OBS, session and mobile", async ({
  page,
}) => {
  let dashboardRequests = 0;
  await page.route("**/api/**", async (route) => {
    dashboardRequests++;
    await route.abort();
  });
  await page.route("**/widget/demo/data", async (route) => {
    expect(route.request().headers().authorization).toBe(`Bearer ${secret}`);
    expect(route.request().url()).not.toContain(secret);
    await route.fulfill({ json: widgetFixture() });
  });
  await page.goto(`/widget/demo#${secret}`);
  await expect(
    page.getByRole("heading", { name: "Example client" }),
  ).toBeVisible();
  await expect(page.getByText("$151.64", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("img", { name: "Token spend in tokens per second" }),
  ).toBeVisible();
  const charts = page.getByRole("region", { name: "Usage history charts" });
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(2);
  await charts.getByRole("button", { name: "Hide token limit" }).click();
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(1);
  await charts.getByRole("button", { name: "Show token limit" }).click();
  await charts.getByRole("button", { name: "Hide cost limit" }).click();
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(1);
  await charts.getByRole("button", { name: "Show cost limit" }).click();
  await page
    .getByRole("button", { name: "Reset session", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Local session" }).getByText("$0.00"),
  ).toBeVisible();
  await mkdir(".scratch/widget-shots", { recursive: true });
  await page.locator(".widget-card").screenshot({
    path: ".scratch/widget-shots/normal.png",
  });
  await page.getByRole("button", { name: "Mini", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Mini", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(
    page.getByRole("button", { name: "Normal", exact: true }),
  ).toHaveAttribute("aria-pressed", "false");
  await expect(
    page.getByRole("region", { name: "Usage history charts" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Budget usage" }),
  ).toContainText("$48.36 / $200.00");
  await expect(page.getByRole("region", { name: "Local session" })).toHaveCount(
    0,
  );
  await expect(page.locator(".widget-budgets")).toHaveCount(0);
  await expect(
    page.getByRole("img", { name: "Token spend in tokens per second" }),
  ).toHaveCount(0);
  await expect(page).toHaveURL(/mode=mini.*#sw-/);
  await page.locator(".widget-card").screenshot({
    path: ".scratch/widget-shots/mini.png",
  });
  await page.getByRole("button", { name: "OBS", exact: true }).click();
  await expect(page.locator("html")).toHaveAttribute("data-widget-mode", "obs");
  await expect(
    page.getByRole("region", { name: "Usage history charts" }),
  ).toHaveCount(0);
  const typography = await page
    .locator(".widget-budget strong")
    .first()
    .evaluate((element) => ({
      size: parseFloat(getComputedStyle(element).fontSize),
      weight: Number(getComputedStyle(element).fontWeight),
    }));
  expect(typography.size).toBeGreaterThanOrEqual(40);
  expect(typography.weight).toBeGreaterThanOrEqual(700);
  expect(
    await page.evaluate(() => getComputedStyle(document.body).backgroundColor),
  ).toBe("rgba(0, 0, 0, 0)");
  await page.getByRole("heading", { name: "Example client" }).click();
  await page.mouse.move(1000, 700);
  await expect(page.locator(".widget-controls")).toHaveCSS("opacity", "0");
  await page.locator(".widget-card").screenshot({
    path: ".scratch/widget-shots/obs.png",
    omitBackground: true,
  });
  await page.getByRole("button", { name: "Normal", exact: true }).focus();
  await page.getByRole("button", { name: "Normal", exact: true }).click();
  await expect(page.locator("html")).toHaveAttribute(
    "data-widget-mode",
    "normal",
  );
  await page.setViewportSize({ width: 390, height: 844 });
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await page.screenshot({
    path: ".scratch/widget-shots/mobile.png",
    fullPage: true,
  });
  await page.getByLabel("Refresh interval").click();
  await page.getByRole("option", { name: "30s", exact: true }).click();
  await expect(page).toHaveURL(/refresh=30/);
  await expect(
    page.getByRole("heading", { name: "Example client" }),
  ).toBeVisible();
  expect(dashboardRequests).toBe(0);
});

test("mini is a single compact budget card including unknown and unlimited states", async ({
  page,
}) => {
  const data = widgetFixture();
  data.quotas = [
    { ...data.quotas[1]!, used: 0, reserved: 0, remaining: 200000000 },
  ];
  await page.route("**/widget/demo/data", (route) =>
    route.fulfill({ json: data }),
  );
  await page.setViewportSize({ width: 320, height: 200 });
  await page.goto(`/widget/demo?mode=mini#${secret}`);
  const usage = page.getByRole("region", { name: "Budget usage" });
  await expect(usage).toHaveText("$0.00 / $200.00");
  await expect(page.locator(".widget-card")).toHaveCount(1);
  await expect(page.locator(".widget-header")).toBeHidden();
  await expect(page.locator(".widget-footer")).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Usage history charts" }),
  ).toHaveCount(0);
  const bounds = await page.locator(".widget-card").boundingBox();
  expect(bounds!.height).toBeLessThan(60);
  expect(bounds!.width).toBeLessThan(260);
  await page.getByRole("button", { name: "Normal", exact: true }).focus();
  await expect(page.locator(".widget-controls")).toHaveCSS("opacity", "1");
  data.quotas[0]!.remaining = null;
  data.quotas[0]!.unresolved = true;
  await page.reload();
  await expect(usage).toHaveText("Unknown / $200.00");
  await expect(page.getByText(/Unknown prior usage/)).toBeVisible();
  data.quotas = [];
  await page.reload();
  await expect(usage).toHaveText("$48.12 / No limit");
});

test("widget handles unknown budgets, revoked links and missing secrets", async ({
  page,
}) => {
  let revoked = false;
  await page.route("**/widget/demo/data", async (route) => {
    if (revoked)
      return route.fulfill({ status: 401, json: { error: "Revoked" } });
    const data = widgetFixture();
    data.quotas = [
      {
        ...data.quotas[0]!,
        remaining: null,
        usedPercent: null,
        reached: false,
        unresolved: true,
      },
    ];
    return route.fulfill({ json: data });
  });
  await page.goto(`/widget/demo#${secret}`);
  await expect(page.getByText("Unknown", { exact: true })).toBeVisible();
  await expect(page.getByText(/Unknown prior usage/)).toBeVisible();
  await expect(page.getByText("Blocked", { exact: true })).toBeVisible();
  revoked = true;
  await page.reload();
  await expect(page.getByRole("alert")).toContainText(
    "expired or been revoked",
  );
  await expect(page.getByText("$151.64", { exact: true })).toHaveCount(0);
  await page.goto("/widget/demo");
  await expect(page.getByRole("alert")).toContainText("Invalid widget link");
});

test("unlimited widget shows charts without budget lines or eye buttons", async ({
  page,
}) => {
  await page.route("**/widget/demo/data", async (route) => {
    const data = widgetFixture();
    data.quotas = [];
    return route.fulfill({ json: data });
  });
  await page.goto(`/widget/demo#${secret}`);
  await expect(page.getByText("No limit", { exact: true })).toBeVisible();
  const charts = page.getByRole("region", { name: "Usage history charts" });
  await expect(
    charts.getByText("API-equivalent cost", { exact: false }),
  ).toBeVisible();
  await expect(
    charts.getByRole("button", { name: /^(Hide|Show) (token|cost) limit$/ }),
  ).toHaveCount(0);
  await expect(charts.locator(".recharts-reference-line-line")).toHaveCount(0);
});

test("settings can issue, regenerate and revoke a widget link below Usage hub", async ({
  page,
}) => {
  const fixture = keyChartFixture();
  let version = 0;
  await page.route("**/api/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/widget-token")) {
      fixture.clientKey.hasWidget = request.method() !== "DELETE";
      version++;
      return route.fulfill({
        json:
          request.method() === "DELETE"
            ? { revoked: true }
            : {
                path: `/widget/${fixture.clientKey.id}#sw-${String(version).repeat(64)}`,
              },
      });
    }
    return route.fulfill({
      json: path.endsWith("/session")
        ? { authenticated: true }
        : path.endsWith("/usage") || path.endsWith("/budgets")
          ? fixture.usage
          : fixture.state,
    });
  });
  await page.goto("/keys");
  await page.getByRole("tab", { name: "Settings", exact: true }).click();
  const section = page.getByRole("region", {
    name: "Usage widget",
    exact: true,
  });
  await section.getByRole("button", { name: "Create widget link" }).click();
  await expect(
    section.getByRole("textbox", { name: "Widget link" }),
  ).toHaveValue(/#sw-1{64}$/);
  await section.getByRole("button", { name: "Regenerate widget link" }).click();
  await expect(
    section.getByRole("textbox", { name: "Widget link" }),
  ).toHaveValue(/#sw-2{64}$/);
  await section.getByRole("button", { name: "Revoke link" }).click();
  await expect(
    section.getByRole("textbox", { name: "Widget link" }),
  ).toHaveCount(0);
  await expect(
    section.getByRole("button", { name: "Create widget link" }),
  ).toBeVisible();
});
