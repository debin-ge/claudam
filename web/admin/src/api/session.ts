// Log in, reauthenticate and log out (03 §4.9, 11 §3.2, §3.7).
import { clearSessionToken, writeSessionToken } from "../lib/session";
import { request } from "./client";
import type { LoginOptions, LoginResponse, ReauthResponse } from "./types";

/**
 * Whether the login asks for a one-time code (03 §4.9, 11 §3.8). No
 * authentication; when it cannot be read the page asks for the code.
 */
export async function loginOptions(signal?: AbortSignal): Promise<LoginOptions> {
  return request<LoginOptions>("GET", "/api/v1/session/login-options", { login: true, signal });
}

/**
 * Exchanges the password and a one-time code (none while the code is
 * off: code is then null) for an operate session and stores the session
 * token. Neither the password nor the code is kept anywhere. A session
 * token already in the cookie goes along in the Authorization header, so
 * claudam-control revokes that older session.
 */
export async function login(password: string, code: string | null, label: string): Promise<LoginResponse> {
  const body: { password: string; code?: string; label?: string } = { password };
  if (code !== null) body.code = code;
  if (label !== "") body.label = label;
  const res = await request<LoginResponse>("POST", "/api/v1/session", { body, login: true });
  if (!res.sessionToken || !res.session) throw new Error("login answer without a session");
  writeSessionToken(res.sessionToken);
  return res;
}

/**
 * Enters a one-time code again (11 §3.7). A 401 is a wrong code, not a lost
 * session, so the cookie stays.
 */
export async function reauth(code: string): Promise<ReauthResponse> {
  return request<ReauthResponse>("POST", "/api/v1/session/reauth", { body: { code }, login: true });
}

/** Revokes the session; the cookie goes even when the request fails. */
export async function logout(): Promise<void> {
  try {
    await request<void>("DELETE", "/api/v1/session", { login: true });
  } finally {
    clearSessionToken();
  }
}
