import { expect, test } from "./support";

test.beforeEach(async ({ api }) => {
  await api.loggedIn();
});

test("manual checks stay separate from the gateway result", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/proxies");
  const row = page.getByRole("row").filter({ hasText: "203.0.113.100:1080" });
  await row.getByRole("button", { name: "连接测试" }).click();
  await expect(row.getByRole("status")).toContainText("SOCKS5 认证通过 · 48 ms");
  await row.getByRole("button", { name: "质量检测" }).click();
  await expect(row.getByRole("status")).toContainText("出口一致 · 成功 2/2");
  await expect(row.getByRole("status")).toContainText("198.51.100.201");
  await expect(row).toContainText("198.51.100.200");
  expect(seen).toContain("POST /api/v1/proxies/100/test");
  expect(seen).toContain("POST /api/v1/proxies/100/quality");
  const bad = page.getByRole("row").filter({ hasText: "203.0.113.103:1080" });
  await bad.getByRole("button", { name: "连接测试" }).click();
  await expect(bad.getByRole("status")).toContainText("代理认证失败");
});

test("edit only changed fields and confirm deletion by id", async ({ page, api }) => {
  const seen = await api.use("followUp");
  await page.goto("/proxies");
  const assigned = page.getByRole("row").filter({ hasText: "203.0.113.101:1080" });
  await expect(assigned.getByRole("button", { name: /删除代理/ })).toHaveCount(0);
  await assigned.getByRole("button", { name: /编辑备注/ }).click();
  await expect(page.getByRole("dialog").getByLabel("代理密码")).toHaveCount(0);
  await page.getByRole("button", { name: "取消" }).click();
  const row = page.getByRole("row").filter({ hasText: "203.0.113.100:1080" });
  await row.getByRole("button", { name: "编辑…" }).click();
  const edit = page.getByRole("dialog");
  await expect(edit.getByLabel("代理密码")).toHaveValue("");
  await edit.getByLabel("端口").fill("1081");
  await expect(edit.getByRole("button", { name: "保存修改" })).toBeDisabled();
  await edit.getByLabel("端口").fill("1080");
  await edit.getByLabel("备注").fill("updated");
  const patch = page.waitForRequest((req) => req.method() === "PATCH");
  await edit.getByRole("button", { name: "保存修改" }).click();
  expect((await patch).postDataJSON()).toEqual({ note: "updated" });
  await expect(row).toContainText("代理已更新");
  await row.getByRole("button", { name: "删除代理…" }).click();
  const box = page.getByRole("form", { name: "删除代理" });
  const submit = box.getByRole("button", { name: "删除代理" });
  await box.getByRole("textbox").fill("101");
  await expect(submit).toBeDisabled();
  expect(seen.some((s) => s.startsWith("DELETE "))).toBe(false);
  await box.getByRole("textbox").fill("100");
  await submit.click();
  await expect.poll(() => seen).toContain("DELETE /api/v1/proxies/100?confirm=100");
});

test("re-enabling a used proxy reports its actual rotation state", async ({ page, api }) => {
  await api.use("followUp");
  await page.goto("/proxies");
  const row = page.getByRole("row").filter({ hasText: "203.0.113.106:1080" });
  const patch = page.waitForRequest((req) => req.method() === "PATCH" && req.url().endsWith("/proxies/106"));
  await row.getByRole("button", { name: "重新启用" }).click();
  expect((await patch).postDataJSON()).toEqual({ state: "Free" });
  await expect(row.getByRole("status")).toContainText("本轮已用，下一轮可复用");
});

test("a swap can start a new round when the only Free proxy is still in use", async ({ page, api }) => {
  await api.use("proxyRound");
  await page.goto("/");
  await expect(page.getByText("下一次分配自动换轮，可复用 1 个")).toBeVisible();
  await page.goto("/proxies");
  const occupied = page.getByRole("row").filter({ hasText: "203.0.113.100:1080" });
  await expect(occupied).toContainText("仍被组占用");
  await expect(occupied.getByRole("button", { name: /删除代理/ })).toHaveCount(0);
  await page.goto("/tenants/aB3xQ9");
  await page.getByRole("button", { name: "换一个代理（出口 IP 会变）…" }).click();
  const box = page.getByRole("form", { name: "换一个代理（出口 IP 会变）" });
  await expect(box).toContainText("下一轮可复用 1 个");
  await box.getByRole("textbox", { name: /确认/ }).fill("aB3xQ9");
  await expect(box.getByRole("button", { name: "换一个代理（出口 IP 会变）" })).toBeEnabled();
  await box.getByRole("combobox", { name: "换成哪个代理" }).click();
  const list = page.getByRole("listbox");
  await expect(list.getByRole("option")).toHaveCount(2);
  await list.getByRole("option", { name: /#102 / }).click();
  const patch = page.waitForRequest((req) => req.method() === "PATCH");
  await box.getByRole("button", { name: "换一个代理（出口 IP 会变）" }).click();
  expect((await patch).postDataJSON()).toEqual({ proxy: { id: 102 } });
});
