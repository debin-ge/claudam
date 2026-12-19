// Moving a host's PVE objects to the new names (M11-07, 11 §5, §6): only on
// an old-family host, the host name typed, then the three steps followed.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Host } from "../api/types";
import { conditions } from "../fixtures/build";
import { err, ok } from "../fixtures/common";
import { answer, encodeReply, fixtureHosts, scenarios, type Reply } from "../fixtures/scenarios";
import { HostTier3 } from "./HostTier3";
import { MigrationFollow } from "./MigrateObjects";

const host = fixtureHosts[0]!;
const name = host.name!;
const LABEL = "把 PVE 上的对象迁到新名字";

/** host as one set up before the rename: sdn.zone cczone. */
function legacy(h: Host = host): Host {
  const spec = { ...(h.config!.spec as object), sdn: { zone: "cczone", vnets: { gwout: {}, ccplat: {} } }, pools: ["cc-gw", "cc-tpl", "cc-work"] };
  return { ...h, config: { ...h.config!, spec } };
}

function serve(extra: Record<string, Reply | Reply[]> = {}, live: Record<string, () => Reply> = {}) {
  const seen: { line: string; body?: string }[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    seen.push({ line: `${method} ${input}`, body: init?.body as string | undefined });
    const r = live[`${method} ${input}`]?.() ?? answer({ title: "", routes: { ...scenarios.tier3.routes, ...extra } }, method, input, 0);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return seen;
}

const view = (h: Host) =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <HostTier3 h={h} />
    </QueryClientProvider>,
  );

afterEach(() => vi.unstubAllGlobals());

describe("MigrateObjects", () => {
  it("is not offered on a host already in the new family", () => {
    serve();
    view(host);
    expect(screen.queryByRole("button", { name: `${LABEL}…` })).toBeNull();
  });

  it("sends the typed host name and follows the new generation", async () => {
    const path = `POST /api/v1/hosts/${name}/migrate-objects`;
    const seen = serve({ [path]: ok({ generation: 8, spec: {}, firewallApplyNeeded: true }) });
    view(legacy());
    const open = screen.getByRole("button", { name: `${LABEL}…` }) as HTMLButtonElement;
    await waitFor(() => expect(open.disabled).toBe(false));
    fireEvent.click(open);
    const box = screen.getByRole("form", { name: LABEL });
    const text = within(box).getByTestId("consequences").textContent ?? "";
    expect(text).toContain("只做一次，迁过不能迁回");
    expect(text).toContain("接入点断一会儿");
    expect(text).toContain("已交付的工作 VM 不改名");
    const send = within(box).getByRole("button", { name: LABEL }) as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: name } });
    fireEvent.click(send);
    await waitFor(() => expect(seen.some((r) => r.line === path)).toBe(true));
    expect(JSON.parse(seen.find((r) => r.line === path)!.body!)).toEqual({ confirm: name });
    const follow = await screen.findByTestId("migration-follow");
    expect(follow.textContent).toContain("已存为第 8 版");
  });

  it("is greyed until the host's configuration has converged", async () => {
    serve();
    const h = legacy();
    const notDone: Host = {
      ...h,
      config: { ...h.config!, status: { ...h.config!.status!, conditions: conditions("HostConfig", { generation: 7, stoppedAt: "SDNReady" }) } },
    };
    view(notDone);
    const open = screen.getByRole("button", { name: `${LABEL}…` }) as HTMLButtonElement;
    await waitFor(() => expect(open.getAttribute("title")).toContain("还没收敛"));
    expect(open.disabled).toBe(true);
  });

  it("shows the refusal as the control plane gives it", async () => {
    const path = `POST /api/v1/hosts/${name}/migrate-objects`;
    serve({ [path]: err(409, "Conflict", "2 resources on metal-test01 are on their way", { reason: "ResourcesInTransit" }) });
    view(legacy());
    const open = screen.getByRole("button", { name: `${LABEL}…` }) as HTMLButtonElement;
    await waitFor(() => expect(open.disabled).toBe(false));
    fireEvent.click(open);
    const box = screen.getByRole("form", { name: LABEL });
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: name } });
    fireEvent.click(within(box).getByRole("button", { name: LABEL }));
    await screen.findByText(/on their way/);
  });
});

describe("MigrationFollow", () => {
  it("lists the three steps and says to apply the firewall once they are done", async () => {
    let now: Host = host;
    serve({}, { [`GET /api/v1/hosts/${name}`]: () => ok(now) });
    const at = (gen: number, stoppedAt?: string): Host => ({
      ...host,
      config: { ...host.config!, generation: gen, status: { ...host.config!.status!, observedGeneration: gen, conditions: conditions("HostConfig", { generation: gen, stoppedAt, stepStatus: "False", stepReason: "InProgress" }) } },
    });
    now = at(8, "ObjectsMigrated");
    const qc = new QueryClient();
    render(
      <QueryClientProvider client={qc}>
        <MigrationFollow host={name} generation={8} />
      </QueryClientProvider>,
    );
    const follow = await screen.findByTestId("migration-follow");
    await waitFor(() => expect(follow.querySelectorAll("li")).toHaveLength(3));
    const states = () => [...follow.querySelectorAll("li")].map((li) => li.getAttribute("data-status"));
    expect(states()).toEqual(["True", "True", "False"]);
    expect(follow.textContent).not.toContain("应用防火墙规则");
    now = at(8);
    await qc.refetchQueries({ queryKey: ["host", name] });
    await waitFor(() => expect(states()).toEqual(["True", "True", "True"]));
    expect(follow.textContent).toContain("点「应用防火墙规则（带自动回退）」");
  });
});
