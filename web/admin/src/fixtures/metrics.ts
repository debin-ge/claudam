// Work VM monitoring (03 §4.6, 11 §5 "监控"): made-up history in the shape
// the agent gives, deterministic, ending at the fixtures' NOW. aB3xQ9 has
// every range, with a stretch where the VM was stopped (nulls) and one
// bucket PVE skipped; other tenants answer each error the page explains.
import type { MetricPoint, WorkMetrics } from "../api/types";
import { NOW } from "./build";
import type { Reply } from "./common";
import { err, ok } from "./common";

const ranges = {
  "30m": { step: 60, count: 30 },
  "1h": { step: 60, count: 60 },
  "24h": { step: 60, count: 1440 },
  "3d": { step: 1800, count: 144 },
  "7d": { step: 1800, count: 336 },
} as const;

const GiB = 1073741824;

/** A smooth, repeatable wave in [0, 1). */
function wave(i: number, period: number, phase = 0): number {
  return (Math.sin((2 * Math.PI * (i + phase)) / period) + 1) / 2;
}

/**
 * When aB3xQ9 was created: inside the 7-day range only, so that range
 * starts late (the control plane drops the buckets before, 03 §4.6).
 */
export const CREATED = new Date(Date.parse(NOW) - 2 * 86400_000).toISOString().replace(/\.\d+Z$/, "Z");

export function workMetrics(range: keyof typeof ranges): WorkMetrics {
  const { step, count } = ranges[range];
  const since = Date.parse(CREATED) / 1000;
  const end = Math.floor(Date.parse(NOW) / 1000 / step) * step - step;
  const points: MetricPoint[] = [];
  for (let i = 0; i < count; i++) {
    const t = end - (count - 1 - i) * step;
    // PVE skips a bucket now and then: the line breaks there.
    if (i === Math.floor(count * 0.3)) continue;
    if (t < since) continue;
    // The VM was stopped for a while: buckets with nulls.
    const stopped = i >= Math.floor(count * 0.6) && i < Math.floor(count * 0.6) + Math.max(2, Math.floor(count / 20));
    const cpu = 0.08 + 0.35 * wave(i, count / 3) * wave(i, 7);
    points.push({
      t,
      cpu: stopped ? null : cpu,
      cpuMax: stopped ? null : Math.min(1, cpu + 0.2 * wave(i, 5, 2)),
      mem: stopped ? null : 1.2 * GiB + 1.6 * GiB * Math.min(1, i / count + 0.2),
      netIn: stopped ? null : 40_000 + 2_500_000 * wave(i, count / 4) ** 4,
      netOut: stopped ? null : 12_000 + 300_000 * wave(i, count / 5, 3) ** 3,
      diskRead: stopped ? null : 2_000_000 * wave(i, count / 2, 1) ** 6,
      diskWrite: stopped ? null : 300_000 + 8_000_000 * wave(i, 11) ** 8,
      psiCpu: stopped ? null : 1.5 * wave(i, 9),
      psiIo: stopped ? null : 4 * wave(i, count / 3, 5) ** 3,
      psiMem: stopped ? null : 0,
    });
  }
  return { vmid: 11001, range, stepSeconds: step, collectedAt: NOW, since: CREATED, points };
}

/** The metrics routes of the overview scenario. */
export function metricsReads(): Record<string, Reply> {
  const out: Record<string, Reply> = {};
  for (const r of Object.keys(ranges) as (keyof typeof ranges)[]) {
    out[`GET /api/v1/tenants/aB3xQ9/metrics/work?range=${r}`] = ok(workMetrics(r));
  }
  out["GET /api/v1/tenants/uNsCh1/metrics/work"] = err(404, "NotFound", "tenant uNsCh1 has no work VM", { reason: "NoWorkVM" });
  out["GET /api/v1/tenants/sVaGtD/metrics/work"] = err(409, "Conflict", "the agent on metal-test01 does not serve metrics yet; upgrade it", {
    reason: "AgentTooOld",
  });
  out["GET /api/v1/tenants/dG7kLm/metrics/work"] = err(503, "Unavailable", "host metal-test01 is not connected", { reason: "HostDisconnected" });
  return out;
}
