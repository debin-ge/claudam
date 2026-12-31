// Events, the status the overview reads, the program library, backups and
// the session.
import type { Artifacts, BackupRemote, EventList, Status, StatusBrief, WhoAmI } from "../api/types";
import { ago } from "./build";
import { hostile } from "./common";
import { host1, host2 } from "./hosts";
import { proxies } from "./proxies";
import { allTenants, needsAttention } from "./tenants";

export const events: EventList = {
  items: [
    { id: 905, time: ago(1), level: "Critical", code: "HOST_FIREWALL_REVERTED", host: "metal-test02", resource: { kind: "HostConfig", name: "metal-test02" }, message: "transaction tx-0011 reverted", details: { reason: "ConfirmTimeout" } },
    { id: 904, time: ago(12), level: "Warning", code: "TENANT_VM_BUSY", host: "metal-test01", resource: { kind: "Tenant", name: "wT2ngB" }, message: "VM 1403 has an active task vncproxy by root@pam", details: { vmid: 1403, foreign: true } },
    { id: 903, time: ago(30), level: "Warning", code: "TENANT_BLOCKED", host: "metal-test01", resource: { kind: "Tenant", name: "Bk00Qx" }, message: hostile, details: { reason: "ProxyCheckFailed", note: hostile } },
    { id: 902, time: ago(60), level: "Info", code: "SOMETHING_NEW_IN_V2", host: "metal-test01", message: "an event code the page does not know", details: {} },
    { id: 901, time: ago(24 * 60 + 5), level: "Info", code: "CP_BACKUP_DONE", message: "backup written", details: {} },
  ],
  nextCursor: null,
};

/** The program library: the agent runs a1b2c3d; 9f8e7d6 rolled back on metal-test01. */
export const artifacts: Artifacts = {
  installVersion: "b2c3d4e",
  items: [
    { version: "b2c3d4e", sha256: "b".repeat(64), sizeBytes: 21_000_000, schemaRevision: 10, minControllerVersion: null, addedAt: ago(60) },
    { version: "9f8e7d6", sha256: "9".repeat(64), sizeBytes: 20_900_000, schemaRevision: 9, minControllerVersion: null, addedAt: ago(3 * 24 * 60) },
    { version: "a1b2c3d", sha256: "a".repeat(64), sizeBytes: 20_800_000, schemaRevision: 9, minControllerVersion: null, addedAt: ago(10 * 24 * 60) },
  ],
  failed: [{ host: "metal-test01", version: "9f8e7d6", sha256: "9".repeat(64), reason: "RolledBack", at: ago(2 * 24 * 60) }],
};

export const brief: StatusBrief = { controller: { id: "ctl-example", epoch: 6, epochLabel: "6-1a2b3c4d", readOnly: null, version: "e2e" }, backup: { lastOkAt: ago(3 * 60) }, portal: { enabled: true, issues: 3, outstanding: 3, suspended: 0, ending: 0 } };

export const backupRemote: BackupRemote = {
  endpoint: "https://s3.example.com",
  region: "us-east-1",
  bucket: "claudam-backups",
  prefix: "claudam/",
  pathStyle: false,
  accessKeyId: "EXAMPLE-ACCESS-KEY-ID",
  secretSet: true,
  version: 2,
  updatedAt: ago(10 * 24 * 60),
  lastAt: ago(3 * 60),
  lastResult: `PutObject: 403 AccessDenied ${hostile}`,
  lastObject: null,
};

/**
 * The backup upload as saved from the page (proposals/backup-remote-ui.md):
 * a change of the one above, and a first configuration on a MinIO with the
 * path style. Public example values only; the secret is never in an answer.
 */
export const backupRemoteChanged: BackupRemote = { ...backupRemote, bucket: "claudam-backups-2", version: 3, updatedAt: ago(0) };
export const backupRemoteNew: BackupRemote = {
  endpoint: "https://minio.example.com:9000",
  region: "us-east-1",
  bucket: "claudam-backups",
  prefix: "claudam/",
  pathStyle: true,
  accessKeyId: "AKIAIOSFODNN7EXAMPLE",
  secretSet: true,
  version: 1,
  updatedAt: ago(0),
  lastAt: null,
  lastResult: null,
  lastObject: null,
};
/** The login credential (11 §3.8): set, one-time code on; and the same with it off. */
export const adminCredential = { set: true, updatedAt: ago(2 * 24 * 60), pending: false, otpRequired: true };
export const adminCredentialOff = { ...adminCredential, otpRequired: false };
/** An example authenticator link: RFC 4648's test secret, not a real one. */
export const otpauthExample = "otpauth://totp/claudam:admin?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=claudam&algorithm=SHA1&digits=6&period=30";

/** POST …/backup-remote/test: the storage took the object, or refused it (written like an upload result). */
export const remoteTestOK = { object: "claudam/claudam-connection-test", result: "ok" };
export const remoteTestRefused = { object: "claudam/claudam-connection-test", result: `403 AccessDenied ${hostile}` };

const byPhase: Record<string, number> = {};
for (const t of allTenants) byPhase[t.phase ?? ""] = (byPhase[t.phase ?? ""] ?? 0) + 1;
const byState: Record<string, number> = {};
for (const p of proxies.proxies ?? []) byState[p.state ?? ""] = (byState[p.state ?? ""] ?? 0) + 1;

const attention = allTenants.filter(needsAttention);
export const status: Status = {
  controller: brief.controller,
  portal: brief.portal,
  hosts: [host1, host2].map((h) => ({
    name: h.name, phase: h.phase, connection: h.connection, cordoned: h.cordoned, schedulable: h.schedulable, agentVersion: h.agent?.version,
    firewall: h.config?.status?.firewall?.state, tenants: allTenants.filter((t) => t.host === h.name).length,
    capacity: { slotsFree: h.capacity?.slotsFree, tenantsFit: h.capacity?.tenantsFit }, writeBlocked: h.writeBlocked, proxySwap: h.proxySwap,
    accessPoint: h.name === "metal-test01" ? { phase: "Degraded", externalCheck: { result: "Failed", failed: ["uP2dTe", "hS7iLe"] }, accounts: { active: 2, pending: 1, failed: 2, inactive: 1 } } : null,
  })),
  tenants: { byPhase, attentionTotal: attention.length, attention: attention.map((t) => ({ id: t.id, phase: t.phase, reason: t.reason })) },
  proxies: { byState },
  held: [{ host: "metal-test02", kind: "Tenant", name: "zZ9yY8", generation: 2, reason: "ImportedByTakeover" }],
  events: { criticalSince: [events.items![0]!] },
  backup: { lastAt: ago(3 * 60), lastResult: "ok", lastOkAt: ago(3 * 60), remote: { configured: true, lastAt: backupRemote.lastAt, lastResult: backupRemote.lastResult, lastObject: backupRemote.lastObject } },
};


/** A read session from the admin token (the dev environment's kind, 11 §8.1). */
export const whoami: WhoAmI = {
  via: "session",
  session: {
    id: "s-example",
    actor: "admin",
    scope: "read",
    auth: "token",
    label: `e2e ${hostile}`,
    createdAt: ago(10),
    expiresAt: ago(-60 * 24 * 30),
    idleExpiresAt: ago(-60 * 24),
    reauthUntil: null,
  },
};

/**
 * A session that may change things: operate scope, from the password login,
 * its one-time code entered 10 minutes ago (so past the 5 of 11 §3.7).
 */
export const operator: WhoAmI = {
  via: "session",
  session: {
    ...whoami.session!,
    scope: "operate",
    auth: "password",
    label: "e2e operator",
    expiresAt: ago(-60 * 12 + 10),
    idleExpiresAt: ago(-30),
    reauthUntil: ago(10 - 5),
  },
};
