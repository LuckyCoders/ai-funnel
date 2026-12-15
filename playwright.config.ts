import { defineConfig } from "@playwright/test";

const port = Number(process.env.FUNNEL_BROWSER_TEST_PORT ?? 4319);
if (!Number.isInteger(port) || port < 1 || port > 65535) {
  throw new Error("FUNNEL_BROWSER_TEST_PORT must be a valid TCP port");
}

export default defineConfig({
  testDir: "./tests/browser",
  workers: 1,
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    headless: true,
    screenshot: "only-on-failure",
  },
  webServer: {
    command: "node tests/browser/server.mjs",
    port,
    reuseExistingServer: false,
  },
});
