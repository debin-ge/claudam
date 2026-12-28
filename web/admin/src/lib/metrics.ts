// Helpers for the work VM charts (11 §5 "监控"): scales, ticks, number
// formats and the line paths. Pure functions, tested in metrics.test.ts.

export const RANGES = [
  { value: "30m", label: "30 分钟", seconds: 1800 },
  { value: "1h", label: "1 小时", seconds: 3600 },
  { value: "24h", label: "24 小时", seconds: 86400 },
  { value: "3d", label: "3 天", seconds: 259200 },
  { value: "7d", label: "7 天", seconds: 604800 },
] as const;

export type Range = (typeof RANGES)[number]["value"];

/**
 * Whether the tenant was created inside the range shown: the control plane
 * drops the buckets before its creation (03 §4.6), so the chart starts late.
 */
export function createdInside(r: Range, collectedAt: string, since: string | undefined): boolean {
  if (!since) return false;
  const secs = RANGES.find((x) => x.value === r)!.seconds;
  return Date.parse(since) > Date.parse(collectedAt) - secs * 1000;
}

/** Ranges refreshed every minute while shown; the others only on request. */
export function autoRefresh(r: Range): boolean {
  return r === "30m" || r === "1h";
}

/** The smallest 1, 2 or 5 × 10^n at or above v (at least `floor`). */
export function niceMax(v: number, floor = 0): number {
  const m = Math.max(v, floor);
  if (!(m > 0) || !Number.isFinite(m)) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(m)));
  for (const k of [1, 2, 5, 10]) if (k * p >= m * (1 - 1e-9)) return k * p;
  return 10 * p;
}

/** A nice top for byte values: 1, 2, 4 … × 1024^n (so the axis reads 512 MiB, 4 GiB). */
export function niceBytesMax(v: number): number {
  if (!(v > 0) || !Number.isFinite(v)) return 1024;
  let unit = 1;
  while (v / unit >= 1024) unit *= 1024;
  let k = 1;
  while (k * unit < v * (1 - 1e-9)) k *= 2;
  return k * unit;
}

const BYTE_UNITS = ["B", "KiB", "MiB", "GiB", "TiB"];

function trim(n: number): string {
  if (n >= 100) return n.toFixed(0);
  if (n >= 10) return n.toFixed(1).replace(/\.0$/, "");
  return n.toFixed(2).replace(/\.?0+$/, "");
}

/** 1536 → "1.5 KiB". */
export function formatBytes(v: number): string {
  let i = 0;
  while (v >= 1024 && i < BYTE_UNITS.length - 1) {
    v /= 1024;
    i++;
  }
  return `${trim(v)} ${BYTE_UNITS[i]}`;
}

/** Bytes per second as "… /s". */
export function formatByteRate(v: number): string {
  return `${formatBytes(v)}/s`;
}

const BIT_UNITS = ["bit/s", "kbit/s", "Mbit/s", "Gbit/s"];

/** Bytes per second shown as bits per second, decimal units (network). */
export function formatBitRate(bytesPerSecond: number): string {
  let v = bytesPerSecond * 8;
  let i = 0;
  while (v >= 1000 && i < BIT_UNITS.length - 1) {
    v /= 1000;
    i++;
  }
  return `${trim(v)} ${BIT_UNITS[i]}`;
}

export function formatPercent(v: number): string {
  return `${trim(v)}%`;
}

/** The time on the axis: the hour for short ranges, the day too for long ones. */
export function formatTick(t: number, long: boolean, timeZone?: string): string {
  const o: Intl.DateTimeFormatOptions = long
    ? { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false, timeZone }
    : { hour: "2-digit", minute: "2-digit", hour12: false, timeZone };
  return new Intl.DateTimeFormat("zh-CN", o).format(new Date(t * 1000));
}

/** About `n` evenly spaced times between from and to, on multiples of a round step. */
export function timeTicks(from: number, to: number, n = 4): number[] {
  if (!(to > from)) return [];
  const steps = [60, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800];
  const want = (to - from) / n;
  const step = steps.find((s) => s >= want) ?? 86400 * Math.ceil(want / 86400);
  // Align to the local wall clock for steps of an hour or more.
  const offset = step >= 3600 ? new Date(from * 1000).getTimezoneOffset() * 60 : 0;
  const out: number[] = [];
  for (let t = Math.ceil((from - offset) / step) * step + offset; t <= to; t += step) out.push(t);
  return out;
}

export interface Pt {
  t: number;
  v: number | null;
}

/**
 * An SVG path through the points; a null value, or a gap longer than 1.5
 * steps, breaks the line (a VM that was stopped is not drawn over).
 */
export function linePath(pts: Pt[], x: (t: number) => number, y: (v: number) => number, step: number): string {
  let d = "";
  let prev: number | null = null;
  for (const p of pts) {
    if (p.v === null) {
      prev = null;
      continue;
    }
    const cmd = prev !== null && p.t - prev <= step * 1.5 ? "L" : "M";
    d += `${cmd}${x(p.t).toFixed(1)} ${y(p.v).toFixed(1)}`;
    prev = p.t;
  }
  return d;
}

/** The index of the point nearest to t (points sorted by t), or -1. */
export function nearest(ts: number[], t: number): number {
  if (ts.length === 0) return -1;
  let lo = 0;
  let hi = ts.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (ts[mid]! < t) lo = mid + 1;
    else hi = mid;
  }
  if (lo > 0 && t - ts[lo - 1]! < ts[lo]! - t) return lo - 1;
  return lo;
}
