// The operator at the web admin, logged in once per file.
import { expect, test, type BrowserContext, type Page } from "@playwright/test";
import { ADMIN, lab } from "./lab";

export const main = (page: Page) => page.getByRole("main");
export const section = (page: Page, title: string) =>
  main(page)
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: title, exact: true }) });

/** Logs in before the file's tests; page() is the web admin. */
export function operator(): () => Page {
  let context: BrowserContext;
  let admin: Page;
  test.beforeAll(async ({ browser }) => {
    context = await browser.newContext({ baseURL: ADMIN });
    admin = await context.newPage();
    const { password, code } = await lab.operator();
    await admin.goto("/login");
    await admin.getByLabel("密码", { exact: true }).fill(password);
    await admin.getByLabel("一次性码", { exact: true }).fill(code);
    await admin.getByRole("button", { name: "登录", exact: true }).click();
    await expect(admin.getByRole("navigation", { name: "导航" })).toBeVisible();
  });
  test.afterAll(async () => {
    await context.close();
  });
  return () => admin;
}
