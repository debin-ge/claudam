// Every scene of the preview, at the width of a computer and of a phone:
// it draws, nothing sticks out sideways, no id is used twice, every link
// inside leads to a page there is, and nothing is fetched.
import { mkdirSync } from "node:fs";
import { expect, test, type Page } from "@playwright/test";

const file = "file:///w/dist-preview/index.html";
const shots = process.env.SHOTS === "1" ? "test-results/shots" : null;

async function open(page: Page, url: string) {
  await page.goto(`${file}#${url}`);
  const scene = url.split("s=")[1] ?? "home";
  await page.locator(`html[data-settled="${scene}"]`).waitFor({ state: "attached", timeout: 20_000 });
  // The boxes fade in for 100 ms.
  await page.waitForTimeout(200);
}

async function sceneUrls(page: Page): Promise<string[]> {
  await open(page, "/");
  return ((await page.locator("[data-scenes]").getAttribute("data-scenes")) ?? "").split(" ");
}

const SHARDS = 4;
for (let shard = 0; shard < SHARDS; shard++) {
  test(`scenes ${shard + 1} of ${SHARDS}`, async ({ page }, info) => {
    test.setTimeout(150_000);
    const problems: string[] = [];
    let at = "";
    page.on("pageerror", (e) => problems.push(`${at}: ${e.message}`));
    page.on("console", (m) => {
      if (m.type() === "error" || m.type() === "warning") problems.push(`${at}: console: ${m.text()}`);
    });
    page.on("request", (r) => {
      if (!/^(file|data|blob):/.test(r.url())) problems.push(`${at}: fetches ${r.url()}`);
    });
    const urls = await sceneUrls(page);
    expect(urls.length).toBeGreaterThan(35);
    const paths = new Set(urls.map((u) => u.split("?")[0]));
    for (const [i, url] of urls.entries()) {
      if (i % SHARDS !== shard) continue;
      at = url;
      await open(page, url);
      if (shots !== null) {
        mkdirSync(`${shots}/${info.project.name}`, { recursive: true });
        const dialog = (await page.getByRole("alertdialog").count()) > 0;
        const name = `${String(i + 1).padStart(2, "0")}-${url.split("s=")[1]}`;
        // Without the preview's own bar.
        await page.addStyleTag({ content: "[data-scenes] { display: none !important }" });
        await page.screenshot({ path: `${shots}/${info.project.name}/${name}.png`, fullPage: !dialog });
      }
      const found = await page.evaluate(() => {
        const ids = [...document.querySelectorAll("[id]")].map((e) => e.id);
        return {
          wide: document.documentElement.scrollWidth - document.documentElement.clientWidth,
          twice: ids.filter((id, n) => ids.indexOf(id) !== n),
          links: [...document.querySelectorAll<HTMLAnchorElement>("a[href^='#']")].map((a) => a.getAttribute("href") ?? ""),
          words: document.querySelector("#root")?.textContent?.length ?? 0,
          // The pages say AI服务 (08 rule 1.29): not in a text, a label or a link either. The preview's own bar does.
          named: [...document.querySelectorAll("body *")]
            .filter((e) => e.closest("[data-scenes], script, style") === null)
            .flatMap((e) => [
              ...[...e.childNodes].filter((n) => n.nodeType === Node.TEXT_NODE).map((n) => n.textContent ?? ""),
              ...["aria-label", "title", "placeholder", "alt", "href", "value"].map((a) => e.getAttribute(a) ?? ""),
            ])
            .filter((text) => /meridian/i.test(text)),
        };
      });
      if (found.wide > 0) problems.push(`${url}: ${found.wide}px too wide`);
      if (found.twice.length > 0) problems.push(`${url}: ids used twice: ${found.twice.join(", ")}`);
      if (found.named.length > 0) problems.push(`${url}: says Meridian: ${found.named.join(" | ")}`);
      if (found.words < 60) problems.push(`${url}: nearly empty`);
      for (const l of found.links) {
        const path = l.slice(1).split("?")[0]!.replace(/^\/environments\/\w{6}$/, "/environments");
        if (!paths.has(path)) problems.push(`${url}: a link to ${l}, which is no page`);
      }
    }
    expect(problems).toEqual([]);
  });
}

test("the phone-sized frame keeps to its page", async ({ page }, info) => {
  test.skip(info.project.name === "phone", "the button is for a computer");
  await open(page, "/environments?s=env");
  await page.getByRole("button", { name: "手机宽度" }).click();
  const frame = page.frameLocator("iframe");
  await frame.getByRole("link", { name: "公告", exact: true }).click();
  await expect(frame.getByRole("heading", { name: "公告" })).toBeVisible();
  await expect(frame.locator("[data-scenes]")).toHaveCount(0);
});

test("for now one can connect and manage the key, nothing else", async ({ page }) => {
  await open(page, "/environments?s=env");
  const main = page.getByRole("main");
  await expect(main).toContainText("ssh -i");
  await expect(main).toContainText("claudam-ab3xq9 ssh-ed25519 ");
  await expect(main).toContainText("-o HostKeyAlias=claudam-ab3xq9 -p 20007 aB3xQ9@192.0.2.10");
  const names = await main.getByRole("button").evaluateAll((all) => all.map((b) => b.getAttribute("aria-label") ?? b.textContent ?? ""));
  expect([...new Set(names.filter((n) => !n.startsWith("复制：")))].sort()).toEqual(["停用", "删掉", "填公钥", "看私钥", "重新生成"].sort());
});

test("logging in to Claude Code is told, never asked for", async ({ page }) => {
  await open(page, "/environments?s=env");
  const card = page.getByRole("main").getByRole("region", { name: "登录 Claude Code" });
  await expect(card).toContainText("claude.ai/install.sh");
  await expect(card.locator("input, textarea, a, iframe")).toHaveCount(0);
  await expect(page.getByRole("main")).not.toContainText("Meridian");
});

test("a reset needs the ID typed as it is", async ({ page }) => {
  await open(page, "/environments?s=reset");
  const box = page.getByRole("alertdialog");
  const button = box.getByRole("button", { name: "清空并重装" });
  const id = (await box.locator("label code").textContent()) ?? "";
  expect(id).toHaveLength(6);
  await expect(button).toBeDisabled();
  await box.getByRole("textbox").fill(id.toLowerCase());
  await expect(button).toBeDisabled();
  await box.getByRole("textbox").fill(id);
  await button.click();
  // Then who it is, then it happens.
  await page.getByLabel("密码").fill("sample");
  await page.getByRole("button", { name: "继续" }).click();
  await expect(page.getByText("正在改你的环境")).toBeVisible();
});

test("a port opens only after saying it has its own login", async ({ page }) => {
  await open(page, "/environments?s=ports-open");
  const box = page.getByRole("alertdialog");
  const button = box.getByRole("button", { name: "开端口", exact: true });
  await box.getByLabel("端口号").fill("7890");
  await box.getByText("这个服务自己有登录或密钥").click();
  await expect(box.getByText("7890 平台自己要用，换一个")).toBeVisible();
  await expect(button).toBeDisabled();
  await box.getByLabel("端口号").fill("3000");
  await button.click();
  await page.getByLabel("密码").fill("sample");
  await page.getByRole("button", { name: "继续" }).click();
  await expect(page.getByText("端口 3000")).toBeVisible();
  await expect(page.getByText("正在生效")).toBeVisible();
});

test("the subscriptions can only be read, and are one click from the environment", async ({ page }) => {
  await open(page, "/environments?s=env");
  await page.getByRole("link", { name: "当前订阅", exact: true }).click();
  const main = page.getByRole("main");
  await expect(main.getByRole("heading", { name: "当前订阅" })).toBeVisible();
  const work = main.getByRole("article", { name: "work" });
  await expect(work).toContainText("Claude Max · a***@example.com");
  await expect(main.locator("input, textarea, iframe, a[download]")).toHaveCount(0);
  await expect(work.getByRole("progressbar", { name: "5 小时额度已用比例" })).toHaveAttribute("value", "0.32");
  await expect(work.getByRole("progressbar", { name: "7 天额度已用比例" })).toHaveAttribute("value", "0.64");
  await main.getByRole("button", { name: "刷新" }).click();
  await expect(main).toContainText("10:22");
  await main.getByRole("link", { name: /aB3xQ9/ }).click();
  await main.getByRole("link", { name: "查看当前订阅" }).click();
  await expect(page).toHaveURL(/subscriptions\?env=aB3xQ9$/);
  await expect(main).toContainText("Claude Max");
});

test("another environment never shows the subscriptions of the one before", async ({ page }) => {
  await open(page, "/subscriptions?s=subscriptions-many");
  const main = page.getByRole("main");
  await expect(main.getByRole("article")).toHaveCount(2);
  await expect(main.getByRole("article", { name: "personal" })).toContainText("已用 0%");
  await main.getByRole("combobox", { name: "选择环境" }).click();
  await page.getByRole("option", { name: "Kp7mN2" }).click();
  await expect(main).toContainText("还没开AI服务的入口");
  await expect(main.getByRole("article")).toHaveCount(0);
  await expect(main).not.toContainText("Claude Max");
});

test("no numbers, logged out, no subscription and no answer are told apart", async ({ page }) => {
  const main = page.getByRole("main");
  await open(page, "/subscriptions?s=subscriptions-partial");
  await expect(main).toContainText("暂无数据");
  await expect(main.getByRole("progressbar")).toHaveCount(1);
  await open(page, "/subscriptions?s=subscriptions-offline");
  await expect(main).toContainText("没登录");
  await expect(main.getByRole("progressbar")).toHaveCount(0);
  await open(page, "/subscriptions?s=subscriptions-empty");
  await expect(main).toContainText("没有 Claude 订阅");
  await expect(main).toContainText("claude auth login");
  await open(page, "/subscriptions?s=subscriptions-failed");
  await expect(main.getByRole("alert")).toContainText("机器要开着");
  await main.getByRole("button", { name: "重试" }).click();
  await expect(main).toContainText("Claude Max");
  await expect(main.getByRole("alert")).toHaveCount(0);
});

test("a shown API key goes when the page is left or hidden, and never comes with the list", async ({ page }) => {
  const main = page.getByRole("main");
  await open(page, "/api-keys?s=api-keys");
  await expect(main.getByRole("listitem").filter({ hasText: "开发电脑" })).toContainText("最后使用");
  await expect(main).not.toContainText("SAMPLE-ONLY");
  await open(page, "/api-keys?s=api-value");
  await expect(page.getByRole("alertdialog")).toContainText("SAMPLE-ONLY");
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { value: true, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect(page.locator("body")).not.toContainText("SAMPLE-ONLY");
});

test("a Meridian port asks for a key and is no link; a closed port says so", async ({ page }) => {
  await open(page, "/environments?s=ports-meridian");
  const ports = page.getByRole("main").getByRole("region", { name: "服务端口" });
  const row = ports.getByRole("listitem").filter({ hasText: "3456" });
  await expect(row).toContainText("要带 API 密钥");
  await expect(row.getByRole("link")).toHaveCount(1);
  await expect(ports.getByRole("listitem").filter({ hasText: "8080" })).toContainText("停着");
  await row.getByRole("link", { name: "API 密钥" }).click();
  await expect(page).toHaveURL(/api-keys\?env=aB3xQ9$/);
});
