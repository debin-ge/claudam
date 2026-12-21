// The system page's 登录 (06 M12 "一次性码的开关", 11 §3.8): the state, the
// switch behind the typed otp, and the authenticator link behind a fresh
// code, shown as a QR code, the grouped secret and the link, then gone.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setReauthHandler } from "../api/client";
import { ReauthDialog, createReauthPrompt } from "../components/ReauthDialog";
import { qrPath } from "../components/QRCode";
import { answer, encodeReply, scenarios, type Scenario } from "../fixtures/scenarios";
import { otpauthExample } from "../fixtures/system";
import { grouped, LoginSection, OTP_LINK_SHOWN_MS, otpSecretOf } from "./LoginSection";

function serve(s: Scenario) {
  const sent: string[] = [];
  const counts = new Map<string, number>();
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const k = `${method} ${input}`;
    sent.push(typeof init?.body === "string" ? `${k} ${init.body}` : k);
    const n = counts.get(k) ?? 0;
    counts.set(k, n + 1);
    const r = answer(s, method, input, n);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return sent;
}

function page() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const prompt = createReauthPrompt();
  setReauthHandler(() => prompt.ask());
  render(
    <QueryClientProvider client={qc}>
      <LoginSection />
      <ReauthDialog prompt={prompt} />
    </QueryClientProvider>,
  );
  return qc;
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  setReauthHandler(null);
});

describe("LoginSection", () => {
  it("shows the code on, and turns it off only once otp is typed", async () => {
    const sent = serve(scenarios.otpLink);
    page();
    await screen.findByText(/开着：登录要密码和验证器上的码/);
    fireEvent.click(screen.getByRole("button", { name: "关掉登录的一次性码…" }));
    const box = screen.getByRole("form", { name: "关掉登录的一次性码" });
    expect(within(box).getByTestId("consequences").textContent).toContain("登录只要密码");
    const send = within(box).getByRole<HTMLButtonElement>("button", { name: "关掉登录的一次性码" });
    expect(send.disabled).toBe(true);
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: "OTP" } });
    expect(send.disabled).toBe(true);
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: "otp" } });
    fireEvent.click(send);
    await screen.findByText(/登录的一次性码关掉了；作废了 2 个别的会话/);
    expect(sent).toContain(`PUT /api/v1/system/admin-credential/otp {"required":false,"confirm":"otp"}`);
  });

  it("turns it back on while it is off, and offers no QR code then", async () => {
    const sent = serve(scenarios.otpOff);
    page();
    await screen.findByText(/关着：登录只要密码/);
    expect(screen.queryByRole("button", { name: "看验证器的二维码…" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "打开登录的一次性码…" }));
    const box = screen.getByRole("form", { name: "打开登录的一次性码" });
    fireEvent.change(within(box).getByRole("textbox", { name: /确认/ }), { target: { value: "otp" } });
    fireEvent.click(within(box).getByRole("button", { name: "打开登录的一次性码" }));
    await screen.findByText(/登录的一次性码打开了/);
    expect(sent).toContain(`PUT /api/v1/system/admin-credential/otp {"required":true,"confirm":"otp"}`);
  });

  it("asks for a fresh code, then shows the QR code, the secret and the link, and forgets them", async () => {
    const sent = serve(scenarios.otpLink);
    const qc = page();
    fireEvent.click(await screen.findByRole("button", { name: "看验证器的二维码…" }));
    // 403 ReauthRequired first: the code box, then the same GET again.
    const reauth = await screen.findByRole("form", { name: "重新验证" });
    fireEvent.change(screen.getByLabelText("一次性码"), { target: { value: "123456" } });
    fireEvent.submit(reauth);
    const shown = await screen.findByTestId("otp-link");
    expect(within(shown).getByTestId("qr-code")).toBeTruthy();
    expect(within(shown).getByTestId("otp-secret").textContent).toBe("JBSW Y3DP EHPK 3PXP JBSW Y3DP EHPK 3PXP");
    expect(within(shown).getByTestId("otp-uri").textContent).toBe(otpauthExample);
    expect(sent.filter((l) => l.startsWith("GET /api/v1/system/admin-credential/otpauth"))).toHaveLength(2);
    // Not in any query's cache.
    expect(JSON.stringify(qc.getQueryCache().getAll().map((q) => q.state.data))).not.toContain("JBSWY3DP");
    fireEvent.click(within(shown).getByRole("button", { name: "关掉" }));
    await waitFor(() => expect(screen.queryByTestId("otp-link")).toBeNull());
  });

  it("hides the link by itself after a minute", async () => {
    serve({ ...scenarios.otpLink, routes: { ...scenarios.otpLink.routes, "GET /api/v1/system/admin-credential/otpauth": { status: 200, body: { otpauthUri: otpauthExample } } } });
    page();
    const open = await screen.findByRole("button", { name: "看验证器的二维码…" });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    fireEvent.click(open);
    await screen.findByTestId("otp-link");
    await act(async () => {
      vi.advanceTimersByTime(OTP_LINK_SHOWN_MS + 1000);
    });
    await waitFor(() => expect(screen.queryByTestId("otp-link")).toBeNull());
  });
});

describe("the link's parts", () => {
  it("takes the secret out of the link and groups it", () => {
    expect(otpSecretOf(otpauthExample)).toBe("JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP");
    expect(otpSecretOf("not a link")).toBeNull();
    expect(grouped("ABCDEFGHIJ")).toBe("ABCD EFGH IJ");
  });

  it("draws a square QR code with a quiet zone", () => {
    const { size, d } = qrPath(otpauthExample);
    // 17 + 4 × version modules, plus 4 on each side; about 110 bytes at
    // medium correction need version 7.
    expect((size - 8 - 17) % 4).toBe(0);
    expect((size - 8 - 17) / 4).toBe(7);
    // The top-left finder pattern starts at the quiet zone's edge.
    expect(d.startsWith("M4 4h1v1h-1z")).toBe(true);
    expect(d).not.toMatch(/M[0-3] /);
  });
});
