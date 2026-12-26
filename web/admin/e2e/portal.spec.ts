// The pages about the user portal (M14, 11 §5) in the built page: what
// users wrote shown as text, a request approved, an owner changed behind
// the typed id, an announcement, and the SMTP settings with the code asked
// for again over the open dialog.
import type { Page } from "@playwright/test";
import { address, anna, ben } from "../src/fixtures/tenants";
import { hostile } from "../src/fixtures/scenarios";
import { expect, noInlineStyles, pick, test } from "./support";

const main = (page: Page) => page.getByRole("main");
const section = (page: Page, title: string) =>
  main(page)
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: title, exact: true }) });
const changes = (seen: string[]) => seen.filter((r) => !r.startsWith("GET "));

async function textOnly(page: Page) {
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
  await expect(main(page).locator("img, script")).toHaveCount(0);
  await noInlineStyles(page);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("不可信内容: addresses, purposes, reasons and announcements are text", async ({ page, api }) => {
  await api.use("followUp");
  for (const [path, times] of [
    ["/users", 1],
    ["/users/usr_hostile000000000000000", 2],
    ["/requests", 5],
    ["/announcements", 2],
    ["/system", 1],
  ] as const) {
    await page.goto(path);
    await expect.poll(async () => (await main(page).innerText()).split(hostile).length - 1, { message: path }).toBeGreaterThanOrEqual(times);
    await textOnly(page);
  }
});

test("the sidebar counts what waits; a request approved with one click", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/");
  await main(page).getByRole("link", { name: /用户端有 3 条申请等你批/ }).click();
  await expect(page).toHaveURL(/\/requests$/);
  await expect(page.getByRole("navigation", { name: "导航" }).getByRole("link", { name: /申请/ })).toContainText("3");
  const card = main(page).getByRole("listitem", { name: ben.email });
  await card.getByRole("button", { name: "批准", exact: true }).click();
  await expect(main(page).getByRole("link", { name: "nEw001" })).toHaveAttribute("href", "/tenants/nEw001");
  expect(changes(seen)).toEqual(["POST /api/v1/environment-requests/req_ben/approve"]);
});

test("a refusal: the reason goes with it", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/requests");
  await main(page).getByRole("listitem", { name: address(hostile) }).getByRole("button", { name: "拒绝…" }).click();
  const box = page.getByRole("form", { name: "拒绝申请" });
  await box.getByLabel(/理由/).fill("写清楚用来做什么");
  const sent = page.waitForRequest((r) => r.method() === "POST");
  await box.getByRole("button", { name: "拒绝", exact: true }).click();
  expect((await sent).postDataJSON()).toEqual({ reason: "写清楚用来做什么" });
  await expect(box).toHaveCount(0);
  await expect(main(page).getByText(/^已拒绝/)).toBeVisible();
});

test("归属: chosen by search, sent after the typed id; the audit log by the user", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await section(page, "归属").getByRole("button", { name: "分给用户…" }).click();
  const box = page.getByRole("form", { name: "分给用户" });
  const send = box.getByRole("button", { name: "分给用户", exact: true });
  await box.getByRole("textbox", { name: /确认/ }).fill("aB3xQ9");
  await expect(send, "nobody chosen").toBeDisabled();
  // Enter in the search does not send the box.
  await box.getByLabel("找用户").fill("ben");
  await box.getByLabel("找用户").press("Enter");
  await box.getByRole("button", { name: `选 ${ben.email}` }).click();
  await box.getByRole("textbox", { name: /确认/ }).fill("ab3xq9");
  await expect(send).toBeDisabled();
  expect(changes(seen)).toEqual([]);
  await box.getByRole("textbox", { name: /确认/ }).fill("aB3xQ9");
  const sent = page.waitForRequest((r) => r.method() === "PUT");
  await send.click();
  expect((await sent).postDataJSON()).toEqual({ user: ben.id });
  await expect(section(page, "归属").getByText(/^已归/)).toBeVisible();

  await page.goto("/audit");
  await main(page).getByRole("button", { name: "选用户…" }).click();
  await page.getByRole("dialog").getByLabel("找用户").fill("anna");
  await page.getByRole("dialog").getByRole("button", { name: `选 ${anna.email}` }).click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect.poll(() => seen).toContain(`GET /api/v1/audit?actor=${encodeURIComponent(`user:${anna.id}`)}&limit=50`);
  await expect(main(page).getByRole("link", { name: anna.id }).first()).toHaveAttribute("href", `/users/${anna.id}`);
});

test("a handover: what is left and what to do", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/tenants/oWnEd2");
  const left = section(page, "归属").getByRole("list", { name: "交接的清理" });
  await expect(left).toContainText("重装工作 VM");
  await expect(section(page, "归属").getByRole("link", { name: ben.email })).toBeVisible();
  await page.goto(`/users/${anna.id}`);
  await main(page).getByRole("link", { name: "在组列表里看" }).click();
  await expect(main(page).getByTestId("owner-filter")).toContainText(anna.email);
});

test("公告: written with mail, times in this computer's zone", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/announcements");
  await main(page).getByRole("button", { name: "写公告…" }).click();
  const box = page.getByRole("form", { name: "写公告" });
  await box.getByLabel("标题").fill("新版本");
  await box.getByLabel("正文").fill("第一行\n第二行");
  await box.getByLabel("开始时间").fill("2027-01-02T03:04");
  await box.getByRole("checkbox").click();
  await noInlineStyles(page);
  const sent = page.waitForRequest((r) => r.method() === "POST");
  await box.getByRole("button", { name: "发布，并发邮件给 4 人" }).click();
  expect((await sent).postDataJSON()).toEqual({
    title: "新版本",
    body: "第一行\n第二行",
    startsAt: await page.evaluate(() => new Date("2027-01-02T03:04").toISOString()),
    sendMail: true,
  });
  await expect(main(page).getByText("已存好，到开始时间显示；邮件到那时发给 4 人")).toBeVisible();
});

test("邮件: tested, then saved; the code asked for again over the open dialog", async ({ page, api }) => {
  const seen = await api.use("portalOff");
  await page.goto("/system");
  const s = section(page, "用户端");
  await expect(s.getByTestId("portal-off")).toBeVisible();
  await s.getByRole("button", { name: "配置邮件…" }).click();
  const box = page.getByRole("form", { name: "配置邮件" });
  await box.getByLabel("服务器").fill("smtp.example.com");
  await pick(box.getByRole("combobox", { name: "加密" }), /STARTTLS/);
  await expect(box.getByLabel("端口"), "the usual port follows").toHaveValue("587");
  await box.getByLabel("端口").fill("2587");
  await pick(box.getByRole("combobox", { name: "加密" }), /^TLS/);
  await expect(box.getByLabel("端口"), "a port of one's own stays").toHaveValue("2587");
  await box.getByLabel("用户名").fill(address("notify"));
  const secret = `pw-${crypto.randomUUID()}`;
  await box.getByLabel("密码", { exact: true }).fill(secret);
  await box.getByLabel("发件地址").fill(address("notify"));
  await box.getByLabel("发一封测试邮件到").fill(address("me"));
  await box.getByRole("button", { name: "发测试邮件" }).click();
  await expect(box.getByTestId("mail-test")).toContainText("发出去了");
  await noInlineStyles(page);

  const first = page.waitForRequest((r) => r.method() === "PUT");
  await box.getByRole("button", { name: "保存", exact: true }).click();
  const body = (await first).postDataJSON() as Record<string, unknown>;
  expect(body).toMatchObject({ host: "smtp.example.com", port: 2587, security: "tls", password: secret });
  const reauth = page.getByRole("form", { name: "重新验证" });
  await expect(reauth).toBeVisible();
  const again = page.waitForRequest((r) => r.method() === "PUT");
  await reauth.getByLabel("一次性码", { exact: true }).fill("222222");
  await reauth.getByLabel("一次性码", { exact: true }).press("Enter");
  expect((await again).postDataJSON()).toEqual(body);
  await expect(box).toHaveCount(0);
  await expect(s.getByText(/^已保存/)).toBeVisible();
  expect(changes(seen)).toEqual(["POST /api/v1/system/mail/test", "PUT /api/v1/system/mail", "POST /api/v1/session/reauth", "PUT /api/v1/system/mail"]);
  expect(await page.content()).not.toContain(secret);
});

test("Google: the address to register is copied as it is; removing wants the name typed", async ({ page, api, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const seen = await api.use("followUp");
  await page.goto("/system");
  const s = section(page, "用户端");
  await s.getByRole("button", { name: "复制回调地址" }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe("https://claudam.example/api/user/v1/google/callback");
  await s.getByRole("button", { name: "删掉 Google 登录…" }).click();
  const box = page.getByRole("form", { name: "删掉 Google 登录" });
  await box.getByRole("textbox", { name: /确认/ }).fill("Google");
  await expect(box.getByRole("button", { name: "删掉 Google 登录", exact: true })).toBeDisabled();
  await box.getByRole("textbox", { name: /确认/ }).fill("google-login");
  await box.getByRole("button", { name: "删掉 Google 登录", exact: true }).click();
  await expect(s.getByText("已删掉 Google 登录")).toBeVisible();
  expect(changes(seen)).toEqual(["DELETE /api/v1/system/google-login?confirm=google-login"]);
});

test("只读: every change greyed with the reason", async ({ page, api }) => {
  await api.use("readOnly");
  for (const [path, names] of [
    [`/users/${ben.id}`, ["停用账号", "删除账号…"]],
    ["/requests", ["批准", "拒绝…"]],
    ["/announcements", ["写公告…", "改…", "删除"]],
    ["/tenants/aB3xQ9", ["分给用户…"]],
    ["/system", ["打开注册", "修改邮件…", "修改 Google 登录…"]],
  ] as const) {
    await page.goto(path);
    for (const name of names) {
      const b = main(page).getByRole("button", { name, exact: true }).first();
      await expect(b, `${path} ${name}`).toBeVisible();
      await expect(b, `${path} ${name}`).toBeDisabled();
      await expect(b, `${path} ${name}`).toHaveAttribute("title", /只读/);
    }
  }
});
