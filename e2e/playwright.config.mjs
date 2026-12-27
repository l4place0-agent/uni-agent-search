import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "*.spec.mjs",
  forbidOnly: true,
  retries: 0,
  workers: 1,
  timeout: 45_000,
  reporter: [["list"], ["junit", { outputFile: "reports/junit.xml" }]],
  use: {
    browserName: "chromium",
    launchOptions: { executablePath: process.env.UAS_E2E_CHROMIUM || undefined },
    serviceWorkers: "block",
    trace: "off",
    screenshot: "only-on-failure",
  },
});
