// The second tier of operations (M9-07, 11 §6) against the fixtures: 06
// M9 rows 确认框 (the name typed, the consequences written out, nothing
// sent on a wrong name), 跟到结果 and 只读, and the root password.
import type { Locator, Page } from "@playwright/test";
import { expect, noInlineStyles, pick, test } from "./support";

const main = (page: Page) => page.getByRole("main");
const section = (page: Page, title: string) =>
  main(page)
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: new RegExp(`^${title}( \\(|$)`) }) });
const opener = (where: Locator, label: string) => where.getByRole("button", { name: `${label}…`, exact: true });
// The confirm box is a dialog over the page, outside main (M9-10).
const box = (page: Page, label: string) => page.getByRole("form", { name: label });

/** Opens the box, checks a wrong name sends nothing, then types the right one and sends. */
async function confirm(page: Page, seen: string[], label: string, name: string, before?: (b: Locator) => Promise<void>) {
  const b = box(page, label);
  await expect(b.getByRole("textbox", { name: /确认/ })).toHaveValue("");
  await before?.(b);
  const send = b.getByRole("button", { name: label, exact: true });
  await b.getByRole("textbox", { name: /确认/ }).fill(name.toUpperCase());
  await expect(send).toBeDisabled();
  const n = seen.length;
  await b.getByRole("textbox", { name: /确认/ }).press("Enter");
  await page.waitForTimeout(200);
  expect(seen.slice(n).filter((r) => !r.startsWith("GET ")), "nothing sent on a wrong name").toEqual([]);
  await b.getByRole("textbox", { name: /确认/ }).fill(name);
  await send.click();
  await expect(b).toHaveCount(0);
}

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("确认框: rebuild the gateway, typed id, followed to the generation", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  const s = section(page, "危险操作");
  await opener(s, "重建网关 VM").click();
  await expect(box(page, "重建网关 VM").getByTestId("consequences")).toContainText("网络中断几分钟");
  await confirm(page, seen, "重建网关 VM", "aB3xQ9");
  expect(seen).toContain("POST /api/v1/tenants/aB3xQ9/actions/rebuild-gateway");
  await expect(s.getByTestId("follow-generation")).toHaveText("agent 已采纳第 5 版", { timeout: 15_000 });
  await noInlineStyles(page);
});

test("确认框: reset the work VM sends the typed id as confirm", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await opener(section(page, "危险操作"), "重装工作 VM（清空数据）").click();
  await expect(box(page, "重装工作 VM（清空数据）").getByTestId("consequences")).toContainText("上面的数据全部清掉");
  await confirm(page, seen, "重装工作 VM（清空数据）", "aB3xQ9");
  expect(seen).toContain("POST /api/v1/tenants/aB3xQ9/actions/reset-work");
  await expect(section(page, "危险操作").getByTestId("follow-generation")).toBeVisible();
});

test("确认框: delete at once with grace 0, the new state shown", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await opener(section(page, "危险操作"), "删除这一组").click();
  await confirm(page, seen, "删除这一组", "aB3xQ9", async (b) => {
    const grace = b.getByRole("textbox", { name: /保留几小时/ });
    await grace.fill("x");
    await expect(b.getByText("保留期填 0 到 720 小时")).toBeVisible();
    await grace.fill("0");
    await expect(b.getByText("马上删", { exact: true })).toBeVisible();
  });
  expect(seen).toContain("DELETE /api/v1/tenants/aB3xQ9?confirm=aB3xQ9&grace=0");
  await expect(section(page, "危险操作").getByTestId("op-outcome")).toContainText("现在是 Deleting");
});

test("确认框: swap the proxy, picked from the Free ones", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  const s = section(page, "危险操作");
  const label = "换一个代理（出口 IP 会变）";
  await opener(s, label).click();
  const b = box(page, label);
  await expect(b.getByTestId("consequences")).toContainText("标为 Used，以后不能再分给任何组");
  await b.getByRole("combobox", { name: "换成哪个代理" }).click();
  await expect(page.getByRole("listbox").getByRole("option").nth(1)).toBeVisible();
  const options = await page.getByRole("listbox").getByRole("option").allTextContents();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  expect(options[0]).toContain("自动");
  expect(options.length).toBeGreaterThan(1);
  for (const o of options.slice(1)) expect(o).toMatch(/^#\d+ 203\.0\.113\.\d+:1080$/);
  await confirm(page, seen, label, "aB3xQ9");
  expect(seen).toContain("PATCH /api/v1/tenants/aB3xQ9");
  await expect(s.getByTestId("follow-generation")).toBeVisible();
});

test("确认框: revoke the key", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await opener(section(page, "危险操作"), "撤销租户公钥").click();
  await expect(box(page, "撤销租户公钥").getByTestId("consequences")).toContainText("会话立即断开");
  await confirm(page, seen, "撤销租户公钥", "aB3xQ9");
  expect(seen).toContain("DELETE /api/v1/tenants/aB3xQ9/access-key");
  await expect(section(page, "危险操作").getByTestId("op-outcome")).toContainText("已撤销");
});

test("确认框: the two other retries say what they do and follow the action", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  const s = section(page, "危险操作");
  await opener(s, "恢复自动纠正").click();
  await expect(box(page, "恢复自动纠正").getByTestId("consequences")).toContainText("先查清是什么在改它");
  await confirm(page, seen, "恢复自动纠正", "aB3xQ9");
  await expect(s.getByTestId("follow-action")).toContainText("act-0001");
  await opener(s, "放行被额度挡住的删除").click();
  await expect(box(page, "放行被额度挡住的删除").getByTestId("consequences")).toContainText("挡住的 VM 会真的删掉");
  await confirm(page, seen, "放行被额度挡住的删除", "aB3xQ9");
  expect(seen.filter((r) => r === "POST /api/v1/tenants/aB3xQ9/actions/retry")).toHaveLength(2);
});

test("the root password: shown after the id is typed, stored nowhere, hidden on request", async ({ page, api, baseURL }) => {
  await api.use("followUp");
  // Made up here; no fixture holds a password.
  const plain = "made-up-for-this-test";
  await page.route(`${new URL(baseURL!).origin}/api/v1/tenants/aB3xQ9/credentials?confirm=aB3xQ9`, (route) =>
    route.fulfill({ status: 200, headers: { "Cache-Control": "no-store", "Content-Type": "application/json" }, body: JSON.stringify({ id: "aB3xQ9", user: "root", password: plain }) }),
  );
  await page.goto("/tenants/aB3xQ9");
  const label = "显示工作 VM 的 root 密码";
  await main(page).getByRole("button", { name: `${label}…` }).click();
  const b = box(page, label);
  await b.getByRole("textbox").fill("ab3xq9");
  await expect(b.getByRole("button", { name: label, exact: true })).toBeDisabled();
  await b.getByRole("textbox").fill("aB3xQ9");
  await b.getByRole("button", { name: label, exact: true }).click();
  await expect(page.getByTestId("root-password")).toHaveText(plain);
  await expect(main(page).getByText(/\d+ 秒后隐藏/)).toBeVisible();
  const stored = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, document.cookie]));
  expect(stored).not.toContain(plain);
  await main(page).getByRole("button", { name: "隐藏" }).click();
  await expect(page.getByTestId("root-password")).toHaveCount(0);
  expect(await page.content()).not.toContain(plain);
});

test("the login private key: shown after the id is typed, copied, stored nowhere, hidden on request", async ({ page, api, baseURL, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await api.use("followUp");
  // Made up here: no fixture holds anything that looks like a key.
  const placeholder = "placeholder-not-a-key-line-1\nplaceholder-not-a-key-line-2";
  await page.route(`${new URL(baseURL!).origin}/api/v1/tenants/aB3xQ9/credentials/access-key?confirm=aB3xQ9`, (route) =>
    route.fulfill({
      status: 200,
      headers: { "Cache-Control": "no-store", "Content-Type": "application/json" },
      body: JSON.stringify({ id: "aB3xQ9", fingerprint: "SHA256:exampleExampleExampleExampleExample0000000", fileName: "claudam-aB3xQ9", privateKey: placeholder }),
    }),
  );
  await page.goto("/tenants/aB3xQ9");
  const label = "显示登录私钥";
  // In 接入 with the key it belongs to (11 §5), not in 危险操作.
  for (const name of [`${label}…`, "重新生成登录密钥…", "删掉存着的登录私钥…"]) {
    await expect(section(page, "接入").getByRole("button", { name, exact: true })).toBeVisible();
    await expect(section(page, "危险操作").getByRole("button", { name, exact: true })).toHaveCount(0);
  }
  await section(page, "接入").getByRole("button", { name: `${label}…` }).click();
  const b = box(page, label);
  await expect(b.getByTestId("consequences")).toContainText("剪贴板");
  await b.getByRole("textbox").fill("ab3xq9");
  await expect(b.getByRole("button", { name: label, exact: true })).toBeDisabled();
  await b.getByRole("textbox").fill("aB3xQ9");
  await b.getByRole("button", { name: label, exact: true }).click();
  await expect(page.getByTestId("login-key")).toHaveText(placeholder);
  await expect(main(page).getByText("~/.ssh/claudam-aB3xQ9")).toBeVisible();
  await main(page).getByRole("button", { name: "复制私钥" }).click();
  await expect(main(page).getByText("已复制")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(placeholder);
  const stored = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, document.cookie]));
  expect(stored).not.toContain("placeholder-not-a-key");
  await page.getByTestId("login-key").locator("xpath=../..").getByRole("button", { name: "隐藏" }).click();
  await expect(page.getByTestId("login-key")).toHaveCount(0);
  expect(await page.content()).not.toContain("placeholder-not-a-key");
});

test("the login key: the text for the tenant has no private key; regenerate and drop ask for the id", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await expect(main(page).getByText("这段内容里没有私钥")).toBeVisible();
  await main(page).getByText("看内容（用户名区分大小写，照原样发）").click();
  const text = (await page.getByTestId("tenant-message").textContent()) ?? "";
  expect(text).toContain("ssh -i ~/.ssh/claudam-aB3xQ9 -p");
  expect(text).not.toMatch(/PRIVATE KEY/);
  await opener(main(page), "重新生成登录密钥").click();
  await expect(box(page, "重新生成登录密钥").getByTestId("consequences")).toContainText("登不进新连接");
  await confirm(page, seen, "重新生成登录密钥", "aB3xQ9");
  expect(seen).toContain("POST /api/v1/tenants/aB3xQ9/actions/generate-access-key");
  await expect(section(page, "接入").getByTestId("op-outcome").filter({ hasText: "SHA256:regeneratedExample" })).toBeVisible();
  await opener(main(page), "删掉存着的登录私钥").click();
  await confirm(page, seen, "删掉存着的登录私钥", "aB3xQ9");
  expect(seen).toContain("DELETE /api/v1/tenants/aB3xQ9/credentials/access-key?confirm=aB3xQ9");
  await expect(section(page, "接入").getByTestId("op-outcome").filter({ hasText: "已删掉存着的登录私钥" })).toBeVisible();
});

test("the login key: nothing to show once the private key is dropped", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/tenants/dG7kLm");
  await expect(main(page).getByRole("button", { name: "显示登录私钥…" })).toBeDisabled();
  await expect(main(page).getByText("控制面没存着这一组的登录私钥")).toBeVisible();
  await expect(section(page, "接入")).toContainText("平台生成，私钥已删");
});

test("确认框: allow-bulk-delete needs the count and minutes, then follows the action", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/hosts/metal-test01");
  const label = "临时放宽删除额度";
  await opener(main(page), label).click();
  await confirm(page, seen, label, "metal-test01", async (b) => {
    await b.getByRole("textbox", { name: /确认/ }).fill("metal-test01");
    await expect(b.getByText("删除次数填 1 到 240")).toBeVisible();
    await expect(b.getByRole("button", { name: label, exact: true })).toBeDisabled();
    await b.getByRole("textbox", { name: "删除次数" }).fill("5");
    await b.getByRole("textbox", { name: "有效期（分钟）" }).fill("30");
  });
  expect(seen).toContain("POST /api/v1/hosts/metal-test01/actions/allow-bulk-delete");
  await expect(page.getByTestId("follow-action")).toContainText("act-0001");
});

test("确认框: the access point's settings, rebuild and delete ask for the host name", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/hosts/metal-test01/access-point");
  await opener(main(page), "改接入点设置").click();
  let b = box(page, "改接入点设置");
  await expect(b.getByText("没改任何一项")).toBeVisible();
  await expect(b.getByRole("textbox", { name: /basePort/ })).toHaveValue("20000");
  await b.getByRole("textbox", { name: /basePort/ }).fill("21000");
  await expect(b.getByTestId("consequences")).toContainText("所有组的端口都变");
  await confirm(page, seen, "改接入点设置", "metal-test01");
  expect(seen).toContain("PATCH /api/v1/hosts/metal-test01/access-point");
  await expect(page.getByTestId("follow-generation")).toContainText("第 4 版");

  await opener(main(page), "重建接入点").click();
  await expect(box(page, "重建接入点").getByTestId("consequences")).toContainText("所有组的会话全断");
  await confirm(page, seen, "重建接入点", "metal-test01");
  expect(seen).toContain("POST /api/v1/hosts/metal-test01/access-point/actions/rebuild");

  await opener(main(page), "删除接入点").click();
  b = box(page, "删除接入点");
  await expect(b.getByText(/输入宿主机名\s*metal-test01/)).toBeVisible();
  await confirm(page, seen, "删除接入点", "metal-test01");
  expect(seen).toContain("DELETE /api/v1/hosts/metal-test01/access-point?confirm=metal-test01");
});

test("a host without an access point: greyed while its writes are stopped", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/hosts/metal-test02/access-point");
  await expect(main(page).getByText("这台宿主机没有接入点")).toBeVisible();
  // metal-test02 is write-blocked in this scenario: greyed with why.
  await expect(opener(main(page), "设置接入点")).toBeDisabled();
  await expect(page.getByTestId("gate").first()).toContainText("宿主机 metal-test02 现在不接受改动");
});

test("确认框: set up an access point: the template is needed, the rest left to the defaults", async ({ page, api, baseURL }) => {
  const seen = await api.use("createAccessPoint");
  const bodies: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "PATCH" && r.url() === `${new URL(baseURL!).origin}/api/v1/hosts/metal-test02/access-point`) bodies.push(r.postData() ?? "");
  });
  await page.goto("/hosts/metal-test02/access-point");
  await opener(main(page), "设置接入点").click();
  const b = box(page, "设置接入点");
  await expect(b.getByText("要选一个 Access 模板")).toBeVisible();
  await expect(b.getByRole("textbox", { name: /basePort/ })).toHaveValue("");
  await confirm(page, seen, "设置接入点", "metal-test02", async (bx) => {
    await pick(bx.getByRole("combobox", { name: "接入点模板" }), /^ap-2027-01/);
    await expect(bx.getByText("要选一个 Access 模板")).toHaveCount(0);
  });
  expect(bodies).toEqual([JSON.stringify({ template: "ap-2027-01" })]);
  await expect(page.getByTestId("op-outcome")).toContainText("已设置 ap-1");
});

test("a host that does not exist is not offered an access point", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/hosts/no-such-host/access-point");
  await expect(main(page).getByText("没有这台宿主机")).toBeVisible();
  await expect(opener(main(page), "设置接入点")).toHaveCount(0);
});

test("确认框: a template in use or default cannot be deleted; a free one can", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/templates");
  const item = (name: string) => section(page, "metal-test01").locator("li").filter({ has: page.getByText(name, { exact: true }) });
  await expect(opener(item("gw-2026-12"), "删除模板")).toBeDisabled();
  await expect(item("gw-2026-12").getByText("30 组用着，不能删")).toBeVisible();
  await expect(item("ap-2026-12").getByText("接入点 ap-1 用着，不能删")).toBeVisible();
  await opener(item("work-2027-01"), "删除模板").click();
  await expect(box(page, "删除模板").getByText(/输入模板名\s*work-2027-01/)).toBeVisible();
  await confirm(page, seen, "删除模板", "work-2027-01");
  expect(seen).toContain("DELETE /api/v1/templates/work-2027-01?host=metal-test01");
  await expect(item("work-2027-01").getByTestId("follow-generation")).toBeVisible();
});

// AWS's documented example key pair; no fixture holds a secret.
const KEY_ID = "AKIAIOSFODNN7EXAMPLE";
const SECRET = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY";

test("备份上传: configured on the page, tested, saved after typing backup-remote and the one-time code; the secret kept nowhere", async ({ page, api }) => {
  const seen = await api.use("backupRemoteOff");
  await page.goto("/system");
  const s = section(page, "备份上传");
  await expect(s).toContainText("没配置：备份只在宿主机上");
  await opener(s, "配置").click();
  const b = box(page, "配置备份上传");
  await expect(b.getByLabel("区域", { exact: true })).toHaveValue("us-east-1");
  await expect(b.getByLabel("前缀", { exact: true })).toHaveValue("claudam/");
  const secret = b.getByLabel("秘密访问密钥", { exact: true });
  await expect(secret).toHaveAttribute("type", "password");
  await expect(secret).toHaveAttribute("autocomplete", "new-password");
  await b.getByLabel("地址", { exact: true }).fill("https://minio.example.com:9000/bucket");
  await expect(b).toContainText("要以 https:// 或 http:// 开头");
  await expect(b.getByRole("button", { name: "测试连接", exact: true })).toBeDisabled();
  await b.getByLabel("地址", { exact: true }).fill("https://minio.example.com:9000");
  await b.getByLabel("存储桶", { exact: true }).fill("claudam-backups");
  await b.getByRole("checkbox").click();
  await b.getByLabel("访问密钥 ID", { exact: true }).fill(KEY_ID);
  await secret.fill(SECRET);

  await b.getByRole("button", { name: "测试连接", exact: true }).click();
  await expect(b.getByTestId("remote-answer")).toContainText("403 AccessDenied");
  await expect(b.getByTestId("remote-answer")).toContainText("没保存，可以改了再试");
  const test = page.waitForRequest((r) => r.method() === "POST" && new URL(r.url()).pathname === "/api/v1/system/backup-remote/test");
  await b.getByRole("button", { name: "测试连接", exact: true }).click();
  expect((await test).postDataJSON()).toMatchObject({ endpoint: "https://minio.example.com:9000", pathStyle: true, secretAccessKey: SECRET });
  await expect(b.getByTestId("remote-answer")).toHaveText("连接正常：写入并读回了 claudam/claudam-connection-test");
  await expect(secret).toHaveValue(SECRET);

  const save = b.getByRole("button", { name: "保存", exact: true });
  await expect(save).toBeDisabled();
  await b.getByRole("textbox", { name: /确认/ }).fill("backup-remote");
  await save.click();
  const reauth = page.getByRole("form", { name: "重新验证" });
  await expect(reauth).toBeVisible();
  // Under the code box the form is out of the accessibility tree: by CSS.
  await expect(page.locator('form[aria-label="配置备份上传"] input[type="password"]')).toHaveValue("");
  await reauth.getByLabel("一次性码", { exact: true }).fill("123456");
  await reauth.getByLabel("一次性码", { exact: true }).press("Enter");
  await expect(s.getByTestId("op-outcome")).toContainText("已保存，正在后台上传最新一份");
  await expect(b).toHaveCount(0);
  expect(seen.filter((r) => r === "PUT /api/v1/system/backup-remote")).toHaveLength(2);

  const stored = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, document.cookie, location.href]));
  expect(stored).not.toContain(SECRET);
  expect(await page.content()).not.toContain(SECRET);
  await noInlineStyles(page);
});

test("备份上传: a change keeps the secret when left empty; a refusal shows under its field", async ({ page, api }) => {
  await api.use("refused");
  await page.goto("/system");
  const s = section(page, "备份上传");
  await opener(s, "修改").click();
  const b = box(page, "修改备份上传");
  await expect(b.getByLabel("地址", { exact: true })).toHaveValue("https://s3.example.com");
  await expect(b.getByLabel("秘密访问密钥", { exact: true })).toHaveValue("");
  await expect(b.getByLabel("秘密访问密钥", { exact: true })).toHaveAttribute("placeholder", "留空：沿用原来的");
  await b.getByLabel("存储桶", { exact: true }).fill("Claudam_Backups");
  await b.getByRole("textbox", { name: /确认/ }).fill("backup-remote");
  const put = page.waitForRequest((r) => r.method() === "PUT" && new URL(r.url()).pathname === "/api/v1/system/backup-remote");
  await b.getByRole("button", { name: "保存", exact: true }).click();
  expect((await put).postDataJSON()).not.toHaveProperty("secretAccessKey");
  await expect(b).toContainText("被拒：bucket: Bucket name contains invalid characters");
  await b.getByRole("button", { name: "取消", exact: true }).click();
  await expect(b).toHaveCount(0);
  // Opened again: the form starts over from what is stored.
  await opener(s, "修改").click();
  await expect(b.getByLabel("存储桶", { exact: true })).toHaveValue("claudam-backups");
});

test("备份上传: turning off asks for backup-remote and leaves the bucket alone", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/system");
  const s = section(page, "备份上传");
  await opener(s, "关掉上传").click();
  await expect(box(page, "关掉上传").getByTestId("consequences")).toContainText("之后备份只在宿主机上，桶里已有的不动");
  await confirm(page, seen, "关掉上传", "backup-remote");
  expect(seen).toContain("DELETE /api/v1/system/backup-remote?confirm=backup-remote");
  await expect(s.getByTestId("op-outcome")).toContainText("已关掉上传");
});

test("只读: every second-tier button is greyed", async ({ page, api }) => {
  await api.use("readOnly");
  await page.goto("/tenants/aB3xQ9");
  for (const l of ["重建网关 VM", "重装工作 VM（清空数据）", "删除这一组", "换一个代理（出口 IP 会变）", "撤销租户公钥", "重新生成登录密钥", "删掉存着的登录私钥", "改服务端口"])
    await expect(opener(main(page), l)).toBeDisabled();
  // A GET: read-only does not stop it.
  await expect(main(page).getByRole("button", { name: "显示工作 VM 的 root 密码…" })).toBeEnabled();
  await expect(main(page).getByRole("button", { name: "显示登录私钥…" })).toBeEnabled();
  await page.goto("/hosts/metal-test01/access-point");
  await expect(opener(main(page), "删除接入点")).toBeDisabled();
  await page.goto("/system");
  for (const l of ["修改", "关掉上传"]) await expect(opener(section(page, "备份上传"), l)).toBeDisabled();
  await expect(section(page, "备份上传").getByTestId("gate")).toContainText("控制面只读");
});

test("refused: a tier not open to sessions says so", async ({ page, api }) => {
  await api.use("refused");
  await page.goto("/tenants/aB3xQ9");
  await opener(main(page), "重建网关 VM").click();
  const b = box(page, "重建网关 VM");
  await b.getByRole("textbox", { name: /确认/ }).fill("aB3xQ9");
  await b.getByRole("button", { name: "重建网关 VM", exact: true }).click();
  const out = section(page, "危险操作").getByTestId("op-outcome");
  await expect(out).toContainText("这一档操作还没对会话开放");
});
