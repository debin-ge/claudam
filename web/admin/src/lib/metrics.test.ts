import { describe, expect, it } from "vitest";
import { formatBitRate, formatByteRate, formatBytes, formatPercent, linePath, nearest, niceBytesMax, niceMax, timeTicks, createdInside } from "./metrics";

describe("scales", () => {
  it("rounds up to 1, 2, 5 × 10^n", () => {
    expect(niceMax(0)).toBe(1);
    expect(niceMax(0, 10)).toBe(10);
    expect(niceMax(37)).toBe(50);
    expect(niceMax(100)).toBe(100);
    expect(niceMax(101)).toBe(200);
    expect(niceMax(0.3)).toBe(0.5);
    expect(niceMax(Number.NaN)).toBe(1);
  });
  it("rounds bytes to powers of two of a unit", () => {
    expect(niceBytesMax(3 * 1073741824)).toBe(4 * 1073741824);
    expect(niceBytesMax(4 * 1073741824)).toBe(4 * 1073741824);
    expect(niceBytesMax(700 * 1048576)).toBe(1024 * 1048576);
    expect(niceBytesMax(0)).toBe(1024);
  });
});

describe("formats", () => {
  it("writes bytes, rates and percentages", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1536)).toBe("1.5 KiB");
    expect(formatBytes(4294967296)).toBe("4 GiB");
    expect(formatByteRate(10 * 1048576)).toBe("10 MiB/s");
    expect(formatBitRate(125_000)).toBe("1 Mbit/s");
    expect(formatBitRate(100)).toBe("800 bit/s");
    expect(formatPercent(12.345)).toBe("12.3%");
    expect(formatPercent(0.5)).toBe("0.5%");
  });
});

describe("lines", () => {
  const x = (t: number) => t;
  const y = (v: number) => v;
  it("breaks at nulls and at missing buckets", () => {
    const d = linePath(
      [
        { t: 0, v: 1 },
        { t: 60, v: 2 },
        { t: 120, v: null },
        { t: 180, v: 3 },
        { t: 240, v: 4 },
        { t: 420, v: 5 },
      ],
      x,
      y,
      60,
    );
    expect(d).toBe("M0.0 1.0L60.0 2.0M180.0 3.0L240.0 4.0M420.0 5.0");
  });
  it("finds the nearest point", () => {
    const ts = [0, 60, 120];
    expect(nearest(ts, -5)).toBe(0);
    expect(nearest(ts, 29)).toBe(0);
    expect(nearest(ts, 31)).toBe(1);
    expect(nearest(ts, 500)).toBe(2);
    expect(nearest([], 1)).toBe(-1);
  });
  it("puts a few round ticks inside the range", () => {
    const from = Date.UTC(2026, 11, 16, 11, 0) / 1000;
    const ticks = timeTicks(from, from + 3600, 4);
    expect(ticks.length).toBeGreaterThanOrEqual(3);
    expect(ticks.length).toBeLessThanOrEqual(5);
    for (const t of ticks) {
      expect(t % 900).toBe(0);
      expect(t >= from && t <= from + 3600).toBe(true);
    }
    expect(timeTicks(10, 10)).toEqual([]);
  });
});

describe("createdInside", () => {
  const at = "2026-12-28T10:54:00Z";
  it("is true only when the tenant was created within the range", () => {
    expect(createdInside("1h", at, "2026-12-28T10:00:00Z")).toBe(true);
    expect(createdInside("1h", at, "2026-12-28T09:50:00Z")).toBe(false);
    expect(createdInside("24h", at, "2026-12-28T08:33:13Z")).toBe(true);
    expect(createdInside("7d", at, "2026-12-21T10:53:59Z")).toBe(false);
    expect(createdInside("7d", at, "2026-12-21T10:54:01Z")).toBe(true);
    expect(createdInside("30m", at, undefined)).toBe(false);
  });
});
