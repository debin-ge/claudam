// The read-only pages of M9-05 (11 §5) against the fixtures: 06 M9 rows
// 版本对不上, 在等不是失败, 每一种情形都看得到 and 不可信内容, plus what
// each page reads.
import type { Page } from "@playwright/test";
import { expect, noInlineStyles, pick, test } from "./support";
import { fixtureAccessPoint, fixtureTenants, hostile, unknownReason } from "../src/fixtures/scenarios";
import { meta } from "../src/fixtures/build";

const pwned = (page: Page) => page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned);

/** The section whose heading starts with title. */
const section = (page: Page, title: string) =>
  page.getByRole("main").locator("section").filter({ has: page.getByRole("heading", { level: 2, name: new RegExp(`^${title}( \\(|$)`) }) });

async function safe(page: Page) {
  expect(await pwned(page)).toBeUndefined();
  expect(await page.locator("main img, main script").count()).toBe(0);
  await noInlineStyles(page);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("overview: the seven things of 09 §6", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/");
  const attention = section(page, "需要关注");
  const expected = fixtureTenants.filter(
    (t) => ["Failed", "Blocked", "Degraded", "Unschedulable"].includes(t.phase ?? "") || (t.reason ?? "").startsWith("Delete/") || t.status?.waiting?.overdue,
  );
  await expect(attention.getByRole("heading")).toHaveText(`需要关注 (${expected.length})`);
  for (const t of expected) await expect(attention.getByRole("link", { name: t.id, exact: true })).toBeVisible();
  // Waiting on its own task is in progress, not in need of attention.
  await expect(attention.getByRole("link", { name: "wT1ngA" })).toHaveCount(0);

  const hosts = section(page, "宿主机");
  await expect(hosts).toContainText("metal-test01");
  await expect(hosts).toContainText("换代理已熔断（连续失败 3 次）");
  await expect(hosts).toContainText(`停止写入：reconcile conflict on Tenant zZ9yY8 ${hostile}`);
  await expect(hosts).toContainText("账号 2 个生效");
  await expect(section(page, "没标已看的严重事件")).toContainText("HOST_FIREWALL_REVERTED");
  await expect(section(page, "代理池")).toContainText("Free");
  await expect(section(page, "接管后暂不下发的资源")).toContainText("zZ9yY8");
  await expect(section(page, "备份")).toContainText(`失败：PutObject: 403 AccessDenied ${hostile}`);
  await safe(page);
});

test("版本对不上: a version not adopted is marked, not shown as done", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/tenants/uP2dTe");
  await expect(page.getByTestId("not-adopted")).toContainText("等 agent 采纳第 5 版");
  const buttons = page.getByRole("list", { name: "步骤条件" }).getByRole("button");
  await expect(buttons.first()).toBeVisible();
  for (const b of await buttons.all()) await expect(b).not.toHaveClass(/text-success/);
  await page.goto("/tenants");
  await expect(page.getByRole("row", { name: /uP2dTe/ })).toContainText("等 agent 采纳第 5 版");
});

test("在等不是失败: waiting shows in progress; only overdue needs attention", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/tenants/wT1ngA");
  const w = page.getByTestId("waiting");
  await expect(w).toContainText("在等：VM 1401 is locked (clone)");
  await expect(w).toHaveClass(/text-progress/);
  await expect(w).not.toContainText("需要关注");
  await page.goto("/tenants/wT2ngB");
  await expect(page.getByTestId("waiting")).toHaveClass(/text-warning/);
  await expect(page.getByTestId("waiting")).toContainText("需要关注");
  await page.goto("/tenants?attention=1");
  await expect(page.getByRole("link", { name: "wT2ngB" })).toBeVisible();
  await expect(page.getByRole("link", { name: "wT1ngA" })).toHaveCount(0);
});

test("每一种情形都看得到: every phase and Blocked reason has a tenant on the pages", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/tenants");
  const table = page.getByRole("table");
  for (const t of fixtureTenants) await expect(table.getByRole("link", { name: t.id, exact: true })).toBeVisible();

  const shown = new Set<string>();
  for (const t of fixtureTenants) {
    await page.goto(`/tenants/${t.id}`);
    const main = page.getByRole("main");
    await expect(main.getByRole("heading", { level: 1 })).toHaveText(t.id ?? "");
    await expect(main).toContainText(t.phase ?? "");
    if (t.status?.phase) {
      await expect(section(page, "开通进度和健康")).toContainText(t.status.phase);
      shown.add(t.status.phase);
    }
    if (t.status?.blocked?.reason) {
      await expect(main).toContainText("被挡住");
      await expect(main).toContainText(t.status.blocked.reason);
    }
    shown.add(t.phase ?? "");
  }
  const agentPhases = meta.resources?.Tenant?.phases ?? [];
  expect(agentPhases.filter((p) => !shown.has(p))).toEqual([]);

  // A reason the page has no Chinese for shows as it is.
  await page.goto("/tenants/uNkN0w");
  await expect(page.getByRole("main")).toContainText(`GatewayHealthy/${unknownReason}`);
  await expect(page.getByRole("button", { name: new RegExp(unknownReason) })).toBeVisible();
});

test("tenant detail: history pages back, events, access and raw status", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/tenants/aB3xQ9");
  // History, events, actions and the raw text are tabs of one part (M9-10).
  const history = section(page, "记录");
  await expect(history.getByRole("tab", { selected: true })).toHaveText("阶段历史 (45)");
  await expect(history.getByRole("row")).toHaveCount(20);
  await history.getByRole("button", { name: "往前翻" }).click();
  await expect(history.getByRole("row")).toHaveCount(45);
  expect(seen).toContain("GET /api/v1/tenants/aB3xQ9/history?limit=50");
  // Each entry once: the route's page overlaps the detail's latest 20.
  const ids = await history.getByRole("row").allTextContents();
  expect(new Set(ids).size).toBe(45);
  expect(seen.some((s) => s.startsWith("GET /api/v1/events?resource=aB3xQ9&order=desc"))).toBe(true);
  const access = section(page, "接入");
  await expect(access).toContainText("Active");
  await expect(access).toContainText("claudam-aB3xQ9");
  await expect(access).toContainText("平台生成，私钥存着");
  await expect(access).toContainText("Pass");
  await history.getByRole("tab", { name: /^原文/ }).click();
  await history.getByRole("button", { name: "status", exact: true }).click();
  await expect(history.locator("pre").filter({ visible: true })).toContainText('"egressIP"');
});

test("不可信内容: notes, key comments, event messages and details, messages show as text", async ({ page, api }) => {
  await api.use("overview");
  for (const path of ["/tenants", "/tenants/hS7iLe", "/tenants/fA1lDl", "/proxies", "/templates", "/hosts/metal-test02", "/system", "/"]) {
    await page.goto(path);
    await expect(page.getByRole("main")).toContainText(hostile);
    await safe(page);
  }
  await page.goto("/events");
  await expect(page.getByRole("main")).toContainText(hostile);
  for (const d of await page.getByText("details", { exact: true }).all()) await d.click();
  await expect(page.locator("pre", { hasText: "ProxyCheckFailed" })).toContainText(hostile.replaceAll('"', '\\"'));
  await safe(page);
  // A code the page does not know shows as it is.
  await expect(page.getByRole("main")).toContainText("SOMETHING_NEW_IN_V2");
});

test("host detail: facts only on request; firewall, breaker and write block", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/hosts/metal-test02");
  const main = page.getByRole("main");
  await expect(main).toContainText("停止写入");
  await expect(section(page, "防火墙")).toContainText("PendingConfirm");
  await expect(section(page, "防火墙")).toContainText("在跑（第 2 次）");
  await expect(main).toContainText("已熔断（连续失败 3 次）");
  // Its HostConfig is at version 7, the agent's status still for 4.
  await expect(main.getByTestId("not-adopted")).toContainText("等 agent 采纳第 7 版");
  expect(seen.filter((s) => s.includes("facts=1"))).toEqual([]);

  await page.goto("/hosts/metal-test01");
  await expect(section(page, "调度")).toContainText("上限 60 核，已用 48，待建 4，余 8");
  await main.getByRole("button", { name: "取硬件信息" }).click();
  await expect(section(page, "硬件和 PVE")).toContainText("9.1.2");
  expect(seen.filter((s) => s.includes("facts=1"))).toEqual(["GET /api/v1/hosts/metal-test01?facts=1"]);
  await safe(page);
});

test("access point: accounts, external check, and a host without one", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/hosts/metal-test01/access-point");
  const main = page.getByRole("main");
  await expect(main).toContainText(fixtureAccessPoint.endpoint?.ports ?? "");
  for (const acc of fixtureAccessPoint.status?.accounts ?? []) {
    await expect(main.getByRole("row", { name: new RegExp(acc.tenant ?? "") })).toContainText(acc.state ?? "");
  }
  await expect(main.getByRole("row", { name: /uP2dTe/ })).toContainText("Unreachable");
  await expect(main.getByRole("row", { name: /hS7iLe/ })).toContainText("HostKeyMismatch");
  await expect(main.getByRole("row", { name: /uNkN0w/ })).toContainText(unknownReason);
  await page.goto("/hosts/metal-test02/access-point");
  await expect(main).toContainText("这台宿主机没有接入点");
  await page.goto("/hosts/no-such-host/access-point");
  await expect(main).toContainText("没有这台宿主机");
  await expect(main).not.toContainText("这台宿主机没有接入点");
});

test("proxies, templates, events and system read what they should", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/proxies");
  await pick(page.getByRole("combobox", { name: "状态" }), /Bad$/);
  await expect.poll(() => seen).toContain("GET /api/v1/proxies?state=Bad&limit=1000");
  await expect(page).toHaveURL(/state=Bad/);
  await expect(page.getByRole("row", { name: /203\.0\.113\.103/ })).toContainText("代理认证失败ProxyAuthFailed");

  await page.goto("/templates");
  const main = page.getByRole("main");
  await expect(main).toContainText("卡在 安装Installed：自检不过SelfTestFailed");
  await expect(main).toContainText("30 组用着，是默认模板");
  await expect(main).toContainText("接入点 ap-1 用着");
  await expect(main).toContainText("agent 还没报");

  await page.goto("/events");
  await pick(page.getByRole("combobox", { name: "级别" }), /Critical$/);
  await expect.poll(() => seen.some((s) => s.startsWith("GET /api/v1/events?level=Critical&order=desc"))).toBe(true);

  await page.goto("/system");
  await expect(main).toContainText("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIControlPlaneExampleExampleExampleExample claudam-control");
  await expect(main).toContainText("已设（不显示）");
  await expect(main).toContainText("只能看");
  await expect(main).not.toContainText("M9-09");
  await page.goto("/backups");
  await expect(main).toContainText("claudam-backup-20261216T090000Z-e6.tar.age");
});

test("events: the text filters follow the URL; paging back stops the polling", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/events?resource=aB3xQ9&since=2026-12-16T10:00:00Z");
  await expect(page.getByLabel("资源（名字，完全一致）")).toHaveValue("aB3xQ9");
  await expect(page.getByLabel("从这个时间起")).not.toHaveValue("");
  await page.getByRole("navigation").getByRole("link", { name: "事件" }).click();
  await expect(page.getByLabel("资源（名字，完全一致）")).toHaveValue("");
  await expect(page.getByLabel("从这个时间起")).toHaveValue("");

  await page.goto("/events?level=Info");
  const table = page.getByRole("main").getByRole("table");
  const first = "GET /api/v1/events?level=Info&order=desc&limit=100";
  await expect(table).toContainText("SOMETHING_NEW_IN_V2");
  await page.getByRole("button", { name: "更早的" }).click();
  await expect(table).toContainText("CP_BACKUP_DONE");
  const count = () => seen.filter((s) => s.startsWith(first)).length;
  const before = count();
  await page.waitForTimeout(11_000);
  expect(count(), "no polling while older pages are open").toBe(before);
  await page.getByRole("button", { name: "回到最新的" }).click();
  await expect(table).not.toContainText("CP_BACKUP_DONE");
  await expect(page.getByRole("button", { name: "更早的" })).toBeVisible();
});

test("a page that cannot reach the control plane says so", async ({ page, api }) => {
  await api.use("networkDown");
  await page.goto("/tenants");
  await expect(page.getByRole("main").getByRole("alert")).toContainText("连不上控制面");
});
