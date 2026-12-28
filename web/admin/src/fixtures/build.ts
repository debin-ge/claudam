// Builders for the fixtures (11 §8.2). The condition lists come from
// meta.json, which a Go test keeps equal to internal/resources, so the
// fixtures carry no copy of 02's tables. Every value is made up: names,
// documentation address ranges (192.0.2.0/24, 198.51.100.0/24,
// 203.0.113.0/24), no real token, password or key.
import type { Access, Condition, Meta, SoftwareProgress, TenantDetail, TenantRow, TenantServicePort, TenantServices, TenantStatus, WaitingInfo } from "../api/types";
import metaJSON from "./meta.json" with { type: "json" };

/** meta.json as the API type (its strings are checked in fixtures.test.ts). */
export const meta = metaJSON as unknown as Meta;

/** The fixtures' "now"; tests and Playwright pin the clock to it. */
export const NOW = "2026-12-16T12:00:00Z";

/** A time `minutes` before NOW, as the API writes it. */
export function ago(minutes: number): string {
  return new Date(Date.parse(NOW) - minutes * 60_000).toISOString().replace(".000Z", "Z");
}

export type Kind = "Tenant" | "HostConfig" | "Template" | "AccessPoint";

export function conditionTypes(kind: Kind, cls: "Step" | "Health"): string[] {
  return (meta.resources?.[kind]?.conditions ?? []).filter((c) => c.class === cls).map((c) => c.type ?? "");
}

export interface ConditionsOptions {
  generation: number;
  /** The step that is not done: earlier steps are True, later NotEvaluated. */
  stoppedAt?: string;
  /** stoppedAt's status and reason; False with the reason, or Unknown InProgress. */
  stepStatus?: "False" | "Unknown";
  stepReason?: string;
  stepMessage?: string;
  /** Health conditions that are False, by type, with their reasons. */
  unhealthy?: Record<string, string>;
  details?: Record<string, Record<string, unknown>>;
}

/** All conditions of a kind in meta's order (11 §5 rule 1). */
export function conditions(kind: Kind, o: ConditionsOptions): Condition[] {
  const steps = conditionTypes(kind, "Step");
  const stop = o.stoppedAt === undefined ? steps.length : steps.indexOf(o.stoppedAt);
  if (stop < 0) throw new Error(`${kind} has no step ${o.stoppedAt}`);
  const at = ago(30);
  const out: Condition[] = steps.map((type, i) => {
    const base = { type, class: "Step" as const, observedGeneration: o.generation, lastTransitionTime: at, message: "" };
    if (i < stop) return { ...base, status: "True", reason: "Done" };
    if (i === stop) {
      const status = o.stepStatus ?? "False";
      return { ...base, status, reason: o.stepReason ?? (status === "Unknown" ? "InProgress" : "RetryBudgetExhausted"), message: o.stepMessage ?? "" };
    }
    return { ...base, status: "Unknown", reason: "NotEvaluated" };
  });
  for (const type of conditionTypes(kind, "Health")) {
    const bad = o.unhealthy?.[type];
    const evaluated = o.stoppedAt === undefined;
    out.push({
      type,
      class: "Health",
      status: bad !== undefined ? "False" : evaluated ? "True" : "Unknown",
      reason: bad ?? (evaluated ? "Healthy" : "NotEvaluated"),
      message: "",
      observedGeneration: o.generation,
      lastTransitionTime: at,
    });
  }
  for (const c of out) {
    const d = o.details?.[c.type ?? ""];
    if (d) c.details = d;
  }
  return out;
}

/** The install items the fixtures use, as a declaration copies them (03 §4.6). */
export const softwareCatalog: Record<string, { verify: string; timeoutSeconds: number }> = {
  node: { verify: "node --version && npm --version", timeoutSeconds: 600 },
  meridian: { verify: "meridian --version", timeoutSeconds: 900 },
  ripgrep: { verify: "rg --version", timeoutSeconds: 120 },
};

/** A made-up SHA-256 per item and revision: 64 hex digits, obviously not real. */
export function fakeSha(name: string, revision: number): string {
  const hex = Array.from(`${name}${revision}`, (c) => c.charCodeAt(0).toString(16)).join("");
  return hex.repeat(Math.ceil(64 / hex.length)).slice(0, 64);
}

export interface SoftwareOption {
  name: string;
  /** The revision copied into the declaration. */
  revision: number;
  /** The agent's progress; omit for an item not reported yet. */
  state?: SoftwareProgress["state"];
  seconds?: number;
}

/** An open service port as the control plane gives it; url "" while the feature is off. */
export function servicePort(tenant: string, port: number, o: Partial<TenantServicePort> = {}): TenantServicePort {
  return { port, protocol: "http", plainHttp: false, note: "", url: `https://${tenant.toLowerCase()}${port}.claudam.example`, live: true, ...o };
}

export interface TenantOptions {
  id: string;
  slot: number;
  /** The control plane's phase (list and detail), meta controlPhases. */
  controlPhase: string;
  reason?: string;
  /** The agent's status.phase; omit for a tenant with no status yet. */
  phase?: string;
  generation?: number;
  observedGeneration?: number;
  cond?: Omit<ConditionsOptions, "generation">;
  status?: Partial<TenantStatus>;
  waiting?: WaitingInfo;
  note?: string;
  host?: string | null;
  accessState?: Access["state"];
  delivered?: boolean;
  deleteAfter?: string | null;
  /** Chosen install items, in order: copied into the spec once scheduled. */
  software?: SoftwareOption[];
  services?: TenantServices;
}

/** A tenant's detail; tenantRow gives its list row. */
export function tenant(o: TenantOptions): TenantDetail {
  const host = o.host === undefined ? "metal-test01" : o.host;
  const generation = o.generation ?? 3;
  const observed = o.observedGeneration ?? generation;
  const egressIP = `198.51.100.${100 + o.slot}`;
  const delivered = o.delivered ?? (o.phase === "Ready" || o.phase === "Degraded" || o.phase === "Updating");
  const chosen = o.software ?? [];
  const progress: SoftwareProgress[] = chosen.flatMap(({ name, revision, state, seconds }) =>
    state === undefined ? [] : [{ name, revision, state, ...(seconds !== undefined && { seconds }) }],
  );
  const status: TenantStatus | null =
    o.phase === undefined
      ? null
      : {
          observedGeneration: observed,
          phase: o.phase,
          conditions: conditions("Tenant", { generation: observed, ...o.cond }),
          everReady: delivered,
          blocked: null,
          ...(host !== null && { gateway: { vmid: 1000 + o.slot * 2, incarnation: 1, power: "running", template: "gw-2026-12", configDigest: "sha256:0000000000000000", secretVersion: 1 } }),
          ...((delivered || progress.length > 0) && {
            work: {
              vmid: 1001 + o.slot * 2,
              incarnation: 1,
              power: "running",
              template: "work-2026-12",
              sshHostKeys: ["ssh-ed25519 SHA256:AAAAexampleexampleexampleexampleexample00"],
              ...(progress.length > 0 && { software: progress }),
            },
          }),
          ...(delivered && { egressIP }),
          ...(o.waiting && { waiting: o.waiting }),
          ...o.status,
        };
  return {
    id: o.id,
    host,
    slot: host === null ? null : o.slot,
    phase: o.controlPhase,
    reason: o.reason ?? "",
    proxySwaps: 0,
    everReady: delivered,
    deliveredAt: delivered ? ago(2 * 24 * 60) : null,
    deleteAfter: o.deleteAfter ?? null,
    note: o.note ?? "",
    createdAt: ago(3 * 24 * 60),
    purgedAt: null,
    software: chosen.map((x) => x.name),
    generation: host === null ? null : generation,
    spec:
      host === null
        ? null
        : {
            state: "Present",
            slot: o.slot,
            gateway: { limits: { maxConnections: 2048, newTcpPerSecond: 200, newUdpPerSecond: 100 } },
            work: {
              power: "Unmanaged",
              sizes: { cores: 4, memoryMiB: 4096, diskGiB: 40 },
              diskLimits: {
                iopsRead: 30000, iopsWrite: 6000, mbpsRead: 160, mbpsWrite: 160,
                burstIopsRead: 60000, burstIopsWrite: 12000, burstMbpsRead: 320, burstMbpsWrite: 320, burstSeconds: 60,
              },
              ...(chosen.length > 0 && {
                software: chosen.map(({ name, revision }) => ({ name, revision, scriptSha256: fakeSha(name, revision), ...softwareCatalog[name] })),
              }),
            },
          },
    status,
    proxy: { id: o.slot, address: `203.0.113.${o.slot}`, port: 1080, state: "Assigned" },
    access: {
      key: null,
      state: o.accessState ?? "NoKey",
      reason: "",
      port: null,
      login: null,
      knownHosts: null,
      externalCheck: null,
    },
    services: o.services ?? { ports: [], blocked: delivered ? null : { reason: "NotDelivered" }, plainHttpAvailable: false },
    owner: null,
    ownership: { state: "Unassigned", version: 0, startedAt: null, nextOwner: null, cleanup: null },
    history: [{ id: o.slot * 10, at: ago(60), from: "Declared", to: o.controlPhase, reason: o.reason ?? "", generation }],
    historyTotal: 1,
  };
}

export function tenantRow(d: TenantDetail, attention = false): TenantRow {
  return {
    id: d.id,
    host: d.host,
    slot: d.slot,
    phase: d.phase,
    reason: d.reason,
    egressIP: d.status?.egressIP ?? null,
    deliveredAt: d.deliveredAt,
    note: d.note,
    createdAt: d.createdAt,
    accessState: d.access?.state,
    generation: d.generation,
    observedGeneration: d.status?.observedGeneration ?? null,
    owner: d.owner,
    attention,
  };
}
