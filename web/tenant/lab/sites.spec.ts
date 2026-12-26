// What depends on the browser's rules for cookies between sites, in each of
// the three: coming back from Google (12 §3.4, §11 item 2) and a page of
// another name of the same domain (12 §9, 06 M14 "来源").
import { expect, test, type BrowserContext, type Page } from "@playwright/test";
import { GOOGLE, OTHER, PORTAL, address, lab, register, thePassword, type Seen } from "./lab";

const SESSION = "__Host-claudam_user";
const OAUTH = "__Host-claudam_oauth";
const PENDING = "__Host-claudam_pending";

let n = 0;
/** A Google account nobody has used, in this browser's name. */
async function person(claims: { email: string } & Record<string, unknown>) {
  const sub = `${test.info().project.name}-${++n}`;
  await lab.person({ sub, email_verified: true, ...claims });
  return claims.email;
}

test.beforeAll(async () => {
  await lab.later();
});

/** To Google with the page's own button, and back as one of its accounts. */
async function viaGoogle(page: Page, who: string) {
  await page.waitForURL((u) => u.origin === GOOGLE);
  await page.getByRole("button", { name: who, exact: true }).click();
  await page.waitForURL((u) => u.origin === PORTAL);
}

const of = (seen: Seen[], method: string, path: string) => seen.filter((r) => r.method === method && r.path === `/api/user/v1${path}`);

async function cookie(context: BrowserContext, name: string) {
  return (await context.cookies(PORTAL)).find((c) => c.name === name);
}

test("a new Google account: the terms, the session, and straight in the next time", async ({ page, context }) => {
  const who = await person({ email: [`${test.info().project.name}.new`, "gmail.com"].join("@") });
  await lab.seen();
  await page.goto("/register");
  await page.getByRole("button", { name: /Google/ }).click();
  await viaGoogle(page, who);
  // Lax came along on the way back, and Strict does on the page's requests.
  await expect(page.getByText(who)).toBeVisible();
  await expect(page).toHaveURL(`${PORTAL}/login`);
  expect(await cookie(context, OAUTH)).toBeUndefined();
  expect(await cookie(context, PENDING)).toMatchObject({ httpOnly: true, secure: true, sameSite: "Strict", path: "/", domain: "claudam.example" });
  await page.getByRole("checkbox").click();
  await page.getByRole("button", { name: "建账号并登录" }).click();
  await expect(page.getByRole("heading", { name: "申请环境" })).toBeVisible();
  let seen = await lab.seen();
  expect(of(seen, "GET", "/google/callback")).toMatchObject([{ cookies: [OAUTH], status: 303 }]);
  expect(of(seen, "GET", "/google/pending").at(-1)).toMatchObject({ cookies: [PENDING], status: 200 });
  expect(of(seen, "POST", "/google/complete").at(-1)).toMatchObject({ cookies: [PENDING], status: 200 });
  expect(await cookie(context, PENDING)).toBeUndefined();
  expect(await cookie(context, SESSION)).toMatchObject({ httpOnly: true, secure: true, sameSite: "Strict", path: "/", domain: "claudam.example" });

  await page.getByRole("button", { name: "退出" }).click();
  await expect(page).toHaveURL(/\/login$/);
  await page.getByRole("button", { name: /Google/ }).click();
  await viaGoogle(page, who);
  await expect(page.getByRole("heading", { name: "申请环境" })).toBeVisible();
  await expect(page).toHaveURL(`${PORTAL}/environments`);
  seen = await lab.seen();
  // The session was made by the answer to a redirect from another site; the
  // page's first question already has it.
  expect(of(seen, "GET", "/google/callback")).toMatchObject([{ status: 303 }]);
  expect(of(seen, "GET", "/me").at(-1)).toMatchObject({ cookies: [SESSION], status: 200 });
  await page.reload();
  await expect(page.getByRole("heading", { name: "申请环境" })).toBeVisible();
});

test("somebody logged in links Google; the way back does not show who", async ({ page }) => {
  const project = test.info().project.name;
  await register(page, address(`${project}.link`));
  const who = await person({ email: address(`${project}.other`) });
  await page.goto("/account");
  await lab.seen();
  await page.getByRole("button", { name: "绑定" }).click();
  await viaGoogle(page, who);
  const box = page.getByRole("alertdialog", { name: "绑定刚才选的 Google 账号？" });
  await box.getByRole("button", { name: "绑定" }).click();
  await expect(page.getByText("已经绑定，两种方式都能登录")).toBeVisible();
  const seen = await lab.seen();
  const [back] = of(seen, "GET", "/google/callback");
  expect(back!.cookies, "12 §3.4: Strict does not come along").toEqual([OAUTH]);
  expect(of(seen, "POST", "/google/complete").at(-1)!.cookies.sort()).toEqual([PENDING, SESSION].sort());
});

test("an address that has an account is proved with its password", async ({ page }) => {
  const email = address(`${test.info().project.name}.has`);
  await register(page, email);
  await page.getByRole("button", { name: "退出" }).click();
  await expect(page).toHaveURL(/\/login$/);
  await person({ email });
  await page.getByRole("button", { name: /Google/ }).click();
  await viaGoogle(page, email);
  await expect(page.getByText("这个邮箱已经有账号")).toBeVisible();
  await page.getByLabel("密码").fill(await thePassword());
  await page.getByRole("button", { name: "绑定 Google 并登录" }).click();
  await expect(page.getByRole("heading", { name: "申请环境" })).toBeVisible();
});

test("an address Google does not vouch for is proved with a code", async ({ page }) => {
  const email = await person({ email: address(`${test.info().project.name}.code`) });
  await page.goto("/login");
  await page.getByRole("button", { name: /Google/ }).click();
  await viaGoogle(page, email);
  await page.getByRole("button", { name: "发验证码到这个邮箱" }).click();
  const code = (await lab.mail(email, "验证码")).match(/\b\d{6}\b/)![0];
  await page.getByLabel("验证码").fill(code);
  await page.getByRole("checkbox").click();
  await page.getByRole("button", { name: "建账号并登录" }).click();
  await expect(page.getByRole("heading", { name: "申请环境" })).toBeVisible();
});

test("given up at Google", async ({ page }) => {
  await page.goto("/login");
  await page.getByRole("button", { name: /Google/ }).click();
  await viaGoogle(page, "Cancel");
  await expect(page.getByText("你在 Google 那边取消了")).toBeVisible();
  await expect(page).toHaveURL(`${PORTAL}/login`);
});

test("a page of another name of the domain changes nothing", async ({ page, context }) => {
  await register(page, address(`${test.info().project.name}.same`));
  const before = await cookie(context, SESSION);
  const other = await context.newPage();
  await other.goto(OTHER);
  await lab.seen();

  // It cannot ask with JSON at all: the browser asks first, and is told no.
  const asked = await other.evaluate(async (portal) => {
    const out: string[] = [];
    for (const [method, path] of [
      ["GET", "/me"],
      ["DELETE", "/session"],
      ["POST", "/requests"],
    ] as const) {
      const body = method === "POST" ? JSON.stringify({ purpose: "x", software: [] }) : undefined;
      const headers: Record<string, string> = body ? { "Content-Type": "application/json" } : {};
      await fetch(`${portal}/api/user/v1${path}`, { method, credentials: "include", headers, body }).then(
        (r) => out.push(`${method} ${path} ${r.status}`),
        () => out.push(`${method} ${path} failed`),
      );
    }
    return out;
  }, PORTAL);
  expect(asked).toEqual(["GET /me failed", "DELETE /session failed", "POST /requests failed"]);

  // What needs no question is sent, with the Strict cookie: the same site.
  await other.evaluate(
    (portal) =>
      fetch(`${portal}/api/user/v1/requests`, { method: "POST", mode: "no-cors", credentials: "include", body: JSON.stringify({ purpose: "x", software: [] }) }),
    PORTAL,
  );
  await other.evaluate((portal) => {
    const f = document.createElement("form");
    f.method = "post";
    f.enctype = "text/plain";
    f.action = `${portal}/api/user/v1/requests`;
    const i = document.createElement("input");
    i.name = '{"purpose":"x","software":[],"y":"';
    i.value = '"}';
    f.append(i);
    document.body.append(f);
    f.submit();
  }, PORTAL);
  await expect(other).toHaveURL(`${PORTAL}/api/user/v1/requests`);
  const seen = of(await lab.seen(), "POST", "/requests");
  expect(seen).toHaveLength(2);
  for (const r of seen) expect(r).toMatchObject({ origin: OTHER, cookies: [SESSION], status: 403 });

  // It cannot plant a session either, nor show the page inside its own.
  await other.goto(OTHER);
  await other.evaluate((name) => {
    for (const domain of ["; Domain=claudam.example", ""]) document.cookie = `${name}=planted; Path=/; Secure${domain}`;
  }, SESSION);
  expect((await cookie(context, SESSION))!.value).toBe(before!.value);
  await lab.seen();
  await other.evaluate((portal) => {
    const f = document.createElement("iframe");
    f.src = `${portal}/environments`;
    document.body.append(f);
  }, PORTAL);
  await other.waitForTimeout(3000);
  // The page would have asked who is logged in.
  expect(await lab.seen()).toEqual([]);

  await page.goto("/environments");
  await expect(page.getByRole("heading", { name: "申请环境" })).toBeVisible();
});
