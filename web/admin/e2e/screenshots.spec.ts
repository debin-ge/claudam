// Screenshots of the pages against the fixture scenarios, for looking at
// the design (M9-10, proposals/web-admin-style.md §3 step 5). Skipped unless
// CLAUDAM_SHOTS is set; the images go to test-results/shots/ (git-ignored), not
// into the repository.
import { existsSync, mkdirSync, readFileSync } from "node:fs";
import { expect, test } from "./support";
import type { scenarios } from "../src/fixtures/scenarios";

const out = "test-results/shots";

const shots: [name: string, scenario: keyof typeof scenarios, path: string][] = [
  ["01-overview", "followUp", "/"],
  ["02-tenants", "followUp", "/tenants"],
  ["03-tenant-ready", "followUp", "/tenants/aB3xQ9"],
  ["04-tenant-degraded", "followUp", "/tenants/dG7kLm"],
  ["05-tenant-waiting", "followUp", "/tenants/wT1ngA"],
  ["06-tenant-installing", "followUp", "/tenants/sWiNst"],
  ["07-hosts", "followUp", "/hosts"],
  ["08-host", "tier3", "/hosts/metal-test01"],
  ["09-access-point", "followUp", "/hosts/metal-test01/access-point"],
  ["10-proxies", "followUp", "/proxies"],
  ["11-templates", "followUp", "/templates"],
  ["12-software", "followUp", "/software"],
  ["13-events", "followUp", "/events"],
  ["14-system", "secondBatch", "/system"],
  ["15-read-only", "readOnly", "/"],
  ["16-read-session", "overview", "/tenants/aB3xQ9"],
  ["21-users", "followUp", "/users"],
  ["22-user", "followUp", "/users/usr_anna000000000000000000"],
  ["23-orders", "followUp", "/orders"],["24-products","followUp","/products"],
  ["24-announcements", "followUp", "/announcements"],
  ["25-tenant-handover", "followUp", "/tenants/oWnEd2"],
  ["26-portal-off", "portalOff", "/system"],
];

test.describe("screenshots", () => {
  test.skip(!process.env.CLAUDAM_SHOTS, "set CLAUDAM_SHOTS=1 to take them");
  test.use({ viewport: { width: 1440, height: 900 } });

  for (const [name, scenario, path] of shots) {
    test(name, async ({ page, api }) => {
      mkdirSync(out, { recursive: true });
      await api.use(scenario);
      await api.loggedIn();
      await page.goto(path);
      await expect(page.getByRole("main")).not.toContainText("正在取…", { timeout: 10_000 });
      await page.waitForTimeout(300);
      await page.screenshot({ path: `${out}/${name}.png`, fullPage: true });
    });
  }

  // The answers of make metricslab (recorded on a real host, replayed),
  // copied to test-results/rrd/ (git-ignored); skipped without them.
  for (const range of ["1h", "24h", "7d"]) {
    test(`30-replayed-metrics-${range}`, async ({ page, api }) => {
      const file = `test-results/rrd/${range}.json`;
      test.skip(!existsSync(file), "no replayed answers in test-results/rrd/");
      mkdirSync(out, { recursive: true });
      await api.use("overview");
      await api.loggedIn();
      await page.route(/\/api\/v1\/tenants\/aB3xQ9\/metrics\/work\?range=/, (route) => {
        const r = new URL(route.request().url()).searchParams.get("range")!;
        const f = `test-results/rrd/${r}.json`;
        return existsSync(f) ? route.fulfill({ status: 200, contentType: "application/json", body: readFileSync(f, "utf8") }) : route.abort();
      });
      await page.goto("/tenants/aB3xQ9");
      await page.getByRole("tab", { name: "工作 VM 监控" }).click();
      if (range !== "1h") await page.getByRole("button", { name: { "24h": "24 小时", "7d": "7 天" }[range]! }).click();
      await expect(page.getByRole("main").locator("figure")).toHaveCount(5);
      await page.waitForTimeout(300);
      await page.getByRole("tabpanel", { name: "工作 VM 监控" }).screenshot({ path: `${out}/30-replayed-metrics-${range}.png` });
    });
  }

  test("29-tenant-metrics", async ({ page, api }) => {
    mkdirSync(out, { recursive: true });
    await api.use("overview");
    await api.loggedIn();
    await page.goto("/tenants/aB3xQ9");
    await page.getByRole("tab", { name: "工作 VM 监控" }).click();
    await expect(page.getByRole("main").locator("figure")).toHaveCount(5);
    const net = page.getByRole("img", { name: "网络，收、发" });
    await net.scrollIntoViewIfNeeded();
    const box = (await net.boundingBox())!;
    await net.hover({ position: { x: box.width * 0.8, y: box.height / 2 } });
    await page.screenshot({ path: `${out}/29-tenant-metrics.png` });
  });

  test("17-login", async ({ page, api }) => {
    mkdirSync(out, { recursive: true });
    await api.use("overview");
    await page.goto("/login");
    await page.screenshot({ path: `${out}/17-login.png`, fullPage: true });
  });

  test("27-mail-dialog", async ({ page, api }) => {
    mkdirSync(out, { recursive: true });
    await api.use("followUp");
    await api.loggedIn();
    await page.goto("/system");
    await page.getByRole("button", { name: "修改邮件…" }).click();
    await page.waitForTimeout(300);
    await page.screenshot({ path: `${out}/27-mail-dialog.png` });
  });

  test("28-owner-dialog", async ({ page, api }) => {
    mkdirSync(out, { recursive: true });
    await api.use("followUp");
    await api.loggedIn();
    await page.goto("/tenants/oWnEd1");
    await page.getByRole("button", { name: "转给别的用户…" }).click();
    await page.getByLabel("找用户").fill("example");
    await page.getByRole("list", { name: "找到的用户" }).waitFor();
    await page.waitForTimeout(300);
    await page.screenshot({ path: `${out}/28-owner-dialog.png` });
  });

  test("18-confirm-dialog", async ({ page, api }) => {
    mkdirSync(out, { recursive: true });
    await api.use("followUp");
    await api.loggedIn();
    await page.goto("/tenants/aB3xQ9");
    await page.getByRole("button", { name: /^删除这一组…$/ }).click();
    await page.getByRole("form", { name: "删除这一组" }).getByRole("textbox", { name: /确认/ }).fill("ab3xq9");
    await page.waitForTimeout(300);
    await page.screenshot({ path: `${out}/18-confirm-dialog.png` });
  });
});
