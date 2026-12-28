// The opening form (11 §5): what is installed is said, not chosen (08
// §5.24); changing the form after a lost answer is a new submission, with a
// new key.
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

describe("OpenTenants", () => {
  it("says which install items go in, in their order, and leaves nothing to choose", async () => {
    const sent = serve("followUp");
    form();
    await waitFor(() => expect(screen.getByTestId("auto-software").textContent).toContain("会自动按次序装：node、meridian、ripgrep。"));
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.getByRole("link", { name: "到安装项页改" }).getAttribute("href")).toBe("/software");
    fireEvent.click(open());
    await waitFor(() => expect(posts(sent)).toHaveLength(1));
    expect(posts(sent)[0]!.body).toEqual({ count: 1 });
  });

  it("says that nothing is installed while there are no items", async () => {
    serve("followUp", { "GET /api/v1/software": { status: 200, body: { items: [] } } });
    form();
    await waitFor(() => expect(screen.getByTestId("auto-software").textContent).toContain("没有安装项：什么都不装"));
  });

  it("changing the form after a lost answer is a new submission", async () => {
    const sent = serve("openRetry");
    form();
    fireEvent.click(open());
    await screen.findByRole("button", { name: "用同一个幂等键重试" });
    fireEvent.change(screen.getByRole("textbox", { name: /备注/ }), { target: { value: "客户乙" } });
    expect(screen.getByText(/改过表单，这次是新的开通/)).toBeTruthy();
    fireEvent.click(open());
    await waitFor(() => expect(posts(sent)).toHaveLength(2));
    const [first, second] = posts(sent);
    expect(first!.body).toEqual({ count: 1 });
    expect(second!.body).toEqual({ count: 1, note: "客户乙" });
    expect(second!.key).not.toBe(first!.key);
  });
});
