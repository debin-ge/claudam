// The login page (M12, 06 row 登录页; 11 §3.2): the password and a one-time
// code, the same words whichever is wrong, the wait of a rate limit, a
// local name that takes no logins, and a session cookie without Max-Age.
import type { Page } from "@playwright/test";
import { expect, noInlineStyles, test } from "./support";

// Made up at run time: no password sits in the repository.
const password = () => `pw-${crypto.randomUUID()}`;

async function logIn(page: Page, pw: string, code: string) {
  await page.getByLabel("密码", { exact: true }).fill(pw);
  await page.getByLabel("一次性码", { exact: true }).fill(code);
  await page.getByRole("button", { name: "登录", exact: true }).click();
}

test("password and code: wrong says only that, 429 shows the wait, then it logs in", async ({ page, api }) => {
  const seen = await api.use("login");
  await page.goto("/hosts");
  await expect(page).toHaveURL(/\/login$/);
  await noInlineStyles(page);
  await expect(page.getByLabel("管理令牌")).toHaveCount(0);
  const pwField = page.getByLabel("密码", { exact: true });
  await expect(pwField).toHaveAttribute("type", "password");
  await expect(pwField).toHaveAttribute("autocomplete", "off");
  const codeField = page.getByLabel("一次性码", { exact: true });
  await expect(codeField).toHaveAttribute("inputmode", "numeric");
  await expect(codeField).toHaveAttribute("autocomplete", "one-time-code");

  const pw = password();
  const first = page.waitForRequest((r) => r.method() === "POST" && new URL(r.url()).pathname === "/api/v1/session");
  await logIn(page, pw, "111111");
  expect(JSON.parse((await first).postData()!)).toEqual({ password: pw, code: "111111" });
  await expect(page.getByRole("alert")).toHaveText("密码或一次性码不对");
  await expect(page).toHaveURL(/\/login$/);
  // A code is used once: the field is empty for the next one.
  await expect(codeField).toHaveValue("");

  await logIn(page, pw, "222222");
  await expect(page.getByRole("alert")).toHaveText("错得太多，37 秒后再试");

  await logIn(page, pw, "333333");
  await expect(page).toHaveURL(/\/hosts$/);
  expect(seen.filter((r) => r === "POST /api/v1/session")).toHaveLength(3);
  const cookie = (await page.context().cookies()).find((c) => c.name === "claudam_session");
  expect(cookie?.value).toBe("cls_" + "F".repeat(43));
  // A session cookie: no Max-Age, no Expires (11 §3.2).
  expect(cookie?.expires).toBe(-1);
  expect(cookie?.sameSite).toBe("Strict");
  expect(JSON.stringify(await page.context().cookies())).not.toContain(pw);
  await noInlineStyles(page);
});

test("a local name takes no logins and says where to log in", async ({ page, api }) => {
  await api.use("loginLocalName");
  await page.goto("/login");
  await logIn(page, password(), "123456");
  await expect(page.getByRole("alert")).toContainText("这个地址不收登录");
  expect((await page.context().cookies()).find((c) => c.name === "claudam_session")).toBeUndefined();
});

test("sends nothing without a password and six digits", async ({ page, api }) => {
  const seen = await api.use("login");
  await page.goto("/login");
  const send = page.getByRole("button", { name: "登录", exact: true });
  await expect(send).toBeDisabled();
  await page.getByLabel("密码", { exact: true }).fill(password());
  await page.getByLabel("一次性码", { exact: true }).fill("12a45");
  await expect(page.getByLabel("一次性码", { exact: true })).toHaveValue("1245");
  await expect(send).toBeDisabled();
  await page.getByLabel("一次性码", { exact: true }).press("Enter");
  await page.waitForTimeout(200);
  expect(seen.filter((r) => r.startsWith("POST "))).toEqual([]);
});
