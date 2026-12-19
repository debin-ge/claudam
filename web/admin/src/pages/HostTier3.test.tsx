// The third tier of a host (11 §6): the checks of 09 §5 listed before each
// operation, and HostConfig sent as a merge patch bound to the generation
// the box opened with.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Host, StatusBrief, TemplateRow, TenantRow } from "../api/types";
import { answer, encodeReply, fixtureHosts, scenarios, type Reply } from "../fixtures/scenarios";
import { pickOption } from "../test-utils";
import { BACKUP_FRESH_MS, HostTier3, PreChecks } from "./HostTier3";

const host = fixtureHosts[0]!;
const name = host.name!;
const NOW = Date.parse("2026-12-17T12:00:00Z");

function seeded(opts: { tenants: Partial<TenantRow>[]; templates: Partial<TemplateRow>[]; lastOkAt: string | null }) {
  const qc = new QueryClient({ defaultOptions: { queries: { enabled: false } } });
  qc.setQueryData(["tenants", { host: name }], opts.tenants);
  qc.setQueryData(["templates"], { templates: opts.templates });
  const brief: StatusBrief = { controller: { id: "c", epoch: 1, epochLabel: "1", readOnly: null, version: "t" }, backup: { lastOkAt: opts.lastOkAt } };
  qc.setQueryData(["status", "brief"], brief, { updatedAt: NOW });
  return qc;
}

const marks = () =>
  within(screen.getByTestId("pre-checks"))
    .getAllByRole("listitem")
    .map((li) => `${li.getAttribute("data-mark")} ${li.textContent}`);

afterEach(() => vi.unstubAllGlobals());

describe("PreChecks", () => {
  it("is all ticks when nothing is moving and the backup is fresh", () => {
    const qc = seeded({
      tenants: [
        { id: "aaaaaa", host: name, phase: "Ready", generation: 3, observedGeneration: 3 },
        // Elsewhere, and gone: neither counts.
        { id: "bbbbbb", host: "metal-test02", phase: "Converging", generation: 2, observedGeneration: 1 },
        { id: "cccccc", host: name, phase: "Purged", generation: 4, observedGeneration: 3 },
        // Refused by the agent: it never adopts this generation, and it is not moving.
        { id: "ffffff", host: name, phase: "Failed", generation: 2, observedGeneration: 1 },
      ],
      templates: [
        { host: name, name: "gw", state: "Present", phase: "Ready", generation: 1, observedGeneration: 1 },
        { host: name, name: "old", state: "Present", phase: "Failed", generation: 2, observedGeneration: 1 },
      ],
      lastOkAt: new Date(NOW - 10 * 60_000).toISOString(),
    });
    render(
      <QueryClientProvider client={qc}>
        <PreChecks h={host} />
      </QueryClientProvider>,
    );
    const m = marks();
    expect(m.every((x) => x.startsWith("ok "))).toBe(true);
    expect(m.join("\n")).toContain("没有组在开通、更新或删除");
    expect(m.join("\n")).toContain("没有模板在建");
    expect(m.join("\n")).toContain("防火墙没有未决的事务");
    expect(m.join("\n")).not.toContain("通知");
  });

  it("warns of tenants and templates on the move, an open transaction, a run, an old backup, and before a reboot", () => {
    const qc = seeded({
      tenants: [
        { id: "aaaaaa", host: name, phase: "Converging", generation: 3, observedGeneration: 3 },
        // Ready but the agent has not adopted the new generation yet.
        { id: "dddddd", host: name, phase: "Ready", generation: 4, observedGeneration: 3 },
        { id: "eeeeee", host: name, phase: "PendingDeletion", generation: 2, observedGeneration: 2 },
      ],
      templates: [
        { host: name, name: "work-new", state: "Present", phase: "Building", generation: 1, observedGeneration: 1 },
        { host: name, name: "gw-old", state: "Absent", phase: "Deleting", generation: 2, observedGeneration: 1 },
      ],
      lastOkAt: new Date(NOW - BACKUP_FRESH_MS - 60_000).toISOString(),
    });
    const h: Host = {
      ...host,
      agentUpgrade: { running: true, version: "b2c3d4e" },
      config: {
        ...host.config!,
        status: {
          ...host.config!.status!,
          firewall: { ...host.config!.status!.firewall!, transaction: { id: "tx-9", state: "PendingConfirm" } },
        },
      },
    };
    render(
      <QueryClientProvider client={qc}>
        <PreChecks h={h} reboot />
      </QueryClientProvider>,
    );
    const m = marks();
    expect(m).toEqual([
      expect.stringMatching(/^warn .*2 组还没收敛（aaaaaa、dddddd）/),
      expect.stringMatching(/^warn .*模板 work-new 还在建/),
      expect.stringMatching(/^warn .*未决的事务 tx-9/),
      expect.stringMatching(/^warn .*agent 正在升级到 b2c3d4e/),
      expect.stringMatching(/^warn .*超过 1 小时/),
      expect.stringMatching(/^warn .*先通知这台宿主机上的租户/),
    ]);
  });

  it("says when there is no good backup at all", () => {
    const qc = seeded({ tenants: [], templates: [], lastOkAt: null });
    render(
      <QueryClientProvider client={qc}>
        <PreChecks h={host} />
      </QueryClientProvider>,
    );
    expect(marks()).toContainEqual(expect.stringMatching(/^warn .*还没有成功的备份/));
  });
});

/** Answers from the tier3 scenario; `live` answers a route from the test's own state. */
function serve(extra: Record<string, Reply | Reply[]> = {}, live: Record<string, () => Reply> = {}) {
  const seen: { line: string; body?: string; ifMatch?: string; type?: string }[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const h = new Headers(init?.headers);
    seen.push({ line: `${method} ${input}`, body: init?.body as string | undefined, ifMatch: h.get("If-Match") ?? undefined, type: h.get("Content-Type") ?? undefined });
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

async function openBox(label: string) {
  const open = screen.getByRole("button", { name: `${label}…` }) as HTMLButtonElement;
  await waitFor(() => expect(open.disabled).toBe(false));
  fireEvent.click(open);
  return screen.getByRole("form", { name: label });
}

describe("HostConfigEdit", () => {
  it("sends only the change, with the generation it opened with, after the host name", async () => {
    const seen = serve();
    render(
      <QueryClientProvider client={new QueryClient()}>
        <HostTier3 h={host} />
      </QueryClientProvider>,
    );
    const open = screen.getByRole("button", { name: "编辑宿主机配置…" });
    await waitFor(() => expect((open as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(open);
    const box = screen.getByRole("form", { name: "编辑宿主机配置" });
    const editor = within(box).getByRole("textbox", { name: "宿主机配置（JSON）" }) as HTMLTextAreaElement;
    expect(JSON.parse(editor.value)).toEqual(host.config!.spec);
    expect(within(box).getByText("没改任何一项")).toBeTruthy();

    fireEvent.change(editor, { target: { value: "{ not json" } });
    expect(within(box).getByText(/不是合法的 JSON/)).toBeTruthy();

    const spec = structuredClone(host.config!.spec) as { policies: { retryBudget: number }; firewall: { extraRules: unknown[] }; ssh: Record<string, unknown> };
    spec.policies.retryBudget = 7;
    spec.firewall.extraRules = [];
    delete spec.ssh.maxAuthTries;
    fireEvent.change(editor, { target: { value: JSON.stringify(spec, null, 2) } });
    expect(within(box).getByTestId("changed-paths").textContent).toBe("ssh.maxAuthTries、firewall.extraRules、policies.retryBudget");
    expect(within(box).getByTestId("consequences").textContent).toContain("应用防火墙");
    expect(within(box).getByTestId("consequences").textContent).toContain(`按打开时的第 ${host.config!.generation} 版改`);

    const send = within(box).getByRole("button", { name: "编辑宿主机配置" }) as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: name } });
    fireEvent.click(send);
    await waitFor(() => expect(seen.some((r) => r.line.startsWith("PATCH "))).toBe(true));
    const patch = seen.find((r) => r.line.startsWith("PATCH "))!;
    expect(patch.line).toBe(`PATCH /api/v1/hosts/${name}/config`);
    expect(patch.ifMatch).toBe(`"${host.config!.generation}"`);
    expect(patch.type).toBe("application/merge-patch+json");
    expect(JSON.parse(patch.body!)).toEqual({ ssh: { maxAuthTries: null }, firewall: { extraRules: [] }, policies: { retryBudget: 7 } });
    await screen.findByText("已存为第 8 版");
    expect(screen.getByText("防火墙规则变了：要生效，点「应用防火墙规则（带自动回退）」")).toBeTruthy();
  });

  it("declares the first configuration of a host with {} at generation 0", async () => {
    const seen = serve();
    view({ ...host, config: null });
    const box = await openBox("编辑宿主机配置");
    expect((within(box).getByRole("textbox", { name: "宿主机配置（JSON）" }) as HTMLTextAreaElement).value).toBe("{}");
    expect(within(box).queryByText("没改任何一项")).toBeNull();
    expect(within(box).getByTestId("consequences").textContent).toContain("什么都不填就是下发初始值");
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: name } });
    fireEvent.click(within(box).getByRole("button", { name: "编辑宿主机配置" }));
    await waitFor(() => expect(seen.some((r) => r.line.startsWith("PATCH "))).toBe(true));
    const patch = seen.find((r) => r.line.startsWith("PATCH "))!;
    expect(patch.ifMatch).toBe('"0"');
    expect(patch.body).toBe("{}");
  });

  it("warns that ssh.exposure needs the firewall applied too", async () => {
    serve();
    view(host);
    const box = await openBox("编辑宿主机配置");
    const spec = structuredClone(host.config!.spec) as { ssh: Record<string, unknown> };
    spec.ssh.exposure = "Open";
    fireEvent.change(within(box).getByRole("textbox", { name: "宿主机配置（JSON）" }), { target: { value: JSON.stringify(spec) } });
    expect(within(box).getByTestId("changed-paths").textContent).toBe("ssh.exposure");
    expect(within(box).getByTestId("consequences").textContent).toContain("应用防火墙");
  });

  it("has no tooltip saying the host is not enrolled when it is", async () => {
    serve();
    view(host);
    const open = screen.getByRole("button", { name: "编辑宿主机配置…" });
    await waitFor(() => expect((open as HTMLButtonElement).disabled).toBe(false));
    expect(open.getAttribute("title")).toBeNull();
  });
});

describe("AgentUpgrade", () => {
  const library = (installVersion: string) => ({
    status: 200,
    body: {
      installVersion,
      items: [
        { version: "c3", sha256: "c".repeat(64), sizeBytes: 1, schemaRevision: null, minControllerVersion: null, addedAt: "2026-12-16T00:00:00Z" },
        { version: "a1b2c3d", sha256: "a".repeat(64), sizeBytes: 1, schemaRevision: null, minControllerVersion: null, addedAt: "2026-12-10T00:00:00Z" },
        { version: "z0", sha256: "0".repeat(64), sizeBytes: 1, schemaRevision: null, minControllerVersion: null, addedAt: "2026-12-01T00:00:00Z" },
      ],
      failed: [],
    },
  });

  it("does not preselect when the bundled version is the running one, and marks a downgrade", async () => {
    serve({ [`GET /api/v1/artifacts?host=${name}`]: library("a1b2c3d") });
    view(host);
    const box = await openBox("升级 agent 程序");
    const pick = await within(box).findByRole("combobox", { name: "agent 版本" });
    await waitFor(() => expect(within(box).getByText("挑一个要升到的版本")).toBeTruthy());
    expect(pick.textContent).toContain("挑一个版本");
    await pickOption(pick, "z0");
    expect(pick.textContent).toContain("z0");
    expect(within(box).getByTestId("downgrade").textContent).toContain("z0 比现在用的 a1b2c3d 登记得早");
    await pickOption(pick, "c3");
    expect(within(box).queryByTestId("downgrade")).toBeNull();
  });

  it("does not preselect a bundled version older than the running one", async () => {
    serve({ [`GET /api/v1/artifacts?host=${name}`]: library("z0") });
    view(host);
    const box = await openBox("升级 agent 程序");
    const pick = await within(box).findByRole("combobox", { name: "agent 版本" });
    await waitFor(() => expect(within(box).getByText("挑一个要升到的版本")).toBeTruthy());
    expect(pick.textContent).toContain("挑一个版本");
  });
});

describe("ReinstallFollow", () => {
  it("waits for the reinstall to be seen running before saying it ended", async () => {
    const running = { ...host, enrollment: { step: "Reinstall/KeyLogin", error: null, running: true } };
    const done = { ...host, enrollment: { step: "Reinstall/Done", error: null, running: false } };
    let now: Host = host;
    serve({}, { [`GET /api/v1/hosts/${name}`]: () => ({ status: 200, body: now }) });
    const qc = new QueryClient();
    render(
      <QueryClientProvider client={qc}>
        <HostTier3 h={host} />
      </QueryClientProvider>,
    );
    const box = await openBox("重装 agent 程序");
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: name } });
    fireEvent.click(within(box).getByRole("button", { name: "重装 agent 程序" }));
    const follow = await screen.findByTestId("reinstall-follow");
    // The host as it was (step Done of an earlier run) is not this run's end.
    expect(follow.textContent).toContain("等重装开始");
    expect(follow.textContent).not.toContain("重装完");
    await qc.refetchQueries({ queryKey: ["host", name] });
    expect(follow.textContent).toContain("等重装开始");
    now = running;
    await qc.refetchQueries({ queryKey: ["host", name] });
    await waitFor(() => expect(follow.textContent).toContain("在跑：Reinstall/KeyLogin"));
    now = done;
    await qc.refetchQueries({ queryKey: ["host", name] });
    await waitFor(() => expect(follow.textContent).toContain("重装完：Reinstall/Done"));
  });
});

