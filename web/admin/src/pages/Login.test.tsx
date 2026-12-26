import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../api/client";
import { readSessionToken } from "../lib/session";
import { codeInput } from "../lib/otp";
import { LoginPage, loginErrorText } from "./Login";

const sessionToken = "cls_" + "D".repeat(43);
// Made up at run time: no password sits in the repository.
const password = () => `pw-${crypto.randomUUID()}`;

function renderLogin() {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={["/login"]}>
        <Routes>
          <Route path="/login" element={<LoginPage />} />
          <Route path="/" element={<p>总览页</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function answer(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });
}

/**
 * Stubs fetch: login-options says whether the code is asked for (11 §3.8),
 * every other request gets `reply`. Returns the mock; `posts` are the calls
 * that were not login-options.
 */
function stub(reply: () => Response, otpRequired: boolean | null = true) {
  const fetch = vi.fn<typeof globalThis.fetch>(async (input) => {
    if (String(input) === "/api/v1/session/login-options") {
      if (otpRequired === null) throw new TypeError("Failed to fetch");
      return answer(200, { otpRequired });
    }
    return reply();
  });
  vi.stubGlobal("fetch", fetch);
  return fetch;
}
const posts = (f: ReturnType<typeof stub>) => f.mock.calls.filter(([url]) => String(url) !== "/api/v1/session/login-options");

function fill(pw: string, code: string) {
  fireEvent.change(screen.getByLabelText("密码"), { target: { value: pw } });
  fireEvent.change(screen.getByLabelText("一次性码"), { target: { value: code } });
}

afterEach(() => vi.unstubAllGlobals());

describe("LoginPage", () => {
  it("asks for the password and the one-time code, in nothing the browser offers to save", () => {
    renderLogin();
    const pw = screen.getByLabelText("密码");
    expect(pw.getAttribute("type")).toBe("password");
    expect(pw.getAttribute("autocomplete")).toBe("off");
    const code = screen.getByLabelText("一次性码");
    expect(code.getAttribute("inputmode")).toBe("numeric");
    expect(code.getAttribute("autocomplete")).toBe("one-time-code");
    expect(code.getAttribute("type")).not.toBe("password");
    expect(screen.queryByLabelText("管理令牌")).toBeNull();
    expect(document.querySelector("form")).toBeNull();
  });

  it("sends nothing until there is a password and six digits", async () => {
    const fetch = stub(() => answer(500, {}));
    renderLogin();
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    const button = screen.getByRole<HTMLButtonElement>("button", { name: "登录" });
    expect(button.disabled).toBe(true);
    fill(password(), "12345");
    expect(button.disabled).toBe(true);
    fireEvent.keyDown(screen.getByLabelText("一次性码"), { key: "Enter" });
    fill("", "123456");
    expect(button.disabled).toBe(true);
    expect(posts(fetch)).toHaveLength(0);
  });

  it("keeps only the digits of the code", () => {
    renderLogin();
    fireEvent.change(screen.getByLabelText("一次性码"), { target: { value: "12a 34-567" } });
    expect(screen.getByLabelText<HTMLInputElement>("一次性码").value).toBe("123456");
  });

  it("logs in with both, stores only the session token, and opens the app", async () => {
    const pw = password();
    const fetch = stub(() => answer(200, { sessionToken, session: { id: "s", scope: "operate", auth: "password" } }));
    renderLogin();
    fill(pw, "123 456");
    fireEvent.change(screen.getByLabelText("这个会话的名字（可省）"), { target: { value: " laptop " } });
    fireEvent.keyDown(screen.getByLabelText("一次性码"), { key: "Enter" });
    await screen.findByText("总览页");
    expect(posts(fetch)).toHaveLength(1);
    const [url, init] = posts(fetch)[0]!;
    expect(url).toBe("/api/v1/session");
    expect(init?.method).toBe("POST");
    expect(JSON.parse(init?.body as string)).toEqual({ password: pw, code: "123456", label: "laptop" });
    expect(readSessionToken()).toBe(sessionToken);
    expect(document.cookie).not.toContain(pw);
  });

  it("says only that one of the two is wrong, and empties the used code", async () => {
    stub(() => answer(401, { error: { code: "Unauthorized", message: "wrong" } }));
    renderLogin();
    fill(password(), "654321");
    fireEvent.click(screen.getByRole("button", { name: "登录" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe("密码或一次性码不对"));
    expect(screen.getByLabelText<HTMLInputElement>("一次性码").value).toBe("");
    expect(readSessionToken()).toBeNull();
  });

  it("shows how long to wait when rate-limited", async () => {
    stub(() => answer(429, { error: { code: "RateLimited", message: "later" } }, { "Retry-After": "900" }));
    renderLogin();
    fill(password(), "111111");
    fireEvent.click(screen.getByRole("button", { name: "登录" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe("错得太多，900 秒后再试"));
  });
});

describe("LoginPage with the one-time code off (11 §3.8)", () => {
  it("asks only for the password and sends no code", async () => {
    const pw = password();
    const fetch = stub(() => answer(200, { sessionToken, session: { id: "s", scope: "operate", auth: "password" } }), false);
    renderLogin();
    await waitFor(() => expect(screen.queryByLabelText("一次性码")).toBeNull());
    expect(screen.getByText(/登录的一次性码关着/)).toBeTruthy();
    const button = screen.getByRole<HTMLButtonElement>("button", { name: "登录" });
    expect(button.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("密码"), { target: { value: pw } });
    expect(button.disabled).toBe(false);
    fireEvent.keyDown(screen.getByLabelText("密码"), { key: "Enter" });
    await screen.findByText("总览页");
    expect(JSON.parse(posts(fetch)[0]![1]?.body as string)).toEqual({ password: pw });
  });

  it("says the password is wrong, not the code", async () => {
    stub(() => answer(401, { error: { code: "Unauthorized", message: "wrong" } }), false);
    renderLogin();
    await waitFor(() => expect(screen.queryByLabelText("一次性码")).toBeNull());
    fireEvent.change(screen.getByLabelText("密码"), { target: { value: password() } });
    fireEvent.click(screen.getByRole("button", { name: "登录" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe("密码不对"));
  });

  it("asks for the code when it cannot tell", async () => {
    const fetch = stub(() => answer(500, {}), null);
    renderLogin();
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(screen.getByLabelText("一次性码")).toBeTruthy();
  });
});

describe("loginErrorText", () => {
  it("never says which of the two was wrong", () => {
    expect(loginErrorText(new ApiError(401, "Unauthorized", "wrong password"))).toBe("密码或一次性码不对");
  });
  it("gives the wait of a rate limit, with no promise for the right password", () => {
    const text = loginErrorText(new ApiError(429, "RateLimited", "", {}, 120));
    expect(text).toBe("错得太多，120 秒后再试");
    expect(text).not.toContain("不受影响");
    expect(loginErrorText(new ApiError(429, "RateLimited", ""))).toContain("60 秒后再试");
  });
  it("does not call a login that was not compared a wrong one", () => {
    expect(loginErrorText(new ApiError(503, "Unavailable", "", {}, 5))).toBe("登录的人太多，几秒后再试");
  });
  it("explains a local name that takes no logins", () => {
    expect(loginErrorText(new ApiError(403, "Forbidden", "", { reason: "PublicHostOnly" }))).toContain("这个地址不收登录");
    expect(loginErrorText(new ApiError(403, "Forbidden", "nope", { reason: "Other" }))).toBe("登录被拒：nope");
  });
  it("names a bad label", () => {
    expect(loginErrorText(new ApiError(400, "SchemaInvalidValue", "", { field: "label" }))).toContain("40 个字符");
  });
  it("says when the control plane is out of reach", () => {
    expect(loginErrorText(new ApiError(0, "Network", ""))).toBe("连不上控制面");
  });
});

describe("codeInput", () => {
  it("keeps six digits at most", () => {
    expect(codeInput("1234567")).toBe("123456");
    expect(codeInput(" 12 34 ")).toBe("1234");
    expect(codeInput("abc")).toBe("");
  });
});
