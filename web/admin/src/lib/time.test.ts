import { describe, expect, it } from "vitest";
import { ago, localTime, olderThanADay, utcTitle } from "./time";

const now = new Date("2026-12-16T12:00:00Z");

describe("time", () => {
  it("says how long ago", () => {
    expect(ago("2026-12-16T11:59:30Z", now)).toBe("30秒钟前");
    expect(ago("2026-12-16T11:55:00Z", now)).toBe("5分钟前");
    expect(ago("2026-12-16T09:00:00Z", now)).toBe("3小时前");
    expect(ago("2026-12-13T12:00:00Z", now)).toBe("3天前");
  });

  it("shows local time and gives UTC on hover", () => {
    expect(localTime("2026-12-16T08:07:00Z", "Asia/Shanghai")).toBe("2026/12/16 16:07");
    expect(utcTitle("2026-12-16T08:07:00Z")).toBe("2026-12-16T08:07:00Z (UTC)");
  });

  it("knows when a backup is more than a day old", () => {
    expect(olderThanADay("2026-12-15T11:59:00Z", now)).toBe(true);
    expect(olderThanADay("2026-12-15T12:01:00Z", now)).toBe(false);
  });
});
