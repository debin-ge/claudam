// The services block of a tenant (11 §5, 06 M13 「界面」): the addresses,
// the reasons no port can be opened with the next step, and the box.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { TenantDetail } from "../api/types";
import { answer, encodeReply, fixtureTenants, hostile, scenarios, type ScenarioName } from "../fixtures/scenarios";
import { TenantServices } from "./TenantServices";

interface Sent {
  method: string;
  url: string;
  body: unknown;
}

function serve(scenario: ScenarioName = "followUp") {
  const sent: Sent[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    sent.push({ method, url: input, body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined });
    const r = answer(scenarios[scenario], method, input, 0);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return sent;
}

const tenant = (id: string) => fixtureTenants.find((t) => t.id === id)!;

function show(t: TenantDetail) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <TenantServices t={t} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const writes = (sent: Sent[]) => sent.filter((s) => s.method !== "GET");
const opener = () => screen.getByRole("button", { name: "改服务端口…" }) as HTMLButtonElement;
const box = () => screen.getByRole("form", { name: "改服务端口" });
const send = () => within(box()).getByRole("button", { name: "改服务端口" }) as HTMLButtonElement;
const check = (name: string | RegExp) => within(box()).getByRole("checkbox", { name });
const type = (name: string, value: string) => fireEvent.change(within(box()).getByRole("textbox", { name }), { target: { value } });
const effects = () => within(box()).getByTestId("service-effects").textContent;
const agree = "这个服务自己有认证，或者就是要公开";
/** Types the tenant id: from here on only the list itself keeps the button grey. */
const typeID = (id: string) => fireEvent.change(within(box()).getByRole("textbox", { name: /确认/ }), { target: { value: id } });

afterEach(() => vi.unstubAllGlobals());

describe("TenantServices", () => {
  it("shows id and port apart, the address as given with a copy button, and opens it without a referrer", () => {
    serve();
    show(tenant("aB3xQ9"));
    const row = screen.getByTestId("service-3456");
    expect(row.textContent).toContain("aB3xQ9 · 3456");
    expect(row.textContent).toContain("只收 HTTPS");
    expect(row.textContent).toContain("已生效");
    expect(row.textContent).toContain("meridian");
    const link = within(row).getByRole("link") as HTMLAnchorElement;
    expect(link.getAttribute("href")).toBe("https://ab3xq93456.claudam.example");
    expect(link.rel).toBe("noopener noreferrer");
    fireEvent.click(within(row).getByRole("button", { name: "复制 https://ab3xq93456.claudam.example" }));
    expect(within(row).getByText("没复制上，选中网址复制")).toBeTruthy();
    expect(screen.queryByTestId("services-blocked")).toBeNull();
  });

  it("not on the gateway yet, http:// taken, and an untrusted note as text", () => {
    serve();
    const { container } = show(tenant("sVpLnA"));
    expect(screen.getByTestId("service-3456").textContent).toContain("也收明文 http://");
    expect(screen.getByTestId("service-3456").textContent).toContain("正在生效");
    expect(screen.getByTestId("service-50051").textContent).toContain(hostile);
    expect(container.querySelector("script, img")).toBeNull();
  });

  it.each([
    ["sWiNst", "NotDelivered", "等这一组第一次 Ready", true],
    ["sVtPLd", "GatewayTemplateTooOld", "网关克隆自 gw-2026-12", true],
    ["sVaGtD", "AgentTooOld", "升级 agent", false],
    ["sVoFfX", "ServicesDisabled", "services-on", false],
  ])("%s: %s with the next step; what is open can still be closed", (id, reason, next, greyed) => {
    serve();
    show(tenant(id));
    const b = screen.getByTestId("services-blocked");
    expect(b.textContent).toContain(reason);
    expect(b.textContent).toContain(next);
    expect(opener().disabled).toBe(greyed);
    expect(within(b).queryByRole("button", { name: "重建网关 VM…" }) !== null).toBe(reason === "GatewayTemplateTooOld");
    if (!greyed) {
      fireEvent.click(opener());
      expect((within(box()).getByRole("button", { name: "加一个端口" }) as HTMLButtonElement).disabled).toBe(true);
    }
  });

  it("opening a port: the consequences, and no button without the tick", async () => {
    const sent = serve();
    show(tenant("aB3xQ9"));
    fireEvent.click(opener());
    typeID("aB3xQ9");
    expect(send().disabled, "nothing changed yet").toBe(true);
    fireEvent.click(within(box()).getByRole("button", { name: "加一个端口" }));
    type("第 3 行的端口号", "7890");
    expect(within(box()).getByText("7890 平台自己要用，换一个")).toBeTruthy();
    type("第 3 行的端口号", "3456");
    expect(within(box()).getByText("3456 前面已经有了")).toBeTruthy();
    type("第 3 行的端口号", "3000");
    type("第 3 行的备注", "demo");
    expect(effects()).toContain("新开 3000：网址对整个互联网开放");
    expect(effects()).toContain("是 Meridian 就勾上");
    expect(effects()).toContain("Updating");
    expect(effects(), "ports were open already").not.toContain("断一次");
    expect(send().disabled).toBe(true);
    fireEvent.click(check(agree));
    expect(send().disabled).toBe(false);
    // Another port than the one ticked for: asked again.
    type("第 3 行的端口号", "3001");
    expect(send().disabled).toBe(true);
    fireEvent.click(check(agree));
    fireEvent.click(send());
    await waitFor(() =>
      expect(writes(sent)).toEqual([
        {
          method: "PUT",
          url: "/api/v1/tenants/aB3xQ9/services",
          body: {
            ports: [
              { port: 3001, protocol: "http", plainHttp: false, note: "demo" },
              { port: 3456, protocol: "http", plainHttp: false, note: "meridian" },
              { port: 8443, protocol: "https", plainHttp: false, note: "" },
            ],
          },
        },
      ]),
    );
    expect(await screen.findByTestId("follow-generation")).toBeTruthy();
  });

  it("closing one needs no tick, and says connections are cut", async () => {
    const sent = serve();
    show(tenant("sVaGtD"));
    fireEvent.click(opener());
    typeID("sVaGtD");
    fireEvent.click(within(box()).getByRole("button", { name: "去掉第 1 行" }));
    expect(effects()).toContain("关掉 3456：新的请求当即 404");
    expect(effects()).toContain("已有的连接会断一次");
    expect(within(box()).queryByRole("checkbox", { name: agree })).toBeNull();
    fireEvent.click(send());
    await waitFor(() => expect(writes(sent).map((s) => s.body)).toEqual([{ ports: [] }]));
  });

  it("http:// is greyed while the host's 80 is closed", () => {
    serve();
    show(tenant("aB3xQ9"));
    fireEvent.click(opener());
    expect(check("第 1 行也收 http://").getAttribute("aria-disabled") ?? check("第 1 行也收 http://").getAttribute("data-disabled")).not.toBeNull();
    expect(box().textContent).toContain("要先放行宿主机的 80");
  });

  it("taking http:// needs the tick; settings alone apply at once, with no version to wait for", async () => {
    const sent = serve();
    show(tenant("sVpLnA"));
    fireEvent.click(opener());
    typeID("sVpLnA");
    fireEvent.click(check("第 2 行也收 http://"));
    expect(effects()).toContain("50051 也收 http://：密钥和内容路上谁都看得到");
    expect(effects()).toContain("马上生效");
    expect(send().disabled).toBe(true);
    fireEvent.click(check(agree));
    fireEvent.click(send());
    expect(await screen.findByText("已改，马上生效；网关不用动")).toBeTruthy();
    expect(screen.queryByTestId("follow-generation")).toBeNull();
    expect(writes(sent)).toHaveLength(1);
  });

  it("a Meridian: how many keys and when, never what they are; marking one needs no other tick", async () => {
    const sent = serve();
    show(tenant("sVmErD"));
    const port = screen.getByTestId("service-3456").textContent;
    expect(port).toContain("Meridian：平台核对密钥 · 2 把，最近使用");
    expect(screen.getByTestId("service-8080").textContent).not.toContain("Meridian");
    fireEvent.click(opener());
    typeID("sVmErD");
    expect(check("第 1 行是 Meridian").getAttribute("aria-disabled") ?? check("第 1 行是 Meridian").getAttribute("data-disabled"), "there is no way back").not.toBeNull();
    fireEvent.click(within(box()).getByRole("button", { name: "去掉第 1 行" }));
    expect(effects()).toContain("3456 是 Meridian：用户的密钥全部作废");
    fireEvent.click(check("第 1 行是 Meridian"));
    expect(effects()).toContain("8080 标成 Meridian：不带平台密钥的请求都会被拒");
    expect(effects()).toContain("请保留 MERIDIAN_API_KEY");
    expect(effects(), "it has an owner").not.toContain("没有归属");
    expect(within(box()).queryByRole("checkbox", { name: agree })).toBeNull();
    fireEvent.click(send());
    await waitFor(() => expect(writes(sent).map((s) => s.body)).toEqual([{ ports: [{ port: 8080, protocol: "http", plainHttp: false, note: "docs", meridian: true }] }]));
  });

  it("stopping the Meridian and opening it again: the id typed, the keys stay", async () => {
    for (const [id, label, frozen, said] of [
      ["sVmErD", "停掉 Meridian 入口", true, "已停掉，密钥都留着"],
      ["sVmFrZ", "恢复 Meridian 入口", false, "已恢复，马上能用"],
    ] as const) {
      const sent = serve();
      const { unmount } = show(tenant(id));
      if (!frozen) expect(screen.getByTestId("service-3456").textContent).toMatch(/入口停掉了.*用户还没有创建密钥/);
      fireEvent.click(screen.getByRole("button", { name: `${label}…` }));
      const b = screen.getByRole("form", { name: label });
      const go = within(b).getByRole("button", { name: label }) as HTMLButtonElement;
      expect(go.disabled).toBe(true);
      fireEvent.change(within(b).getByRole("textbox", { name: /确认/ }), { target: { value: id } });
      fireEvent.click(go);
      expect(await screen.findByText(said)).toBeTruthy();
      expect(writes(sent)).toEqual([{ method: "PUT", url: `/api/v1/tenants/${id}/meridian/frozen`, body: { frozen } }]);
      unmount();
    }
    serve();
    show(tenant("aB3xQ9"));
    expect(screen.queryByRole("button", { name: /Meridian 入口/ })).toBeNull();
  });

  it("after a restore: each port is told what it is, or stays closed", async () => {
    const sent = serve();
    show(tenant("sVhElD"));
    expect(screen.getByTestId("services-held").textContent).toContain("恢复或接管之后，3456、8080 先停着");
    expect(screen.getByTestId("service-3456").textContent).toContain("停着，等你核对");
    fireEvent.click(opener());
    typeID("sVhElD");
    expect(within(box()).getAllByText("没选，接着停着")).toHaveLength(2);
    expect(send().disabled, "nothing said yet").toBe(true);
    // One or the other, never both.
    fireEvent.click(check("第 1 行不是 Meridian，照旧打开"));
    fireEvent.click(check("第 1 行是 Meridian"));
    expect(effects()).toContain("3456 标成 Meridian");
    expect(effects()).toContain("没有归属");
    expect(effects()).not.toContain("照旧打开 3456");
    fireEvent.click(check("第 2 行不是 Meridian，照旧打开"));
    expect(effects()).toContain("照旧打开 8080：谁都能访问");
    fireEvent.click(send());
    await waitFor(() =>
      expect(writes(sent).map((s) => s.body)).toEqual([
        {
          ports: [
            { port: 3456, protocol: "http", plainHttp: false, note: "", meridian: true },
            { port: 8080, protocol: "http", plainHttp: false, note: "docs", held: false },
          ],
        },
      ]),
    );
  });

  it("a tenant being deleted: the addresses answer 404, nothing to change", () => {
    serve();
    show(tenant("pD4lTn"));
    expect(screen.getByText(/这些网址现在都回 404/)).toBeTruthy();
    expect(opener().disabled).toBe(true);
  });

  it("a refusal names the reason", async () => {
    serve("refused");
    show(tenant("aB3xQ9"));
    fireEvent.click(opener());
    typeID("aB3xQ9");
    fireEvent.click(within(box()).getByRole("button", { name: "去掉第 2 行" }));
    fireEvent.click(send());
    const alert = await screen.findByText(/cannot serve ports/);
    expect(alert.closest("[role=alert]")!.textContent).toContain("网关的模板太旧");
  });
});
