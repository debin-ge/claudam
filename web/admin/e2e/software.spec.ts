// Install items in the browser (M10-07, 11 §5 and §6) against the
// fixtures: 06 M10 row 界面. The items page, the opening form, the tenant
// detail installing, installed and failed, with the log's tail (script tags
// in it) shown as text, the install order, and the list changed on a stuck
// tenant.
import type { Locator, Page } from "@playwright/test";
import { logTail } from "../src/fixtures/scenarios";
import { expect, noInlineStyles, test } from "./support";

const main = (page: Page) => page.getByRole("main");
const section = (page: Page, title: string) =>
  main(page)
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: new RegExp(`^${title}( \\(|$)`) }) });
// The confirm box is a dialog over the page, outside main (M9-10).
const box = (page: Page, label: string) => page.getByRole("form", { name: label });
const pwned = (page: Page) => page.evaluate(() => (window as unknown as { __pwned?: number }).__pwned);

async function safe(page: Page) {
  expect(await pwned(page)).toBeUndefined();
  expect(await page.locator("main img, main script").count()).toBe(0);
  await noInlineStyles(page);
}

async function typeName(b: Locator, name: string) {
  await b.getByRole("textbox", { name: /确认/ }).fill(name);
}

/** The JSON body of the next request to path with method. */
const bodyOf = (page: Page, method: string, path: string) =>
  page.waitForRequest((r) => r.method() === method && new URL(r.url()).pathname + new URL(r.url()).search === path).then((r) => r.postDataJSON() as unknown);

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("安装项页: the list from the nav, untrusted text as text, a script on request", async ({ page, api }) => {
  const seen = await api.use("overview");
  await page.goto("/");
  await page.getByRole("navigation").getByRole("link", { name: "安装项" }).click();
  await expect(page).toHaveURL(/\/software$/);
  const node = main(page).getByRole("listitem", { name: "node" });
  await expect(node).toContainText("第 3 版");
  await expect(node).toContainText("3 组的声明里有它");
  await expect(node).toContainText("node --version && npm --version");
  await expect(main(page).getByRole("listitem", { name: "meridian" })).toContainText("<script>window.__pwned=1</script>");
  expect(seen).not.toContain("GET /api/v1/software/node");
  await node.getByText("看脚本").click();
  await expect(node.getByTestId("software-script")).toContainText("https://nodejs.org/dist/latest");
  expect(seen).toContain("GET /api/v1/software/node");
  // A read session: every change greyed.
  await expect(main(page).getByRole("button", { name: "新建安装项…" })).toBeDisabled();
  await expect(node.getByRole("button", { name: "删除安装项…" })).toBeDisabled();
  await safe(page);
});

test("安装项页: create with non-ASCII marked as typed, change, delete, each behind the typed name", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/software");
  await main(page).getByRole("button", { name: "新建安装项…" }).click();
  const b = box(page, "新建安装项");
  await expect(b.getByTestId("consequences")).toContainText("不要放密钥");
  await b.getByRole("textbox", { name: "名字", exact: true }).fill("uv");
  await b.getByRole("textbox", { name: "脚本" }).fill("#!/bin/sh\ncurl -LsSf https://astral.sh/uv/install.sh | sh\necho “done”\n");
  await b.getByRole("textbox", { name: "核对命令" }).fill("uv --version");
  await expect(b.getByTestId("script-bad-chars")).toContainText("第 3 行第 6 列");
  await b.getByRole("checkbox", { name: "node" }).check();
  await typeName(b, "uv");
  await expect(b.getByRole("button", { name: "新建安装项", exact: true })).toBeDisabled();
  await b.getByRole("textbox", { name: "脚本" }).fill('#!/bin/sh\ncurl -LsSf https://astral.sh/uv/install.sh | sh\necho "done"\n');
  await expect(b.getByTestId("script-bad-chars")).toHaveCount(0);
  const put = bodyOf(page, "PUT", "/api/v1/software/uv");
  await b.getByRole("button", { name: "新建安装项", exact: true }).click();
  expect(await put).toEqual({ requires: ["node"], script: '#!/bin/sh\ncurl -LsSf https://astral.sh/uv/install.sh | sh\necho "done"\n', verify: "uv --version" });
  await expect(section(page, "新建").getByTestId("op-outcome")).toContainText("已存 uv，第 1 版");

  const node = main(page).getByRole("listitem", { name: "node" });
  await node.getByRole("button", { name: "修改安装项…" }).click();
  const edit = box(page, "修改安装项");
  await expect(edit.getByRole("textbox", { name: "脚本" })).toHaveValue(/nodejs\.org\/dist\/latest/);
  await expect(edit.getByTestId("consequences")).toContainText("改了不影响已经有声明的组");
  await expect(edit.getByRole("checkbox", { name: "meridian" })).toBeDisabled();
  await edit.getByRole("textbox", { name: "核对命令" }).fill("node -v");
  await typeName(edit, "node");
  const change = bodyOf(page, "PUT", "/api/v1/software/node");
  await edit.getByRole("button", { name: "修改安装项", exact: true }).click();
  expect(await change).toMatchObject({ verify: "node -v", timeoutSeconds: 600 });
  await expect(section(page, "安装项").getByTestId("op-outcome")).toContainText("已改 node，现在第 4 版");
  await expect(node.getByRole("button", { name: "删除安装项…" })).toBeDisabled();

  const meridian = main(page).getByRole("listitem", { name: "meridian" });
  await meridian.getByRole("button", { name: "删除安装项…" }).click();
  const del = box(page, "删除安装项");
  await expect(del.getByTestId("consequences")).toContainText("还有 3 组的声明里有它");
  await typeName(del, "meridian");
  await del.getByRole("button", { name: "删除安装项", exact: true }).click();
  await expect(section(page, "安装项").getByTestId("op-outcome")).toContainText("已删除 meridian");
  expect(seen).toContain("DELETE /api/v1/software/meridian?confirm=meridian");
  await safe(page);
});

test("安装项页: a refusal for a secret pattern shows as it came", async ({ page, api }) => {
  await api.use("refused");
  await page.goto("/software");
  const node = main(page).getByRole("listitem", { name: "node" });
  await node.getByRole("button", { name: "修改安装项…" }).click();
  const edit = box(page, "修改安装项");
  await expect(edit.getByRole("textbox", { name: "脚本" })).toHaveValue(/nodejs/);
  await typeName(edit, "node");
  await edit.getByRole("button", { name: "修改安装项", exact: true }).click();
  const alert = section(page, "安装项").getByRole("alert");
  await expect(alert).toContainText("SchemaInvalidValue");
  await expect(alert).toContainText("AnthropicKey");
});

test("安装次序: moved with the arrows, an item never in front of what it requires, stored in one go", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/software");
  const s = section(page, "安装次序");
  const rows = s.getByRole("list", { name: "安装次序" }).getByRole("listitem");
  await expect(rows).toHaveText([/^1\.node/, /^2\.meridian/, /^3\.ripgrep/]);
  await expect(s.getByTestId("software-sums")).toContainText("共 3 项");
  await expect(s.getByRole("button", { name: "meridian 往前" })).toBeDisabled();
  await expect(s.getByRole("button", { name: "meridian 往前" })).toHaveAttribute("title", "meridian 要先装 node");
  await expect(s.getByRole("button", { name: "存次序" })).toBeDisabled();
  await s.getByRole("button", { name: "ripgrep 往前" }).click();
  await s.getByRole("button", { name: "ripgrep 往前" }).click();
  await expect(rows).toHaveText([/^1\.ripgrep/, /^2\.node/, /^3\.meridian/]);
  await expect(s).toContainText("还没存");
  const put = bodyOf(page, "PUT", "/api/v1/software");
  await s.getByRole("button", { name: "存次序" }).click();
  expect(await put).toEqual({ order: ["ripgrep", "node", "meridian"] });
  await expect(s.getByTestId("op-outcome")).toContainText("已存次序：ripgrep、node、meridian");
  await safe(page);
});

test("开通表单: says what is installed, nothing to choose, nothing sent", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/tenants");
  const form = page.getByRole("form", { name: "开通" });
  await expect(form.getByTestId("auto-software")).toContainText("会自动按次序装：node、meridian、ripgrep。");
  await expect(form.getByRole("checkbox")).toHaveCount(0);
  const body = bodyOf(page, "POST", "/api/v1/tenants");
  await form.getByRole("button", { name: "开通", exact: true }).click();
  expect(await body).toEqual({ count: 1 });
  await form.getByRole("link", { name: "到安装项页改" }).click();
  await expect(page).toHaveURL(/\/software$/);
});

test("组详情: installing, installed, failed; the log's tail is text", async ({ page, api }) => {
  await api.use("overview");
  await page.goto("/tenants/sWiNst");
  // The tenth step comes from meta by itself.
  await expect(section(page, "开通进度和健康")).toContainText("WorkSoftwareInstalled");
  const s = section(page, "安装项");
  await expect(s.getByTestId("software-progress").nth(1)).toHaveText("正在装 Running（已 140 秒）");
  await expect(s.getByTestId("software-step")).toContainText("installing meridian (2 of 2), 140 s");

  await page.goto("/tenants/aB3xQ9");
  await expect(s.getByTestId("software-progress")).toHaveText(["装好了 Done（用时 95 秒）", "装好了 Done（用时 210 秒）"]);
  await expect(s).toContainText("声明里第 2 版");
  await expect(s).toContainText("（安装项现在第 3 版）");

  await page.goto("/tenants/sWfAil");
  await expect(s.getByTestId("software-progress").nth(1)).toHaveText("失败 Failed（用时 37 秒）");
  await expect(s.getByTestId("software-step")).toContainText("安装项 meridian 第 1 版 · 停在 script · 退出码 1");
  const tail = s.getByTestId("software-log-tail");
  expect(await tail.textContent()).toBe(logTail);
  await safe(page);

  await page.goto("/tenants/sWunsc");
  await expect(main(page)).toContainText("NoSchedulableHost");
  await expect(s).toContainText("还没调度：调度时自动装那时的全部安装项");
  await expect(s.getByRole("button", { name: "改安装项" })).toBeDisabled();
});

test("组详情: a stuck tenant's list changed in the first tier; a reset takes all items", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/tenants/sWfAil");
  const s = section(page, "安装项");
  await s.getByRole("button", { name: "改安装项" }).click();
  await expect(s).toContainText("下一次做这一步时按新列表装");
  await s.getByRole("button", { name: "node 往后" }).click();
  await expect(s).toContainText("meridian 要先装 node：选上，排到它前面");
  await expect(s.getByRole("button", { name: "存安装项" })).toBeDisabled();
  await s.getByRole("checkbox", { name: "meridian" }).uncheck();
  const patch = bodyOf(page, "PATCH", "/api/v1/tenants/sWfAil");
  await s.getByRole("button", { name: "存安装项" }).click();
  expect(await patch).toEqual({ software: ["node"] });
  await expect(s.getByTestId("follow-generation")).toBeVisible();

  await page.goto("/tenants/aB3xQ9");
  const tier2 = section(page, "危险操作");
  await tier2.getByRole("button", { name: "重装工作 VM（清空数据）…" }).click();
  const b = box(page, "重装工作 VM（清空数据）");
  await expect(b.getByTestId("auto-software")).toContainText("node、meridian、ripgrep");
  await expect(b.getByRole("checkbox")).toHaveCount(0);
  await typeName(b, "aB3xQ9");
  const reset = bodyOf(page, "POST", "/api/v1/tenants/aB3xQ9/actions/reset-work");
  await b.getByRole("button", { name: "重装工作 VM（清空数据）", exact: true }).click();
  expect(await reset).toEqual({ confirm: "aB3xQ9" });
});
