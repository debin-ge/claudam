// The work VM's monitoring tab (M14-19, 11 §5 "监控") in the built page:
// opened only on request, five charts drawn without inline styles or a
// policy violation, the ranges, the pointer readout, and an old agent.
import { workMetrics } from "../src/fixtures/metrics";
import { expect, noInlineStyles, test } from "./support";

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("the charts, the ranges and the readout", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/tenants/aB3xQ9");
  await expect(page.getByRole("tab", { name: "工作 VM 监控" })).toBeVisible();
  expect(seen.some((r) => r.includes("/metrics/")), "not read before the tab is opened").toBe(false);
  await page.getByRole("tab", { name: "工作 VM 监控" }).click();
  const charts = page.getByRole("main").locator("figure");
  await expect(charts).toHaveCount(5);
  await expect(page.getByText("宿主机为这台 VM 实际占用的内存", { exact: false })).toBeVisible();
  expect(seen).toContain("GET /api/v1/tenants/aB3xQ9/metrics/work?range=1h");
  await noInlineStyles(page);

  const net = page.getByRole("img", { name: "网络，收、发" });
  await net.scrollIntoViewIfNeeded();
  const box = (await net.boundingBox())!;
  await net.hover({ position: { x: box.width * 0.9, y: box.height / 2 } });
  await expect(page.getByTestId("chart-readout").filter({ hasText: "收" })).toContainText(/收 [\d.]+ [kMG]?bit\/s/);

  await page.getByRole("button", { name: "7 天" }).click();
  await expect(page.getByRole("img", { name: /^CPU.*平均、最大$/ })).toBeVisible();
  expect(seen).toContain("GET /api/v1/tenants/aB3xQ9/metrics/work?range=7d");
  await expect(page.getByText("不自动刷新。", { exact: false })).toBeVisible();
});

test.describe("time axis", () => {
  test.use({ timezoneId: "UTC" });

  test("keeps the final time and date labels inside the chart", async ({ page, api }) => {
    await api.use("overview");
    // End on a round tick at noon, right at the edge of the plot.
    for (const range of ["1h", "24h"] as const) {
      const data = workMetrics(range);
      for (const point of data.points) point.t += data.stepSeconds;
      await page.route(`**/metrics/work?range=${range}`, (route) => route.fulfill({ json: data }));
    }
    await page.goto("/tenants/aB3xQ9");
    await page.getByRole("tab", { name: "工作 VM 监控" }).click();
    const chart = page.getByRole("img", { name: "网络，收、发" });
    for (const [range, label] of [["1 小时", "12:00"], ["24 小时", "12/16 12:00"]] as const) {
      await page.getByRole("button", { name: range, exact: true }).click();
      const tick = chart.getByText(label, { exact: true });
      await expect(tick).toBeVisible();
      for (const width of [1440, 390]) {
        await page.setViewportSize({ width, height: 900 });
        const overflow = await tick.evaluate((el) => el.getBoundingClientRect().right - el.closest("svg")!.getBoundingClientRect().right);
        expect(overflow, `${label} at ${width}px`).toBeLessThanOrEqual(0);
      }
    }
  });
});

test("an agent too old to answer", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/tenants/sVaGtD");
  await page.getByRole("tab", { name: "工作 VM 监控" }).click();
  await expect(page.getByText("这台宿主机的 agent 太旧")).toBeVisible();
  await expect(page.getByRole("tabpanel", { name: "工作 VM 监控" }).getByText("AgentTooOld")).toBeVisible();
});
