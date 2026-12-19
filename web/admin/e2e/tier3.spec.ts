// The third tier of operations (M9-08, 11 §6) against the fixtures: 06 M9
// rows 确认框 (the host name typed, the checks of 09 §5 listed first,
// nothing sent on a wrong name), If-Match, 跟到结果 and 只读.
import type { Locator, Page, Request } from "@playwright/test";
import { fixtureHosts } from "../src/fixtures/scenarios";
import { expect, noInlineStyles, pick, test } from "./support";

const HOST = "metal-test01";
const main = (page: Page) => page.getByRole("main");
const tier3 = (page: Page) =>
  main(page)
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: /^危险操作( \(|$)/ }) });
const opener = (where: Locator, label: string) => where.getByRole("button", { name: `${label}…`, exact: true });
// The confirm box is a dialog over the page, outside main (M9-10).
const box = (page: Page, label: string) => page.getByRole("form", { name: label });

/** Checks a wrong name sends nothing, then types the right one and sends. */
async function confirm(page: Page, seen: string[], label: string, name = HOST) {
  const b = box(page, label);
  const input = b.getByRole("textbox", { name: /确认/ });
  await expect(input).toHaveValue("");
  const send = b.getByRole("button", { name: label, exact: true });
  await input.fill(name.toUpperCase());
  await expect(send).toBeDisabled();
  const n = seen.length;
  await input.press("Enter");
  await page.waitForTimeout(200);
  expect(seen.slice(n).filter((r) => !r.startsWith("GET ")), "nothing sent on a wrong name").toEqual([]);
  await input.fill(name);
  await send.click();
  await expect(b).toHaveCount(0);
}

/** The body of the first non-GET request to `path`. */
function bodyOf(page: Page, method: string, path: string): Promise<Request> {
  return page.waitForRequest((r) => r.method() === method && new URL(r.url()).pathname === path);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("确认框: every tier-3 box lists the checks of 09 §5 first", async ({ page, api }) => {
  await api.use("tier3");
  await page.goto(`/hosts/${HOST}`);
  for (const label of ["编辑宿主机配置", "应用防火墙规则（带自动回退）", "升级宿主机软件包", "重启宿主机", "升级 agent 程序", "重装 agent 程序"]) {
    await opener(tier3(page), label).click();
    const checks = box(page, label).getByTestId("pre-checks");
    await expect(checks).toContainText("组");
    await expect(checks).toContainText("模板");
    await expect(checks).toContainText("防火墙");
    // The fixture's last good backup is 3 hours old.
    await expect(checks).toContainText("超过 1 小时");
    if (label === "重启宿主机") await expect(checks).toContainText("先通知这台宿主机上的租户");
    else await expect(checks).not.toContainText("通知");
    await box(page, label).getByRole("button", { name: "取消" }).click();
  }
  await noInlineStyles(page);
});

test("If-Match: HostConfig is sent as the change only, bound to its generation, then followed", async ({ page, api }) => {
  const seen = await api.use("tier3");
  await page.goto(`/hosts/${HOST}`);
  await opener(tier3(page), "编辑宿主机配置").click();
  const b = box(page, "编辑宿主机配置");
  const editor = b.getByRole("textbox", { name: "宿主机配置（JSON）" });
  const spec = JSON.parse(await editor.inputValue());
  spec.policies.deleteQuotaPerHour = 6;
  spec.firewall.extraRules.push({ iface: "vmbr0", proto: "tcp", dport: 8443, comment: "alt" });
  await editor.fill(JSON.stringify(spec, null, 2));
  await expect(b.getByTestId("changed-paths")).toHaveText("firewall.extraRules、policies.deleteQuotaPerHour");
  await expect(b.getByTestId("consequences")).toContainText("按打开时的第 7 版改");
  const req = bodyOf(page, "PATCH", `/api/v1/hosts/${HOST}/config`);
  await confirm(page, seen, "编辑宿主机配置");
  const r = await req;
  expect(r.headers()["if-match"]).toBe('"7"');
  expect(r.headers()["content-type"]).toBe("application/merge-patch+json");
  expect(JSON.parse(r.postData()!)).toEqual({ firewall: { extraRules: spec.firewall.extraRules }, policies: { deleteQuotaPerHour: 6 } });
  const out = tier3(page).getByTestId("op-outcome");
  await expect(out).toContainText("已存为第 8 版");
  await expect(out.getByTestId("follow-generation")).toContainText("等 agent 采纳");
  await expect(out).toContainText("防火墙规则变了");
});

test("If-Match: changed elsewhere first, 412 says so and nothing is retried", async ({ page, api }) => {
  const seen = await api.use("ifMatchConflict");
  await page.goto(`/hosts/${HOST}`);
  await opener(tier3(page), "编辑宿主机配置").click();
  const editor = box(page, "编辑宿主机配置").getByRole("textbox", { name: "宿主机配置（JSON）" });
  const spec = JSON.parse(await editor.inputValue());
  spec.policies.retryBudget = 9;
  await editor.fill(JSON.stringify(spec));
  await confirm(page, seen, "编辑宿主机配置");
  const out = tier3(page).getByTestId("op-outcome");
  await expect(out).toContainText("PreconditionFailed");
  await expect(out).toContainText("已被改过");
  await expect(out).toContainText("别处先改过（现在是第 8 版），这次没改");
  await page.waitForTimeout(500);
  expect(seen.filter((s) => s.startsWith("PATCH ")), "sent once, not retried").toHaveLength(1);
  // Opened again, it starts from what the page has now, the name empty.
  await opener(tier3(page), "编辑宿主机配置").click();
  await expect(box(page, "编辑宿主机配置").getByRole("textbox", { name: /确认/ })).toHaveValue("");
});

test("跟到结果: firewall-apply is followed through the action to the transaction's result", async ({ page, api }) => {
  const seen = await api.use("tier3");
  await page.goto(`/hosts/${HOST}`);
  await opener(tier3(page), "应用防火墙规则（带自动回退）").click();
  await expect(box(page, "应用防火墙规则（带自动回退）").getByTestId("consequences")).toContainText("agent 到点自己回退到原来的规则");
  await confirm(page, seen, "应用防火墙规则（带自动回退）");
  expect(seen).toContain(`POST /api/v1/hosts/${HOST}/actions/firewall-apply`);
  const f = tier3(page).getByTestId("firewall-follow");
  await expect(f.getByTestId("follow-action")).toContainText("Succeeded", { timeout: 15_000 });
  await expect(f).toContainText("上一次事务 tx-0007");
  await expect(f).toContainText("Confirmed");
});

test("跟到结果: upgrade-packages shows whether a reboot is needed and the PVE version", async ({ page, api }) => {
  const seen = await api.use("tier3");
  await page.goto(`/hosts/${HOST}`);
  await opener(tier3(page), "升级宿主机软件包").click();
  await expect(box(page, "升级宿主机软件包").getByTestId("consequences")).toContainText("PVE 版本超出测试过的范围");
  const req = bodyOf(page, "POST", `/api/v1/hosts/${HOST}/actions/upgrade-packages`);
  await confirm(page, seen, "升级宿主机软件包");
  expect(JSON.parse((await req).postData()!)).toEqual({ confirm: HOST });
  await expect(tier3(page).getByTestId("packages-result")).toHaveText("要重启才生效；PVE 9.1.4", { timeout: 15_000 });
});

test("确认框: reboot warns of the outage, sends the typed name and shows the checks after it", async ({ page, api }) => {
  const seen = await api.use("tier3");
  await page.goto(`/hosts/${HOST}`);
  await opener(tier3(page), "重启宿主机").click();
  await expect(box(page, "重启宿主机").getByTestId("consequences")).toContainText("上面所有组的网络中断几分钟");
  const req = bodyOf(page, "POST", `/api/v1/hosts/${HOST}/actions/reboot`);
  await confirm(page, seen, "重启宿主机");
  expect(JSON.parse((await req).postData()!)).toEqual({ confirm: HOST });
  const after = tier3(page).getByTestId("after-reboot");
  await expect(after).toContainText("防火墙");
  await expect(after).toContainText(/组：\d+\/\d+ 个 Ready/);
});

test("跟到结果: the agent upgrade picks from the library, needs force for a failed one, and is followed", async ({ page, api, baseURL }) => {
  const seen = await api.use("tier3");
  const origin = new URL(baseURL!).origin;
  let sent = false;
  // After the PUT the host shows the upgrade running, then done.
  let reads = 0;
  await page.route(`${origin}/api/v1/hosts/${HOST}`, async (route) => {
    if (!sent) return route.fallback();
    reads++;
    const h = fixtureHosts[0]!;
    const body = reads === 1 ? { ...h, agentUpgrade: { running: true, version: "b2c3d4e" } } : { ...h, agent: { ...h.agent, version: "b2c3d4e" } };
    await route.fulfill({ json: body, headers: { "Cache-Control": "no-store" } });
  });
  page.on("request", (r) => {
    if (r.method() === "PUT") sent = true;
  });
  await page.goto(`/hosts/${HOST}`);
  await opener(tier3(page), "升级 agent 程序").click();
  const b = box(page, "升级 agent 程序");
  const version = b.getByRole("combobox", { name: "agent 版本" });
  await expect(version).toContainText("b2c3d4e（控制面带的）");
  await version.click();
  await expect(page.getByRole("listbox").getByRole("option")).toHaveText([
    "b2c3d4e（控制面带的）",
    "9f8e7d6（在这台失败过：RolledBack）",
    "a1b2c3d（现在用的）",
  ]);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await expect(b).toBeVisible();
  await pick(version, /^a1b2c3d/);
  await expect(b.getByText("agent 已经是 a1b2c3d")).toBeVisible();
  await pick(version, /^9f8e7d6/);
  await expect(b.getByText(/9f8e7d6 在这台宿主机上失败过（RolledBack）/)).toBeVisible();
  await b.getByRole("textbox", { name: /确认/ }).fill(HOST);
  await expect(b.getByRole("button", { name: "升级 agent 程序", exact: true })).toBeDisabled();
  await b.getByRole("checkbox", { name: /再试一次/ }).check();
  await expect(b.getByRole("button", { name: "升级 agent 程序", exact: true })).toBeEnabled();
  // Back to the bundled one: force is not sent for it.
  await pick(version, /^b2c3d4e/);
  await b.getByRole("textbox", { name: /确认/ }).fill("");
  const req = bodyOf(page, "PUT", `/api/v1/hosts/${HOST}/agent-release`);
  await confirm(page, seen, "升级 agent 程序");
  expect(JSON.parse((await req).postData()!)).toEqual({ version: "b2c3d4e" });
  await expect(tier3(page).getByTestId("upgrade-follow")).toHaveText("已升到 b2c3d4e", { timeout: 15_000 });
});

test("确认框: reinstall works on a write-blocked host, with the options asked for", async ({ page, api }) => {
  const seen = await api.use("tier3");
  await page.goto("/hosts/metal-test02");
  const s = tier3(page);
  // Writes stopped: the rest are greyed with the reason, reinstall is not.
  await expect(opener(s, "编辑宿主机配置")).toBeDisabled();
  await expect(opener(s, "重启宿主机")).toBeDisabled();
  await expect(s.getByTestId("gate").first()).toContainText("现在不接受改动");
  await opener(s, "重装 agent 程序").click();
  const b = box(page, "重装 agent 程序");
  await expect(b.getByTestId("consequences")).not.toContainText("换新的本地库");
  await b.getByRole("checkbox", { name: /换新的本地库/ }).check();
  await expect(b.getByTestId("consequences")).toContainText("没有结果的动作作废");
  const req = bodyOf(page, "POST", "/api/v1/hosts/metal-test02/actions/reinstall-agent");
  await confirm(page, seen, "重装 agent 程序", "metal-test02");
  expect(JSON.parse((await req).postData()!)).toEqual({ confirm: "metal-test02", renewCertificate: false, resetStore: true, bundledVersion: false });
  await expect(s.getByTestId("reinstall-follow")).toContainText("已发出重装，装 a1b2c3d");
  // The fixture host never shows it running: not taken for the end.
  await expect(s.getByTestId("reinstall-follow")).toContainText("等重装开始");
});

test("只读: every tier-3 operation is greyed with the reason", async ({ page, api }) => {
  await api.use("readOnly");
  await page.goto(`/hosts/${HOST}`);
  const s = tier3(page);
  for (const label of ["编辑宿主机配置", "应用防火墙规则（带自动回退）", "升级宿主机软件包", "重启宿主机", "升级 agent 程序", "重装 agent 程序"]) {
    await expect(opener(s, label)).toBeDisabled();
  }
  await expect(s.getByTestId("gate").first()).toContainText("控制面只读");
});
