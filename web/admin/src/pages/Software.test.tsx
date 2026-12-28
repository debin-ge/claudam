// The install items page (11 §5, M10-07): the list with untrusted
// descriptions as text, a script on request, and the second tier behind
// the typed name: non-ASCII marked while typing, nothing sent until fixed.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { answer, encodeReply, hostile, scenarios } from "../fixtures/scenarios";
import { SoftwarePage } from "./Software";

interface Sent {
  method: string;
  url: string;
  body: unknown;
}

function serve() {
  const sent: Sent[] = [];
  const counts = new Map<string, number>();
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    sent.push({ method, url: input, body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined });
    const k = `${method} ${input}`;
    const n = counts.get(k) ?? 0;
    counts.set(k, n + 1);
    const r = answer(scenarios.followUp, method, input, n);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return sent;
}

function page() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <SoftwarePage />
    </QueryClientProvider>,
  );
}

const writes = (sent: Sent[]) => sent.filter((s) => s.method !== "GET");
const item = (name: string) => screen.findByRole("listitem", { name });
const box = (label: string) => screen.getByRole("form", { name: label });
const confirmField = (b: HTMLElement) => within(b).getByRole("textbox", { name: /确认/ });
const send = (b: HTMLElement, label: string) => within(b).getByRole("button", { name: label }) as HTMLButtonElement;

afterEach(() => vi.unstubAllGlobals());

describe("SoftwarePage", () => {
  it("lists the items with untrusted text as text, and fetches a script only when asked", async () => {
    const sent = serve();
    const { container } = page();
    const node = await item("node");
    expect(node.textContent).toContain("第 3 版");
    expect(node.textContent).toContain("3 组选着");
    expect(node.textContent).toContain("node --version && npm --version");
    expect(node.textContent).toMatch(/SHA-256 [0-9a-f]{64}/);
    expect((await item("meridian")).textContent).toContain(hostile);
    expect((await item("meridian")).textContent).toContain("要先装node");
    expect(node.textContent).not.toContain("要先装");
    expect(container.querySelector("script, img")).toBeNull();
    expect(sent.some((s) => s.url === "/api/v1/software/node")).toBe(false);

    fireEvent.click(within(node).getByRole("button", { name: "看脚本" }));
    const script = await screen.findByTestId("software-script");
    expect(script.textContent).toContain("https://nodejs.org/dist/latest");
    expect(sent.some((s) => s.url === "/api/v1/software/node")).toBe(true);
  });

  it("marks non-ASCII in a new script as typed and sends it only fixed and confirmed", async () => {
    const sent = serve();
    page();
    await item("node");
    fireEvent.click(screen.getByRole("button", { name: "新建安装项…" }));
    const b = box("新建安装项");
    expect(within(b).getByTestId("consequences").textContent).toContain("不要放密钥");
    fireEvent.change(within(b).getByRole("textbox", { name: "名字" }), { target: { value: "uv" } });
    fireEvent.change(within(b).getByRole("textbox", { name: "脚本" }), { target: { value: "#!/bin/sh\necho “done”\n" } });
    fireEvent.change(within(b).getByRole("textbox", { name: "核对命令" }), { target: { value: "uv --version" } });
    expect(within(b).getByTestId("script-bad-chars").textContent).toContain("第 2 行第 6 列");
    expect(within(b).getByTestId("script-bad-chars").textContent).toContain("U+201C");
    expect(b.textContent).toContain("脚本里有 2 个不收的字符");
    fireEvent.change(confirmField(b), { target: { value: "uv" } });
    expect(send(b, "新建安装项").disabled).toBe(true);
    fireEvent.submit(b);
    expect(writes(sent)).toEqual([]);

    fireEvent.change(within(b).getByRole("textbox", { name: "脚本" }), { target: { value: '#!/bin/sh\necho "done"\n' } });
    expect(within(b).queryByTestId("script-bad-chars")).toBeNull();
    expect(send(b, "新建安装项").disabled).toBe(false);
    fireEvent.click(send(b, "新建安装项"));
    await screen.findByText("已存 uv，第 1 版");
    expect(writes(sent)).toEqual([{ method: "PUT", url: "/api/v1/software/uv", body: { script: '#!/bin/sh\necho "done"\n', verify: "uv --version" } }]);
  });

  it("refuses a name that is taken: that is a change, made from the list", async () => {
    serve();
    page();
    await item("node");
    fireEvent.click(screen.getByRole("button", { name: "新建安装项…" }));
    const b = box("新建安装项");
    fireEvent.change(within(b).getByRole("textbox", { name: "名字" }), { target: { value: "node" } });
    expect(b.textContent).toContain("已经有 node");
  });

  it("changes an item from its script as fetched when the box opens", async () => {
    const sent = serve();
    page();
    const node = await item("node");
    fireEvent.click(within(node).getByRole("button", { name: "修改安装项…" }));
    const b = box("修改安装项");
    const script = (await within(b).findByRole("textbox", { name: "脚本" })) as HTMLTextAreaElement;
    expect(script.value).toContain("https://nodejs.org/dist/latest");
    expect(within(b).queryByRole("textbox", { name: "名字" })).toBeNull();
    expect(within(b).getByTestId("consequences").textContent).toContain("改了不影响已经有声明的组");
    fireEvent.change(within(b).getByRole("textbox", { name: "核对命令" }), { target: { value: "node -v" } });
    fireEvent.change(confirmField(b), { target: { value: "node" } });
    fireEvent.click(send(b, "修改安装项"));
    await screen.findByText("已改 node，现在第 4 版");
    const put = writes(sent)[0]!;
    expect(put.url).toBe("/api/v1/software/node");
    expect(put.body).toMatchObject({ verify: "node -v", timeoutSeconds: 600, description: "Node.js 和 npm，官方压缩包的最新版" });
    expect((put.body as { script: string }).script).toBe(script.value);
  });

  it("what an item requires: ticked from the others, sent with it, never in a circle", async () => {
    const sent = serve();
    page();
    const node = await item("node");
    fireEvent.click(screen.getByRole("button", { name: "新建安装项…" }));
    const b = box("新建安装项");
    fireEvent.change(within(b).getByRole("textbox", { name: "名字" }), { target: { value: "uv" } });
    fireEvent.change(within(b).getByRole("textbox", { name: "脚本" }), { target: { value: "x" } });
    fireEvent.change(within(b).getByRole("textbox", { name: "核对命令" }), { target: { value: "true" } });
    fireEvent.click(within(b).getByRole("checkbox", { name: "meridian" }));
    fireEvent.click(within(b).getByRole("checkbox", { name: "node" }));
    fireEvent.click(within(b).getByRole("checkbox", { name: "meridian" }));
    fireEvent.change(confirmField(b), { target: { value: "uv" } });
    fireEvent.click(send(b, "新建安装项"));
    await screen.findByText("已存 uv，第 1 版");
    expect(writes(sent)).toEqual([{ method: "PUT", url: expect.stringMatching(/\/software\/uv$/) as string, body: { requires: ["node"], script: "x", verify: "true" } }]);

    // meridian requires node: node cannot require meridian.
    fireEvent.click(within(node).getByRole("button", { name: "修改安装项…" }));
    const edit = box("修改安装项");
    await within(edit).findByRole("textbox", { name: "脚本" });
    expect(within(edit).queryByRole("checkbox", { name: "node" })).toBeNull();
    expect(within(edit).getByRole("checkbox", { name: "meridian" }).getAttribute("aria-disabled")).toBe("true");
    expect(edit.textContent).toContain("它要先装 node，不能反过来");
  });

  it("does not delete an item another one requires, and says which", async () => {
    serve();
    page();
    const del = within(await item("node")).getByRole("button", { name: "删除安装项…" }) as HTMLButtonElement;
    expect(del.disabled).toBe(true);
    expect(del.title).toBe("meridian 要先装它：先在那里去掉");
  });

  it("deletes behind the typed name, saying who still chooses it", async () => {
    const sent = serve();
    page();
    const meridian = await item("meridian");
    fireEvent.click(within(meridian).getByRole("button", { name: "删除安装项…" }));
    const b = box("删除安装项");
    expect(within(b).getByTestId("consequences").textContent).toContain("还有 3 组选着它");
    fireEvent.change(confirmField(b), { target: { value: "Meridian" } });
    expect(send(b, "删除安装项").disabled).toBe(true);
    fireEvent.change(confirmField(b), { target: { value: "meridian" } });
    fireEvent.click(send(b, "删除安装项"));
    await screen.findByText("已删除 meridian");
    await waitFor(() => expect(writes(sent).map((s) => `${s.method} ${s.url}`)).toEqual(["DELETE /api/v1/software/meridian?confirm=meridian"]));
  });
});
