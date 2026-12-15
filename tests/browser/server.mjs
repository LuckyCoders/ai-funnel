import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";

const directory = mkdtempSync(join(tmpdir(), "ai-funnel-browser-"));
const port = process.env.FUNNEL_BROWSER_TEST_PORT ?? "4319";
const executable = join(
  directory,
  process.platform === "win32" ? "funnel.exe" : "funnel",
);
function cleanup() {
  if (
    dirname(resolve(directory)) !== resolve(tmpdir()) ||
    !basename(directory).startsWith("ai-funnel-browser-")
  ) {
    throw new Error("Unexpected browser test directory");
  }
  rmSync(directory, { recursive: true, force: true });
}

try {
  execFileSync("go", ["build", "-o", executable, "./cmd/funnel"], {
    stdio: "inherit",
  });
} catch (error) {
  cleanup();
  throw error;
}
const child = spawn(executable, [], {
  stdio: "inherit",
  env: {
    ...process.env,
    DATA_DIR: join(directory, "state"),
    HOST: "127.0.0.1",
    PORT: port,
    ADMIN_TOKEN: "browser-test-dashboard-key",
    PUBLIC_URL: `http://127.0.0.1:${port}`,
  },
});
for (const signal of ["SIGINT", "SIGTERM"]) {
  process.once(signal, () => child.kill(signal));
}
child.once("error", (error) => {
  cleanup();
  throw error;
});
child.once("exit", (code) => {
  cleanup();
  process.exitCode = code ?? 0;
});
