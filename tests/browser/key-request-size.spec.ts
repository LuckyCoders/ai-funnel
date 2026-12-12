import { test, expect } from "@playwright/test";

test("key request size is editable, persisted and reset to the server default", async ({
  page,
}) => {
  const clientKey = {
    id: "client",
    name: "Example client",
    prefix: "fixture",
    enabled: true,
    expiresAt: null,
    dailyLimit: null,
    maxRequestBodyMiB: null as number | null,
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
  const updates: Array<number | null> = [];
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/api/session")
      return route.fulfill({ json: { authenticated: true } });
    if (path === "/api/connections/example/models")
      return route.fulfill({ json: { data: [{ id: "fixture-model" }] } });
    if (path === "/api/keys/client" && route.request().method() === "PATCH") {
      const settings = route.request().postDataJSON();
      clientKey.maxRequestBodyMiB = settings.maxRequestBodyMiB;
      updates.push(clientKey.maxRequestBodyMiB);
      return route.fulfill({ json: clientKey });
    }
    if (path.endsWith("/usage"))
      return route.fulfill({ json: { daily: {}, hourly: {} } });
    return route.fulfill({ json: state });
  });
  await page.goto("/keys");
  await page.getByRole("tab", { name: "Settings", exact: true }).click();
  const limit = page.getByRole("spinbutton", {
    name: "Request size limit (MiB)",
  });
  const save = page.getByRole("button", { name: "Save changes", exact: true });
  await expect(limit).toHaveValue("");
  await expect(limit).toHaveAttribute("placeholder", "Server default (50)");
  await expect(save).toBeDisabled();
  await limit.fill("128");
  await expect(save).toBeEnabled();
  await save.click();
  await expect(save).toBeDisabled();
  expect(updates).toEqual([128]);
  await page.reload();
  await page.getByRole("tab", { name: "Settings", exact: true }).click();
  await expect(limit).toHaveValue("128");
  await limit.fill("1025");
  expect(
    await limit.evaluate(
      (input: HTMLInputElement) => input.validity.rangeOverflow,
    ),
  ).toBe(true);
  await limit.fill("0");
  expect(
    await limit.evaluate(
      (input: HTMLInputElement) => input.validity.rangeUnderflow,
    ),
  ).toBe(true);
  await limit.fill("1.5");
  expect(
    await limit.evaluate(
      (input: HTMLInputElement) => input.validity.stepMismatch,
    ),
  ).toBe(true);
  await limit.fill("");
  await save.click();
  await expect(save).toBeDisabled();
  expect(updates).toEqual([128, null]);
  await page.getByRole("button", { name: "Add key", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await expect(
    dialog.getByRole("spinbutton", { name: "Request size limit (MiB)" }),
  ).toHaveValue("");
});
