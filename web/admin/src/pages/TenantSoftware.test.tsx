// A tenant's install items (11 §5, M10-07): installing, installed and
// failed; the log's tail shown as text, never markup; changing the list in
// the first tier, for a delivered tenant and for one not scheduled yet.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { TenantDetail } from "../api/types";
import { answer, encodeReply, fixtureTenants, hostile, logTail, scenarios } from "../fixtures/scenarios";
import { TenantSoftware } from "./TenantSoftware";

interface Sent {
  method: string;
  url: string;
  body: unknown;
}

function serve(scenario: keyof typeof scenarios = "followUp") {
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
      <TenantSoftware t={t} />
    </QueryClientProvider>,
  );
}

const rows = () => within(screen.getByRole("list", { name: "这一组的安装项" })).getAllByRole("listitem");
const progress = () => screen.getAllByTestId("software-progress").map((p) => p.textContent);
const writes = (sent: Sent[]) => sent.filter((s) => s.method !== "GET");

afterEach(() => vi.unstubAllGlobals());

describe("TenantSoftware", () => {
  it("installed: each item with its declared revision, SHA-256 and time; a newer item revision is noted", async () => {
    serve();
    show(tenant("aB3xQ9"));
    expect(rows()).toHaveLength(2);
    expect(progress()).toEqual(["装好了 Done（用时 95 秒）", "装好了 Done（用时 210 秒）"]);
    const [node, meridian] = rows();
    expect(node!.textContent).toContain("声明里第 2 版");
    expect(node!.textContent).toMatch(/脚本 SHA-256 [0-9a-f]{64}/);
    expect(node!.textContent).toContain("核对 node --version && npm --version");
    await waitFor(() => expect(node!.textContent).toContain("（安装项现在第 3 版）"));
    expect(meridian!.textContent).not.toContain("安装项现在");
    expect(screen.queryByTestId("software-step")).toBeNull();
  });

  it("installing: the running item says so, with the step's message", () => {
    serve();
    show(tenant("sWiNst"));
    expect(progress()).toEqual(["装好了 Done（用时 95 秒）", "正在装 Running（已 140 秒）"]);
    expect(screen.getAllByTestId("software-progress")[1]!.className).toContain("text-progress-text");
    const step = screen.getByTestId("software-step");
    expect(step.textContent).toContain("InProgress");
    expect(step.textContent).toContain("installing meridian (2 of 2), 140 s");
    expect(screen.queryByTestId("software-log-tail")).toBeNull();
  });

  it("failed: the item, the stage and exit code, and the log's tail as plain text", () => {
    serve();
    const { container } = show(tenant("sWfAil"));
    expect(progress()).toEqual(["装好了 Done（用时 95 秒）", "失败 Failed（用时 37 秒）"]);
    const step = screen.getByTestId("software-step");
    expect(step.textContent).toContain("RetryBudgetExhausted");
    expect(step.textContent).toContain("安装项 meridian 第 1 版 · 停在 script · 退出码 1");
    const tail = screen.getByTestId("software-log-tail");
    expect(tail.tagName).toBe("PRE");
    expect(tail.textContent).toBe(logTail);
    expect(tail.textContent).toContain(hostile);
    expect(tail.children).toHaveLength(0);
    expect(container.querySelector("script, img")).toBeNull();
  });

  it("a delivered tenant: the new list waits for the next reset, and is sent only with what its items require", async () => {
    const sent = serve();
    show(tenant("aB3xQ9"));
    fireEvent.click(screen.getByRole("button", { name: "改安装项" }));
    expect(screen.getByText(/要到下次重装工作 VM 才用到/)).toBeTruthy();
    await screen.findByTestId("software-sums");
    fireEvent.click(screen.getByRole("button", { name: "node 往后" }));
    expect(screen.getByText("meridian 要先装 node：选上，排到它前面")).toBeTruthy();
    expect(screen.getByRole("button", { name: "存安装项" })).toHaveProperty("disabled", true);
    fireEvent.click(screen.getByRole("checkbox", { name: "meridian" }));
    fireEvent.click(screen.getByRole("button", { name: "存安装项" }));
    await waitFor(() => expect(writes(sent)).toEqual([{ method: "PATCH", url: "/api/v1/tenants/aB3xQ9", body: { software: ["node"] } }]));
    expect(await screen.findByTestId("follow-generation")).toBeTruthy();
  });

  it("not scheduled: a deleted item is marked and must go; the answer has no generation", async () => {
    const sent = serve();
    show(tenant("sWunsc"));
    expect(screen.getByText(/还没调度/)).toBeTruthy();
    await waitFor(() => expect(rows()[1]!.textContent).toContain("安装项已删除"));
    fireEvent.click(screen.getByRole("button", { name: "改安装项" }));
    await screen.findByTestId("software-sums");
    const save = () => screen.getByRole("button", { name: "存安装项" }) as HTMLButtonElement;
    expect(save().disabled).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: "old-tool" }));
    expect(save().disabled).toBe(false);
    fireEvent.click(save());
    await screen.findByText("已改：这一组还没调度，调度时按 node 装");
    expect(writes(sent)).toEqual([{ method: "PATCH", url: "/api/v1/tenants/sWunsc", body: { software: ["node"] } }]);
  });

  it("a refusal for an old agent names the reason", async () => {
    serve("refused");
    show(tenant("sWiNst"));
    fireEvent.click(screen.getByRole("button", { name: "改安装项" }));
    await screen.findByTestId("software-sums");
    fireEvent.click(screen.getByRole("button", { name: "存安装项" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("AgentTooOld");
    expect(alert.textContent).toContain("agent 太旧");
  });

  it("no items chosen and none to choose: says so", () => {
    serve();
    show(tenant("pN0new"));
    expect(screen.getByText("这一组没有选安装项")).toBeTruthy();
  });
});
