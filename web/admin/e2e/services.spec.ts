// The services of a work VM (M13, 11 §5) in the built page: opening a port
// behind the tick and the typed id, followed to its generation; the reasons
// none can be opened; copying an address; and read-only.
import type { Page } from "@playwright/test";
import { expect, noInlineStyles, pick, test } from "./support";

const section = (page: Page) =>
  page
    .getByRole("main")
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 2, name: "服务", exact: true }) });
const open = (page: Page) => section(page).getByRole("button", { name: "改服务端口…" });
const box = (page: Page) => page.getByRole("form", { name: "改服务端口" });
const agree = "这个服务自己有认证，或者就是要公开";

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("opens a port: tick, typed id, followed to the generation", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  await expect(section(page).getByTestId("service-3456")).toContainText("aB3xQ9 · 3456");
  await open(page).click();
  const b = box(page);
  const send = b.getByRole("button", { name: "改服务端口", exact: true });
  await b.getByRole("textbox", { name: /确认/ }).fill("aB3xQ9");
  await expect(send).toBeDisabled();
  await b.getByRole("button", { name: "加一个端口" }).click();
  await b.getByRole("textbox", { name: "第 3 行的端口号" }).fill("50051");
  await pick(b.getByRole("combobox", { name: "第 3 行到 VM 的协议" }), "h2c");
  await expect(b.getByTestId("service-effects")).toContainText("新开 50051：网址对整个互联网开放");
  await expect(b.getByRole("checkbox", { name: "第 3 行也收 http://" })).toBeDisabled();
  await expect(send, "not without the tick").toBeDisabled();
  await b.getByRole("textbox", { name: /确认/ }).press("Enter");
  expect(seen.filter((r) => r.startsWith("PUT "))).toEqual([]);
  await b.getByRole("checkbox", { name: agree }).click();
  const sent = page.waitForRequest((r) => r.method() === "PUT");
  await send.click();
  expect((await sent).postDataJSON()).toEqual({
    ports: [
      { port: 3456, protocol: "http", plainHttp: false, note: "meridian" },
      { port: 8443, protocol: "https", plainHttp: false, note: "" },
      { port: 50051, protocol: "h2c", plainHttp: false, note: "" },
    ],
  });
  await expect(section(page).getByTestId("follow-generation")).toHaveText("agent 已采纳第 5 版", { timeout: 15_000 });
  await noInlineStyles(page);
});

test("copies an address, and the tenant's text has it", async ({ page, api, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await api.use("followUp");
  await page.goto("/tenants/aB3xQ9");
  const row = section(page).getByTestId("service-3456");
  await row.getByRole("button", { name: /^复制 / }).click();
  await expect(row.getByText("已复制")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("https://ab3xq93456.claudam.example");
  await page.getByText("看内容（用户名区分大小写，照原样发）").click();
  const text = page.getByTestId("tenant-message");
  await expect(text).toContainText("https://ab3xq93456.claudam.example   -> port 3456 on your VM");
  await expect(text).toContainText("Running tunnels or similar tools");
});

test("each reason with its next step", async ({ page, api }) => {
  await api.use("overview");
  for (const [id, reason, next] of [
    ["sVtPLd", "GatewayTemplateTooOld", "先用新的网关模板重建网关"],
    ["sVaGtD", "AgentTooOld", "升级 agent"],
    ["sVoFfX", "ServicesDisabled", "先打开这个功能"],
    ["sWiNst", "NotDelivered", "第一次 Ready"],
  ] as const) {
    await page.goto(`/tenants/${id}`);
    const b = section(page).getByTestId("services-blocked");
    await expect(b).toContainText(reason);
    await expect(b).toContainText(next);
  }
});

test("a Meridian: marked in place, stopped, and the ports a restore left closed", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/tenants/sVmErD");
  await expect(section(page).getByTestId("service-3456")).toContainText("平台核对密钥 · 2 把，最近使用");
  await section(page).getByRole("button", { name: "停掉 Meridian 入口…" }).click();
  const stop = page.getByRole("form", { name: "停掉 Meridian 入口" });
  await expect(stop.getByTestId("consequences")).toContainText("密钥都留着");
  await stop.getByRole("textbox", { name: /确认/ }).fill("sVmErD");
  await stop.getByRole("button", { name: "停掉 Meridian 入口", exact: true }).click();
  await expect(section(page).getByTestId("op-outcome")).toContainText("已停掉");
  expect(seen).toContain("PUT /api/v1/tenants/sVmErD/meridian/frozen");

  await page.goto("/tenants/sVhElD");
  await expect(section(page).getByTestId("services-held")).toContainText("3456、8080 先停着");
  await open(page).click();
  const b = box(page);
  await b.getByRole("checkbox", { name: "第 1 行是 Meridian" }).click();
  await expect(b.getByRole("combobox", { name: "第 1 行到 VM 的协议" })).toContainText("http");
  await expect(b.getByRole("combobox", { name: "第 1 行到 VM 的协议" })).toBeDisabled();
  await expect(b.getByText("没选，接着停着")).toHaveCount(1);
  await b.getByRole("textbox", { name: /确认/ }).fill("sVhElD");
  const sent = page.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/services"));
  await b.getByRole("button", { name: "改服务端口", exact: true }).click();
  expect((await sent).postDataJSON()).toEqual({
    ports: [
      { port: 3456, protocol: "http", plainHttp: false, note: "", meridian: true },
      { port: 8080, protocol: "http", plainHttp: false, note: "docs" },
    ],
  });
  await noInlineStyles(page);
});

test("只读: greyed, with the reason", async ({ page, api }) => {
  await api.use("readOnly");
  await page.goto("/tenants/aB3xQ9");
  await expect(open(page)).toBeDisabled();
  await expect(section(page).getByTestId("gate")).toContainText("控制面只读");
});
