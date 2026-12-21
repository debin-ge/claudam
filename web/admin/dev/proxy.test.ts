// @vitest-environment node
// 06 M9 "开发环境只读": only GET is forwarded, credentials never, and the
// browser's Authorization and Cookie are replaced by the session token;
// requests from another Host or another page are not forwarded.
import http from "node:http";
import type { AddressInfo } from "node:net";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { devProxy, foreign, refusal } from "./proxy";

const token = "cls_" + "E".repeat(43);

interface Seen {
  method: string;
  url: string;
  headers: http.IncomingHttpHeaders;
  body: string;
}

/** Set by a test to hold the upstream's answer; resolves when the request closes. */
let hold: ((closed: Promise<void>) => void) | null = null;

let seen: Seen[] = [];
let upstream: http.Server;
let front: (writes: boolean, tok?: string | null) => Promise<string>;
const fronts: http.Server[] = [];

function listen(server: http.Server): Promise<string> {
  return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve(`127.0.0.1:${(server.address() as AddressInfo).port}`)));
}

beforeAll(async () => {
  upstream = http.createServer((req, res) => {
    if (hold !== null) {
      hold(new Promise((resolve) => res.on("close", () => resolve())));
      return; // never answers
    }
    let body = "";
    req.on("data", (c: Buffer) => (body += c.toString()));
    req.on("end", () => {
      seen.push({ method: req.method ?? "", url: req.url ?? "", headers: req.headers, body });
      res.writeHead(200, { "Content-Type": "application/json", "Set-Cookie": "x=y", "Cache-Control": "no-store" });
      res.end(JSON.stringify({ ok: true }));
    });
  });
  const up = await listen(upstream);
  front = async (writes, tok = token) => {
    let mw: ReturnType<typeof devProxy> | null = null;
    const s = http.createServer((req, res) => mw!(req, res, () => res.writeHead(404).end("next")));
    fronts.push(s);
    // The page is opened on the front's own address here.
    const host = await listen(s);
    mw = devProxy({ upstream: up, token: tok, writes, host });
    return `http://${host}`;
  };
});

afterAll(() => {
  upstream.close();
  fronts.forEach((s) => s.close());
});

describe("devProxy", () => {
  it("forwards GET with the session token instead of the browser's credentials", async () => {
    seen = [];
    const base = await front(false);
    const res = await fetch(`${base}/api/v1/tenants?phase=Ready`, {
      headers: { Authorization: "Bearer stolen", Cookie: "claudam_session=cls_x", "X-Forwarded-For": "1.2.3.4" },
    });
    expect(res.status).toBe(200);
    expect(res.headers.get("set-cookie")).toBeNull();
    expect(seen).toHaveLength(1);
    expect(seen[0]!.url).toBe("/api/v1/tenants?phase=Ready");
    expect(seen[0]!.headers.authorization).toBe(`Bearer ${token}`);
    expect(seen[0]!.headers.host).toBe("127.0.0.1:7080");
    expect(seen[0]!.headers.cookie).toBeUndefined();
    expect(seen[0]!.headers["x-forwarded-for"]).toBeUndefined();
  });

  it("forwards a GET that carries a body without hanging", async () => {
    seen = [];
    const base = await front(false);
    const res = await new Promise<number>((resolve, reject) => {
      const u = new URL(`${base}/api/v1/status/brief`);
      const r = http.request({ hostname: u.hostname, port: u.port, path: u.pathname, method: "GET", headers: { "Content-Length": "2" } }, (res) => {
        res.resume();
        resolve(res.statusCode ?? 0);
      });
      r.setTimeout(3000, () => reject(new Error("hung")));
      r.end("{}");
    });
    expect(res).toBe(200);
    expect(seen[0]?.body).toBe("{}");
  });

  it("refuses requests from another Host or another page without forwarding them", async () => {
    seen = [];
    const base = await front(true);
    const get = (headers: Record<string, string>) =>
      new Promise<number>((resolve, reject) => {
        const u = new URL(`${base}/api/v1/status/brief`);
        http
          .request({ hostname: u.hostname, port: u.port, path: u.pathname, method: "POST", headers }, (res) => {
            res.resume();
            resolve(res.statusCode ?? 0);
          })
          .on("error", reject)
          .end("{}");
      });
    const own = new URL(base).host;
    // DNS rebinding: the page is on evil.example, resolved to us.
    expect(await get({ Host: "evil.example:5173" })).toBe(403);
    // Another page in the same browser.
    expect(await get({ Host: own, Origin: "http://evil.example" })).toBe(403);
    expect(await get({ Host: own, "Sec-Fetch-Site": "cross-site" })).toBe(403);
    expect(await get({ Host: own, "Sec-Fetch-Site": "same-site" })).toBe(403);
    expect(seen).toHaveLength(0);
    // The dev page itself.
    expect(await get({ Host: own, Origin: `http://${own}`, "Sec-Fetch-Site": "same-origin" })).toBe(200);
    expect(seen).toHaveLength(1);
  });

  it("drops the request to claudam-control when the browser gives up", async () => {
    let closed: Promise<void> | null = null;
    const arrived = new Promise<void>((resolve) => {
      hold = (c) => {
        closed = c;
        resolve();
      };
    });
    const base = await front(false);
    const ctl = new AbortController();
    const pending = fetch(`${base}/api/v1/hosts/x?facts=1`, { signal: ctl.signal }).catch(() => "aborted");
    await arrived;
    ctl.abort();
    expect(await pending).toBe("aborted");
    await closed;
    hold = null;
  });

  it("refuses changes without forwarding them", async () => {
    seen = [];
    const base = await front(false);
    for (const method of ["POST", "PATCH", "PUT", "DELETE"]) {
      const res = await fetch(`${base}/api/v1/system/backup`, { method, body: method === "DELETE" ? undefined : "{}" });
      expect(res.status).toBe(403);
      expect(((await res.json()) as { error: { message: string } }).error.message).toContain("只读");
    }
    expect(seen).toHaveLength(0);
  });

  it("never forwards credentials or the session routes, even with WRITES=1", async () => {
    seen = [];
    const base = await front(true);
    for (const [method, path] of [
      ["GET", "/api/v1/tenants/aB3xQ9/credentials?confirm=aB3xQ9"],
      ["GET", "/api/v1/tenants/aB3xQ9/%63redentials?confirm=aB3xQ9"],
      ["GET", "/api/v1/tenants/aB3xQ9/x/../credentials"],
      ["GET", "/api/v1/tenants/aB3xQ9/credentials/access-key?confirm=aB3xQ9"],
      ["DELETE", "/api/v1/tenants/aB3xQ9/credentials/access-key?confirm=aB3xQ9"],
      ["GET", "/api/v1/system/admin-credential/otpauth"],
      ["GET", "/api/v1/system/admin-credential/%6ftpauth"],
      ["POST", "/api/v1/session"],
      ["DELETE", "/api/v1/session"],
      ["POST", "/api/v1/session/read"],
      ["POST", "/api/v1/session/reauth"],
      ["POST", "/api/v1/session/%72eauth"],
      ["PUT", "/api/v1/session/anything"],
    ] as const) {
      const res = await fetch(`${base}${path}`, { method, body: method === "POST" ? "{}" : undefined });
      expect(res.status, `${method} ${path}`).toBe(403);
    }
    expect(seen).toHaveLength(0);
  });

  it("forwards changes with WRITES=1, body included", async () => {
    seen = [];
    const base = await front(true);
    const res = await fetch(`${base}/api/v1/system/backup`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "Idempotency-Key": "k1" },
      body: '{"a":1}',
    });
    expect(res.status).toBe(200);
    expect(seen[0]).toMatchObject({ method: "POST", body: '{"a":1}' });
    expect(seen[0]!.headers["idempotency-key"]).toBe("k1");
  });

  it("answers 503 without a session token, and leaves other paths alone", async () => {
    const base = await front(false, null);
    expect((await fetch(`${base}/api/v1/status`)).status).toBe(503);
    expect(await (await fetch(`${base}/index.html`)).text()).toBe("next");
  });
});

describe("foreign", () => {
  it("allows the dev page and clients that say nothing of where they come from", () => {
    const host = "dev.localhost:5173";
    expect(foreign({ host }, host)).toBeNull();
    expect(foreign({ host, origin: "http://dev.localhost:5173", "sec-fetch-site": "same-origin" }, host)).toBeNull();
    expect(foreign({ host: "localhost:5173" }, host)).not.toBeNull();
    expect(foreign({ host, origin: "https://dev.localhost:5173" }, host)).not.toBeNull();
    expect(foreign({ host, "sec-fetch-site": "none" }, host)).not.toBeNull();
  });
});

describe("refusal", () => {
  it("allows GET under /api/v1 only", () => {
    expect(refusal("GET", "/api/v1/status", false)).toBeNull();
    expect(refusal("GET", "/api/v1/session", false)).toBeNull();
    expect(refusal("GET", "/api/v2/x", false)).not.toBeNull();
    expect(refusal("GET", "/api/v1/%E0%A4%A", false)).not.toBeNull();
    expect(refusal("HEAD", "/api/v1/status", false)).not.toBeNull();
  });

  it("leaves the session to make web-dev, with or without writes", () => {
    for (const writes of [false, true]) {
      for (const [method, path] of [
        ["POST", "/api/v1/session"],
        ["DELETE", "/api/v1/session"],
        ["POST", "/api/v1/session/read"],
        ["POST", "/api/v1/session/reauth"],
        ["POST", "/api/v1/session/reauth?x=1"],
        ["DELETE", "/api/v1/session/read"],
      ]) {
        expect(refusal(method!, path!, writes), `${method} ${path} writes=${writes}`).toContain("make web-dev 管");
      }
    }
    // Who is calling, and the list of sessions on the system page.
    expect(refusal("GET", "/api/v1/session", true)).toBeNull();
    expect(refusal("GET", "/api/v1/sessions", false)).toBeNull();
    expect(refusal("DELETE", "/api/v1/sessions/s-1", true)).toBeNull();
    expect(refusal("DELETE", "/api/v1/sessions/s-1", false)).toContain("只读");
  });
});
