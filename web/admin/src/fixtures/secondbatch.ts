// The second batch of the API (M9-09, 03 §4.9) in the fixtures: the lists
// the system, events, proxy and detail pages read, and the three changes.
// Built by a function the scenarios call with their own values, so this
// file needs nothing from scenarios.ts at load time.
import type { ActionListItem, AuditEntry, BackupRecord, Page, ProxyHistoryEntry, SessionListItem } from "../api/secondbatch";
import type { Artifacts, Event } from "../api/types";
import { ago } from "./build";
import type { Reply } from "./common";

const ok = (body: unknown): Reply => ({ status: 200, body });
const page = <T,>(items: T[], nextBefore: number | string | null = null): Page<T> => ({ items, nextBefore });

export interface SecondBatchInput {
  /** Untrusted text that must show as text (11 §4.1). */
  hostile: string;
  /** The overview's events, newest first; the first is Critical. */
  events: Event[];
  /** The session making the requests (GET /api/v1/session). */
  current: string;
  /** The proxies in the pool. */
  proxyIds: number[];
}

/** The audit log: a full first page (so there is an older one) and three more. */
function audit(hostile: string, current: string): AuditEntry[] {
  const kinds: [string, string, { kind: string; name: string } | null, number, string | null][] = [
    ["POST", "/api/v1/tenants/aB3xQ9/actions/verify", { kind: "Tenant", name: "aB3xQ9" }, 202, null],
    ["PATCH", "/api/v1/tenants/aB3xQ9", { kind: "Tenant", name: "aB3xQ9" }, 409, "Conflict"],
    ["POST", "/api/v1/system/backup", null, 200, null],
    ["POST", "/api/v1/session", null, 200, null],
  ];
  return Array.from({ length: 53 }, (_, i) => {
    const [method, path, target, status, errorCode] = kinds[i % kinds.length]!;
    return {
      id: 1100 - i,
      at: ago(5 + i * 7),
      actor: i % 3 === 0 ? "token" : `session:${current}`,
      // Local name for the admin token; a documentation address for the
      // sessions; empty on the oldest records, written before M12.
      source: i >= 50 ? "" : i % 3 === 0 ? "local" : "198.51.100.23",
      method,
      path,
      target,
      status,
      errorCode,
      summary: path.endsWith("/session") ? { result: "ok", label: "laptop" } : i === 1 ? { note: hostile } : {},
      digest: (i % 10).toString().repeat(64),
    };
  });
}

const backups: BackupRecord[] = [
  { id: 42, at: ago(3 * 60), file: "claudam-backup-20261216T090000Z-e6.tar.age", sizeBytes: 3_400_000, sha256: "4".repeat(64), result: "ok", epoch: 6, remote: { at: ago(3 * 60 - 1), result: "ok" } },
  { id: 41, at: ago(27 * 60), file: "", sizeBytes: 0, sha256: "", result: "pg_dump: connection refused", epoch: 6, remote: null },
  { id: 40, at: ago(51 * 60), file: "claudam-backup-20261214T090000Z-e6.tar.age", sizeBytes: 3_300_000, sha256: "3".repeat(64), result: "ok", epoch: 6, remote: null },
];

/** Every agent version the control plane carries, and the failed releases of both hosts. */
const artifacts: Artifacts = {
  installVersion: "b2c3d4e",
  items: [
    { version: "b2c3d4e", sha256: "b".repeat(64), sizeBytes: 21_000_000, schemaRevision: 10, minControllerVersion: null, addedAt: ago(60) },
    { version: "9f8e7d6", sha256: "9".repeat(64), sizeBytes: 20_900_000, schemaRevision: 9, minControllerVersion: null, addedAt: ago(3 * 24 * 60) },
    { version: "a1b2c3d", sha256: "a".repeat(64), sizeBytes: 20_800_000, schemaRevision: 9, minControllerVersion: null, addedAt: ago(10 * 24 * 60) },
  ],
  failed: [
    { host: "metal-test01", version: "9f8e7d6", sha256: "9".repeat(64), reason: "RolledBack", at: ago(2 * 24 * 60) },
    { host: "metal-test02", version: "9f8e7d6", sha256: "9".repeat(64), reason: "RolledBack", at: ago(2 * 24 * 60 + 30) },
  ],
};

const action = (a: Partial<ActionListItem> & Pick<ActionListItem, "id" | "kind" | "state">): ActionListItem => ({
  host: "metal-test01",
  target: { kind: "Tenant", name: "aB3xQ9" },
  reason: "",
  result: null,
  issuedAt: ago(60),
  expiresAt: ago(50),
  finishedAt: null,
  ...a,
});

const hostActions: ActionListItem[] = [
  action({ id: "01JFAKE000000000000000000C", kind: "RunChecks", state: "Running", target: { kind: "HostConfig", name: "metal-test01" }, issuedAt: ago(2), expiresAt: ago(-8) }),
  action({ id: "01JFAKE000000000000000000B", kind: "Verify", state: "Succeeded", issuedAt: ago(20), finishedAt: ago(19), result: { checks: ["ok"] } }),
  action({
    id: "01JFAKE000000000000000000A",
    kind: "FirewallApply",
    state: "Failed",
    target: { kind: "HostConfig", name: "metal-test01" },
    issuedAt: ago(3 * 60),
    finishedAt: ago(3 * 60 - 1),
    result: { error: "transaction tx-0010 already open" },
  }),
];

const tenantActions: ActionListItem[] = [
  hostActions[1]!,
  action({ id: "01JFAKE0000000000000000009", kind: "RestartGatewayServices", state: "Expired", issuedAt: ago(2 * 24 * 60), expiresAt: ago(2 * 24 * 60 - 10) }),
];

function sessions(hostile: string, current: string): SessionListItem[] {
  return [
    {
      id: current,
      scope: "read",
      label: `e2e ${hostile}`,
      actor: "admin",
      createdAt: ago(10),
      lastUsedAt: ago(0),
      expiresAt: ago(-60 * 24 * 30),
      idleExpiresAt: ago(-60 * 24 * 7),
      userAgent: "Mozilla/5.0 (X11; Linux x86_64) Playwright",
      current: true,
    },
    {
      id: "s-laptop",
      scope: "operate",
      label: "laptop",
      actor: "admin",
      createdAt: ago(2 * 24 * 60),
      lastUsedAt: ago(90),
      expiresAt: ago(-60 * 24 * 28),
      idleExpiresAt: ago(-60 * 24 * 7 + 90),
      userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_0) Firefox/140.0",
      current: false,
    },
    {
      id: "s-devenv",
      scope: "read",
      label: "make web-dev",
      actor: "admin",
      createdAt: ago(5 * 60),
      lastUsedAt: ago(5),
      expiresAt: ago(-60 * 24 * 30 + 5 * 60),
      idleExpiresAt: ago(-60 * 24 * 7 + 5),
      userAgent: hostile,
      current: false,
    },
  ];
}

function proxyHistory(id: number, hostile: string): ProxyHistoryEntry[] {
  const imported: ProxyHistoryEntry = { id: id * 10, at: ago(10 * 24 * 60), from: "", to: "Free", tenant: null, reason: "Imported", details: null };
  if (id !== 100) return [imported];
  return [
    { id: id * 10 + 2, at: ago(45), from: "Assigned", to: "Suspect", tenant: "aB3xQ9", reason: "ProxyUnreachable", details: { proxy: `203.0.113.${id}:1080`, verdict: hostile, generation: 3 } },
    { id: id * 10 + 1, at: ago(3 * 24 * 60), from: "Free", to: "Assigned", tenant: "aB3xQ9", reason: "Assigned", details: null },
    imported,
  ];
}

export function secondBatch(o: SecondBatchInput) {
  const log = audit(o.hostile, o.current);
  const critical = o.events.filter((e) => e.level === "Critical");
  const older: Event = {
    id: 880,
    time: ago(3 * 24 * 60),
    level: "Critical",
    code: "CP_AGENT_UPGRADE_FAILED",
    host: "metal-test02",
    resource: { kind: "HostConfig", name: "metal-test02" },
    message: "upgrade to 9f8e7d6 rolled back",
    details: {},
    acknowledgedAt: null,
  };
  const unseen = o.events.filter((e) => e.id !== undefined && e.id >= 904).map((e) => ({ ...e, acknowledgedAt: null }));
  const seen = o.events.filter((e) => e.id !== undefined && e.id < 904).map((e) => ({ ...e, acknowledgedAt: ago(20) }));

  const reads: Record<string, Reply | Reply[]> = {
    "GET /api/v1/audit?limit=50": ok(page(log.slice(0, 50), log[49]!.id)),
    "GET /api/v1/audit?before=1051&limit=50": ok(page(log.slice(50))),
    "GET /api/v1/audit?target=aB3xQ9&limit=50": ok(page(log.filter((a) => a.target?.name === "aB3xQ9"))),
    "GET /api/v1/system/backups?limit=50": ok(page(backups)),
    "GET /api/v1/artifacts": ok(artifacts),
    "GET /api/v1/sessions": ok({ items: sessions(o.hostile, o.current) }),
    "GET /api/v1/actions?host=metal-test01&limit=50": ok(page(hostActions)),
    "GET /api/v1/actions?target=aB3xQ9&limit=50": ok(page(tenantActions)),
    // Any other host or object: none yet.
    "GET /api/v1/actions": ok(page([])),
    // The overview: the critical events not marked seen, however old.
    "GET /api/v1/events?level=Critical&acknowledged=false&order=desc&limit=21": ok({ items: [...critical.map((e) => ({ ...e, acknowledgedAt: null })), older], nextCursor: null }),
    "GET /api/v1/events?acknowledged=false&order=desc&limit=100": ok({ items: unseen, nextCursor: null }),
    "GET /api/v1/events?acknowledged=true&order=desc&limit=100": ok({ items: seen, nextCursor: null }),
  };
  for (const id of o.proxyIds) reads[`GET /api/v1/proxies/${id}/history`] = ok(page(proxyHistory(id, o.hostile)));

  /** The first-tier changes of the second batch, taken (11 §6). */
  const tier1: Record<string, Reply | Reply[]> = {
    "POST /api/v1/events/ack": ok({ acknowledged: 2, at: ago(0) }),
    "DELETE /api/v1/sessions/s-laptop": { status: 204 },
    "DELETE /api/v1/sessions/s-devenv": { status: 204 },
  };
  return { reads, tier1 };
}
