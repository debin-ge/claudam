// The app in and out of the dev server (11 §8.1): no login page and no log
// out in the dev server, its banner, and a lost session shown there rather
// than sent to a login page that does not exist.
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { request } from "./api/client";
import { createApp } from "./App";
import { answer, encodeReply, scenarios, type ScenarioName } from "./fixtures/scenarios";
import { DevBanner } from "./components/DevBanner";
import { resetDevSessionExpired } from "./lib/dev";

function serve(name: ScenarioName) {
  const counts = new Map<string, number>();
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const key = `${method} ${input}`;
    const n = counts.get(key) ?? 0;
    counts.set(key, n + 1);
    const r = answer(scenarios[name], method, input, n);
    if (r === null) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
}

function open(path: string, mode: "read" | "write" | null, name: ScenarioName = "overview") {
  serve(name);
  window.history.replaceState(null, "", path);
  const App = createApp(mode === null ? null : { mode, Banner: DevBanner });
  render(<App />);
}

beforeEach(() => resetDevSessionExpired());
afterEach(() => vi.unstubAllGlobals());

describe("dev server mode", () => {
  it("skips the login page, shows the read-only banner and no log out", async () => {
    open("/login", "read");
    expect(await screen.findByRole("alert")).toHaveProperty("textContent", "开发环境 · 连的是真的控制面 · 只读");
    expect(window.location.pathname).toBe("/");
    expect(await screen.findByText("工作区")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "退出" })).toBeNull();
    expect(screen.getByRole("status").textContent).not.toContain("版本不一致");
  });

  it("asks for no one-time code: a 403 ReauthRequired goes to the page as it is", async () => {
    open("/", "write");
    await screen.findByText("工作区");
    const fetch = vi.fn<typeof globalThis.fetch>().mockResolvedValue(
      new Response(JSON.stringify({ error: { code: "Forbidden", message: "x", details: { reason: "ReauthRequired" } } }), { status: 403 }),
    );
    vi.stubGlobal("fetch", fetch);
    await expect(request("POST", "/api/v1/tenants/t1/actions/reinstall")).rejects.toMatchObject({ details: { reason: "ReauthRequired" } });
    expect(screen.queryByRole("form", { name: "重新验证" })).toBeNull();
    expect(fetch).toHaveBeenCalledOnce();
  });

  it("says writable in the banner with WRITES=1", async () => {
    open("/", "write");
    expect((await screen.findByRole("alert")).textContent).toContain("可写");
  });

  it("shows a lost session in the banner and stays on the page", async () => {
    open("/hosts", "read", "unauthorized");
    expect(await screen.findByText(/会话失效：重新运行 make web-dev/, {}, { timeout: 4000 })).toBeTruthy();
    expect(window.location.pathname).toBe("/hosts");
  });
});

describe("outside the dev server", () => {
  it("has no banner, asks for a login, and logs out", async () => {
    open("/hosts", null);
    expect(await screen.findByLabelText("密码")).toBeTruthy();
    expect(screen.getByLabelText("一次性码")).toBeTruthy();
    expect(window.location.pathname).toBe("/login");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("asks for the one-time code when a route wants it", async () => {
    open("/login", null);
    await screen.findByLabelText("密码");
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>().mockResolvedValue(
        new Response(JSON.stringify({ error: { code: "Forbidden", message: "x", details: { reason: "ReauthRequired" } } }), { status: 403 }),
      ),
    );
    const result = request("POST", "/api/v1/tenants/t1/actions/reinstall").catch((e: unknown) => e);
    expect(await screen.findByRole("form", { name: "重新验证" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    expect(await result).toMatchObject({ details: { reason: "ReauthRequired" } });
  });
});

// 2026-12-20 (11 §5): the audit log and the backup records left the system
// page for 记录; the system page is a group of its own.
describe("the record pages", () => {
  it("lists the audit log and the backup records under 记录, and the system page alone", async () => {
    open("/audit", "read");
    expect(await screen.findByRole("heading", { name: "审计日志", level: 1 })).toBeTruthy();
    const nav = screen.getByRole("navigation", { name: "导航" });
    // The label alone, without the number of requests waiting after 申请.
    const links = [...nav.querySelectorAll("a")].map((a) => [...a.childNodes].find((n) => n.nodeType === Node.TEXT_NODE)?.textContent);
    expect(links).toEqual(["总览", "组", "宿主机", "代理池", "模板", "安装项", "用户", "申请", "公告", "事件", "审计日志", "备份记录", "系统"]);
    expect(await screen.findByTestId("audit-log")).toBeTruthy();
    expect((await screen.findByTestId("nav-waiting")).closest("a")?.getAttribute("href")).toBe("/requests");
    expect(screen.getByTestId("nav-waiting").textContent).toBe("3 个待办");
  });

  it("shows no number when no request waits", async () => {
    open("/requests", "read", "portalOff");
    expect(await screen.findByText("没有待批的申请")).toBeTruthy();
    expect(screen.queryByTestId("nav-waiting")).toBeNull();
  });

  it("shows the backup records on their own page", async () => {
    open("/backups", "read");
    expect(await screen.findByRole("heading", { name: "备份记录", level: 1 })).toBeTruthy();
  });

  it("no longer puts the audit log or the backup records on the system page", async () => {
    open("/system", "read");
    expect(await screen.findByRole("heading", { name: "系统", level: 1 })).toBeTruthy();
    expect(await screen.findByText("登录")).toBeTruthy();
    expect(screen.queryByTestId("audit-log")).toBeNull();
    expect(screen.queryByRole("heading", { name: "审计日志" })).toBeNull();
  });
});

