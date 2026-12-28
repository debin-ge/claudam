// The work VM's monitoring tab (11 §5 "监控", 06 M14-19 「页面」): five
// ranges, five charts, the memory note, no disk usage, and the errors.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { answer, encodeReply, fixtureTenants, scenarios } from "../fixtures/scenarios";
import { MEMORY_NOTE, TenantMetrics } from "./TenantMetrics";

function serve() {
  const urls: string[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    urls.push(input);
    const r = answer(scenarios.overview, init?.method ?? "GET", input, 0);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return urls;
}

function show(id: string) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const t = fixtureTenants.find((x) => x.id === id)!;
  return render(
    <QueryClientProvider client={qc}>
      <TenantMetrics t={t} />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe("TenantMetrics", () => {
  it("draws five charts for an hour, then each range on request", async () => {
    const urls = serve();
    show("aB3xQ9");
    for (const title of ["内存", "网络", "磁盘读写"]) expect(await screen.findByTestId(`chart-${title}`)).toBeTruthy();
    expect(screen.getAllByRole("img")).toHaveLength(5);
    expect(screen.getByText(MEMORY_NOTE)).toBeTruthy();
    expect(screen.queryByText(/磁盘使用率|已用空间/)).toBeNull();
    expect(urls.at(-1)).toContain("/api/v1/tenants/aB3xQ9/metrics/work?range=1h");
    expect(screen.getByRole("button", { name: "1 小时" }).getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByText(/每分钟自动刷新/)).toBeTruthy();
    // Created two days ago (fixtures): no note within the hour.
    expect(screen.queryByTestId("metrics-since")).toBeNull();
    for (const label of ["30 分钟", "24 小时", "3 天", "7 天"]) {
      fireEvent.click(screen.getByRole("button", { name: label }));
      await waitFor(() => expect(screen.getByRole("button", { name: label }).getAttribute("aria-pressed")).toBe("true"));
    }
    await waitFor(() => expect(urls.some((u) => u.endsWith("range=7d"))).toBe(true));
    for (const r of ["30m", "24h", "3d"]) expect(urls.some((u) => u.endsWith(`range=${r}`))).toBe(true);
    expect(await screen.findByText("不自动刷新。", { exact: false })).toBeTruthy();
    // The long ranges add the peak to the CPU chart.
    await waitFor(() => expect(screen.getByLabelText(/CPU.*平均、最大/)).toBeTruthy());
    // 7 days reach back before the tenant was created: the chart starts late, and says why.
    expect((await screen.findByTestId("metrics-since")).textContent).toMatch(/这一组建于.*之前同一编号的 VM 属于别的组/);
  });

  it("shows the value under the pointer", async () => {
    serve();
    show("aB3xQ9");
    const chart = await screen.findByLabelText("网络，收、发");
    chart.getBoundingClientRect = () => ({ left: 0, top: 0, width: 560, height: 180, right: 560, bottom: 180, x: 0, y: 0, toJSON: () => ({}) });
    fireEvent.pointerMove(chart, { clientX: 550, clientY: 50 });
    const readout = screen.getAllByTestId("chart-readout").find((p) => p.textContent?.includes("收"))!;
    expect(readout.textContent).toMatch(/收 [\d.]+ [kMG]?bit\/s/);
  });

  it.each([
    ["uNsCh1", "还没有工作 VM", "NoWorkVM"],
    ["sVaGtD", "这台宿主机的 agent 太旧", "AgentTooOld"],
    ["dG7kLm", "宿主机没连上", "HostDisconnected"],
  ])("explains %s", async (id, title, reason) => {
    serve();
    show(id);
    expect(await screen.findByText(title)).toBeTruthy();
    expect(screen.getByText(reason)).toBeTruthy();
    expect(screen.queryAllByRole("img")).toHaveLength(0);
  });
});
