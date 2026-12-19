// What a scenario is made of (11 §8.2): replies, and the untrusted text every
// scenario carries.
import type { ErrorBody } from "../api/types";

export interface Reply {
  /** 0: no answer at all (the connection fails). */
  status: number;
  /** JSON, unless text is given. */
  body?: unknown;
  /** A text/plain answer (GET /api/v1/system/ssh-public-key). */
  text?: string;
  headers?: Record<string, string>;
}

/** The bytes and headers a reply goes out with, for tests and Playwright alike. */
export function encodeReply(r: Reply): { body: string | null; headers: Record<string, string> } {
  if (r.text !== undefined) return { body: r.text, headers: { "Content-Type": "text/plain; charset=utf-8", ...r.headers } };
  return { body: r.status === 204 || r.body === undefined ? null : JSON.stringify(r.body), headers: { "Content-Type": "application/json", ...r.headers } };
}

export interface Scenario {
  /** What the scenario shows, in the owner's words. */
  title: string;
  routes: Record<string, Reply | Reply[]>;
}

export const ok = (body: unknown): Reply => ({ status: 200, body });
/** The request is lost: the browser sees a network failure. */
export const down: Reply = { status: 0 };
export const err = (status: number, code: ErrorBody["error"]["code"], message: string, details?: Record<string, unknown>): Reply => ({
  status,
  body: { error: { code, message, ...(details && { details }) } } satisfies ErrorBody,
});

/** Untrusted text that must show as text (11 §4.1). */
export const hostile = `<script>window.__pwned=1</script><img src=x onerror="window.__pwned=1">"'&`;

/** A reason code the page has no Chinese for: shown as is (11 §5 rule 5). */
export const unknownReason = "SomethingNewInV2";
