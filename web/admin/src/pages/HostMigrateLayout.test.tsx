// The layout migration on the host's third tier (11 §6, 04 §15.5): shown in
// the naming-family group of a host set up before the rename, greyed while
// the agent is older than revision 4, sent with the host name typed, and
// followed on the host's enrollment until it ends.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Host } from "../api/types";
import { answer, encodeReply, fixtureHosts, scenarios } from "../fixtures/scenarios";
import { MIN_LAYOUT_REVISION } from "./HostMigrateLayout";
import { HostTier3 } from "./HostTier3";

const name = fixtureHosts[0]!.name!;

/** The fixture host as one set up before the rename: sdn.zone cczone. */
function legacy(h: Host): Host {
  const spec = { ...(h.config!.spec as object), sdn: { zone: "cczone", vnets: { gwout: {}, ccplat: {} } }, pools: ["cc-gw", "cc-tpl", "cc-work"] };
  return { ...h, config: { ...h.config!, spec } };
}
const host = legacy(fixtureHosts[0]!);

afterEach(() => vi.unstubAllGlobals());

function serve(live: Record<string, () => { status: number; body: unknown }> = {}) {
  const seen: { line: string; body?: string }[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    seen.push({ line: `${method} ${input}`, body: init?.body as string | undefined });
    const r = live[`${method} ${input}`]?.() ?? answer({ title: "", routes: scenarios.tier3.routes }, method, input, 0);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return seen;
}

const view = (h: Host, qc = new QueryClient()) =>
  render(
    <QueryClientProvider client={qc}>
      <HostTier3 h={h} />
    </QueryClientProvider>,
  );

describe("MigrateLayout", () => {
  it("is not offered on a host set up after the rename", () => {
    serve();
    view(fixtureHosts[0]!);
    expect(screen.queryByRole("button", { name: "迁移到新布局…" })).toBeNull();
  });

  it("is greyed with the reason while the agent is older than revision 4", () => {
    serve();
    view({ ...host, agent: { ...host.agent!, schemaRevision: MIN_LAYOUT_REVISION - 1 } });
    const open = screen.getByRole("button", { name: "迁移到新布局…" }) as HTMLButtonElement;
    expect(open.disabled).toBe(true);
    expect(screen.getByText(`现在不能做：agent 的修订号是 ${MIN_LAYOUT_REVISION - 1}，要先升级到 ${MIN_LAYOUT_REVISION} 或更高`)).toBeTruthy();
  });

  it("is greyed while an SSH job runs on the host", () => {
    serve();
    view({ ...host, enrollment: { step: "Reinstall/Start", error: null, running: true } });
    expect((screen.getByRole("button", { name: "迁移到新布局…" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("sends the host name typed and follows the migration until it ends", async () => {
    const running = { ...host, enrollment: { step: "MigrateLayout/MoveDirs", error: null, running: true } };
    const done = { ...host, enrollment: { step: "MigrateLayout/Done", error: null, running: false } };
    let now: Host = host;
    const seen = serve({ [`GET /api/v1/hosts/${name}`]: () => ({ status: 200, body: now }) });
    const qc = new QueryClient();
    view(host, qc);
    const open = screen.getByRole("button", { name: "迁移到新布局…" }) as HTMLButtonElement;
    await waitFor(() => expect(open.disabled).toBe(false));
    fireEvent.click(open);
    const box = screen.getByRole("form", { name: "迁移到新布局" });
    expect(box.textContent).toContain("中间停 agent 一会儿");
    expect(box.textContent).toContain("删掉旧的 PVE 用户和角色");
    const send = within(box).getByRole("button", { name: "迁移到新布局" }) as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: name } });
    fireEvent.click(send);
    const follow = await screen.findByTestId("migrate-layout-follow");
    const post = seen.find((r) => r.line === `POST /api/v1/hosts/${name}/migrate-layout`);
    expect(JSON.parse(post!.body!)).toEqual({ confirm: name });
    // The host as it was is not this run's end.
    expect(follow.textContent).toContain("等迁移开始");
    now = running;
    await qc.refetchQueries({ queryKey: ["host", name] });
    await waitFor(() => expect(follow.textContent).toContain("在跑：MigrateLayout/MoveDirs"));
    now = done;
    await qc.refetchQueries({ queryKey: ["host", name] });
    await waitFor(() => expect(follow.textContent).toContain("迁移完：MigrateLayout/Done"));
  });
});
