import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { ApiError, change, get, onAnswer, serverNow } from "./client";

interface Sent {
  url: string;
  init: RequestInit;
}

let sent: Sent[] = [];
let answers: Response[] = [];
let undo: (() => void)[] = [];

const answer = (status: number, body?: unknown, headers: Record<string, string> = {}) => new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
const refused = (status: number, code: string, details = {}, headers = {}) => answer(status, { error: { code, message: "english", details } }, headers);
const failure = async (work: Promise<unknown>) => {
  try {
    await work;
  } catch (err) {
    if (err instanceof ApiError) return err;
    throw err;
  }
  throw new Error("went through");
};

beforeEach(() => {
  sent = [];
  answers = [];
  undo = [];
  vi.stubGlobal("fetch", (url: string, init: RequestInit) => {
    sent.push({ url, init });
    const next = answers.shift();
    return next ? Promise.resolve(next) : Promise.reject(new TypeError("no answer"));
  });
});

afterEach(() => {
  undo.forEach((f) => f());
  vi.unstubAllGlobals();
});

test("a read has no body, a change always has one", async () => {
  answers = [answer(200, { a: 1 }), answer(204), answer(202)];
  expect(await get("/options")).toEqual({ a: 1 });
  await change("DELETE", "/session");
  await change("POST", "/registrations", { email: "x" });
  expect(sent.map((s) => [s.url, s.init.method, s.init.body])).toEqual([
    ["/api/user/v1/options", "GET", undefined],
    ["/api/user/v1/session", "DELETE", "{}"],
    ["/api/user/v1/registrations", "POST", '{"email":"x"}'],
  ]);
  expect(sent.every((s) => s.init.credentials === "same-origin" && s.init.redirect === "error" && s.init.cache === "no-store")).toBe(true);
  expect((sent[1]!.init.headers as Record<string, string>)["Content-Type"]).toBe("application/json");
});

test("a refusal keeps its reason, its field and how long to wait", async () => {
  answers = [refused(429, "RateLimited", {}, { "Retry-After": "60" }), refused(400, "SchemaInvalidValue", { field: "email" }), new Response("Bad Gateway", { status: 502 })];
  expect(await failure(get("/a"))).toMatchObject({ status: 429, code: "RateLimited", retryAfter: 60, reason: null });
  expect(await failure(get("/a"))).toMatchObject({ field: "email", retryAfter: null });
  // Caddy, not claudam-control.
  expect(await failure(get("/a"))).toMatchObject({ status: 502, code: "HTTP 502" });
  expect(await failure(get("/a"))).toMatchObject({ status: 0, code: "Network" });
});

test("only a lost session counts as signed out", async () => {
  const signedOut = vi.fn();
  undo.push(onAnswer({ signedOut }));
  answers = [refused(401, "Unauthorized"), refused(401, "Unauthorized", { reason: "WrongCredential" })];
  await failure(change("POST", "/session", {}, { login: true }));
  await failure(change("POST", "/reauth", { password: "x" }));
  expect(signedOut).not.toHaveBeenCalled();
  answers = [refused(401, "Unauthorized")];
  await failure(get("/environments"));
  expect(signedOut).toHaveBeenCalledOnce();
});

test("a wanted proof: asked once, then the same request once more", async () => {
  const reauth = vi.fn(() => Promise.resolve(true));
  undo.push(onAnswer({ reauth }));
  const wanted = () => refused(403, "Forbidden", { reason: "ReauthRequired" });
  answers = [wanted(), answer(200, { done: true })];
  expect(await change("PUT", "/me/password", { password: "p" })).toEqual({ done: true });
  expect(sent.map((s) => s.init.body)).toEqual(['{"password":"p"}', '{"password":"p"}']);
  // Still wanted afterwards: it stops there.
  answers = [wanted(), wanted()];
  expect((await failure(change("DELETE", "/me"))).reason).toBe("ReauthRequired");
  expect(reauth).toHaveBeenCalledTimes(2);
  // Given up.
  reauth.mockResolvedValueOnce(false);
  sent = [];
  answers = [wanted()];
  await failure(change("DELETE", "/me"));
  expect(sent).toHaveLength(1);
});

test("taking a handler back leaves a newer one alone", async () => {
  const old = vi.fn();
  const now = vi.fn();
  const first = onAnswer({ termsChanged: old });
  undo.push(onAnswer({ termsChanged: now }));
  first();
  answers = [refused(403, "Forbidden", { reason: "TermsNotAccepted" })];
  await failure(get("/environments"));
  expect(old).not.toHaveBeenCalled();
  expect(now).toHaveBeenCalledOnce();
});

test("the server's clock, not the browser's", async () => {
  answers = [answer(200, {}, { Date: "Fri, 01 Jan 2027 00:00:00 GMT" })];
  await get("/options");
  const off = serverNow() - Date.parse("2027-01-01T00:00:00Z");
  expect(off).toBeGreaterThanOrEqual(0);
  expect(off).toBeLessThan(5_000);
});
