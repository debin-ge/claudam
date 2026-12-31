// The whole way with the real pages of both sites (06 M14 "整条路"):
// somebody registers, buys, gets an environment and its login
// key, makes a key for its Meridian, cannot leave while it is there, and
// leaves once it is gone.
import { createHash, generateKeyPairSync } from "node:crypto";
import { expect, test, type Page } from "@playwright/test";
import { address, lab, PORTAL, register, thePassword } from "./lab";
import { main, operator, section } from "./operator";

const theAdmin = operator();

test("from registering to leaving", async ({ page, browser }) => {
  test.setTimeout(300_000);
  const admin = theAdmin();
  const email = address("someone");
  await register(page, email);
  await page.getByRole("link", { name: "选购环境" }).click();
  await page.getByRole("link", { name: "购买 1 个月" }).click();
  await page.getByRole("button", { name: "提交订单并支付" }).click();
  await page.getByRole("button", { name: "模拟支付成功" }).click();
  const made = page.getByRole("link", { name: /查看环境 / });
  await expect(made).toBeVisible();
  const id = (await made.innerText()).split(" ")[1]!;
  const order = page.url().split("/").pop()!;
  // A second signed-in account cannot see or operate on this order,
  // even with its exact number. Use its own browser session.
  const other = await browser.newPage({ baseURL: PORTAL, ignoreHTTPSErrors: true });
  try {
    await register(other, address("another"));
    const statuses = await other.evaluate(async (order) => {
      const path = "/api/user/v1/orders/" + order;
      const read = await fetch(path);
      const cancel = await fetch(path + "/cancel", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
      return [read.status, cancel.status];
    }, order);
    expect(statuses).toEqual([404, 404]);
  } finally {
    await other.close();
  }
  expect(await lab.mail(email, "付款成功")).toContain(order);
  await admin.goto("/orders");
  await expect(main(admin).getByText(order)).toBeVisible();
  await made.click();
  await expect(page.getByText("正在准备这台机器")).toBeVisible();
  await lab.deliver(id);
  await expect(page.getByRole("heading", { name: id })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("ssh -i").first()).toBeVisible();
  await expect(main(page)).toContainText("nodejs、AI服务");
  const ready = await lab.mail(email, "准备好了");
  expect(ready).toContain(id);
  expect(ready).not.toContain("ssh");

  // The key: shown, then replaced with one of the user's own.
  const key = page.getByRole("region", { name: "登录密钥" });
  await key.getByRole("button", { name: "看私钥" }).click();
  const box = page.getByRole("alertdialog", { name: "登录密钥（私钥）" });
  await expect(box).toContainText("BEGIN OPENSSH PRIVATE KEY");
  await page.keyboard.press("Escape");
  await expect(box).toHaveCount(0);
  const own = publicKey();
  await key.getByRole("button", { name: "填公钥" }).click();
  await page.getByRole("textbox", { name: "公钥" }).fill(`${own.line} my laptop`);
  await page.getByRole("button", { name: "换成这把" }).click();
  await expect(key).toContainText(own.fingerprint);
  await expect(key.getByRole("button", { name: "看私钥" })).toHaveCount(0);

  await page.getByRole("link", { name: "续费", exact: true }).click();
  await page.getByRole("link", { name: "续费 1 个月" }).click();
  await page.getByRole("button", { name: "提交订单并支付" }).click();
  await page.getByRole("button", { name: "模拟支付成功" }).click();
  await expect(page.getByText("已生效", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "查看环境 " + id })).toBeVisible();
  await meridian(page, admin, id);

  // Not while there is an environment.
  await page.goto("/account");
  await expect(page.getByRole("button", { name: "注销", exact: true })).toBeDisabled();

  // The operator deletes it: first with time to change one's mind, then at once.
  await admin.goto(`/tenants/${id}`);
  await expect(section(admin, "归属").getByRole("link", { name: email })).toBeVisible();
  await deleteTenant(admin, id, "1");
  await page.goto("/environments");
  await expect(page.getByText("会删除这个环境")).toBeVisible();
  await deleteTenant(admin, id, "0");
  await lab.gone(id);
  await page.goto("/environments");
  await expect(page.getByRole("heading", { name: "我的环境" })).toBeVisible();

  await page.goto("/account");
  await page.getByRole("button", { name: "注销", exact: true }).click();
  await page.getByRole("alertdialog").getByRole("textbox").fill(email);
  await page.getByRole("button", { name: "注销账号" }).click();
  await expect(page).toHaveURL(/\/login$/);
  await page.getByLabel("邮箱").fill(email);
  await page.getByLabel("密码").fill(await thePassword());
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("邮箱或密码不对。")).toBeVisible();
  await admin.goto("/users");
  await expect(main(admin).getByRole("heading", { level: 1 })).toBeVisible();
  await expect(main(admin).getByText(email)).toHaveCount(0);
});

/** The environment came with its Meridian's port open (08 §5.25); the user makes a key for it, which the entrance knows (docs/13). */
async function meridian(page: Page, admin: Page, id: string) {
  await page.goto("/api-keys");
  await expect(page).toHaveURL(new RegExp(`/api-keys\\?env=${id}$`));
  await expect(page.getByText("能用", { exact: true })).toBeVisible();
  const address = await page.getByText(new RegExp(`^https://${id.toLowerCase()}2\\d{4}\\.claudam\\.example$`)).innerText();
  const port = address.slice(`https://${id}`.length, -".claudam.example".length);
  await expect(page.locator("body")).not.toContainText(/meridian/i);
  expect(await lab.entrance(id, port, ""), "open, and nobody has a key").toBe(401);

  await admin.goto(`/tenants/${id}`);
  const services = section(admin, "服务");
  const opened = services.getByTestId(`service-${port}`);

  // Made, then changed: the entrance follows at once.
  const main = page.getByRole("main");
  const value = page.getByRole("alertdialog", { name: "笔记本" });
  await main.getByRole("button", { name: "创建" }).click();
  await page.getByLabel("名称").fill("笔记本");
  await page.getByRole("alertdialog", { name: "创建 API 密钥" }).getByRole("button", { name: "创建" }).click();
  const first = await value.locator("code").innerText();
  expect(await lab.entrance(id, port, first)).toBe(200);
  expect(await lab.entrance(id, port, `${first}A`)).toBe(401);
  await value.getByRole("button", { name: "关上" }).click();
  const row = main.getByRole("listitem").filter({ hasText: "笔记本" });
  await row.getByRole("button", { name: "轮换" }).click();
  await page.getByRole("alertdialog", { name: "轮换 API 密钥" }).getByRole("button", { name: "轮换" }).click();
  const second = await value.locator("code").innerText();
  expect(second).not.toBe(first);
  expect(await lab.entrance(id, port, first)).toBe(401);
  expect(await lab.entrance(id, port, second)).toBe(200);
  await value.getByRole("button", { name: "关上" }).click();

  // Stopped by the operator, who sees how many keys there are and nothing else of them.
  await admin.reload();
  await expect(opened).toContainText("Meridian：平台核对密钥 · 1 把");
  await expect(services).not.toContainText("笔记本");
  const freeze = async (label: string) => {
    await services.getByRole("button", { name: `${label}…` }).click();
    const form = admin.getByRole("form", { name: label });
    await form.getByRole("textbox", { name: /确认/ }).fill(id);
    await form.getByRole("button", { name: label, exact: true }).click();
    await expect(form).toHaveCount(0);
  };
  await freeze("停掉 Meridian 入口");
  await expect(opened).toContainText("入口停掉了");
  expect(await lab.entrance(id, port, second)).toBe(404);
  await page.goto("/api-keys");
  await expect(main.getByText("暂时停着")).toBeVisible();
  await expect(row.getByRole("button", { name: "轮换" })).toBeDisabled();
  // A paid renewal must not undo a separate administrative freeze.
  await lab.expire(id);
  await page.goto("/environments");
  await expect(page.getByRole("region", { name: "服务期限" })).toContainText("已暂停");
  await expect(main.getByText("ssh -i")).toHaveCount(0);
  await page.getByRole("link", { name: "续费", exact: true }).click();
  await page.getByRole("link", { name: "续费 1 个月" }).click();
  await page.getByRole("button", { name: "提交订单并支付" }).click();
  await page.getByRole("button", { name: "模拟支付成功" }).click();
  await expect(main.getByText("恢复中", { exact: true })).toBeVisible();
  await lab.resume(id);
  await expect(main.getByText("已生效", { exact: true })).toBeVisible();
  expect(await lab.entrance(id, port, second)).toBe(404);
  await page.goto("/api-keys");
  await expect(main.getByText("暂时停着")).toBeVisible();
  await admin.reload();
  await freeze("恢复 Meridian 入口");
  await expect(opened).toContainText("已生效");
  expect(await lab.entrance(id, port, second)).toBe(200);

  await row.getByRole("button", { name: "删除" }).click();
  await page.getByRole("alertdialog", { name: "删除 API 密钥" }).getByRole("button", { name: "删除" }).click();
  await expect(main.getByText("一把都没有")).toBeVisible();
  expect(await lab.entrance(id, port, second)).toBe(401);
  await page.goto("/activity");
  await expect(main).toContainText("轮换 API 密钥");
}

async function deleteTenant(admin: Page, id: string, hours: string) {
  await section(admin, "危险操作").getByRole("button", { name: "删除这一组…" }).click();
  const box = admin.getByRole("form", { name: "删除这一组" });
  await box.getByLabel("保留几小时").fill(hours);
  await box.getByRole("textbox", { name: /确认/ }).fill(id);
  await box.getByRole("button", { name: "删除这一组", exact: true }).click();
  await expect(box).toHaveCount(0);
}

/** A new Ed25519 key as in an authorized_keys file. */
function publicKey() {
  const raw = generateKeyPairSync("ed25519").publicKey.export({ type: "spki", format: "der" }).subarray(-32);
  const field = (b: Buffer) => Buffer.concat([Buffer.from([0, 0, 0, b.length]), b]);
  const blob = Buffer.concat([field(Buffer.from("ssh-ed25519")), field(raw)]);
  return {
    line: `ssh-ed25519 ${blob.toString("base64")}`,
    fingerprint: `SHA256:${createHash("sha256").update(blob).digest("base64").replace(/=+$/, "")}`,
  };
}
