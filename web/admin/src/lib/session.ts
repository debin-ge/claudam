// Where the page keeps the session token (11 §3.2). The cookie is only
// storage: claudam-control never reads it, every request carries the token in
// the Authorization header (src/api/client.ts).

const tokenPattern = /^cls_[A-Za-z0-9_-]{43}$/;

function secure(): boolean {
  return window.location.protocol === "https:";
}

/** claudam_session; __Host-claudam_session when the page is served over https. */
export function cookieName(): string {
  return secure() ? "__Host-claudam_session" : "claudam_session";
}

function attributes(): string {
  return "; Path=/; SameSite=Strict" + (secure() ? "; Secure" : "");
}

/** The stored session token, or null when there is none or it is malformed. */
export function readSessionToken(): string | null {
  const name = cookieName();
  for (const part of document.cookie.split(";")) {
    const eq = part.indexOf("=");
    if (eq < 0 || part.slice(0, eq).trim() !== name) continue;
    const value = part.slice(eq + 1).trim();
    return tokenPattern.test(value) ? value : null;
  }
  return null;
}

/**
 * Stores the token as a session cookie: no Max-Age and no Expires, so it goes
 * when the browser closes (11 §3.2). claudam-control ends the session itself
 * at its idle and maximum lifetimes; the page learns of it from a 401.
 */
export function writeSessionToken(token: string): void {
  if (!tokenPattern.test(token)) throw new Error("not a session token");
  document.cookie = `${cookieName()}=${token}${attributes()}`;
}

/** Deletes the cookie; Max-Age=0 here only removes it. */
export function clearSessionToken(): void {
  document.cookie = `${cookieName()}=${attributes()}; Max-Age=0`;
}
