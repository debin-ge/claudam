// The box that asks for the one-time code again (11 §3.7), with the client
// that waits on it: a wrong code keeps it open, a rate limit shows the wait,
// a right code sends the refused request again, 取消 gives it up.
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, request, setReauthHandler } from "../api/client";
import { writeSessionToken } from "../lib/session";
import { ReauthDialog, createReauthPrompt, reauthErrorText } from "./ReauthDialog";

const token = "cls_" + "E".repeat(43);

function answer(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });
}

const reauthRequired = () => answer(403, { error: { code: "Forbidden", message: "enter a one-time code again", details: { reason: "ReauthRequired" } } });

/** Answers in order; returns what was asked, as "METHOD path body". */
function serve(...replies: Response[]): string[] {
  const seen: string[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    seen.push(`${init?.method ?? "GET"} ${input}${init?.body ? " " + String(init.body) : ""}`);
    const r = replies.shift();
    if (!r) throw new TypeError("Failed to fetch");
    return r;
  });
  return seen;
}

function mount() {
  const prompt = createReauthPrompt();
  setReauthHandler(() => prompt.ask());
  render(<ReauthDialog prompt={prompt} />);
  return prompt;
}

async function enter(code: string) {
  const box = await screen.findByRole("form", { name: "重新验证" });
  fireEvent.change(screen.getByLabelText("一次性码"), { target: { value: code } });
  fireEvent.submit(box);
}

afterEach(() => {
  vi.unstubAllGlobals();
  setReauthHandler(null);
});

describe("ReauthDialog", () => {
  it("asks only for the code, stays open on a wrong one, shows the wait, then sends the request again", async () => {
    writeSessionToken(token);
    const seen = serve(
      reauthRequired(),
      answer(401, { error: { code: "Unauthorized", message: "wrong one-time code" } }),
      answer(429, { error: { code: "RateLimited", message: "later" } }, { "Retry-After": "30" }),
      answer(200, { session: { id: "s1" } }),
      answer(200, { id: "t1", user: "root" }),
    );
    mount();
    const result = request("GET", "/api/v1/tenants/t1/credentials?confirm=t1");

    const box = await screen.findByRole("form", { name: "重新验证" });
    expect(box.querySelectorAll("input")).toHaveLength(1);
    const input = screen.getByLabelText("一次性码");
    expect(input.getAttribute("autocomplete")).toBe("one-time-code");
    expect(input.getAttribute("inputmode")).toBe("numeric");

    await enter("111111");
    expect(await screen.findByText("一次性码不对")).toBeTruthy();
    expect(screen.getByRole("form", { name: "重新验证" })).toBeTruthy();

    await enter("222222");
    expect(await screen.findByText("错得太多，30 秒后再试")).toBeTruthy();

    await enter("333333");
    await expect(result).resolves.toEqual({ id: "t1", user: "root" });
    await waitFor(() => expect(screen.queryByRole("form", { name: "重新验证" })).toBeNull());
    expect(seen).toEqual([
      "GET /api/v1/tenants/t1/credentials?confirm=t1",
      'POST /api/v1/session/reauth {"code":"111111"}',
      'POST /api/v1/session/reauth {"code":"222222"}',
      'POST /api/v1/session/reauth {"code":"333333"}',
      "GET /api/v1/tenants/t1/credentials?confirm=t1",
    ]);
  });

  it("取消 gives the operation up with the 403", async () => {
    const seen = serve(reauthRequired());
    mount();
    const result = request("POST", "/api/v1/tenants/t1/actions/reinstall", { body: { confirm: "t1" } }).catch((e: unknown) => e);
    await screen.findByRole("form", { name: "重新验证" });
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    const err = await result;
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, details: { reason: "ReauthRequired" } });
    expect(seen).toHaveLength(1);
    await waitFor(() => expect(screen.queryByRole("form", { name: "重新验证" })).toBeNull());
  });

  it("sends no code until it has six digits", async () => {
    const seen = serve(reauthRequired());
    mount();
    void request("POST", "/api/v1/tenants/t1/actions/reinstall").catch(() => {});
    await enter("12345");
    expect((screen.getByRole("button", { name: "验证" }) as HTMLButtonElement).disabled).toBe(true);
    expect(seen).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
  });

  it("asks once for requests refused at the same time", async () => {
    const prompt = createReauthPrompt();
    const a = prompt.ask();
    const b = prompt.ask();
    expect(prompt.isOpen()).toBe(true);
    act(() => prompt.finish(true));
    await expect(Promise.all([a, b])).resolves.toEqual([true, true]);
    expect(prompt.isOpen()).toBe(false);
    const c = prompt.ask();
    prompt.cancel();
    await expect(c).resolves.toBe(false);
  });
});

describe("reauthErrorText", () => {
  it("names a wrong code, the wait and a lost answer", () => {
    expect(reauthErrorText(new ApiError(401, "Unauthorized", "wrong one-time code"))).toBe("一次性码不对");
    expect(reauthErrorText(new ApiError(429, "RateLimited", "", {}, 45))).toBe("错得太多，45 秒后再试");
    expect(reauthErrorText(new ApiError(0, "Network", ""))).toBe("连不上控制面");
  });
});
