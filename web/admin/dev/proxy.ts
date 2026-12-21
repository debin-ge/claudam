// The dev server's forwarding of /api/ to the real claudam-control (11 §8.1).
// Runs inside the Vite dev server only (vite.config.ts), never in the page.
//
// The browser gets no token: its Authorization and Cookie headers are
// dropped and the session token of `make web-dev` is put in instead. Two
// layers keep the dev environment read-only: the session has the read
// scope (claudam-control refuses the rest), and this module forwards only GET
// unless WRITES=1. Some paths are never forwarded, writes or not: the
// root password (credentials), the authenticator link (otpauth) and the
// session routes, so the page cannot
// end or replace the session of `make web-dev`.
import http from "node:http";
import type { IncomingMessage, ServerResponse } from "node:http";

export interface DevProxyOptions {
  /** claudam-control as the container reaches it, "claudam-control:7080". */
  upstream: string;
  /** The session token from `make web-dev`; null when there is none. */
  token: string | null;
  /** WRITES=1: forward changes as well (still not the paths below). */
  writes: boolean;
  /** The Host the page is opened on, "dev.localhost:5173" (11 §8.1). */
  host: string;
}

/** The Host header claudam-control allows without changing its configuration. */
export const upstreamHost = "127.0.0.1:7080";

/** Request headers passed on from the browser; everything else is dropped. */
const passHeaders = ["accept", "content-type", "content-length", "if-match", "idempotency-key"];

/** Response headers not passed back (hop-by-hop, or not for the dev page). */
const dropResponseHeaders = new Set(["connection", "keep-alive", "transfer-encoding", "set-cookie", "clear-site-data"]);

/**
 * Why the dev server will not forward a request, or null when it will.
 * The path is checked decoded, so %63redentials is credentials too.
 */
export function refusal(method: string, url: string, writes: boolean): string | null {
  const raw = url.split("?")[0] ?? "";
  let path: string;
  try {
    path = decodeURIComponent(raw);
  } catch {
    return "开发环境不转发这个地址";
  }
  if (!path.startsWith("/api/v1/") || path.includes("..") || path.includes("//")) return "开发环境不转发这个地址";
  if (path.includes("credentials")) return "开发环境不转发看 root 密码的请求";
  // The authenticator link (11 §3.8): a read session is refused anyway.
  if (path.includes("otpauth")) return "开发环境不转发看验证器二维码的请求";
  // Log in, log out, a read session, reauthentication: the session is
  // make web-dev's (11 §8.1), also with WRITES=1. /api/v1/sessions (the
  // list on the system page) is another route.
  if ((path === "/api/v1/session" || path.startsWith("/api/v1/session/")) && method !== "GET")
    return "开发环境的会话由 make web-dev 管：页面不登录、不退出、不换会话，也不重新验证";
  if (method !== "GET" && !writes) return "开发环境只读：只转发 GET（要试操作时用 make web-dev WRITES=1）";
  return null;
}

/**
 * Why a request does not come from the dev page itself, or null. The dev
 * server adds the session to every request that reaches it, so it checks
 * where a request comes from: another Origin or a cross-site fetch is a
 * web page in the same browser borrowing the session; another Host is DNS
 * rebinding (Vite's host check refuses it first; this is a second layer).
 */
export function foreign(headers: IncomingMessage["headers"], host: string): string | null {
  if (headers.host !== host) return `开发环境只认 ${host}`;
  const origin = headers.origin;
  if (origin !== undefined && origin !== `http://${host}`) return "开发环境不转发别的网页发来的请求";
  const site = headers["sec-fetch-site"];
  if (site !== undefined && site !== "same-origin") return "开发环境不转发别的网页发来的请求";
  return null;
}

/** The headers sent to claudam-control. */
export function upstreamHeaders(incoming: IncomingMessage["headers"], token: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const name of passHeaders) {
    const v = incoming[name];
    if (typeof v === "string") out[name] = v;
  }
  out.host = upstreamHost;
  out.authorization = `Bearer ${token}`;
  out["user-agent"] = "claudam-web-dev";
  return out;
}

function refuse(res: ServerResponse, status: number, code: string, message: string): void {
  res.writeHead(status, { "Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store" });
  res.end(JSON.stringify({ error: { code, message, details: { reason: "DevServer" } } }));
}

/** Connect middleware for /api/. */
export function devProxy(opts: DevProxyOptions) {
  const [hostname, portText] = opts.upstream.split(":");
  const port = Number(portText ?? "80");
  return (req: IncomingMessage, res: ServerResponse, next: () => void): void => {
    const url = req.url ?? "";
    if (!url.startsWith("/api/")) return next();
    const method = req.method ?? "GET";
    const why = foreign(req.headers, opts.host) ?? refusal(method, url, opts.writes);
    if (why !== null) return refuse(res, 403, "Forbidden", why);
    if (opts.token === null) return refuse(res, 503, "Unavailable", "开发服务器没有会话令牌：用 make web-dev 起");

    const up = http.request({ hostname, port, method, path: url, headers: upstreamHeaders(req.headers, opts.token) }, (upRes) => {
      const headers: Record<string, string | string[]> = {};
      for (const [k, v] of Object.entries(upRes.headers)) {
        if (v !== undefined && !dropResponseHeaders.has(k)) headers[k] = v;
      }
      res.writeHead(upRes.statusCode ?? 502, headers);
      upRes.pipe(res);
    });
    // The browser gave up (a cancelled query, a page left): so does the
    // request to claudam-control.
    res.on("close", () => {
      if (!res.writableFinished) up.destroy();
    });
    up.on("error", () => {
      if (!res.headersSent) refuse(res, 502, "Unavailable", "开发服务器连不上 claudam-control");
      else res.destroy();
    });
    // Always the body as it came: Content-Length is passed on, so a GET
    // that carries one must send it too or claudam-control waits for it.
    req.pipe(up);
  };
}
