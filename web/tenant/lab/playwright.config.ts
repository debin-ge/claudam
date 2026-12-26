// The browser's part of `make portallab` (test/portallab, 12 §10): the real
// pages of both sites, the real control plane and a real Caddy with HTTPS.
// Never part of `make tenant-e2e`: without the lab there is nothing to ask.
import { defineConfig, devices } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  outputDir: "../test-results/lab",
  reporter: [["list"]],
  forbidOnly: true,
  retries: 0,
  workers: 1,
  timeout: 90_000,
  expect: { timeout: 15_000 },
  use: {
    baseURL: "https://claudam.example",
    // A button that stays greyed says so here, not at the end of the test.
    actionTimeout: 20_000,
    // The lab's certificate is its own.
    ignoreHTTPSErrors: true,
    trace: "off",
    screenshot: "only-on-failure",
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
  },
  projects: [
    // The operator opens the portal first; the others need it open.
    { name: "setup", testMatch: "setup.spec.ts", use: { ...devices["Desktop Chrome"] } },
    { name: "way", testMatch: "way.spec.ts", dependencies: ["setup"], use: { ...devices["Desktop Chrome"] } },
    { name: "chromium", testMatch: "sites.spec.ts", dependencies: ["setup"], use: { ...devices["Desktop Chrome"] } },
    { name: "firefox", testMatch: "sites.spec.ts", dependencies: ["setup"], use: { ...devices["Desktop Firefox"] } },
    { name: "webkit", testMatch: "sites.spec.ts", dependencies: ["setup"], use: { ...devices["Desktop Safari"] } },
  ],
});
