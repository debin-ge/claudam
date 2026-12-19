// The second batch of the API on the pages (M9-09, 03 §4.9): the note's
// limits checked as typed, events marked seen a row or a page at a time,
// sessions revoked (also while read-only), and the lists paged back.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ackEvents, noteProblem } from "../api/secondbatch";
import type { TenantDetail } from "../api/types";
import { EventTable } from "../components/EventTable";
import { answer, encodeReply, fixtureTenants, hostile, scenarios, type Reply } from "../fixtures/scenarios";
import { AuditLog, BackupRecords, SessionList } from "./SystemLists";
import { UnseenCritical } from "./Overview";
import { TenantNote } from "./TenantNote";

afterEach(() => vi.unstubAllGlobals());

interface Seen {
  line: string;
  body?: string;
}

/** Answers from a scenario; every request is recorded. */
function serve(routes: Record<string, Reply | Reply[]>) {
  const seen: Seen[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    seen.push({ line: `${method} ${input}`, body: init?.body as string | undefined });
    const r = answer({ title: "", routes }, method, input, 0);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return seen;
}

const view = (ui: ReactNode) =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );

const sent = (seen: Seen[], method: string) => seen.filter((r) => r.line.startsWith(`${method} `));

describe("noteProblem", () => {
  it("counts characters as claudam-control does, not UTF-16 units", () => {
    expect(noteProblem("界".repeat(200))).toBeNull();
    expect(noteProblem("😀".repeat(200))).toBeNull();
    expect(noteProblem("界".repeat(201))).toContain("最多 200 个字，现在 201 个");
    expect(noteProblem("")).toBeNull();
  });
  it("refuses the control characters claudam-control refuses", () => {
    for (const c of ["\n", "\t", "\u0000", "\u007f", "\u0085"]) expect(noteProblem(`a${c}b`), JSON.stringify(c)).toContain("控制字符");
    expect(noteProblem("客户 A（续费到 2027-06）")).toBeNull();
  });
});

describe("TenantNote", () => {
  const t = fixtureTenants.find((x) => x.id === "aB3xQ9")!;

  async function open() {
    const button = screen.getByRole("button", { name: "改备注" }) as HTMLButtonElement;
    await waitFor(() => expect(button.disabled).toBe(false));
    fireEvent.click(button);
    return screen.getByRole("form", { name: "改备注" });
  }

  it("sends only the note, after checking it as typed", async () => {
    const seen = serve(scenarios.secondBatch.routes);
    view(<TenantNote t={t} />);
    const box = await open();
    const input = within(box).getByRole("textbox", { name: "备注" }) as HTMLInputElement;
    const save = within(box).getByRole("button", { name: "保存备注" }) as HTMLButtonElement;
    expect(input.value).toBe(t.note);
    expect(save.disabled).toBe(true);

    fireEvent.change(input, { target: { value: "界".repeat(201) } });
    expect(within(box).getByTestId("note-hint").textContent).toContain("最多 200 个字");
    expect(save.disabled).toBe(true);

    fireEvent.change(input, { target: { value: "客户乙" } });
    expect(within(box).getByTestId("note-hint").textContent).toBe("3 / 200 字");
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await screen.findByText("备注已改");
    const patch = sent(seen, "PATCH");
    expect(patch.map((r) => r.line)).toEqual(["PATCH /api/v1/tenants/aB3xQ9"]);
    expect(JSON.parse(patch[0]!.body!)).toEqual({ note: "客户乙" });
    expect(screen.queryByRole("form", { name: "改备注" })).toBeNull();
  });

  it("clears the note with an empty string", async () => {
    const seen = serve(scenarios.secondBatch.routes);
    view(<TenantNote t={t} />);
    const box = await open();
    fireEvent.change(within(box).getByRole("textbox", { name: "备注" }), { target: { value: "" } });
    fireEvent.click(within(box).getByRole("button", { name: "保存备注" }));
    await screen.findByText("备注已清掉");
    expect(JSON.parse(sent(seen, "PATCH")[0]!.body!)).toEqual({ note: "" });
  });

  it("is greyed for a read session and for a purged tenant", async () => {
    serve(scenarios.overview.routes);
    const { unmount } = view(<TenantNote t={t} />);
    const button = screen.getByRole("button", { name: "改备注" }) as HTMLButtonElement;
    await waitFor(() => expect(button.title).toContain("只能看"));
    expect(button.disabled).toBe(true);
    unmount();

    serve(scenarios.secondBatch.routes);
    view(<TenantNote t={{ ...t, purgedAt: t.createdAt } as TenantDetail} />);
    const purged = screen.getByRole("button", { name: "改备注" }) as HTMLButtonElement;
    expect(purged.disabled).toBe(true);
    expect(purged.title).toBe("已清除的组不能改备注");
  });
});

describe("EventTable with ack", () => {
  it("marks the shown events not yet seen, all at once", async () => {
    const seen = serve(scenarios.secondBatch.routes);
    view(<EventTable filter={{ acknowledged: "false" }} ack />);
    const all = await screen.findByRole("button", { name: "把列出的标为已看（2 条）" });
    await waitFor(() => expect((all as HTMLButtonElement).disabled).toBe(false));
    expect(screen.getAllByRole("button", { name: "标为已看" })).toHaveLength(2);
    fireEvent.click(all);
    await screen.findByText("标了 2 条");
    const post = sent(seen, "POST");
    expect(post.map((r) => r.line)).toEqual(["POST /api/v1/events/ack"]);
    expect(JSON.parse(post[0]!.body!)).toEqual({ ids: [905, 904] });
  });

  it("marks one row", async () => {
    const seen = serve(scenarios.secondBatch.routes);
    view(<EventTable filter={{ acknowledged: "false" }} ack />);
    await screen.findByRole("button", { name: "把列出的标为已看（2 条）" });
    const row = screen.getAllByRole("button", { name: "标为已看" })[1] as HTMLButtonElement;
    await waitFor(() => expect(row.disabled).toBe(false));
    fireEvent.click(row);
    await waitFor(() => expect(sent(seen, "POST")).toHaveLength(1));
    expect(JSON.parse(sent(seen, "POST")[0]!.body!)).toEqual({ ids: [904] });
  });

  it("shows when the seen ones were marked, with nothing left to mark", async () => {
    serve(scenarios.secondBatch.routes);
    view(<EventTable filter={{ acknowledged: "true" }} ack />);
    const all = (await screen.findByRole("button", { name: "把列出的标为已看（0 条）" })) as HTMLButtonElement;
    expect(all.disabled).toBe(true);
    expect(screen.queryAllByRole("button", { name: "标为已看" })).toHaveLength(0);
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toContain("已看");
  });

  it("has no seen column elsewhere", async () => {
    serve(scenarios.secondBatch.routes);
    view(<EventTable filter={{ resource: "aB3xQ9" }} />);
    await screen.findAllByRole("row");
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).not.toContain("已看");
    expect(screen.queryByRole("button", { name: /标为已看/ })).toBeNull();
  });

  it("sends at most 200 ids a request", async () => {
    const seen = serve({ "POST /api/v1/events/ack": { status: 200, body: { acknowledged: 1, at: "2026-12-16T12:00:00Z" } } });
    const r = await ackEvents(Array.from({ length: 450 }, (_, i) => i + 1));
    expect(r.acknowledged).toBe(3);
    expect(r.done).toHaveLength(450);
    expect(r.error).toBeUndefined();
    expect(sent(seen, "POST").map((x) => (JSON.parse(x.body!) as { ids: number[] }).ids.length)).toEqual([200, 200, 50]);
  });

  it("keeps what went through when a later request fails", async () => {
    // The first request is taken, the second is lost.
    let n = 0;
    vi.stubGlobal("fetch", async () => {
      if (n++ === 0) return new Response(JSON.stringify({ acknowledged: 200, at: "2026-12-16T12:00:00Z" }), { status: 200, headers: { "Content-Type": "application/json" } });
      throw new TypeError("Failed to fetch");
    });
    const r = await ackEvents(Array.from({ length: 450 }, (_, i) => i + 1));
    expect(r.acknowledged).toBe(200);
    expect(r.done).toHaveLength(200);
    expect(r.error).toBeDefined();
    expect(n).toBe(2);
  });

  it("throws when nothing went through", async () => {
    vi.stubGlobal("fetch", async () => {
      throw new TypeError("Failed to fetch");
    });
    await expect(ackEvents([1, 2])).rejects.toBeDefined();
  });

  it("marks the rows of older pages too, which are not fetched again", async () => {
    const at = "2026-12-16T11:59:00Z";
    const ev = (id: number) => ({ id, time: "2026-12-16T10:00:00Z", level: "Warning", code: "TENANT_VM_BUSY", message: `m${id}`, details: {}, acknowledgedAt: null });
    serve({
      "GET /api/v1/events?order=desc&limit=100": { status: 200, body: { items: [ev(3)], nextCursor: "c2" } },
      "GET /api/v1/events?order=desc&limit=100&cursor=c2": { status: 200, body: { items: [ev(2), ev(1)], nextCursor: null } },
      "POST /api/v1/events/ack": { status: 200, body: { acknowledged: 3, at } },
      "GET /api/v1/session": (scenarios.secondBatch.routes as Record<string, Reply>)["GET /api/v1/session"]!,
      "GET /api/v1/status/brief": (scenarios.secondBatch.routes as Record<string, Reply>)["GET /api/v1/status/brief"]!,
    });
    view(<EventTable filter={{}} ack />);
    fireEvent.click(await screen.findByRole("button", { name: "更早的" }));
    const all = await screen.findByRole("button", { name: "把列出的标为已看（3 条）" });
    await waitFor(() => expect((all as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(all);
    await screen.findByText("标了 3 条");
    await waitFor(() => expect(screen.queryAllByRole("button", { name: "标为已看" })).toHaveLength(0));
    expect(screen.getByRole("button", { name: "把列出的标为已看（0 条）" })).toBeTruthy();
    expect(screen.getAllByRole("row").slice(1).every((row) => row.querySelector(`time[datetime="${at}"]`) !== null)).toBe(true);
  });
});

describe("SessionList", () => {
  it("revokes another session, never this one", async () => {
    const seen = serve(scenarios.secondBatch.routes);
    view(<SessionList />);
    const list = await screen.findByTestId("session-list");
    expect(within(list).getByText("就是这个（退出在右上角）")).toBeTruthy();
    // The user agent and label are text, whatever they hold.
    expect(within(list).getByText(hostile)).toBeTruthy();
    expect(list.querySelector("img, script")).toBeNull();
    const revoke = within(list).getAllByRole("button", { name: "撤销" }) as HTMLButtonElement[];
    expect(revoke).toHaveLength(2);
    await waitFor(() => expect(revoke[0]!.disabled).toBe(false));
    fireEvent.click(revoke[0]!);
    await screen.findByText("已撤销会话 s-laptop");
    expect(sent(seen, "DELETE").map((r) => r.line)).toEqual(["DELETE /api/v1/sessions/s-laptop"]);
  });

  it("revokes while read-only, not with a read session", async () => {
    serve(scenarios.readOnly.routes);
    const { unmount } = view(<SessionList />);
    const list = await screen.findByTestId("session-list");
    const revoke = within(list).getAllByRole("button", { name: "撤销" })[0] as HTMLButtonElement;
    await waitFor(() => expect(revoke.disabled).toBe(false));
    unmount();

    serve(scenarios.overview.routes);
    view(<SessionList />);
    const read = within(await screen.findByTestId("session-list")).getAllByRole("button", { name: "撤销" })[0] as HTMLButtonElement;
    await waitFor(() => expect(read.title).toContain("只能看"));
    expect(read.disabled).toBe(true);
  });
});

describe("AuditLog", () => {
  it("pages back by nextBefore and filters by target", async () => {
    const seen = serve(scenarios.overview.routes);
    view(<AuditLog />);
    const log = await screen.findByTestId("audit-log");
    expect(within(log).getAllByRole("row")).toHaveLength(51);
    expect(within(log).getAllByText("管理令牌").length).toBeGreaterThan(0);
    expect(within(log).getAllByText("s-example").length).toBeGreaterThan(0);
    // Where each came from (03 §4.9): local for the admin token here.
    const sources = within(log).getAllByTestId("audit-source").map((e) => e.textContent);
    expect(sources).toContain("来自 本机");
    expect(sources).toContain("来自 198.51.100.23");
    fireEvent.click(screen.getByRole("button", { name: "更早的" }));
    await waitFor(() => expect(within(screen.getByTestId("audit-log")).getAllByRole("row")).toHaveLength(54));
    expect(seen.map((r) => r.line)).toContain("GET /api/v1/audit?before=1051&limit=50");
    expect(screen.queryByRole("button", { name: "更早的" })).toBeNull();

    fireEvent.change(screen.getByLabelText("对象（名字，完全一致）"), { target: { value: " aB3xQ9 " } });
    fireEvent.click(screen.getByRole("button", { name: "筛选" }));
    await waitFor(() => expect(seen.map((r) => r.line)).toContain("GET /api/v1/audit?target=aB3xQ9&limit=50"));
  });
});

describe("BackupRecords", () => {
  it("lists every backup with its upload", async () => {
    serve(scenarios.overview.routes);
    view(<BackupRecords />);
    const rows = within(await screen.findByTestId("backup-records")).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(3);
    expect(rows[0]!.textContent).toContain("claudam-backup-20261216T090000Z-e6.tar.age");
    expect(rows[1]!.textContent).toContain("pg_dump: connection refused");
    expect(rows[1]!.textContent).toContain("没传");
    expect(rows[2]!.textContent).toContain("没传");
  });
});

describe("UnseenCritical", () => {
  const ev = (id: number) => ({ id, time: "2026-12-16T10:00:00Z", level: "Critical", code: "CP_HOST_OFFLINE", message: `m${id}`, details: {}, acknowledgedAt: null });
  const route = "GET /api/v1/events?level=Critical&acknowledged=false&order=desc&limit=21";
  // The API sets nextCursor on any full page; the count goes by the 21st item only.
  it.each([
    [20, "没标已看的严重事件 (20)", 20],
    [21, "没标已看的严重事件 (20+)", 20],
    [3, "没标已看的严重事件 (3)", 3],
  ])("with %i unseen shows %s", async (n, title, rows) => {
    serve({ [route]: { status: 200, body: { items: Array.from({ length: n }, (_, i) => ev(100 - i)), nextCursor: n >= 20 ? "c" : null } } });
    view(<UnseenCritical />);
    expect(await screen.findByRole("heading", { name: title })).toBeTruthy();
    // The header row, then one per event.
    expect(within(screen.getByTestId("unseen-critical")).getAllByRole("row").slice(1)).toHaveLength(rows);
  });
});
