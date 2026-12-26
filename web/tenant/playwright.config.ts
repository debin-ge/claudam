// Whole-page checks, run by `make tenant-e2e` in the Playwright image:
// preview.spec.ts the preview file, app.spec.ts the real pages of the built
// web image, in the web container's network namespace on an internal Docker
// network: no control plane, no internet.
import { defineConfig, devices } from "@playwright/test";

export default defineConfig({
  testDir: "e2e",
  // Outside the mounted web/tenant/, unless asked for (screenshots).
  outputDir: "/tmp/test-results",
  reporter: [["list"]],
  forbidOnly: true,
  retries: 0,
  fullyParallel: true,
  workers: 4,
  use: {
    // user.localhost is the container itself, and a secure context.
    baseURL: process.env.CLAUDAM_E2E_BASE ?? "http://user.localhost:8081",
    trace: "off",
    screenshot: "off",
    locale: "en-US",
    timezoneId: "Asia/Shanghai",
  },
  projects: [
    { name: "desktop", use: { ...devices["Desktop Chrome"], viewport: { width: 1280, height: 900 } } },
    { name: "phone", use: { ...devices["Desktop Chrome"], viewport: { width: 390, height: 844 } } },
  ],
});
