// The one place that talks to claudam-control (11 §3.1): same origin only,
// the session token in the Authorization header, the cookie never sent.
import { clearSessionToken, readSessionToken } from "../lib/session";
import type { ErrorBody } from "./types";

export class ApiError extends Error {
  readonly status: number;
  /** The error code of 02 §7.4, or "Network" when no answer came back. */
  readonly code: string;
  readonly details: Record<string, unknown>;
  /** Seconds, from Retry-After (429 RateLimited, 503 Unavailable). */
  readonly retryAfter: number | null;

  constructor(status: number, code: string, message: string, details: Record<string, unknown> = {}, retryAfter: number | null = null) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.details = details;
    this.retryAfter = retryAfter;
  }
}

let onUnauthorized: () => void = () => {};

/** What to do when claudam-control no longer accepts the session (11 §3.2 "401"). */
export function setUnauthorizedHandler(handler: () => void): void {
  onUnauthorized = handler;
}

let onReauthRequired: (() => Promise<boolean>) | null = null;
let pendingReauth: Promise<boolean> | null = null;

/**
 * What to do when a route wants a fresh one-time code (11 §3.7: 403
 * Forbidden, details.reason ReauthRequired): ask for the code and resolve
 * true once claudam-control took it, false when the user gave up. The
 * request is then sent again once, or fails with the 403. null removes the
 * handler (the dev environment has none: its session cannot reauthenticate).
 */
export function setReauthHandler(handler: (() => Promise<boolean>) | null): void {
  onReauthRequired = handler;
}

/** One question for every request that is waiting on the same code. */
function reauthenticate(handler: () => Promise<boolean>): Promise<boolean> {
  pendingReauth ??= Promise.resolve()
    .then(handler)
    .catch(() => false)
    .finally(() => {
      pendingReauth = null;
    });
  return pendingReauth;
}

function wantsReauth(err: unknown): err is ApiError {
  return err instanceof ApiError && err.status === 403 && err.code === "Forbidden" && err.details.reason === "ReauthRequired";
}

export interface RequestOptions {
  body?: unknown;
  signal?: AbortSignal;
  /**
   * The login, reauthentication and logout requests: a 401 there is a wrong
   * password or code, not a lost session, and they never ask for a code.
   */
  login?: boolean;
  /** The answer is text/plain (GET /api/v1/system/ssh-public-key). */
  text?: boolean;
  /** A body sent as it is, with its content type (the proxy import's CSV). */
  raw?: { body: string; type: string };
  /** Further request headers (Idempotency-Key). */
  headers?: Record<string, string>;
}

export async function request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
  if (!path.startsWith("/api/v1/")) throw new Error(`not an API path: ${path}`);
  try {
    return await send<T>(method, path, opts);
  } catch (err) {
    const handler = onReauthRequired;
    if (opts.login || handler === null || !wantsReauth(err)) throw err;
    if (!(await reauthenticate(handler))) throw err;
    // The same request once more: same method, path, body and headers.
    return send<T>(method, path, opts);
  }
}

async function send<T>(method: string, path: string, opts: RequestOptions): Promise<T> {
  const headers: Record<string, string> = { ...opts.headers, Accept: opts.text ? "text/plain" : "application/json" };
  const token = readSessionToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  let body: string | undefined;
  if (opts.raw !== undefined) {
    headers["Content-Type"] = opts.raw.type;
    body = opts.raw.body;
  } else if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(opts.body);
  }

  let res: Response;
  try {
    res = await fetch(path, {
      method,
      headers,
      body,
      credentials: "omit",
      cache: "no-store",
      redirect: "error",
      signal: opts.signal,
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    throw new ApiError(0, "Network", "连不上控制面");
  }

  if (res.ok) {
    if (res.status === 204) return undefined as T;
    const text = await res.text();
    if (opts.text) return text as T;
    // Some changes answer 200 with no body (OpenAPI lists no content).
    return (text === "" ? undefined : JSON.parse(text)) as T;
  }

  let errBody: Partial<ErrorBody> = {};
  try {
    errBody = (await res.json()) as ErrorBody;
  } catch {
    // Not JSON: e.g. the web container could not reach claudam-control.
  }
  const retry = Number.parseInt(res.headers.get("Retry-After") ?? "", 10);
  const err = new ApiError(
    res.status,
    errBody.error?.code ?? `HTTP ${res.status}`,
    errBody.error?.message ?? res.statusText,
    errBody.error?.details ?? {},
    Number.isFinite(retry) ? retry : null,
  );
  if (res.status === 401 && !opts.login) {
    clearSessionToken();
    onUnauthorized();
  }
  throw err;
}
