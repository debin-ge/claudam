// The shared pieces of operations (11 §6, 06 M9): why a button is greyed,
// how an error reads, how a new version is followed, and the faster
// polling while something is followed.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../api/client";
import { pagePoll, POLL_ERROR_MS, POLL_FOLLOW_MS, POLL_MS, startFollowing } from "../api/queries";
import { answer, encodeReply, hostile, scenarios, type ScenarioName } from "../fixtures/scenarios";
import { DevModeContext } from "../lib/dev";
import { FOLLOW_GENERATION_MS, FollowGeneration, OpError, refreshAfterChange, useWriteGate, type GateOptions } from "./ops";

function serve(name: ScenarioName) {
  const counts = new Map<string, number>();
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const key = `${method} ${input}`;
    const n = counts.get(key) ?? 0;
    counts.set(key, n + 1);
    const r = answer(scenarios[name], method, input, n);
    if (r === null) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
}

function wrap(children: ReactNode, dev: "read" | "write" | null = null) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return (
    <QueryClientProvider client={qc}>
      <DevModeContext value={dev}>{children}</DevModeContext>
    </QueryClientProvider>
  );
}

function Probe(props: GateOptions) {
  const g = useWriteGate(props);
  return <p data-testid="probe">{g.disabled ? `off: ${g.reason}` : "on"}</p>;
}

const probe = () => screen.getByTestId("probe").textContent ?? "";

afterEach(() => vi.unstubAllGlobals());

describe("useWriteGate", () => {
  it("greys everything for a read session, and says how to write in the dev server", async () => {
    serve("overview");
    render(wrap(<Probe />));
    await vi.waitFor(() => expect(probe()).toContain("这个会话只能看"));
    serve("overview");
    render(wrap(<Probe />, "read"));
    await vi.waitFor(() => expect(screen.getAllByTestId("probe")[1]?.textContent).toContain("启动开发环境时没开写"));
  });

  it("greys changes while read-only, but not a backup", async () => {
    serve("readOnly");
    render(wrap(<Probe />));
    await vi.waitFor(() => expect(probe()).toContain("控制面只读：epoch 6 is behind 7"));
    serve("readOnly");
    render(wrap(<Probe readOnlyOK />));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.getAllByTestId("probe")[1]?.textContent).toBe("on");
  });

  it("greys only what goes to a write-blocked host", async () => {
    serve("followUp");
    render(
      wrap(
        <>
          <Probe host="metal-test02" />
          <Probe host="metal-test01" />
        </>,
      ),
    );
    await vi.waitFor(() => expect(screen.getAllByTestId("probe")[0]?.textContent).toContain("宿主机 metal-test02 现在不接受改动"));
    expect(screen.getAllByTestId("probe")[1]?.textContent).toBe("on");
  });
});

describe("OpError", () => {
  it("shows the message as text, the code with its Chinese, the hint and why 403", () => {
    render(<OpError error={new ApiError(403, "Forbidden", hostile, { reason: "NotOpenToSessions", hint: "open tier 1" })} />);
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(hostile);
    expect(alert.querySelector("img, script")).toBeNull();
    expect(alert.textContent).toContain("Forbidden");
    expect(alert.textContent).toContain("没有权限");
    expect(alert.textContent).toContain("这一档操作还没对会话开放");
    expect(alert.textContent).toContain("open tier 1");
  });

  it("says a code was wanted and not given, and that the dev environment cannot give one", () => {
    const err = new ApiError(403, "Forbidden", "enter a one-time code again", { reason: "ReauthRequired" });
    const { unmount } = render(<OpError error={err} />);
    expect(screen.getByRole("alert").textContent).toContain("要在 5 分钟内输过一次性码");
    unmount();
    render(
      <DevModeContext value="write">
        <OpError error={err} />
      </DevModeContext>,
    );
    expect(screen.getByRole("alert").textContent).toContain("开发环境里做不了要重新验证的操作");
  });

  it("says a lost answer leaves it unknown whether it was done", () => {
    render(<OpError error={new ApiError(0, "Network", "连不上控制面")} />);
    expect(screen.getByRole("alert").textContent).toContain("不知道控制面做了没有");
  });

  it("shows other details folded", () => {
    render(<OpError error={new ApiError(409, "HostWriteBlocked", "writes to host x are stopped", { reason: "conflict", remedy: "POST /api/v1/system/takeover" })} />);
    expect(screen.getByRole("alert").textContent).toContain("这台宿主机现在不接受改动");
    expect(screen.getByText("details")).toBeTruthy();
  });
});

describe("following", () => {
  it("polls every 3 s while something is followed", () => {
    const q = { state: { status: "success" } };
    expect(pagePoll(q)).toBe(POLL_MS);
    const stop = startFollowing();
    const stop2 = startFollowing();
    expect(pagePoll(q)).toBe(POLL_FOLLOW_MS);
    stop();
    stop();
    expect(pagePoll(q)).toBe(POLL_FOLLOW_MS);
    stop2();
    expect(pagePoll(q)).toBe(POLL_MS);
    expect(pagePoll({ state: { status: "error" } })).toBe(POLL_ERROR_MS);
  });

  it("waits for the agent to adopt the version, then says so", () => {
    const { rerender } = render(<FollowGeneration sent={5} observed={4} />);
    expect(screen.getByTestId("follow-generation").textContent).toBe("已发出第 5 版，等 agent 采纳（现在是第 4 版）");
    expect(pagePoll({ state: { status: "success" } })).toBe(POLL_FOLLOW_MS);
    rerender(<FollowGeneration sent={5} observed={5} />);
    expect(screen.getByTestId("follow-generation").textContent).toBe("agent 已采纳第 5 版");
    expect(pagePoll({ state: { status: "success" } })).toBe(POLL_MS);
  });
});

describe("following, limits", () => {
  it("goes back to 10 s after 10 minutes without adoption, still saying it waits", () => {
    vi.useFakeTimers();
    try {
      render(<FollowGeneration sent={5} observed={4} />);
      expect(pagePoll({ state: { status: "success" } })).toBe(POLL_FOLLOW_MS);
      act(() => vi.advanceTimersByTime(FOLLOW_GENERATION_MS));
      expect(screen.getByTestId("follow-generation").textContent).toContain("10 分钟还没采纳");
      expect(pagePoll({ state: { status: "success" } })).toBe(POLL_MS);
    } finally {
      vi.useRealTimers();
    }
  });

  it("refreshes after a change, but not actions or a list paged back", async () => {
    const qc = new QueryClient();
    qc.setQueryData(["tenant", "aB3xQ9"], { id: "aB3xQ9" });
    qc.setQueryData(["action", "act-1"], { state: "Running" });
    qc.setQueryData(["events", {}], { pages: [1, 2], pageParams: ["", "c"] });
    qc.setQueryData(["events", { level: "Info" }], { pages: [1], pageParams: [""] });
    await refreshAfterChange(qc);
    const stale = (key: unknown[]) => qc.getQueryState(key)?.isInvalidated;
    expect(stale(["tenant", "aB3xQ9"])).toBe(true);
    expect(stale(["events", { level: "Info" }])).toBe(true);
    expect(stale(["action", "act-1"])).toBe(false);
    expect(stale(["events", {}])).toBe(false);
  });
});
