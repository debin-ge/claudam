// The first tier of operations (M9-06, 11 §6) against the fixtures: 06 M9
// rows 只读, 跟到结果 (action id, generation, new state; the background
// kind is tier 3) and 幂等, plus the import that carries passwords and the
// text sent to a tenant.
import { readFile } from "node:fs/promises";
import type { Page } from "@playwright/test";
import { expect, noInlineStyles, pick, test } from "./support";
import { fixtureTenants } from "../src/fixtures/scenarios";
import { tenantMessage } from "../src/lib/tenantMessage";

const section = (page: Page, title: string) =>
  page.getByRole("main").locator("section").filter({ has: page.getByRole("heading", { level: 2, name: new RegExp(`^${title}( \\(|$)`) }) });
const button = (page: Page, name: string) => page.getByRole("main").getByRole("button", { name, exact: true });
/** Second tier: nothing goes out before the name is typed. tier2.spec.ts tries a wrong one. */
async function confirm(page: Page, seen: string[], heading: string, label: string, name: string) {
  const box = page.getByRole("alertdialog", { name: heading });
  const send = box.getByRole("button", { name: label, exact: true });
  await expect(send).toBeDisabled();
  const before = seen.filter((r) => !r.startsWith("GET ")).length;
  await box.getByRole("textbox", { name: /确认/ }).fill(name.toUpperCase());
  await expect(send).toBeDisabled();
  expect(seen.filter((r) => !r.startsWith("GET "))).toHaveLength(before);
  await box.getByRole("textbox", { name: /确认/ }).fill(name);
  await send.click();
  await expect(box).toHaveCount(0);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("只读: changes greyed with the reason, backup still taken", async ({ page, api }) => {
  await api.use("readOnly");
  await page.goto("/tenants/aB3xQ9");
  await expect(button(page, "自检网关和代理")).toBeDisabled();
  await expect(page.getByTestId("gate").first()).toContainText("控制面只读：epoch 6 is behind 7");
  await page.goto("/hosts/metal-test01");
  await expect(button(page, "封存（不再放新组）")).toBeDisabled();

  await page.goto("/");
  const backup = button(page, "立即备份控制面");
  await expect(backup).toBeEnabled();
  await backup.click();
  const out = page.getByTestId("op-outcome");
  await expect(out).toContainText("/backups/claudam-backup-20261216T120000Z-e6.tar.age");
  await expect(out).toContainText("没传（没配置上传，或控制面只读）");
  await noInlineStyles(page);
});

test("a read session greys every change and says why", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/hosts/metal-test01");
  await expect(button(page, "封存（不再放新组）")).toBeDisabled();
  await expect(page.getByTestId("gate").first()).toContainText("这个会话只能看");
  await page.goto("/");
  await expect(button(page, "立即备份控制面")).toBeDisabled();
});

test("只读: a write-blocked host greys only what goes to it", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/hosts/metal-test02");
  await expect(button(page, "立即巡检宿主机")).toBeDisabled();
  await expect(page.getByTestId("gate").first()).toContainText("宿主机 metal-test02 现在不接受改动");
  // Cordon is not refused for a write block (it only marks the host here).
  await expect(page.getByRole("main").getByRole("button", { name: /^(封存（不再放新组）|解除封存)$/ })).toBeEnabled();
  await page.goto("/hosts/metal-test01");
  await expect(button(page, "立即巡检宿主机")).toBeEnabled();
  await page.goto("/proxies");
  // The breaker is per host: metal-test02's is greyed, the pool's buttons are not.
  await expect(section(page, "换代理的熔断").getByRole("button", { name: "恢复自动换代理" })).toBeDisabled();
  await expect(page.getByRole("main").getByRole("button", { name: "停用这个代理" }).first()).toBeEnabled();
});

test("跟到结果: an action id is followed until it ends", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await button(page, "自检网关和代理").click();
  const follow = page.getByTestId("follow-action");
  await expect(follow).toContainText("act-0001");
  await expect(follow).toContainText("Succeeded", { timeout: 15_000 });
  await expect(follow.getByText("结果")).toBeVisible();
  expect(seen.filter((r) => r === "GET /api/v1/actions/act-0001").length).toBeGreaterThanOrEqual(3);
});

test("跟到结果: a generation is followed until the agent adopts it", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await expect(page.getByText("租户会断开").first()).toBeVisible();
  await button(page, "关机（租户会断开）").click();
  const follow = page.getByTestId("follow-generation");
  await expect(follow).toContainText("已发出第 5 版，等 agent 采纳");
  await expect(follow).toHaveText("agent 已采纳第 5 版", { timeout: 15_000 });
});

test("跟到结果: a new state is shown at once", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/system");
  await button(page, "立即备份控制面").click();
  const out = page.getByTestId("op-outcome");
  await expect(out).toContainText("0".repeat(64));
  await expect(out).toContainText("120.6 KiB");
  await expect(out).toContainText("成功");

  await page.goto("/hosts/metal-test01");
  await button(page, "封存（不再放新组）").click();
  await expect(page.getByTestId("op-outcome")).toContainText("已封存");
});

test("幂等: a lost answer is retried with the same key and opens one batch", async ({ page, api }) => {
  await api.use("openRetry");
  const sent: { key: string | null; body: string | null }[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && new URL(r.url()).pathname === "/api/v1/tenants") sent.push({ key: r.headers()["idempotency-key"] ?? null, body: r.postData() });
  });
  await page.goto("/tenants");
  const form = page.getByRole("form", { name: "开通" });
  await form.getByRole("textbox").first().fill("2");
  await form.getByRole("button", { name: "开通" }).click();
  await expect(form.getByRole("alert")).toContainText("没收到回答");
  await form.getByRole("button", { name: "用同一个幂等键重试" }).click();
  await expect(form.getByRole("link", { name: "nEw001" })).toBeVisible();
  await expect(form.getByRole("link", { name: "nEw002" })).toBeVisible();
  expect(sent).toHaveLength(2);
  expect(sent[0]!.key).toMatch(/^[0-9a-f-]{36}$/);
  expect(sent[1]).toEqual(sent[0]);
  // The next submission is a new one.
  await form.getByRole("button", { name: "开通" }).click();
  await expect.poll(() => sent.length).toBe(3);
  expect(sent[2]!.key).not.toBe(sent[0]!.key);
});

test("幂等: a form changed after a lost answer is a new submission, and says so", async ({ page, api }) => {
  await api.use("openRetry");
  const keys: (string | null)[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && new URL(r.url()).pathname === "/api/v1/tenants") keys.push(r.headers()["idempotency-key"] ?? null);
  });
  await page.goto("/tenants");
  const form = page.getByRole("form", { name: "开通" });
  await form.getByRole("button", { name: "开通" }).click();
  await expect(form.getByRole("button", { name: "用同一个幂等键重试" })).toBeVisible();
  await form.getByRole("textbox").nth(1).fill("another note");
  await expect(form.getByRole("button", { name: "开通" })).toBeVisible();
  await expect(form).toContainText("可能已经开了");
  await form.getByRole("button", { name: "开通" }).click();
  await expect.poll(() => keys.length).toBe(2);
  expect(keys[1]).not.toBe(keys[0]);
});

test("the proxy import sends the text as CSV and keeps none of it", async ({ page, api }) => {
  await api.use("followUp");
  const bodies: { type: string | undefined; body: string | null }[] = [];
  page.on("request", (r) => {
    if (new URL(r.url()).pathname === "/api/v1/proxies/import") bodies.push({ type: r.headers()["content-type"], body: r.postData() });
  });
  await page.goto("/proxies");
  const box = page.getByRole("textbox", { name: "代理列表" });
  await expect(box).toHaveAttribute("autocomplete", "off");
  await expect(box).toHaveAttribute("spellcheck", "false");
  const csv = "203.0.113.50,1080,u1,example-pass-1\n203.0.113.51,1080,u2,example-pass-2\n203.0.113.50,1080,u1,example-pass-1\n";
  await box.fill(csv);
  await button(page, "导入代理").click();
  await expect(box).toHaveValue("");
  const out = section(page, "导入代理").getByTestId("op-outcome");
  await expect(out).toContainText("导入 2 个，跳过 1 行");
  await expect(out).toContainText("第 3 行");
  expect(bodies).toEqual([{ type: "text/csv", body: csv }]);
  expect(await page.content()).not.toContain("example-pass");

  await page.getByRole("main").getByRole("button", { name: "停用这个代理" }).first().click();
  await expect(page.getByText("已停用（Disabled）")).toBeVisible();
});

test("the text for a tenant is copied as 09 §9.3, and exported for all", async ({ page, api, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await api.use("followUp");
  const t = fixtureTenants.find((x) => x.id === "aB3xQ9")!;
  // aB3xQ9's key is generated (08 rule 5.18): the version with -i.
  const text = tenantMessage(t.access, t.id, t.services?.ports)!;
  expect(text).toContain("ssh -i ~/.ssh/claudam-aB3xQ9 -p");
  await page.goto("/tenants/aB3xQ9");
  await button(page, "复制发给租户的内容").click();
  await expect(page.getByText("已复制")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(text);

  await page.goto("/hosts/metal-test01/access-point");
  const [download] = await Promise.all([page.waitForEvent("download"), button(page, "导出发给各组的内容").click()]);
  expect(download.suggestedFilename()).toBe("access-metal-test01.txt");
  const file = await readFile((await download.path())!, "utf8");
  expect(file).toContain(`===== aB3xQ9 =====\n${text}`);
  expect(file).toContain("===== dG7kLm =====\n(not ready:");
  // One tenant could not be read: listed with why, the others still exported.
  expect(file).toContain("===== uNkN0w =====\n(not ready: could not read the tenant: NotFound)");
  await expect(page.getByText("已导出；1 组没取到，文件里写明了")).toBeVisible();
});

test("each first-tier button sends its request", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  for (const name of ["重启网关里的服务", "重试失败的步骤"]) {
    await button(page, name).click();
    await expect(page.getByTestId("follow-action").first()).toContainText("act-0001");
  }
  await page.getByRole("textbox", { name: /换一把公钥|登记公钥/ }).fill("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample new@laptop");
  await button(page, "换租户公钥").click();
  await expect(page.getByText("已登记 SHA256:newKeyExample")).toBeVisible();
  const limits = page.getByRole("form", { name: "网关限额（gateway.limits）" });
  await limits.getByRole("textbox").first().fill("4096");
  await limits.getByRole("button", { name: "保存" }).click();
  await expect(page.getByTestId("follow-generation")).toBeVisible();

  await page.goto("/tenants/pD4lTn");
  await button(page, "取消删除（保留期内）").click();
  await expect(page.getByText("已撤销，现在是 Ready")).toBeVisible();

  await page.goto("/hosts/metal-test01");
  for (const name of ["立即巡检宿主机", "重试失败的步骤", "暂停 agent 的改动"]) {
    await button(page, name).click();
    await expect(page.getByTestId("follow-action")).toContainText("act-0001");
  }
  const defaults: (string | null)[] = [];
  page.on("request", (r) => {
    if (new URL(r.url()).pathname === "/api/v1/hosts/metal-test01/default-templates") defaults.push(r.postData());
  });
  await pick(page.getByRole("combobox", { name: "默认工作 VM 模板" }), /^work-2027-01/);
  await button(page, "设为默认…").click();
  await expect(page.getByRole("alertdialog")).toContainText("换成 work-2027-01");
  await confirm(page, seen, "设默认模板", "设为默认", "metal-test01");
  await expect(page.getByText("已设好")).toBeVisible();
  // Both, though only one changed (03 §4.6).
  expect(defaults.map((b) => JSON.parse(b ?? "null"))).toEqual([{ gateway: "gw-2026-12", work: "work-2027-01" }]);

  await page.goto("/hosts/metal-test01/access-point");
  await button(page, "重试失败的步骤").click();
  await expect(page.getByTestId("follow-action")).toContainText("act-0001");

  await page.goto("/templates");
  await button(page, "重试失败的步骤").click();
  await expect(page.getByTestId("follow-action")).toContainText("act-0001");
  const create = page.getByRole("form", { name: "建模板" });
  const boxes = create.getByRole("textbox");
  await boxes.nth(0).fill("https://example.com/gw.qcow2");
  await boxes.nth(1).fill("sha256:" + "1".repeat(64));
  await boxes.nth(2).fill("https://example.com/sing-box.tar.gz");
  await boxes.nth(3).fill("sha256:" + "2".repeat(64));
  await create.getByRole("button", { name: "建模板…" }).click();
  await expect(page.getByRole("alertdialog")).toContainText("https://example.com/gw.qcow2");
  await confirm(page, seen, "建模板", "建模板", "metal-test01");
  await expect(create).toContainText("已声明 gw-2027.1.1");

  for (const r of [
    "POST /api/v1/tenants/aB3xQ9/actions/restart-gateway-services",
    "POST /api/v1/tenants/aB3xQ9/actions/retry",
    "PUT /api/v1/tenants/aB3xQ9/access-key",
    "PATCH /api/v1/tenants/aB3xQ9",
    "POST /api/v1/tenants/pD4lTn/actions/undelete",
    "POST /api/v1/hosts/metal-test01/actions/run-checks",
    "POST /api/v1/hosts/metal-test01/actions/retry",
    "POST /api/v1/hosts/metal-test01/actions/pause",
    "PUT /api/v1/hosts/metal-test01/default-templates",
    "POST /api/v1/hosts/metal-test01/access-point/actions/retry",
    "POST /api/v1/templates/work-2027-01/actions/retry?host=metal-test01",
    "POST /api/v1/templates",
  ])
    expect(seen, r).toContain(r);
  await noInlineStyles(page);
});

test("a refusal shows as it came: tier not open, a bad value, a conflict", async ({ page, api }) => {
  await api.use("refused");
  await page.goto("/tenants/aB3xQ9");
  await button(page, "自检网关和代理").click();
  await expect(page.getByRole("alert").filter({ hasText: "这一档操作还没对会话开放" })).toBeVisible();
  await page.getByRole("textbox", { name: /换一把公钥|登记公钥/ }).fill("ssh-rsa AAAAB3Nza example");
  await button(page, "换租户公钥").click();
  await expect(page.getByRole("alert").filter({ hasText: "SchemaInvalidValue" })).toContainText("ssh-keygen -t ed25519");
  await button(page, "开机").click();
  await expect(page.getByRole("alert").filter({ hasText: "Conflict" })).toContainText("和现在的状态冲突");
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
});
