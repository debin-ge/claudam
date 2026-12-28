// The opening form with install items (11 §5, M10-07): the field is not
// there while no item exists; the chosen items go in their order; changing
// them after a lost answer is a new submission, with a new key.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { answer, encodeReply, scenarios, type Reply } from "../fixtures/scenarios";
import { OpenTenants } from "./OpenTenants";

interface Sent {
  method: string;
  url: string;
  body: unknown;
  key: string | null;
}

function serve(scenario: keyof typeof scenarios, extra: Record<string, Reply> = {}) {
  const sent: Sent[] = [];
  const counts = new Map<string, number>();
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const key = new Headers(init?.headers).get("Idempotency-Key");
    sent.push({ method, url: input, body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined, key });
    const k = `${method} ${input}`;
    const n = counts.get(k) ?? 0;
    counts.set(k, n + 1);
    const r = extra[k] ?? answer(scenarios[scenario], method, input, n);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return sent;
}

function form() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <OpenTenants />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const posts = (sent: Sent[]) => sent.filter((s) => s.method === "POST");
const open = () => screen.getByRole("button", { name: /^(开通|用同一个幂等键重试)$/ });

afterEach(() => vi.unstubAllGlobals());

describe("OpenTenants with install items", () => {
  it("has no install item field while none exists", async () => {
    const sent = serve("followUp", { "GET /api/v1/software": { status: 200, body: { items: [] } } });
    form();
    await waitFor(() => expect(sent.some((s) => s.url === "/api/v1/software")).toBe(true));
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByRole("group", { name: "安装项" })).toBeNull();
    fireEvent.click(open());
    await waitFor(() => expect(posts(sent)).toHaveLength(1));
    expect(posts(sent)[0]!.body).toEqual({ count: 1 });
  });

  it("sends the chosen items in their order, with what they require in front", async () => {
    const sent = serve("followUp");
    form();
    fireEvent.click(await screen.findByRole("checkbox", { name: "meridian" }));
    fireEvent.click(screen.getByRole("button", { name: "node 往后" }));
    expect(open()).toHaveProperty("disabled", true);
    fireEvent.click(screen.getByRole("button", { name: "node 往前" }));
    fireEvent.click(open());
    await waitFor(() => expect(posts(sent)).toHaveLength(1));
    expect(posts(sent)[0]!.body).toEqual({ count: 1, software: ["node", "meridian"] });
  });

  it("changing the items after a lost answer is a new submission", async () => {
    const sent = serve("openRetry");
    form();
    fireEvent.click(await screen.findByRole("checkbox", { name: "node" }));
    fireEvent.click(open());
    await screen.findByRole("button", { name: "用同一个幂等键重试" });
    fireEvent.click(screen.getByRole("checkbox", { name: "meridian" }));
    expect(screen.getByText(/改过表单，这次是新的开通/)).toBeTruthy();
    fireEvent.click(open());
    await waitFor(() => expect(posts(sent)).toHaveLength(2));
    const [first, second] = posts(sent);
    expect(first!.body).toEqual({ count: 1, software: ["node"] });
    expect(second!.body).toEqual({ count: 1, software: ["node", "meridian"] });
    expect(second!.key).not.toBe(first!.key);
  });
});
