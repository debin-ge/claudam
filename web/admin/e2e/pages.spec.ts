// 06 M9 rows checked in the browser: 响应头, 没有外来的东西, 不可信内容,
// 只读, 版本对不上, and the login and 401 flows. Pages built in M9-05 on
// add their own checks here, against the same scenarios.
import { expect, noInlineStyles, test } from "./support";
import { hostile } from "../src/fixtures/scenarios";

// 11 §4.3, word for word (the same as test/weblab).
const headers = {
  "content-security-policy":
    "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; worker-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
  "x-content-type-options": "nosniff",
  "referrer-policy": "no-referrer",
  "cross-origin-opener-policy": "same-origin",
};

test("the page comes with the security headers", async ({ page, api }) => {
  await api.use("overview");
  const res = await page.goto("/");
  expect(res?.status()).toBe(200);
  const got = res!.headers();
  for (const [k, v] of Object.entries(headers)) expect(got[k], k).toBe(v);
});

test("without a session the page asks for the password and a one-time code, then shows the status bar", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/tenants");
  await expect(page).toHaveURL(/\/login$/);
  await noInlineStyles(page);
  await page.getByLabel("密码", { exact: true }).fill(`pw-${crypto.randomUUID()}`);
  await page.getByLabel("一次性码", { exact: true }).fill("123456");
  await page.getByLabel("一次性码", { exact: true }).press("Enter");
  await expect(page).toHaveURL(/\/tenants$/);
  await expect(page.getByRole("status")).toContainText("可写");
  await expect(page.getByRole("status")).not.toContainText("版本不一致");
  expect(seen).toContain("POST /api/v1/session");
  // The session token is sent in the header, the cookie only stores it.
  const cookies = await page.context().cookies();
  const cookie = cookies.find((c) => c.name === "claudam_session");
  expect(cookie?.httpOnly).toBe(false);
  // A session cookie: gone when the browser closes (11 §3.2).
  expect(cookie?.expires).toBe(-1);
  await noInlineStyles(page);
});

test("read-only turns the status bar into a banner; its reason is text, not HTML", async ({ page, api }) => {
  await api.use("readOnly");
  await api.loggedIn();
  await page.goto("/");
  const bar = page.getByRole("status");
  await expect(bar).toContainText("控制面只读");
  await expect(bar).toContainText(hostile);
  expect(await page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned)).toBeUndefined();
  expect(await page.locator("img[src=x], main script, [role=status] script").count()).toBe(0);
  await noInlineStyles(page);
});

test("a version the control plane does not match is called out", async ({ page, api }) => {
  await api.use("versionMismatch");
  await api.loggedIn();
  await page.goto("/");
  await expect(page.getByRole("status")).toContainText("版本不一致");
});

test("no successful backup is called out", async ({ page, api }) => {
  await api.use("noBackup");
  await api.loggedIn();
  await page.goto("/");
  await expect(page.getByRole("status")).toContainText("还没有成功的备份");
});

test("a 401 goes back to the login page and drops the cookie", async ({ page, api }) => {
  await api.use("unauthorized");
  await api.loggedIn();
  await page.goto("/hosts");
  await expect(page).toHaveURL(/\/login$/);
  expect((await page.context().cookies()).find((c) => c.name === "claudam_session")).toBeUndefined();
});

test("log out revokes the session and clears the cookie", async ({ page, api }) => {
  const seen = await api.use("overview");
  await api.loggedIn();
  await page.goto("/");
  await page.getByRole("button", { name: "退出" }).click();
  await expect(page).toHaveURL(/\/login$/);
  expect(seen).toContain("DELETE /api/v1/session");
  expect((await page.context().cookies()).find((c) => c.name === "claudam_session")).toBeUndefined();
});

test("no Service Worker is registered", async ({ page, api }) => {
  await api.use("overview");
  await api.loggedIn();
  await page.goto("/");
  await expect(page.getByRole("status")).toContainText("可写");
  // eslint-disable-next-line no-restricted-properties -- checking there is none
  expect(await page.evaluate(async () => (await navigator.serviceWorker.getRegistrations()).length)).toBe(0);
});

test("an unreachable control plane is shown, not a blank page", async ({ page, api }) => {
  await api.use("networkDown");
  await page.goto("/login");
  await page.getByLabel("密码", { exact: true }).fill(`pw-${crypto.randomUUID()}`);
  await page.getByLabel("一次性码", { exact: true }).fill("123456");
  await page.getByLabel("一次性码", { exact: true }).press("Enter");
  await expect(page.getByText("连不上控制面")).toBeVisible();
});
