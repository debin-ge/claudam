// The authenticator's one-time code (03 §4.9): what the login page and the
// reauthentication box take, and how a rate limit reads.
import type { ApiError } from "../api/client";

/** Six digits. */
export const codePattern = /^[0-9]{6}$/;

/** Keeps the digits of what was typed or pasted ("123 456"), at most six. */
export function codeInput(value: string): string {
  return value.replace(/[^0-9]/g, "").slice(0, 6);
}

/**
 * The wait of a 429 RateLimited (Retry-After). Per source or every login
 * paused: the right password and code wait too, so it promises nothing.
 */
export function waitText(err: ApiError): string {
  return `错得太多，${err.retryAfter ?? 60} 秒后再试`;
}
