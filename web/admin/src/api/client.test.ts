import { afterEach, describe, expect, it, vi } from "vitest";
import { readSessionToken, writeSessionToken } from "../lib/session";
import { ApiError, request, setReauthHandler, setUnauthorizedHandler } from "./client";
import { login, logout, reauth } from "./session";

const token = "cls_" + "B".repeat(43);
const later = () => new Date(Date.now() + 3600_000).toISOString();
// Made up at run time: no password sits in the repository.
const password = () => `pw-${crypto.randomUUID()}`;

function answer(status: number, body?: unknown, headers: Record<string, string> = {}) {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });
}

function mockFetch(...responses: Response[]) {
  const fn = vi.fn<typeof fetch>();
  for (const r of responses) fn.mockResolvedValueOnce(r);
  vi.stubGlobal("fetch", fn);
  return fn;
}

afterEach(() => {
  vi.unstubAllGlobals();
  setUnauthorizedHandler(() => {});
  setReauthHandler(null);
});

describe("request", () => {
  it("sends a raw body with its content type and extra headers", async () => {
    const fetch = mockFetch(answer(200, { imported: 1 }));
    await request("POST", "/api/v1/proxies/import", { raw: { body: "a,1,u,p\n", type: "text/csv" }, headers: { "Idempotency-Key": "k-1" } });
    const [, init] = fetch.mock.calls[0]!;
    const headers = init?.headers as Record<string, string>;
    expect(init?.body).toBe("a,1,u,p\n");
    expect(headers["Content-Type"]).toBe("text/csv");
    expect(headers["Idempotency-Key"]).toBe("k-1");
    expect(headers.Accept).toBe("application/json");
  });

  it("takes a 200 with no body", async () => {
    mockFetch(new Response("", { status: 200 }));
    await expect(request("PATCH", "/api/v1/proxies/1", { body: { state: "Free" } })).resolves.toBeUndefined();
  });

  it("sends the session token in the Authorization header, never the cookie", async () => {
    writeSessionToken(token);
    const fetch = mockFetch(answer(200, { ok: true }));
    await expect(request("GET", "/api/v1/status")).resolves.toEqual({ ok: true });
    const [url, init] = fetch.mock.calls[0]!;
    expect(url).toBe("/api/v1/status");
    expect((init?.headers as Record<string, string>).Authorization).toBe(`Bearer ${token}`);
    expect(init?.credentials).toBe("omit");
    expect(init?.cache).toBe("no-store");
  });

  it("sends no Authorization header without a session", async () => {
    const fetch = mockFetch(answer(200, {}));
    await request("GET", "/api/v1/status");
    expect((fetch.mock.calls[0]![1]?.headers as Record<string, string>).Authorization).toBeUndefined();
  });

  it("only calls /api/v1 on the same origin", async () => {
    mockFetch();
    await expect(request("GET", "https://elsewhere.example/api/v1/status")).rejects.toThrow();
    await expect(request("GET", "//elsewhere.example/api/v1/status")).rejects.toThrow();
  });

  it("turns the error body into an ApiError", async () => {
    mockFetch(answer(403, { error: { code: "Forbidden", message: "no", details: { reason: "NotOpenToSessions" } } }));
    const err = await request("POST", "/api/v1/system/backup").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, code: "Forbidden", details: { reason: "NotOpenToSessions" } });
  });

  it("on 401 drops the cookie and goes to the login page", async () => {
    writeSessionToken(token);
    const lost = vi.fn();
    setUnauthorizedHandler(lost);
    mockFetch(answer(401, { error: { code: "Unauthorized", message: "no" } }));
    await expect(request("GET", "/api/v1/status")).rejects.toMatchObject({ status: 401 });
    expect(readSessionToken()).toBeNull();
    expect(lost).toHaveBeenCalledOnce();
  });

  it("reports a network failure as Network", async () => {
    vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockRejectedValue(new TypeError("failed")));
    await expect(request("GET", "/api/v1/status")).rejects.toMatchObject({ status: 0, code: "Network" });
  });

  it("survives an error answer that is not JSON", async () => {
    mockFetch(new Response("Bad Gateway", { status: 502, statusText: "Bad Gateway" }));
    await expect(request("GET", "/api/v1/status")).rejects.toMatchObject({ status: 502, code: "HTTP 502" });
  });
});

describe("login and logout", () => {
  it("sends the password and the code, stores the session token and sends the old one to be revoked", async () => {
    const old = "cls_" + "C".repeat(43);
    const pw = password();
    writeSessionToken(old);
    const fetch = mockFetch(answer(200, { sessionToken: token, session: { id: "s1", scope: "operate", auth: "password", expiresAt: later() } }));
    await login(pw, "123456", "laptop");
    const [url, init] = fetch.mock.calls[0]!;
    expect(url).toBe("/api/v1/session");
    expect(init!.method).toBe("POST");
    expect(JSON.parse(init!.body as string)).toEqual({ password: pw, code: "123456", label: "laptop" });
    expect((init!.headers as Record<string, string>).Authorization).toBe(`Bearer ${old}`);
    expect((init!.headers as Record<string, string>)["Content-Type"]).toBe("application/json");
    expect(readSessionToken()).toBe(token);
    expect(document.cookie).not.toContain(pw);
  });

  it("leaves out an empty label", async () => {
    const pw = password();
    const fetch = mockFetch(answer(200, { sessionToken: token, session: { id: "s1" } }));
    await login(pw, "000000", "");
    expect(JSON.parse(fetch.mock.calls[0]![1]!.body as string)).toEqual({ password: pw, code: "000000" });
  });

  it("refuses an answer without a session token", async () => {
    mockFetch(answer(200, { session: { id: "s1" } }));
    await expect(login(password(), "123456", "")).rejects.toThrow();
    expect(readSessionToken()).toBeNull();
  });

  it("a wrong password or code is not a lost session", async () => {
    const lost = vi.fn();
    setUnauthorizedHandler(lost);
    mockFetch(answer(401, { error: { code: "Unauthorized", message: "wrong password or code" } }));
    await expect(login(password(), "123456", "")).rejects.toMatchObject({ code: "Unauthorized" });
    expect(lost).not.toHaveBeenCalled();
  });

  it("carries Retry-After of a rate-limited login", async () => {
    mockFetch(answer(429, { error: { code: "RateLimited", message: "later" } }, { "Retry-After": "61" }));
    await expect(login(password(), "123456", "")).rejects.toMatchObject({ code: "RateLimited", retryAfter: 61 });
  });

  it("reauthenticates with the code alone; a wrong code keeps the session", async () => {
    writeSessionToken(token);
    const lost = vi.fn();
    setUnauthorizedHandler(lost);
    const fetch = mockFetch(answer(401, { error: { code: "Unauthorized", message: "wrong one-time code" } }), answer(200, { session: { id: "s1" } }));
    await expect(reauth("111111")).rejects.toMatchObject({ code: "Unauthorized" });
    expect(readSessionToken()).toBe(token);
    expect(lost).not.toHaveBeenCalled();
    await expect(reauth("222222")).resolves.toEqual({ session: { id: "s1" } });
    const [url, init] = fetch.mock.calls[1]!;
    expect(url).toBe("/api/v1/session/reauth");
    expect(init!.method).toBe("POST");
    expect(JSON.parse(init!.body as string)).toEqual({ code: "222222" });
    expect((init!.headers as Record<string, string>).Authorization).toBe(`Bearer ${token}`);
  });

  it("logout drops the cookie even when the request fails", async () => {
    writeSessionToken(token);
    vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockRejectedValue(new TypeError("failed")));
    await expect(logout()).rejects.toMatchObject({ code: "Network" });
    expect(readSessionToken()).toBeNull();
  });
});

const reauthRequired = () => answer(403, { error: { code: "Forbidden", message: "enter a one-time code again", details: { reason: "ReauthRequired" } } });

describe("reauthentication (11 §3.7)", () => {
  it("asks for the code and sends the same request once more", async () => {
    writeSessionToken(token);
    const ask = vi.fn(async () => true);
    setReauthHandler(ask);
    const fetch = mockFetch(reauthRequired(), answer(202, { actionId: "act-1" }));
    const res = await request("POST", "/api/v1/hosts/h1/actions/firewall-apply", { body: { confirm: "h1" }, headers: { "Idempotency-Key": "k-9" } });
    expect(res).toEqual({ actionId: "act-1" });
    expect(ask).toHaveBeenCalledOnce();
    expect(fetch).toHaveBeenCalledTimes(2);
    const [first, second] = fetch.mock.calls;
    expect(second![0]).toBe(first![0]);
    expect(second![1]!.method).toBe("POST");
    expect(second![1]!.body).toBe(first![1]!.body);
    expect(second![1]!.headers).toEqual(first![1]!.headers);
    expect((second![1]!.headers as Record<string, string>)["Idempotency-Key"]).toBe("k-9");
  });

  it("gives up with the 403 when the code is not given", async () => {
    const ask = vi.fn(async () => false);
    setReauthHandler(ask);
    const fetch = mockFetch(reauthRequired());
    const err = await request("GET", "/api/v1/tenants/t1/credentials?confirm=t1").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, code: "Forbidden", details: { reason: "ReauthRequired" } });
    expect(ask).toHaveBeenCalledOnce();
    expect(fetch).toHaveBeenCalledOnce();
  });

  it("treats a handler that fails as given up", async () => {
    setReauthHandler(async () => {
      throw new Error("closed");
    });
    mockFetch(reauthRequired());
    await expect(request("GET", "/api/v1/tenants/t1/credentials")).rejects.toMatchObject({ details: { reason: "ReauthRequired" } });
  });

  it("sends again only once", async () => {
    const ask = vi.fn(async () => true);
    setReauthHandler(ask);
    const fetch = mockFetch(reauthRequired(), reauthRequired());
    await expect(request("POST", "/api/v1/tenants/t1/actions/reinstall")).rejects.toMatchObject({ details: { reason: "ReauthRequired" } });
    expect(ask).toHaveBeenCalledOnce();
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("shares one question among requests refused at the same time", async () => {
    let open!: (ok: boolean) => void;
    const ask = vi.fn(() => new Promise<boolean>((resolve) => (open = resolve)));
    setReauthHandler(ask);
    const counts = new Map<string, number>();
    vi.stubGlobal("fetch", async (input: string) => {
      const n = (counts.get(input) ?? 0) + 1;
      counts.set(input, n);
      return n === 1 ? reauthRequired() : answer(200, { path: input });
    });
    const a = request("GET", "/api/v1/tenants/a/credentials");
    const b = request("GET", "/api/v1/tenants/b/credentials");
    await vi.waitFor(() => expect(ask).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 0));
    open(true);
    await expect(a).resolves.toEqual({ path: "/api/v1/tenants/a/credentials" });
    await expect(b).resolves.toEqual({ path: "/api/v1/tenants/b/credentials" });
    expect(ask).toHaveBeenCalledOnce();
  });

  it("without a handler (the dev environment) the 403 goes straight to the page", async () => {
    const fetch = mockFetch(reauthRequired());
    await expect(request("POST", "/api/v1/tenants/t1/actions/reinstall")).rejects.toMatchObject({ status: 403, details: { reason: "ReauthRequired" } });
    expect(fetch).toHaveBeenCalledOnce();
  });

  it("leaves other 403s alone", async () => {
    const ask = vi.fn(async () => true);
    setReauthHandler(ask);
    mockFetch(answer(403, { error: { code: "Forbidden", message: "no", details: { reason: "ReadScope" } } }));
    await expect(request("GET", "/api/v1/tenants/t1/credentials")).rejects.toMatchObject({ details: { reason: "ReadScope" } });
    expect(ask).not.toHaveBeenCalled();
  });

  it("never asks for the login, reauthentication or logout requests", async () => {
    const ask = vi.fn(async () => true);
    setReauthHandler(ask);
    mockFetch(reauthRequired());
    await expect(reauth("123456")).rejects.toMatchObject({ details: { reason: "ReauthRequired" } });
    expect(ask).not.toHaveBeenCalled();
  });
});
