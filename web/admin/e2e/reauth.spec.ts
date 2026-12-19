// Reauthentication (M12, 06 row 登录页; 11 §3.7): a third-tier operation
// refused with 403 ReauthRequired opens a box that asks only for the
// one-time code; a wrong code keeps it open, a right one sends the same
// request again and the page follows its result. 取消 gives it up.
import type { Page } from "@playwright/test";
import { expect, noInlineStyles, test } from "./support";

const HOST = "metal-test01";
const LABEL = "应用防火墙规则（带自动回退）";
const APPLY = `POST /api/v1/hosts/${HOST}/actions/firewall-apply`;
const tier3 = (page: Page) =>
  page
    .getByRole("main")
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: /^危险操作( \(|$)/ }) });
const reauthBox = (page: Page) => page.getByRole("form", { name: "重新验证" });

/** Opens the firewall box, types the host name and sends. */
async function applyFirewall(page: Page) {
  await tier3(page).getByRole("button", { name: `${LABEL}…`, exact: true }).click();
  const confirm = page.getByRole("form", { name: LABEL });
  await confirm.getByRole("textbox", { name: /确认/ }).fill(HOST);
  await confirm.getByRole("button", { name: LABEL, exact: true }).click();
  await expect(confirm).toHaveCount(0);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("ReauthRequired asks for the code; a wrong one stays, a right one sends the request again", async ({ page, api }) => {
  const seen = await api.use("reauth");
  await page.goto(`/hosts/${HOST}`);
  const first = page.waitForRequest((r) => r.method() === "POST" && new URL(r.url()).pathname.endsWith("/firewall-apply"));
  await applyFirewall(page);
  const body = (await first).postData();

  const box = reauthBox(page);
  await expect(box).toBeVisible();
  await expect(box.getByRole("textbox")).toHaveCount(1);
  const code = box.getByLabel("一次性码", { exact: true });
  await expect(code).toHaveAttribute("autocomplete", "one-time-code");
  await noInlineStyles(page);

  const wrong = page.waitForRequest((r) => new URL(r.url()).pathname === "/api/v1/session/reauth");
  await code.fill("111111");
  await box.getByRole("button", { name: "验证", exact: true }).click();
  expect(JSON.parse((await wrong).postData()!)).toEqual({ code: "111111" });
  await expect(box.getByRole("alert")).toHaveText("一次性码不对");
  await expect(box).toBeVisible();
  expect(seen.filter((r) => r === APPLY), "not sent again on a wrong code").toHaveLength(1);

  const again = page.waitForRequest((r) => r.method() === "POST" && new URL(r.url()).pathname.endsWith("/firewall-apply"));
  await code.fill("222222");
  await code.press("Enter");
  const resent = await again;
  expect(resent.postData()).toBe(body);
  await expect(box).toHaveCount(0);
  expect(seen.filter((r) => r === "POST /api/v1/session/reauth")).toHaveLength(2);
  expect(seen.filter((r) => r === APPLY)).toHaveLength(2);

  // The resent request's answer is followed as usual.
  const f = tier3(page).getByTestId("firewall-follow");
  await expect(f.getByTestId("follow-action")).toContainText("Succeeded", { timeout: 15_000 });
  await expect(tier3(page).getByTestId("op-outcome")).not.toContainText("ReauthRequired");
});

test("取消 gives the operation up and says why", async ({ page, api }) => {
  const seen = await api.use("reauth");
  await page.goto(`/hosts/${HOST}`);
  await applyFirewall(page);
  const box = reauthBox(page);
  await expect(box).toBeVisible();
  await box.getByRole("button", { name: "取消", exact: true }).click();
  await expect(box).toHaveCount(0);
  const out = tier3(page).getByTestId("op-outcome");
  await expect(out).toContainText("要在 5 分钟内输过一次性码");
  expect(seen.filter((r) => r === APPLY)).toHaveLength(1);
  expect(seen).not.toContain("POST /api/v1/session/reauth");
});

test("the host detail says when the firewall is only confirmed from the host itself", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/hosts/metal-test02");
  await expect(page.getByTestId("firewall-confirmed-by")).toContainText("本机确认");
  await page.goto("/hosts/metal-test01");
  await expect(page.getByRole("main")).toContainText("从外面确认");
  await expect(page.getByTestId("firewall-confirmed-by")).toHaveCount(0);
});
