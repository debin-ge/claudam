// The operator sets the portal up in the web admin (09 §16, 11 §5).
import { expect, test } from "@playwright/test";
import { address, lab } from "./lab";
import { operator, section } from "./operator";

const theAdmin = operator();

test("the operator sets up mail and Google, and opens registration", async ({ page }) => {
  const admin = theAdmin();
  await page.goto("/register");
  await expect(page.getByText("现在不接受新注册")).toBeVisible();

  await admin.goto("/system");
  const s = section(admin, "用户端");
  await s.getByRole("button", { name: "配置邮件…" }).click();
  const mail = admin.getByRole("form", { name: "配置邮件" });
  const smtp = await lab.smtp();
  await mail.getByLabel("服务器").fill(smtp.host);
  await mail.getByRole("combobox", { name: "加密" }).click();
  await admin.getByRole("option", { name: /STARTTLS/ }).click();
  await mail.getByLabel("端口").fill(String(smtp.port));
  await mail.getByLabel("用户名").fill(smtp.username);
  await mail.getByLabel("密码", { exact: true }).fill(smtp.password);
  await mail.getByLabel("发件地址").fill(address("no-reply"));
  await mail.getByLabel("发一封测试邮件到").fill(address("operator"));
  await mail.getByRole("button", { name: "发测试邮件" }).click();
  await expect(mail.getByTestId("mail-test")).toContainText("发出去了");
  expect(await lab.mail(address("operator"), "测试邮件")).toContain("这组发信设置能用");
  await mail.getByRole("button", { name: "保存", exact: true }).click();
  await expect(mail).toHaveCount(0);

  await s.getByRole("button", { name: "配置 Google 登录…" }).click();
  const google = admin.getByRole("form", { name: "配置 Google 登录" });
  const client = await lab.google();
  await google.getByLabel("客户端标识").fill(client.clientId);
  await google.getByLabel("客户端密钥").fill(client.clientSecret);
  await google.getByRole("button", { name: "保存", exact: true }).click();
  await expect(google).toHaveCount(0);

  await s.getByRole("button", { name: "打开注册" }).click();
  await expect(s.getByText(/^开着\s*任何人都能注册$/)).toBeVisible();
  await page.goto("/register");
  await expect(page.getByLabel("邮箱")).toBeVisible();
  await expect(page.getByRole("button", { name: /Google/ })).toBeVisible();
});
