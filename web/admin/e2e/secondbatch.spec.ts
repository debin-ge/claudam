// The second batch of the API (M9-09, 03 §4.9) against the fixtures: the
// lists on the system, events, proxy and detail pages, untrusted text kept
// as text, and the three first-tier changes (mark seen, revoke a session,
// change a note) as they go out, read-only included.
import type { Page } from "@playwright/test";
import { hostile } from "../src/fixtures/scenarios";
import { expect, noInlineStyles, pick, test } from "./support";

const main = (page: Page) => page.getByRole("main");
const section = (page: Page, title: string) =>
  main(page)
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: new RegExp(`^${title}( \\(|$)`) }) });
const pwned = (page: Page) => page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned);

async function safe(page: Page) {
  expect(await pwned(page)).toBeUndefined();
  expect(await page.locator("main img, main script").count()).toBe(0);
  await noInlineStyles(page);
}

/** The body of the next request of this method to this path. */
async function bodyOf(page: Page, method: string, path: string, click: () => Promise<void>): Promise<unknown> {
  const [req] = await Promise.all([page.waitForRequest((r) => r.method() === method && new URL(r.url()).pathname === path), click()]);
  const b = req.postData();
  return b === null ? null : JSON.parse(b);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("system: agent versions and sessions; the backup records and the audit log on their own pages", async ({ page, api }) => {
  const seen = await api.use("overview");
  // Since 2026-12-20 (11 §5) both lists have their own page under 记录.
  await page.goto("/backups");
  const backups = section(page, "备份记录");
  await expect(backups.getByRole("row")).toHaveCount(4);
  await expect(backups).toContainText("pg_dump: connection refused");

  await page.goto("/system");
  await expect(main(page).getByRole("heading", { name: "审计日志" })).toHaveCount(0);
  await expect(section(page, "登录")).toContainText("开着：登录要密码和验证器上的码");
  await expect(section(page, "控制面带的 agent 版本")).toContainText("接入和重装时装：b2c3d4e");
  await expect(section(page, "控制面带的 agent 版本")).toContainText("metal-test02");

  const sessions = section(page, "有效的会话");
  await expect(sessions).toContainText("就是这个（退出在右上角）");
  await expect(sessions).toContainText(hostile);
  // A read session revokes nothing.
  for (const b of await sessions.getByRole("button", { name: "撤销" }).all()) await expect(b).toBeDisabled();

  await page.getByRole("navigation", { name: "导航" }).getByRole("link", { name: "审计日志" }).click();
  await expect(page).toHaveURL(/\/audit$/);
  const audit = section(page, "审计日志");
  await expect(audit.getByRole("row")).toHaveCount(51);
  await audit.getByRole("button", { name: "更早的" }).click();
  await expect(audit.getByRole("row")).toHaveCount(54);
  expect(seen).toContain("GET /api/v1/audit?before=1051&limit=50");
  await audit.getByLabel("对象（名字，完全一致）").fill("aB3xQ9");
  await audit.getByRole("button", { name: "筛选" }).click();
  await expect.poll(() => seen).toContain("GET /api/v1/audit?target=aB3xQ9&limit=50");
  await audit.getByText("正文摘要").first().click();
  await safe(page);
});

test("overview: the critical events not marked seen, however old", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/");
  const critical = section(page, "没标已看的严重事件");
  await expect(critical.getByRole("heading")).toHaveText("没标已看的严重事件 (2)");
  await expect(critical).toContainText("HOST_FIREWALL_REVERTED");
  // Three days old: more than the 24 hours of status.events.criticalSince.
  await expect(critical).toContainText("CP_AGENT_UPGRADE_FAILED");
  expect(seen).toContain("GET /api/v1/events?level=Critical&acknowledged=false&order=desc&limit=21");
  await critical.getByRole("link", { name: /去事件页/ }).click();
  await expect(page).toHaveURL(/\/events\?level=Critical&acknowledged=false$/);
  await expect(page.getByRole("combobox", { name: "已看" })).toHaveText(/没标已看的/);
  await expect.poll(() => seen).toContain("GET /api/v1/events?level=Critical&acknowledged=false&order=desc&limit=100");
});

test("events: filter by seen, mark a page, mark a row", async ({ page, api }) => {
  const seen = await api.use("secondBatch");
  await page.goto("/events");
  await pick(page.getByRole("combobox", { name: "已看" }), "没标已看的");
  await expect(page).toHaveURL(/acknowledged=false/);
  const all = main(page).getByRole("button", { name: "把列出的标为已看（2 条）" });
  await expect(all).toBeEnabled();
  expect(await bodyOf(page, "POST", "/api/v1/events/ack", () => all.click())).toEqual({ ids: [905, 904] });
  await expect(page.getByTestId("op-outcome")).toContainText("标了 2 条");
  // The list is fetched again after the change.
  await expect.poll(() => seen.filter((s) => s === "GET /api/v1/events?acknowledged=false&order=desc&limit=100").length).toBeGreaterThan(1);

  const row = main(page).getByRole("button", { name: "标为已看", exact: true }).last();
  expect(await bodyOf(page, "POST", "/api/v1/events/ack", () => row.click())).toEqual({ ids: [904] });

  await pick(page.getByRole("combobox", { name: "已看" }), "标过已看的");
  await expect(main(page).getByRole("button", { name: "把列出的标为已看（0 条）" })).toBeDisabled();
  await expect(main(page).getByRole("table")).toContainText("CP_BACKUP_DONE");
  await safe(page);
});

test("sessions: another one revoked, this one not", async ({ page, api }) => {
  await api.use("secondBatch");
  await page.goto("/system");
  const sessions = section(page, "有效的会话");
  await expect(sessions.getByRole("button", { name: "撤销" })).toHaveCount(2);
  const revoke = sessions.getByRole("button", { name: "撤销" }).first();
  await expect(revoke).toBeEnabled();
  expect(await bodyOf(page, "DELETE", "/api/v1/sessions/s-laptop", () => revoke.click())).toBeNull();
  await expect(sessions.getByTestId("op-outcome")).toContainText("已撤销会话 s-laptop");
});

test("tenant: the note changed, and the tenant's actions", async ({ page, api }) => {
  await api.use("secondBatch");
  await page.goto("/tenants/aB3xQ9");
  await main(page).getByRole("button", { name: "改备注" }).click();
  const box = main(page).getByRole("form", { name: "改备注" });
  const input = box.getByRole("textbox", { name: "备注" });
  await expect(input).toHaveValue("客户甲");
  await input.fill("a".repeat(201));
  await expect(box.getByRole("button", { name: "保存备注" })).toBeDisabled();
  await expect(box.getByTestId("note-hint")).toContainText("最多 200 个字");
  await input.fill("客户乙");
  expect(await bodyOf(page, "PATCH", "/api/v1/tenants/aB3xQ9", () => box.getByRole("button", { name: "保存备注" }).click())).toEqual({ note: "客户乙" });
  await expect(main(page).getByText("备注已改")).toBeVisible();

  // In the records' tabs since M9-10.
  await main(page).getByRole("tab", { name: "动作记录" }).click();
  const actions = page.getByTestId("action-list");
  await expect(actions).toBeVisible();
  await expect(actions).toContainText("Verify");
  await expect(actions).toContainText("RestartGatewayServices");
  await expect(actions).toContainText("Expired");
});

test("host: the host's actions, one still running", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/hosts/metal-test01");
  const actions = section(page, "动作记录");
  await expect(actions).toContainText("RunChecks");
  await expect(actions).toContainText("没结束");
  await expect(actions).toContainText("FirewallApply");
  expect(seen).toContain("GET /api/v1/actions?host=metal-test01&limit=50");
  // A closed result is not rendered (M9-10): open the failed one's.
  await actions.getByRole("row").filter({ hasText: "FirewallApply" }).getByText("result").click();
  await expect(actions).toContainText("transaction tx-0010 already open");
});

test("proxy pool: a proxy's history opened from its row", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/proxies");
  const row = main(page).getByRole("row").filter({ hasText: "203.0.113.100:1080" });
  await row.getByRole("button", { name: "历史" }).click();
  const history = page.getByTestId("proxy-history-100");
  await expect(history).toContainText("Imported");
  await expect(history).toContainText("ProxyUnreachable");
  await expect(history.getByRole("link", { name: "aB3xQ9" }).first()).toBeVisible();
  await history.getByText("依据").first().click();
  // Shown as JSON text: the quotes come escaped, the tags as they are.
  await expect(history).toContainText(JSON.stringify(hostile).slice(1, -1));
  expect(seen).toContain("GET /api/v1/proxies/100/history?limit=50");
  await row.getByRole("button", { name: "收起历史" }).click();
  await expect(history).toHaveCount(0);
  await safe(page);
});

test("只读: a session is still revoked, events are not marked", async ({ page, api }) => {
  await api.use("readOnly");
  await page.goto("/system");
  await expect(section(page, "有效的会话").getByRole("button", { name: "撤销" }).first()).toBeEnabled();
  await page.goto("/events?acknowledged=false");
  await expect(main(page).getByRole("button", { name: "把列出的标为已看（2 条）" })).toBeDisabled();
  await expect(page.getByTestId("gate").first()).toContainText("控制面只读");
  await page.goto("/tenants/aB3xQ9");
  await expect(main(page).getByRole("button", { name: "改备注" })).toBeDisabled();
});
