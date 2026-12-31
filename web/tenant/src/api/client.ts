// The one place that talks to the control plane (12 §8.3): same origin only.
// The session is an HttpOnly cookie, which pages cannot read; whether
// somebody is logged in is what GET /me says.
import type { components } from "./schema";

const PREFIX = "/api/user/v1";

export class ApiError extends Error {
  /** 0 when no answer came. */
  readonly status: number;
  /** The error code of 02 §7.4, or "Network". */
  readonly code: string;
  readonly reason: string | null;
  readonly field: string | null;
  /** Seconds, from Retry-After. */
  readonly retryAfter: number | null;

  constructor(status: number, code: string, message: string, about: { reason?: string; field?: string; retryAfter?: number } = {}) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.reason = about.reason ?? null;
    this.field = about.field ?? null;
    this.retryAfter = about.retryAfter ?? null;
  }
}

interface Handlers {
  /** The session is over. */
  signedOut: () => void;
  /** The terms changed while the pages were open. */
  termsChanged: () => void;
  /** Asks who it is; true once proved (12 §3.6). */
  reauth: () => Promise<boolean>;
}

let handlers: Partial<Handlers> = {};

/** Sets what happens on such answers; returns what takes it back. */
export function onAnswer(next: Partial<Handlers>): () => void {
  handlers = { ...handlers, ...next };
  return () => {
    handlers = Object.fromEntries(Object.entries(handlers).filter(([k, v]) => next[k as keyof Handlers] !== v));
  };
}

// The server's clock, as of the last answer: verifiedUntil is compared with
// it, never with the browser's.
let clock: { server: number; here: number } | null = null;

export function serverNow(): number {
  return clock === null ? Date.now() : clock.server + (performance.now() - clock.here);
}

export interface SendOptions {
  idempotencyKey?: string;
  /** A 401 is a wrong password or "nobody is logged in", not a lost session. */
  login?: boolean;
}

export function get<T>(path: string, options: SendOptions = {}): Promise<T> {
  return send<T>("GET", path, undefined, options);
}

/** A change always has a JSON body: `{}` when there is nothing to say (03 §4.12). */
export async function change<T = void>(method: "POST" | "PUT" | "DELETE", path: string, body: object = {}, options: SendOptions = {}): Promise<T> {
  try {
    return await send<T>(method, path, body, options);
  } catch (err) {
    if (!(err instanceof ApiError) || err.reason !== "ReauthRequired" || handlers.reauth === undefined) throw err;
    if (!(await handlers.reauth())) throw err;
    return send<T>(method, path, body, options);
  }
}

async function send<T>(method: string, path: string, body: object | undefined, options: SendOptions): Promise<T> {
  let res: Response;
  try {
    res = await fetch(PREFIX + path, {
      method,
      headers: {
        ...(options.idempotencyKey && { "Idempotency-Key": options.idempotencyKey }),
        Accept: "application/json",
        ...(body !== undefined && { "Content-Type": "application/json" }),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: "same-origin",
      cache: "no-store",
      redirect: "error",
    });
  } catch {
    throw new ApiError(0, "Network", "no answer");
  }
  const date = Date.parse(res.headers.get("Date") ?? "");
  if (!Number.isNaN(date)) clock = { server: date, here: performance.now() };

  if (res.ok) {
    if (res.status === 204 || (res.status === 202 && path !== "/orders")) return undefined as T;
    try {
      return (await res.json()) as T;
    } catch {
      throw new ApiError(0, "Network", "the answer broke off");
    }
  }
  const err = await refusal(res);
  if (res.status === 401 && !options.login && err.reason !== "WrongCredential") handlers.signedOut?.();
  if (err.reason === "TermsNotAccepted") handlers.termsChanged?.();
  throw err;
}

async function refusal(res: Response): Promise<ApiError> {
  let error: Partial<components["schemas"]["Error"]["error"]> = {};
  try {
    error = ((await res.json()) as components["schemas"]["Error"]).error;
  } catch {
    // Not JSON: Caddy could not reach claudam-control.
  }
  const wait = Number.parseInt(res.headers.get("Retry-After") ?? "", 10);
  return new ApiError(res.status, error.code ?? `HTTP ${res.status}`, error.message ?? res.statusText, {
    reason: error.details?.reason,
    field: error.details?.field,
    retryAfter: Number.isFinite(wait) ? wait : undefined,
  });
}
