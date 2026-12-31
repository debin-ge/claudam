// The real pages, as they are in the web image, against fixed answers
// (12 §8.3, §10): what they ask for, what they say, and where they go.
import { TERMS_VERSION } from "../src/lib/terms";
import { announcements, catalog, meridian, privateKey, order, secondEnvironment } from "../preview/data";
import type { ApiKey, Environment, Order } from "../src/api/types";
import { environment, expect, looksRight, refuse, test } from "./backend";

const queued: Environment = {
  ...environment,
  state: "Queued",
  power: null,
  egressIP: null,
  deliveredAt: null,
  services: [],
  access: { state: "Preparing", login: null, knownHosts: null, keySource: "generated", keyFingerprint: null, privateKeyStored: false },
};
test("a visitor reads the home page and the terms, with or without the API", async ({ page, api }) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1 })).toContainText("适合运行 Claude Code");
  await looksRight(page);
  api.down = true;
  for (const [path, title] of [
    ["/terms", "使用条款"],
    ["/privacy", "隐私政策"],
  ] as const) {
    await page.goto(path);
    await expect(page.getByRole("heading", { name: title, level: 1 })).toBeVisible();
    await expect(page.getByText("这是草稿")).toHaveCount(TERMS_VERSION.startsWith("draft-") ? 1 : 0);
    await looksRight(page);
  }
  await page.goto("/");
  await expect(page.getByText("连不上服务器")).toBeVisible({ timeout: 15_000 });
  api.down = false;
  await page.getByRole("button", { name: "重试" }).click();
  await expect(page.getByRole("main").getByRole("link", { name: "注册账号" })).toBeVisible();
});

test("what is not set up is not shown", async ({ page, api }) => {
  api.options = { ...api.options, emailEnabled: false };
  await page.goto("/login");
  await expect(page.getByRole("button", { name: /Google/ })).toBeVisible();
  await expect(page.getByRole("link", { name: "忘了密码？" })).toHaveCount(0);
  await page.goto("/register");
  await expect(page.getByLabel("邮箱")).toHaveCount(0);

  api.options = { ...api.options, emailEnabled: true, googleEnabled: false };
  await page.goto("/register");
  await expect(page.getByLabel("邮箱")).toBeVisible();
  await expect(page.getByRole("button", { name: /Google/ })).toHaveCount(0);

  api.options = { ...api.options, registrationOpen: false };
  await page.goto("/register");
  await expect(page.getByText("现在不接受新注册")).toBeVisible();
  await expect(page.getByLabel("邮箱")).toHaveCount(0);

  api.options = { ...api.options, pilotEnabled: true };
  await page.goto("/register");
  await expect(page.getByText("仅限测试账号")).toBeVisible();
  await expect(page.getByLabel("邮箱")).toBeVisible();
  await page.goto("/");
  await expect(page.getByText("仅限测试账号")).toBeVisible();
});

test("registering by mail, and the link leaves the address bar", async ({ page, api }) => {
  api.on("POST /registrations", () => ({ status: 202 }));
  await page.goto("/register");
  await page.getByLabel("邮箱").fill("new@example.com");
  const send = page.getByRole("button", { name: "发链接给我" });
  await expect(send).toBeDisabled();
  await page.getByRole("checkbox").click();
  await send.click();
  await expect(page.getByText("去邮箱里看一下")).toBeVisible();
  await looksRight(page);
  expect(api.changes).toEqual([`POST /registrations {"email":"new@example.com","termsVersion":"${TERMS_VERSION}"}`]);
  // The page starts afresh from its own link.
  await page.getByRole("link", { name: "换一个地址再试" }).click();
  await expect(page.getByLabel("邮箱")).toHaveValue("");

  const token = "rt_sampleSampleSample";
  api.on("POST /registrations/complete", () => ({ status: 201, body: { user: api.login({ email: "new@example.com", googleLinked: false }) } }));
  await page.goto(`/register/complete#${token}`);
  await expect(page).toHaveURL(/\/register\/complete$/);
  await page.getByLabel("密码").fill("short");
  await expect(page.getByText("还差 7 个字符")).toBeVisible();
  await expect(page.getByRole("button", { name: "建账号并登录" })).toBeDisabled();
  await page.getByLabel("密码").fill("a long enough password");
  await page.getByRole("button", { name: "建账号并登录" }).click();
  await expect(page.getByRole("heading", { name: "我的环境" })).toBeVisible();
  expect(api.changes.at(-1)).toBe(`POST /registrations/complete {"token":"${token}","password":"a long enough password"}`);
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state, location.href]))).not.toContain(token);
});

test("a used or broken link says so", async ({ page, api }) => {
  await page.goto("/register/complete");
  await expect(page.getByText("链接没有复制全")).toBeVisible();
  await expect(page.getByLabel("密码")).toHaveCount(0);
  api.on("POST /password-resets/complete", () => refuse(400, "SchemaInvalidValue", { field: "token" }));
  await page.goto("/reset#old");
  await page.getByLabel("密码").fill("a long enough password");
  await page.getByRole("button", { name: "保存，去登录" }).click();
  await expect(page.getByText("这个链接用过了、过期了，或者没有复制全")).toBeVisible();
  // Another link in the same tab counts, not the old one.
  api.on("POST /password-resets/complete", () => ({}));
  await page.evaluate(() => {
    location.hash = "#new";
  });
  await expect(page.getByText("这个链接用过了")).toHaveCount(0);
  await page.getByLabel("密码").fill("a long enough password");
  await page.getByRole("button", { name: "保存，去登录" }).click();
  await expect(page).toHaveURL(/\/login$/);
  await expect(page.getByText("新密码设好了，用它登录")).toBeVisible();
  expect(api.changes.at(-1)).toContain('"token":"new"');
});

test("logging in, and back to the page that wanted it", async ({ page, api }) => {
  await page.goto("/activity");
  await expect(page).toHaveURL(/\/login$/);
  await page.getByLabel("邮箱").fill("alex@example.com");
  await page.getByLabel("密码").fill("wrong");
  api.on("POST /session", () => refuse(401, "Unauthorized"));
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("邮箱或密码不对。")).toBeVisible();
  api.on("POST /session", () => refuse(429, "RateLimited", {}, { "Retry-After": "840" }));
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("错的次数太多，14 分钟后再试。")).toBeVisible();
  await looksRight(page);
  api.on("POST /session", () => ({ body: { user: api.login() } }));
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(/\/activity$/);
  await expect(page.getByText("提交订单")).toBeVisible();
  // Logged in: these pages are over.
  for (const path of ["/", "/login", "/register", "/forgot"]) {
    await page.goto(path);
    await expect(page).toHaveURL(/\/environments$/);
  }
});

test("a session ended elsewhere shows nothing of it any more", async ({ page, api }) => {
  api.login();
  api.environments = [environment];
  await page.goto("/environments");
  await expect(page.getByText("ssh -i").first()).toBeVisible();
  api.me = null;
  api.on("DELETE /environments/aB3xQ9/access-key", () => refuse(401, "Unauthorized"));
  await page.getByRole("button", { name: "停用", exact: true }).click();
  await page.getByRole("button", { name: "停用登录" }).click();
  await expect(page).toHaveURL(/\/login$/);
  await expect(page.locator("body")).not.toContainText("ssh -i");
});

test("logging out", async ({ page, api }) => {
  api.login();
  await page.goto("/announcements");
  await expect(page.getByRole("heading", { name: "公告" })).toBeVisible();
  api.on("DELETE /session", () => refuse(500, "Internal"));
  const out = page.getByRole("button", { name: "退出" });
  await out.click();
  await expect(page.getByText(/没退出成/)).toBeVisible();
  api.on("DELETE /session", () => {
    api.me = null;
    return {};
  });
  await out.click();
  await expect(page).toHaveURL(/\/login$/);
  await expect(page.getByRole("button", { name: "登录", exact: true })).toBeVisible();
});

test("Google: off to it, and what it says on the way back", async ({ page, api, baseURL }) => {
  api.on("POST /google/start", () => ({ body: { url: `${baseURL}/privacy` } }));
  await page.goto("/login");
  await page.getByRole("button", { name: /Google/ }).click();
  await expect(page).toHaveURL(/\/privacy$/);
  expect(api.changes).toEqual(['POST /google/start {"purpose":"login"}']);
  for (const [result, words] of [
    ["closed", "现在不接受新注册"],
    ["disabled", "这个账号停用了"],
    ["cancelled", "你在 Google 那边取消了"],
    ["expired", "过期了"],
    ["failed", "和 Google 对接时出错了"],
    // Nothing is pending any more, whatever the address says.
    ["terms", "过期了"],
  ] as const) {
    await page.goto("about:blank");
    await page.goto(`/login#google=${result}`);
    await expect(page.getByRole("alert").filter({ hasText: words })).toBeVisible();
    await expect(page).toHaveURL(/\/login$/);
  }
});

test("Google: a new account agrees to the terms, with a code where it is wanted", async ({ page, api }) => {
  const pending = { step: "code", email: "alex@example.org", passwordAvailable: false, codeAvailable: true };
  api.on("GET /google/pending", () => ({ body: pending }));
  api.on("POST /google/complete", (body) =>
    body.sendCode === true
      ? { status: 202 }
      : body.code === "123456"
        ? { body: { user: api.login({ hasPassword: false }) } }
        : refuse(400, "SchemaInvalidValue", { field: "code" }),
  );
  await page.goto("/login#google=code");
  await page.getByRole("button", { name: "发验证码到这个邮箱" }).click();
  await page.getByLabel("验证码").fill("000000");
  await page.getByRole("checkbox").click();
  await page.getByRole("button", { name: "建账号并登录" }).click();
  await expect(page.getByText("验证码不对，或者已经过期。")).toBeVisible();
  await looksRight(page);
  await page.getByLabel("验证码").fill("123456");
  await page.getByRole("button", { name: "建账号并登录" }).click();
  await expect(page.getByRole("heading", { name: "我的环境" })).toBeVisible();
  expect(api.changes).toEqual([
    'POST /google/complete {"sendCode":true}',
    `POST /google/complete {"termsVersion":"${TERMS_VERSION}","code":"000000"}`,
    `POST /google/complete {"termsVersion":"${TERMS_VERSION}","code":"123456"}`,
  ]);
});

test("Google: an address that has an account is proved, or given up", async ({ page, api }) => {
  api.on("GET /google/pending", () => ({ body: { step: "prove", email: "alex@example.com", passwordAvailable: true, codeAvailable: true } }));
  api.on("POST /google/complete", (body) =>
    body.cancel === true ? {} : body.password === "right" ? { body: { user: api.login() } } : refuse(401, "Unauthorized", { reason: "WrongCredential" }),
  );
  await page.goto("/login#google=prove");
  await page.getByRole("button", { name: "换一种方式登录" }).click();
  await expect(page.getByLabel("邮箱")).toBeVisible();
  expect(api.changes).toEqual(['POST /google/complete {"cancel":true}']);
  await page.goto("about:blank");
  await page.goto("/login#google=prove");
  await page.getByLabel("密码").fill("wrong");
  await page.getByRole("button", { name: "绑定 Google 并登录" }).click();
  await expect(page.getByText("密码不对。")).toBeVisible();
  await page.getByLabel("密码").fill("right");
  await page.getByRole("button", { name: "绑定 Google 并登录" }).click();
  await expect(page).toHaveURL(/\/environments$/);
});

test("new terms come before everything else", async ({ page, api }) => {
  api.login({ termsVersion: "2025-01-01" });
  api.on("PUT /me/terms", () => ({ body: api.login() }));
  await page.goto("/announcements");
  await expect(page.getByText("条款更新了")).toBeVisible();
  expect(api.asked.filter((a) => a.includes("/announcements"))).toEqual([]);
  await page.getByRole("checkbox").click();
  await page.getByRole("button", { name: "同意，继续" }).click();
  await expect(page.getByRole("heading", { name: "公告" })).toBeVisible();
  expect(api.changes).toEqual([`PUT /me/terms {"termsVersion":"${TERMS_VERSION}"}`]);
  // The control plane is ahead of the page: it has no new text to agree to.
  api.options = { ...api.options, termsVersion: "2027-06-01" };
  await page.goto("/announcements");
  await expect(page.getByRole("button", { name: "刷新页面" })).toBeVisible();
  await expect(page.getByRole("checkbox")).toHaveCount(0);
});

test("a visitor selects a term, signs in and returns to pay the original order", async ({ page, api }) => {
  api.on("POST /session", () => ({ body: { user: api.login() } }));
  api.on("POST /orders", () => ({ status: 201, body: { order, url: "/orders/ord_1#checkout" } }));
  api.on("GET /orders/ord_1", () => ({ body: order }));
  await page.goto("/");
  await page.getByRole("link", { name: "购买 1 个月" }).click();
  await expect(page).toHaveURL(/login/);
  await page.getByLabel("邮箱").fill("alex@example.org");
  await page.getByLabel("密码").fill("sample-pass");
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByRole("heading", { name: "确认订单" })).toBeVisible();
  await expect(page.getByText("付款后不支持退款，请先核对产品和时长。")).toBeVisible();
  await page.getByRole("button", { name: "提交订单并支付" }).click();
  await expect(page.getByRole("heading", { name: "模拟收银台" })).toBeVisible();
  await page.getByRole("link", { name: "暂不支付" }).click();
  await expect(page.getByRole("button", { name: "继续支付" })).toBeVisible();
  await looksRight(page);
});
test("order validation never creates an environment", async ({ page, api }) => {
  api.login();
  api.on("POST /orders", () => refuse(409, "Conflict", { reason: "TenantLimitReached" }));
  await page.goto("/purchase/prd_1");
  await page.getByRole("button", { name: "提交订单并支付" }).click();
  await expect(page.getByText("名下的环境已经到上限")).toBeVisible();
});
test("the private key: proved first, shown for 60 seconds, kept nowhere", async ({ page, api }) => {
  await page.clock.install();
  api.login({}, false);
  api.environments = [environment];
  api.on("POST /reauth", (body) => (body.password === "right" ? { body: api.login() } : refuse(401, "Unauthorized", { reason: "WrongCredential" })));
  api.on("POST /environments/aB3xQ9/credentials/access-key/reveal", () => ({ body: { privateKey } }));
  await page.goto("/environments");
  const show = page.getByRole("region", { name: "登录密钥" }).getByRole("button", { name: "看私钥" });
  await show.click();
  // Asked before anything is sent.
  await expect(page.getByText("先确认是你本人")).toBeVisible();
  expect(api.changes).toEqual([]);
  await page.getByLabel("密码").fill("wrong");
  await page.getByRole("button", { name: "继续" }).click();
  await expect(page.getByText("密码不对。")).toBeVisible();
  await page.getByLabel("密码").fill("right");
  await page.getByRole("button", { name: "继续" }).click();
  const box = page.getByRole("alertdialog", { name: "登录密钥（私钥）" });
  await expect(box).toContainText(privateKey);
  await looksRight(page);
  await page.clock.runFor(61_000);
  await expect(page.locator("body")).not.toContainText(privateKey);
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]))).not.toContain(privateKey);
  // Within the 10 minutes it does not ask again.
  await show.click();
  await expect(box).toBeVisible();
});

test("the server wants a proof the page did not know of: asked, then sent again", async ({ page, api }) => {
  api.login({ hasPassword: false });
  api.environments = [environment];
  let proved = false;
  api.on("POST /reauth/code", () => ({ status: 202 }));
  api.on("POST /reauth", () => {
    proved = true;
    return { body: api.login({ hasPassword: false }) };
  });
  const access = { ...environment.access, keyFingerprint: "SHA256:theNewOne" };
  api.on("POST /environments/aB3xQ9/actions/generate-access-key", () =>
    proved ? { body: { access } } : refuse(403, "Forbidden", { reason: "ReauthRequired" }),
  );
  await page.goto("/environments");
  await page.getByRole("button", { name: "重新生成", exact: true }).click();
  const ask = page.getByRole("alertdialog", { name: "重新生成登录密钥？" });
  await ask.getByRole("button", { name: "重新生成" }).click();
  await expect(page.getByText("6 位验证码发到 alex@example.com")).toBeVisible();
  await page.getByLabel("验证码").fill("123456");
  api.environments = [{ ...environment, access }];
  await page.getByRole("button", { name: "继续" }).click();
  await expect(page.getByText("SHA256:theNewOne")).toBeVisible();
  await expect(page.getByRole("alertdialog")).toHaveCount(0);
  expect(api.changes).toEqual([
    "POST /environments/aB3xQ9/actions/generate-access-key {}",
    "POST /reauth/code {}",
    'POST /reauth {"code":"123456"}',
    "POST /environments/aB3xQ9/actions/generate-access-key {}",
  ]);
});

test("the key is changed, forgotten and revoked", async ({ page, api }) => {
  api.login();
  api.environments = [environment];
  await page.goto("/environments");
  api.on("DELETE /environments/aB3xQ9/credentials/access-key", () => {
    api.environments = [{ ...environment, access: { ...environment.access, privateKeyStored: false } }];
    return {};
  });
  await page.getByRole("button", { name: "删掉", exact: true }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "删掉" }).click();
  await expect(page.getByRole("button", { name: "看私钥" })).toHaveCount(0);

  const own = { ...environment.access, privateKeyStored: false, keySource: "own", keyFingerprint: "SHA256:mine" } as const;
  api.on("PUT /environments/aB3xQ9/access-key", (body) => {
    if (body.publicKey === "ssh-ed25519 AAAAbad") return refuse(400, "SchemaInvalidValue", { field: "publicKey" });
    api.environments = [{ ...environment, access: own }];
    return { body: { access: own } };
  });
  await page.getByRole("button", { name: "填公钥" }).click();
  await page.getByRole("textbox", { name: "公钥" }).fill("ssh-ed25519 AAAAbad");
  await page.getByRole("button", { name: "换成这把" }).click();
  await expect(page.getByText("这把公钥用不了")).toBeVisible();
  await page.getByRole("textbox", { name: "公钥" }).fill("ssh-ed25519 AAAAgood alex");
  await page.getByRole("button", { name: "换成这把" }).click();
  await expect(page.getByText("SHA256:mine")).toBeVisible();

  api.on("DELETE /environments/aB3xQ9/access-key", () => {
    api.environments = [{ ...environment, access: { ...own, state: "Unavailable", keySource: null, keyFingerprint: null } }];
    return {};
  });
  await page.getByRole("button", { name: "停用", exact: true }).click();
  await page.getByRole("button", { name: "停用登录" }).click();
  await expect(page.getByText("登录已停用")).toBeVisible();
  await looksRight(page);
});

test("what cannot be read again stays, and says from when it is", async ({ page, api }) => {
  await page.clock.install();
  api.login();
  api.environments = [environment];
  await page.goto("/environments");
  await expect(page.getByRole("heading", { name: environment.id })).toBeVisible();
  api.down = true;
  await page.clock.runFor(70_000);
  await expect(page.getByText("没更新到")).toBeVisible();
  await expect(page.getByRole("heading", { name: environment.id })).toBeVisible();
  api.down = false;
  await page.clock.runFor(61_000);
  await expect(page.getByText("没更新到")).toHaveCount(0);
});

test("more than one environment, and one that is not there", async ({ page, api }) => {
  api.login({ tenantLimit: 3 });
  api.environments = [environment, secondEnvironment];
  await page.goto("/environments");
  await expect(page.getByText(announcements[0]!.title)).toBeVisible();
  await expect(page.getByText("最多可以有 3 个，现在 2 个")).toBeVisible();
  await looksRight(page);
  await page.getByRole("link", { name: "Kp7mN2" }).click();
  await expect(page).toHaveURL(/\/environments\/Kp7mN2$/);
  await expect(page.getByRole("heading", { name: "Kp7mN2" })).toBeVisible();
  await page.goto("/environments/zzzzzz");
  await expect(page.getByRole("heading", { name: "没有这个环境" })).toBeVisible();
  await page.goto("/environments");
  await page.getByRole("link", { name: "选购环境", exact: true }).click();
  await expect(page.getByRole("heading", { name: "选购环境" })).toBeVisible();
  // At the limit there is no way to ask for one more.
  api.login({ tenantLimit: 2 });
  await page.goto("/environments/apply");
  await expect(page).toHaveURL(/\/products$/);
  await expect(page.getByText("最多可以有")).toHaveCount(0);
});

test("paying at Stripe: there, back, and asked once", async ({ page, api, baseURL }) => {
  const stripe = "https://checkout.stripe.com/c/pay/cs_test_1";
  const mine: Order = { ...order, id: "ord_pay", progress: "Waiting" };
  const path = "/orders/" + mine.id;
  let paid = false;
  const now = (): Order => (paid ? { ...mine, state: "Paid", progress: "Preparing", paidAt: mine.createdAt } : mine);
  api.login();
  api.leaves = "https://checkout.stripe.com/";
  await page.route("https://checkout.stripe.com/**", (route) =>
    route.fulfill({ contentType: "text/html", body: `<a href="${baseURL}${path}?checkout=done">paid</a>` }),
  );
  api.on("GET /products", () => ({ body: { ...catalog, simulation: false, test: true } }));
  api.on("POST /orders", () => ({ status: 201, body: { order: mine, url: stripe } }));
  api.on("GET " + path, () => ({ body: now() }));
  api.on(`POST ${path}/reconcile`, () => ({ body: { order: now() } }));
  await page.goto("/purchase/prd_1");
  const main = page.getByRole("main");
  await expect(main.getByText("测试付款 · 不会真实扣款")).toBeVisible();
  await expect(main.getByText("转到 Stripe 的页面")).toBeVisible();
  await looksRight(page);
  await main.getByRole("button", { name: "提交订单并支付" }).click();
  await expect(page).toHaveURL(stripe);
  // The way back leads to the order, not to the form that made it.
  await page.goBack();
  await expect(page).toHaveURL(baseURL + path);
  await expect(main.getByRole("button", { name: "继续支付" })).toBeEnabled();
  await page.goForward();
  paid = true;
  await page.getByRole("link", { name: "paid" }).click();
  await expect(main.getByText("准备中")).toBeVisible();
  await expect(page).toHaveURL(baseURL + path);
  expect(api.changes.filter((a) => a.includes("reconcile"))).toHaveLength(1);
  const kept = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]));
  expect(kept).not.toContain("stripe");
});

test("an address that is not Stripe's is not followed", async ({ page, api, baseURL }) => {
  const path = "/orders/" + order.id;
  api.login();
  api.on("GET /products", () => ({ body: { ...catalog, simulation: false } }));
  api.on("GET " + path, () => ({ body: order }));
  api.on(`POST ${path}/checkout`, () => ({ body: { order, url: "https://checkout.stripe.com.example/c" } }));
  await page.goto(path);
  await page.getByRole("button", { name: "继续支付" }).click();
  await expect.poll(() => api.changes.length).toBe(1);
  await expect(page.getByRole("button", { name: "继续支付" })).toBeEnabled();
  await expect(page).toHaveURL(baseURL + path);
});

test("the subscriptions: read, read again, and nothing old when they cannot be", async ({ page, api }) => {
  api.login();
  api.environments = [environment, secondEnvironment];
  api.on(`GET /environments/${secondEnvironment.id}/meridian`, () => ({ body: { state: "NotSet", baseUrl: null, maxKeys: 10 } }));
  api.on(`GET /environments/${secondEnvironment.id}/api-keys`, () => ({ body: { items: [] } }));
  await page.goto("/subscriptions");
  await expect(page).toHaveURL(/\/subscriptions\?env=aB3xQ9$/);
  const main = page.getByRole("main");
  await expect(main.getByRole("article", { name: "work" })).toContainText("已用 32%");
  await looksRight(page);
  api.subscriptions = null;
  await main.getByRole("button", { name: "刷新" }).click();
  await expect(main).toContainText("读不到这个环境里的AI服务");
  await expect(main).toContainText("机器要开着");
  await expect(main).not.toContainText("32%");
  // An entrance that is closed is not asked behind.
  const reads = () => api.asked.filter((a) => a.endsWith("/subscriptions")).length;
  const before = reads();
  api.meridian = { ...api.meridian, state: "Closed", baseUrl: null };
  await main.getByRole("button", { name: "重试" }).click();
  await expect(main).toContainText("入口暂时停着");
  expect(reads()).toBe(before);
  // Neither is one there is not; the other page is about the same environment.
  await main.getByRole("combobox", { name: "选择环境" }).click();
  await page.getByRole("option", { name: secondEnvironment.id }).click();
  await expect(main).toContainText("还没开AI服务的入口");
  await page.getByRole("link", { name: "API 密钥", exact: true }).click();
  await expect(page).toHaveURL(/\/api-keys\?env=Kp7mN2$/);
  await expect(main).toContainText("开了才能创建密钥");
  expect(reads()).toBe(before);
});

test("no connection: the old numbers are gone, and come back", async ({ page, api }) => {
  api.login();
  api.environments = [environment];
  await page.goto("/subscriptions");
  await expect(page.getByText("已用 32%")).toBeVisible();
  api.down = true;
  await page.getByRole("button", { name: "刷新" }).click();
  await expect(page.getByText("连不上服务器")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("已用 32%")).toHaveCount(0);
  api.down = false;
  await page.getByRole("button", { name: "重试" }).click();
  await expect(page.getByText("已用 32%")).toBeVisible();
});

test("the Meridian pages: somebody else's environment, and none at all", async ({ page, api }) => {
  api.login();
  api.environments = [environment];
  for (const [path, seen] of [
    ["/subscriptions", "work"],
    ["/api-keys", "开发电脑"],
  ] as const) {
    await page.goto(`${path}?env=zzzzzz`);
    await expect(page.getByText("打不开这个环境")).toBeVisible();
    await looksRight(page);
    await page.getByRole("button", { name: environment.id }).click();
    await expect(page.getByRole("main")).toContainText(seen);
  }
  expect(api.asked.filter((a) => a.includes("zzzzzz"))).toEqual([]);
  api.environments = [queued];
  await page.goto("/api-keys");
  await expect(page.getByText("还没准备好")).toBeVisible();
  api.environments = [];
  api.orders = [order];
  await page.goto("/subscriptions");
  await expect(page.getByText("你的订单正在处理")).toBeVisible();
  await page.getByRole("link", { name: "看进度" }).click();
  await expect(page).toHaveURL(/\/environments$/);
  api.orders = [];
  await page.goto("/api-keys");
  await page.getByRole("link", { name: "选购环境" }).click();
  await expect(page.getByRole("heading", { name: "选购环境" })).toBeVisible();
});

test("API keys: proved first, shown for 60 seconds, kept nowhere", async ({ page, api }) => {
  await page.clock.install();
  api.login({}, false);
  api.environments = [environment];
  api.apiKeys = [];
  const path = `/environments/${environment.id}/api-keys`;
  const made: ApiKey = { id: "mk_9", name: "笔记本", suffix: "wxyz", createdAt: new Date().toISOString(), rotatedAt: null, lastUsedAt: null };
  const [first, second] = ["cm_firstSampleValueFirstSampleValueFirstwxyz", "cm_secondSampleValueSecondSampleValueSec1234"];
  api.on("POST /reauth", () => ({ body: api.login() }));
  api.on(`POST ${path}`, () => {
    api.apiKeys = [made];
    return { status: 201, body: { key: made, value: first } };
  });
  api.on(`POST ${path}/mk_9/rotate`, () => {
    api.apiKeys = [{ ...made, suffix: "1234", rotatedAt: new Date().toISOString() }];
    return { body: { key: api.apiKeys[0], value: second } };
  });
  api.on(`POST ${path}/mk_9/reveal`, () => ({ body: { key: api.apiKeys[0], value: second } }));
  api.on(`DELETE ${path}/mk_9`, () => {
    api.apiKeys = [];
    return {};
  });
  await page.goto("/api-keys");
  const main = page.getByRole("main");
  await expect(main).toContainText("https://ab3xq93456.claudam.example");
  await expect(main).toContainText("ANTHROPIC_AUTH_TOKEN");
  await expect(main).toContainText("0 / 10 把");
  await main.getByRole("button", { name: "创建" }).click();
  // The question who it is fades out behind the next one: each by its name.
  const box = (name: string) => page.getByRole("alertdialog", { name });
  const creating = box("创建 API 密钥");
  const value = box("笔记本");
  await expect(creating.getByRole("button", { name: "创建" })).toBeDisabled();
  await creating.getByLabel("名称").fill("长".repeat(49));
  await expect(creating).toContainText("最多 48 个字符");
  await expect(creating.getByRole("button", { name: "创建" })).toBeDisabled();
  await creating.getByLabel("名称").fill("  笔记本 ");
  await creating.getByRole("button", { name: "创建" }).click();
  // Asked before anything is sent.
  await expect(page.getByText("先确认是你本人")).toBeVisible();
  expect(api.changes).toEqual([]);
  await page.getByLabel("密码").fill("right");
  await page.getByRole("button", { name: "继续" }).click();
  await expect(value).toContainText(first);
  await looksRight(page);
  expect(api.changes.slice(1)).toEqual([`POST ${path} {"name":"笔记本"}`]);
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state, location.href]))).not.toContain(first);
  await page.clock.runFor(61_000);
  await expect(page.locator("body")).not.toContainText(first);
  const row = main.getByRole("listitem").filter({ hasText: "笔记本" });
  await expect(row).toContainText("从未使用");
  await expect(main).toContainText("1 / 10 把");

  await row.getByRole("button", { name: "轮换" }).click();
  await expect(box("轮换 API 密钥")).toContainText("旧的马上失效");
  await box("轮换 API 密钥").getByRole("button", { name: "轮换" }).click();
  await expect(value).toContainText(second);
  await value.getByRole("button", { name: "关上" }).click();
  await expect(page.locator("body")).not.toContainText(second);
  await expect(row).toContainText("…1234");
  await expect(row).toContainText("轮换后没用过");

  await row.getByRole("button", { name: "查看" }).click();
  await box("查看 API 密钥").getByRole("button", { name: "显示密钥" }).click();
  await expect(value).toContainText(second);
  await value.getByRole("button", { name: "关上" }).click();
  await row.getByRole("button", { name: "删除" }).click();
  await expect(box("删除 API 密钥")).toContainText("笔记本 · 尾号 1234");
  await box("删除 API 密钥").getByRole("button", { name: "删除" }).click();
  await expect(main).toContainText("一把都没有");
  expect(api.changes.slice(2)).toEqual([`POST ${path}/mk_9/rotate {}`, `POST ${path}/mk_9/reveal {}`, `DELETE ${path}/mk_9 {}`]);
});

test("an answer about a key that got lost: not sent again, the list tells", async ({ page, api }) => {
  api.login();
  api.environments = [environment];
  const path = `/environments/${environment.id}/api-keys`;
  api.on(`POST ${path}`, () => {
    api.apiKeys = [{ ...api.apiKeys[0]!, id: "mk_9", name: "笔记本" }, ...api.apiKeys];
    return { status: 502 };
  });
  await page.goto("/api-keys");
  const main = page.getByRole("main");
  await main.getByRole("button", { name: "创建" }).click();
  const box = page.getByRole("alertdialog");
  await box.getByLabel("名称").fill("笔记本");
  await box.getByRole("button", { name: "创建" }).click();
  await expect(box).toContainText("没收到回答，可能已经做成了");
  await box.getByRole("button", { name: "取消" }).click();
  await expect(main.getByRole("listitem").filter({ hasText: "笔记本" })).toBeVisible();
  expect(api.changes).toHaveLength(1);
  // Said by the server: that is certain.
  api.on(`POST ${path}`, () => refuse(409, "Conflict", { reason: "KeyLimitReached" }));
  await main.getByRole("button", { name: "创建" }).click();
  await box.getByLabel("名称").fill("手机");
  await box.getByRole("button", { name: "创建" }).click();
  await expect(box).toContainText("密钥已经有 10 把");
});

test("ten keys, and an entrance that is closed or opening", async ({ page, api }) => {
  await page.clock.install();
  api.login();
  api.environments = [environment];
  const own = api.apiKeys;
  api.apiKeys = Array.from({ length: 10 }, (_, i) => ({ ...own[0]!, id: `mk_${i}`, name: `应用 ${i}` }));
  await page.goto("/api-keys");
  const main = page.getByRole("main");
  await expect(main).toContainText("10 / 10 把，满了");
  await expect(main.getByRole("button", { name: "创建" })).toBeDisabled();
  api.apiKeys = own;
  api.meridian = { ...api.meridian, state: "Closed", baseUrl: null };
  await page.goto("/api-keys");
  await expect(main).toContainText("暂时停着");
  await expect(main.getByRole("button", { name: "创建" })).toBeDisabled();
  await expect(main.getByRole("button", { name: "轮换" }).first()).toBeDisabled();
  await expect(main.getByRole("button", { name: "查看" }).first()).toBeEnabled();
  await expect(main.getByRole("button", { name: "删除" }).first()).toBeEnabled();
  await expect(main).not.toContainText("ANTHROPIC_BASE_URL");
  await looksRight(page);
  // It opens without touching the page.
  const { baseUrl } = meridian;
  api.meridian = { state: "Preparing", baseUrl, maxKeys: 10 };
  await page.goto("/api-keys");
  await expect(main).toContainText("正在打开");
  await expect(main.getByRole("button", { name: "创建" })).toBeEnabled();
  api.meridian = { state: "Ready", baseUrl, maxKeys: 10 };
  await page.clock.runFor(6_000);
  await expect(main).toContainText("能用");
  await expect(main).not.toContainText("正在打开");
});

test("the account: devices, the password, Google", async ({ page, api, baseURL }) => {
  api.login({ googleLinked: false });
  await page.goto("/account");
  await looksRight(page);
  api.on("DELETE /sessions/s2", () => {
    api.sessions = api.sessions.filter((s) => s.id !== "s2");
    return {};
  });
  await page.getByRole("list", { name: "登录中的设备" }).getByRole("button", { name: "退出" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "退出" }).click();
  await expect(page.getByText("Safari · iPhone")).toHaveCount(0);

  api.on("PUT /me/password", () => ({ body: api.login({ googleLinked: false }) }));
  await page.getByRole("button", { name: "改密码" }).click();
  await page.getByLabel("新密码").fill("a long enough password");
  await page.getByRole("button", { name: "保存" }).click();
  await expect(page.getByRole("alertdialog")).toHaveCount(0);

  api.on("POST /google/start", () => ({ body: { url: `${baseURL}/account#google=confirm` } }));
  api.on("POST /google/complete", () => ({ body: { user: api.login() } }));
  await page.getByRole("button", { name: "绑定" }).click();
  const box = page.getByRole("alertdialog", { name: "绑定刚才选的 Google 账号？" });
  await box.getByRole("button", { name: "绑定" }).click();
  await expect(page.getByText("已经绑定，两种方式都能登录")).toBeVisible();
  await expect(box).toHaveCount(0);
  await expect(page).toHaveURL(/\/account$/);

  api.on("DELETE /me/google", () => ({ body: api.login({ googleLinked: false }) }));
  await page.getByRole("button", { name: "解绑" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "解绑" }).click();
  await expect(page.getByText("没有绑定")).toBeVisible();
  expect(api.changes).toEqual([
    "DELETE /sessions/s2 {}",
    'PUT /me/password {"password":"a long enough password"}',
    'POST /google/start {"purpose":"link"}',
    "POST /google/complete {}",
    "DELETE /me/google {}",
  ]);
  await page.goto("about:blank");
  await page.goto("/account#google=inUse");
  await expect(page.getByText("这个 Google 账号绑不了")).toBeVisible();
});

test("closing the account needs the address typed, and nothing left", async ({ page, api }) => {
  api.login();
  api.orders = [order];
  await page.goto("/account");
  await expect(page.getByRole("button", { name: "注销", exact: true })).toBeDisabled();
  api.orders = [];
  await page.goto("/account");
  api.on("DELETE /me", () => {
    api.me = null;
    return {};
  });
  await page.getByRole("button", { name: "注销", exact: true }).click();
  const button = page.getByRole("button", { name: "注销账号" });
  await expect(button).toBeDisabled();
  await page.getByRole("alertdialog").getByRole("textbox").fill("alex@example.com");
  await button.click();
  await expect(page).toHaveURL(/\/login$/);
  expect(api.changes).toEqual(['DELETE /me {"confirm":"alex@example.com"}']);
});

test("a page there is not", async ({ page, api }) => {
  api.options = { ...api.options, registrationOpen: false };
  await page.goto("/nowhere/at-all");
  await expect(page.getByText("没有这个页面")).toBeVisible();
  await page.getByRole("link", { name: "回到首页" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("适合运行 Claude Code");
  await expect(page.getByText("现在不接受新注册")).toBeVisible();
});
