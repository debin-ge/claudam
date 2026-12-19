// Whole-page checks (11 §8.2), run by `make web-e2e` in the Playwright
// image against the built web image, in the web container's network
// namespace on an internal Docker network: no control plane, no internet.
import { defineConfig, devices } from "@playwright/test";

export default defineConfig({
  testDir: "e2e",
  // Outside the mounted web/admin/: nothing is left in the repository.
  outputDir: "/tmp/test-results",
  reporter: [["list"]],
  forbidOnly: true,
  retries: 0,
  use: {
    // Playwright shares the web container's network namespace, so the page
    // is on claudam.localhost as in real use: a secure context for the browser.
    baseURL: process.env.CLAUDAM_E2E_BASE ?? "http://claudam.localhost:8080",
    trace: "off",
    screenshot: "off",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
