import { describe, expect, it } from "vitest";
import type { PortalMail } from "../api/portal";
import {
  addressProblem,
  BODY_MAX,
  checkMail,
  emptyMail,
  fromInput,
  fromMail,
  limitProblem,
  lineProblem,
  mailBody,
  shown,
  textProblem,
  TITLE_MAX,
  toInput,
  wantsPassword,
} from "./portal";

const at = (name: string) => [name, "example.com"].join("@");
const stored: PortalMail = { host: "smtp.example.com", port: 465, security: "tls", username: at("notify"), passwordSet: true, from: at("notify"), fromName: "" };

describe("what an announcement and a refusal may hold", () => {
  it("one line, counted in characters", () => {
    expect(lineProblem("标题", " ", TITLE_MAX)).toBe("标题要填");
    expect(lineProblem("标题", "🙂".repeat(TITLE_MAX), TITLE_MAX)).toBeNull();
    expect(lineProblem("标题", "字".repeat(TITLE_MAX + 1), TITLE_MAX)).toContain("最多 100 个字，现在 101 个");
    expect(lineProblem("标题", "a\nb", TITLE_MAX)).toContain("一行");
    expect(lineProblem("标题", "a\u0085b", TITLE_MAX)).toContain("控制字符");
  });
  it("text with line breaks and tabs, no other control characters", () => {
    expect(textProblem("正文", "a\n\tb", BODY_MAX)).toBeNull();
    expect(textProblem("正文", "a\u001b[31mb", BODY_MAX)).toContain("控制字符");
    expect(textProblem("正文", "", BODY_MAX)).toBe("正文要填");
    expect(textProblem("理由", "", 500, true)).toBeNull();
  });
  it("a limit of 0 to 20", () => {
    for (const s of ["0", "1", "20"]) expect(limitProblem(s), s).toBeNull();
    for (const s of ["", "21", "-1", "1.5", "x", "1e1"]) expect(limitProblem(s), s).not.toBeNull();
  });
});

describe("when an announcement is shown", () => {
  const now = new Date("2026-12-16T12:00:00Z");
  it.each([
    ["2026-12-16T12:00:01Z", null, "before"],
    ["2026-12-16T12:00:00Z", null, "now"],
    ["2026-12-16T11:00:00Z", "2026-12-16T12:00:01Z", "now"],
    ["2026-12-16T11:00:00Z", "2026-12-16T12:00:00Z", "over"],
  ] as const)("%s to %s: %s", (startsAt, endsAt, want) => expect(shown({ startsAt, endsAt }, now)).toBe(want));

  it("typed times go there and back in this computer's zone", () => {
    const typed = toInput("2026-12-16T12:34:56Z");
    expect(typed).toMatch(/^2026-12-1[567]T\d\d:\d4$/);
    expect(fromInput(typed)).toBe("2026-12-16T12:34:00.000Z");
    expect(toInput(null)).toBe("");
    expect(fromInput("")).toBeUndefined();
    expect(fromInput("no time")).toBeUndefined();
  });
});

describe("the SMTP account", () => {

  it("wants the password again for another server or account, not for the rest", () => {
    const f = fromMail(stored);
    expect(wantsPassword(f, null)).toBe(true);
    expect(wantsPassword(f, stored)).toBe(false);
    expect(wantsPassword({ ...f, host: "SMTP.example.com ", port: "587", security: "starttls", from: at("other") }, stored)).toBe(false);
    expect(wantsPassword({ ...f, host: "smtp2.example.com" }, stored)).toBe(true);
    expect(wantsPassword({ ...f, username: at("other") }, stored)).toBe(true);
    expect(checkMail({ ...f, username: at("other") }, "", stored).password).toContain("重新填");
    expect(checkMail(f, "", stored)).toEqual({});
  });
  it("names what is wrong", () => {
    expect(Object.keys(checkMail(emptyMail, "", null)).sort()).toEqual(["from", "host", "password", "username"]);
    const f = fromMail(stored);
    for (const host of ["smtp://smtp.example.com", "smtp.example.com:465", "-x", "a b"]) expect(checkMail({ ...f, host }, "x", stored).host, host).toBeTruthy();
    for (const host of ["192.0.2.5", "2001:db8::5", "smtp"]) expect(checkMail({ ...f, host }, "x", stored).host, host).toBeUndefined();
    expect(checkMail({ ...f, port: "25" }, "", stored).port).toContain("465");
    expect(checkMail({ ...f, port: "70000" }, "", stored).port).toBeTruthy();
    expect(checkMail({ ...f, fromName: "a\r\nBcc: x" }, "", stored).fromName).toBeTruthy();
    expect(addressProblem(`claudam <${at("x")}>`)).toBeTruthy();
    expect(addressProblem(at("x"))).toBeNull();
  });
  it("sends a password only when one was typed", () => {
    const f = { ...fromMail(stored), host: " smtp.example.com " };
    expect(mailBody(f, "")).toEqual({ host: "smtp.example.com", port: 465, security: "tls", username: at("notify"), from: at("notify") });
    expect(mailBody({ ...f, fromName: " claudam " }, "typed")).toMatchObject({ password: "typed", fromName: "claudam" });
  });
});
