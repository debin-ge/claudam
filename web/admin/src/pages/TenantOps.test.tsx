// The copy button without a clipboard (an insecure context): it says so.
// The work VM's root password (11 §4.1): shown after the tenant id is
// typed, kept out of the query cache, hidden after 30 seconds, and not
// asked for at all in the dev server.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { answer, encodeReply, fixtureTenants, scenarios, type Reply } from "../fixtures/scenarios";
import { DevModeContext } from "../lib/dev";
import { AccessOps, PASSWORD_SHOWN_MS, TenantActions, TenantTier2 } from "./TenantOps";

describe("AccessOps", () => {
  it("tells that copying failed when the browser has no clipboard", () => {
    const t = fixtureTenants.find((x) => x.access?.login)!;
    expect((navigator as { clipboard?: Clipboard }).clipboard).toBeUndefined();
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { enabled: false } } })}>
        <AccessOps t={t} />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "复制发给租户的内容" }));
    expect(screen.getByText("没复制上，从下面选中复制")).toBeTruthy();
  });
});

// Made up here, never in src/fixtures/.
const PLAIN = "made-up-for-this-test";
const credentials = "GET /api/v1/tenants/aB3xQ9/credentials?confirm=aB3xQ9";

function serve(extra: Record<string, Reply>) {
  const seen: string[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    seen.push(`${method} ${input}`);
    const r = extra[`${method} ${input}`] ?? answer(scenarios.followUp, method, input, 0);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return seen;
}

function wrap(qc: QueryClient, children: ReactNode, dev: "read" | "write" | null = null) {
  return (
    <QueryClientProvider client={qc}>
      <DevModeContext value={dev}>{children}</DevModeContext>
    </QueryClientProvider>
  );
}

const tenant = fixtureTenants.find((x) => x.id === "aB3xQ9")!;
const PASSWORD = "显示工作 VM 的 root 密码";
const openButton = () => screen.getByRole("button", { name: `${PASSWORD}…` }) as HTMLButtonElement;

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("RootPassword", () => {
  it("shows it once the id is typed, keeps it out of the query cache, and hides it after 30 s", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const seen = serve({ [credentials]: { status: 200, body: { id: "aB3xQ9", user: "root", password: PLAIN }, headers: { "Cache-Control": "no-store" } } });
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(wrap(qc, <TenantTier2 t={tenant} />));
    await vi.waitFor(() => expect(openButton().disabled).toBe(false));
    fireEvent.click(openButton());
    const box = screen.getByRole("form", { name: PASSWORD });
    const input = within(box).getByRole("textbox") as HTMLInputElement;
    expect(input.value).toBe("");
    fireEvent.change(input, { target: { value: "AB3XQ9" } });
    fireEvent.submit(box);
    expect(seen.some((r) => r.includes("/credentials"))).toBe(false);

    fireEvent.change(input, { target: { value: "aB3xQ9" } });
    fireEvent.click(within(box).getByRole("button", { name: PASSWORD }));
    expect((await screen.findByTestId("root-password")).textContent).toBe(PLAIN);
    expect(seen.filter((r) => r === credentials)).toHaveLength(1);
    const cached = JSON.stringify(qc.getQueryCache().getAll().map((q) => q.state.data));
    expect(cached).not.toContain(PLAIN);
    // Not asked again while shown.
    expect(openButton().disabled).toBe(true);

    act(() => {
      vi.advanceTimersByTime(PASSWORD_SHOWN_MS);
    });
    expect(screen.queryByTestId("root-password")).toBeNull();
    expect(document.body.textContent).not.toContain(PLAIN);
  });

  it("hides it on 隐藏 and when the page is left", async () => {
    serve({ [credentials]: { status: 200, body: { id: "aB3xQ9", user: "root", password: PLAIN } } });
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(wrap(qc, <TenantTier2 t={tenant} />));
    const show = async () => {
      await vi.waitFor(() => expect(openButton().disabled).toBe(false));
      fireEvent.click(openButton());
      const box = screen.getByRole("form", { name: PASSWORD });
      fireEvent.change(within(box).getByRole("textbox"), { target: { value: "aB3xQ9" } });
      fireEvent.submit(box);
      await screen.findByTestId("root-password");
    };
    await show();
    fireEvent.click(screen.getByRole("button", { name: "隐藏" }));
    expect(screen.queryByTestId("root-password")).toBeNull();
    await show();
    unmount();
    expect(document.body.textContent).not.toContain(PLAIN);
  });

  it("is greyed in the dev server, which never forwards it", async () => {
    const seen = serve({});
    render(wrap(new QueryClient({ defaultOptions: { queries: { retry: false } } }), <TenantTier2 t={tenant} />, "write"));
    await vi.waitFor(() => expect(screen.getAllByTestId("gate").some((g) => g.textContent?.includes("开发环境不转发看密码的请求"))).toBe(true));
    expect(openButton().disabled).toBe(true);
    expect(seen.some((r) => r.includes("/credentials"))).toBe(false);
  });
});

describe("the power of a paid tenant whose term ran out", () => {
  const term = { state: "Suspended" as const, canRenew: false, expiresAt: "2026-12-01T00:00:00Z", retainUntil: "2026-12-08T00:00:00Z" };
  const page = (countdownPaused: boolean) => {
    const bodies: unknown[] = [];
    serve({});
    const plain = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      if (init?.method === "PATCH") {
        bodies.push(JSON.parse(String(init.body)));
        return new Response(JSON.stringify({ generation: 9 }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return plain(input, init);
    });
    render(wrap(new QueryClient({ defaultOptions: { queries: { retry: false } } }), <TenantActions t={{ ...tenant, term: { ...term, countdownPaused } }} />));
    return bodies;
  };
  it("lets the operator lift their own stop, and nothing else", async () => {
    const bodies = page(true);
    const lift = screen.getByRole("button", { name: "解除停机限制" }) as HTMLButtonElement;
    await vi.waitFor(() => expect(lift.disabled).toBe(false));
    expect(screen.queryByRole("button", { name: "开机" })).toBeNull();
    fireEvent.click(lift);
    await vi.waitFor(() => expect(bodies).toEqual([{ work: { power: "Unmanaged" } }]));
  });
  it("offers no power at all without one", () => {
    page(false);
    expect(screen.queryByRole("button", { name: /解除停机限制|开机|不管电源/ })).toBeNull();
  });
});
