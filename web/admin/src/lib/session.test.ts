import { afterEach, describe, expect, it, vi } from "vitest";
import { clearSessionToken, cookieName, readSessionToken, writeSessionToken } from "./session";

const token = "cls_" + "A".repeat(43);

/** What the page writes to document.cookie, one string per write. */
function spyCookieWrites(): string[] {
  const writes: string[] = [];
  const desc = Object.getOwnPropertyDescriptor(Document.prototype, "cookie")!;
  vi.spyOn(document, "cookie", "set").mockImplementation((v: string) => {
    writes.push(v);
    desc.set!.call(document, v);
  });
  return writes;
}

afterEach(() => vi.restoreAllMocks());

describe("session cookie", () => {
  it("stores, reads and clears the session token", () => {
    expect(readSessionToken()).toBeNull();
    writeSessionToken(token);
    expect(readSessionToken()).toBe(token);
    clearSessionToken();
    expect(readSessionToken()).toBeNull();
  });

  it("is named claudam_session over http", () => {
    expect(cookieName()).toBe("claudam_session");
  });

  it("is a session cookie: Path=/ and SameSite=Strict, no Max-Age, no Expires, no Domain", () => {
    const writes = spyCookieWrites();
    writeSessionToken(token);
    expect(writes).toHaveLength(1);
    const [pair, ...attrs] = writes[0]!.split(";").map((s) => s.trim());
    expect(pair).toBe(`claudam_session=${token}`);
    expect(attrs).toEqual(["Path=/", "SameSite=Strict"]);
    expect(writes[0]).not.toMatch(/max-age|expires|domain|secure|httponly/i);
    clearSessionToken();
  });

  it("is deleted with Max-Age=0 and nothing in it", () => {
    writeSessionToken(token);
    const writes = spyCookieWrites();
    clearSessionToken();
    expect(writes).toEqual(["claudam_session=; Path=/; SameSite=Strict; Max-Age=0"]);
  });

  it("over https is __Host-claudam_session with Secure", () => {
    // Vitest's jsdom environment leaves its JSDOM object on globalThis.
    const dom = (globalThis as unknown as { jsdom: { reconfigure(o: { url: string }): void } }).jsdom;
    const before = window.location.href;
    dom.reconfigure({ url: "https://claudam.example/" });
    try {
      const writes = spyCookieWrites();
      expect(cookieName()).toBe("__Host-claudam_session");
      writeSessionToken(token);
      expect(writes[0]).toBe(`__Host-claudam_session=${token}; Path=/; SameSite=Strict; Secure`);
      expect(readSessionToken()).toBe(token);
      clearSessionToken();
      expect(writes[1]).toBe("__Host-claudam_session=; Path=/; SameSite=Strict; Secure; Max-Age=0");
      expect(readSessionToken()).toBeNull();
    } finally {
      dom.reconfigure({ url: before });
    }
  });

  it("ignores a value that is not a session token", () => {
    document.cookie = "claudam_session=cls_short; Path=/";
    expect(readSessionToken()).toBeNull();
    document.cookie = `claudam_session=${"x".repeat(47)}; Path=/`;
    expect(readSessionToken()).toBeNull();
    document.cookie = `other=${token}; Path=/`;
    expect(readSessionToken()).toBeNull();
    document.cookie = "claudam_session=; Path=/; Max-Age=0";
    document.cookie = "other=; Path=/; Max-Age=0";
  });

  it("refuses to store anything but a session token", () => {
    expect(() => writeSessionToken("an admin token")).toThrow();
    expect(() => writeSessionToken(token + "\r\nX: y")).toThrow();
  });
});
