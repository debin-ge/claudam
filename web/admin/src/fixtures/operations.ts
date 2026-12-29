// Changes answering as claudam-control does when it takes them, tier by tier
// (11 §6), and the second batch (M9-09).
import type { ActionRecord, ActionRef } from "../api/types";
import { NOW, ago, fakeSha } from "./build";
import type { Reply } from "./common";
import { hostile, ok } from "./common";
import { hostSpec } from "./hosts";
import { portalTier1, portalTier2 } from "./portal";
import { proxies } from "./proxies";
import { secondBatch } from "./secondbatch";
import { orderedSoftware, softwareFull, withoutScript } from "./software";
import { backupRemoteChanged, events, remoteTestOK, whoami } from "./system";
import { readyWithKey, withMeridian } from "./tenants";

export const actionRef: ActionRef = { actionId: "act-0001", state: "Pending" };
export const actionAt = (state: string, result: unknown = null): ActionRecord => ({
  id: "act-0001", host: "metal-test01", kind: "Verify", target: { kind: "Tenant", name: "aB3xQ9" }, state, reason: "", result, expiresAt: ago(-10),
});

/** The second batch's lists and changes (M9-09). */
export const second = secondBatch({ hostile, events: events.items ?? [], current: whoami.session!.id!, proxyIds: (proxies.proxies ?? []).map((p) => p.id!) });

/** Every first-tier change answering as claudam-control does when it takes it (11 §6). */
export const tier1: Record<string, Reply | Reply[]> = {
  "POST /api/v1/tenants/aB3xQ9/actions/verify": ok(actionRef),
  "POST /api/v1/tenants/aB3xQ9/actions/restart-gateway-services": ok(actionRef),
  "POST /api/v1/tenants/aB3xQ9/actions/retry": ok(actionRef),
  "POST /api/v1/tenants/pD4lTn/actions/undelete": ok({ id: "pD4lTn", phase: "Ready" }),
  "PATCH /api/v1/tenants/aB3xQ9": ok({ generation: 5 }),
  "PUT /api/v1/tenants/aB3xQ9/access-key": ok({
    access: { ...readyWithKey.access, state: "Pending", key: { ...readyWithKey.access!.key, fingerprint: "SHA256:newKeyExample", source: "registered", privateKeyStored: false } },
  }),
  "POST /api/v1/tenants": { status: 201, body: { tenants: [{ id: "nEw001", phase: "Scheduled" }, { id: "nEw002", phase: "Unschedulable" }], unschedulable: 1 } },
  "POST /api/v1/hosts/metal-test01/actions/cordon": ok({ name: "metal-test01", cordoned: true }),
  "POST /api/v1/hosts/metal-test01/actions/uncordon": ok({ name: "metal-test01", cordoned: false }),
  "POST /api/v1/hosts/metal-test01/actions/pause": ok(actionRef),
  "POST /api/v1/hosts/metal-test01/actions/resume": ok(actionRef),
  "POST /api/v1/hosts/metal-test01/actions/run-checks": ok(actionRef),
  "POST /api/v1/hosts/metal-test01/actions/retry": ok(actionRef),
  "POST /api/v1/hosts/metal-test01/actions/resume-proxy-swap": ok({ host: "metal-test01", proxySwapSuspended: false }),
  "POST /api/v1/hosts/metal-test01/access-point/actions/retry": ok(actionRef),
  "PUT /api/v1/hosts/metal-test01/default-templates": ok({ gateway: "gw-2026-12", work: "work-2027-01" }),
  "POST /api/v1/templates": { status: 201, body: { host: "metal-test01", name: "gw-2027.1.1", generation: 1, spec: {} } },
  "POST /api/v1/templates/work-2027-01/actions/retry?host=metal-test01": ok(actionRef),
  "POST /api/v1/proxies/import": ok({ imported: 2, skipped: [{ line: 3, reason: "Duplicate" }] }),
  "POST /api/v1/proxies/100/test": ok({ ok: true, handshakeMs: 48 }),
  "POST /api/v1/proxies/103/test": ok({ ok: false, handshakeMs: 63, reason: "ProxyAuthFailed" }),
  "POST /api/v1/proxies/100/quality": ok({
    ok: true, handshakeMs: 50, egressIP: "198.51.100.201",
    targets: [
      { target: "https://one.example.net/", ms: 130, egressIP: "198.51.100.201" },
      { target: "https://two.example.net/", ms: 155, egressIP: "198.51.100.201" },
    ],
  }),
  "PATCH /api/v1/proxies/100": ok({ id: 100, state: "Disabled" }),
  "PATCH /api/v1/proxies/103": ok({ id: 103, state: "Free" }),
  "PATCH /api/v1/proxies/106": ok({ id: 106, state: "Used" }),
  ...second.tier1,
  ...portalTier1,
  "PUT /api/v1/software": ok({ items: orderedSoftware }),
  "PATCH /api/v1/tenants/sWfAil": ok({ generation: 5 }),
};

/**
 * Every second-tier change answering as claudam-control does when it takes it
 * (11 §6). The root password is not here: no fixture holds anything that
 * looks like a secret (fixtures.test.ts); the tests that show it answer
 * that one route themselves.
 */
export const tier2: Record<string, Reply | Reply[]> = {
  "DELETE /api/v1/proxies/100?confirm=100": { status: 204 },
  // The login key (08 rule 5.18). Reading the private key is not here either.
  "POST /api/v1/tenants/aB3xQ9/actions/generate-access-key": ok({
    access: { ...readyWithKey.access, state: "Pending", key: { ...readyWithKey.access!.key, fingerprint: "SHA256:regeneratedExample" } },
  }),
  "DELETE /api/v1/tenants/aB3xQ9/credentials/access-key?confirm=aB3xQ9": { status: 204 },
  "POST /api/v1/tenants/aB3xQ9/actions/rebuild-gateway": ok({ generation: 5 }),
  "POST /api/v1/tenants/aB3xQ9/actions/reset-work": ok({ generation: 5 }),
  // The generation as it is when only protocol, plainHttp or note change.
  "PUT /api/v1/tenants/aB3xQ9/services": ok({ generation: 5, services: readyWithKey.services }),
  "PUT /api/v1/tenants/sVpLnA/services": ok({ generation: 6, services: { ports: [], blocked: null, plainHttpAvailable: true } }),
  "PUT /api/v1/tenants/sVaGtD/services": ok({ generation: 4, services: { ports: [], blocked: { reason: "AgentTooOld" }, plainHttpAvailable: false } }),
  "PUT /api/v1/tenants/sVmErD/services": ok({ generation: 5, services: withMeridian.services }),
  "PUT /api/v1/tenants/sVhElD/services": ok({ generation: 4, services: withMeridian.services }),
  "PUT /api/v1/tenants/sVmErD/meridian/frozen": ok({ services: withMeridian.services }),
  "PUT /api/v1/tenants/sVmFrZ/meridian/frozen": ok({ services: withMeridian.services }),
  "DELETE /api/v1/tenants/aB3xQ9?confirm=aB3xQ9": ok({ id: "aB3xQ9", phase: "PendingDeletion", deleteAfter: ago(-24 * 60) }),
  "DELETE /api/v1/tenants/aB3xQ9?confirm=aB3xQ9&grace=0": ok({ id: "aB3xQ9", phase: "Deleting", deleteAfter: NOW }),
  "DELETE /api/v1/tenants/aB3xQ9/access-key": { status: 204 },
  "POST /api/v1/hosts/metal-test01/actions/allow-bulk-delete": ok(actionRef),
  "PATCH /api/v1/hosts/metal-test01/access-point": ok({ name: "ap-1", generation: 4, spec: {}, endpoint: { address: "192.0.2.11", ports: "21001:21240" } }),
  "PATCH /api/v1/hosts/metal-test02/access-point": ok({ name: "ap-1", generation: 1, spec: {}, endpoint: { address: "192.0.2.12", ports: "20001:20240" } }),
  "POST /api/v1/hosts/metal-test01/access-point/actions/rebuild": ok({ name: "ap-1", generation: 4 }),
  "DELETE /api/v1/hosts/metal-test01/access-point?confirm=metal-test01": ok({ name: "ap-1", generation: 4 }),
  "DELETE /api/v1/templates/work-2027-01?host=metal-test01": ok({ generation: 3 }),
  "PUT /api/v1/software/uv": {
    status: 201,
    body: { name: "uv", revision: 1, description: "", verify: "uv --version", timeoutSeconds: 600, scriptSha256: fakeSha("uv", 1), scriptBytes: 61, usedBy: 0, updatedAt: NOW },
  },
  "PUT /api/v1/software/node": ok({ ...withoutScript(softwareFull[0]!), revision: 4, scriptSha256: fakeSha("node", 4), updatedAt: NOW }),
  "DELETE /api/v1/software/meridian?confirm=meridian": { status: 204 },
  // The backup upload (second tier with reauthentication since 2026-12-19).
  "PUT /api/v1/system/backup-remote": ok(backupRemoteChanged),
  "POST /api/v1/system/backup-remote/test": ok(remoteTestOK),
  "DELETE /api/v1/system/backup-remote?confirm=backup-remote": { status: 200 },
  ...portalTier2,
};

/** Every third-tier change answering as claudam-control does when it takes it (11 §6). */
export const tier3: Record<string, Reply | Reply[]> = {
  "PATCH /api/v1/hosts/metal-test01/config": ok({ generation: 8, spec: hostSpec("metal-test01", 1), firewallApplyNeeded: true }),
  "POST /api/v1/hosts/metal-test01/actions/firewall-apply": { status: 202, body: { actionId: "act-fw01" } },
  "POST /api/v1/hosts/metal-test01/actions/upgrade-packages": { status: 202, body: { actionId: "act-pk01" } },
  "POST /api/v1/hosts/metal-test01/actions/reboot": { status: 202, body: { actionId: "act-rb01" } },
  "PUT /api/v1/hosts/metal-test01/agent-release": { status: 202, body: { version: "b2c3d4e", sha256: "b".repeat(64) } },
  // The login's one-time code (11 §3.8).
  "PUT /api/v1/system/admin-credential/otp": ok({ otpRequired: false, revokedSessions: 2 }),
  "POST /api/v1/hosts/metal-test01/actions/reinstall-agent": { status: 202, body: { name: "metal-test01", reinstall: "started", version: "a1b2c3d" } },
  "POST /api/v1/hosts/metal-test02/actions/reinstall-agent": { status: 202, body: { name: "metal-test02", reinstall: "started", version: "a1b2c3d" } },
  "POST /api/v1/hosts/metal-test01/migrate-layout": { status: 202, body: { name: "metal-test01", migrateLayout: "started" } },
  "GET /api/v1/actions/act-fw01": [
    ok({ ...actionAt("Running"), id: "act-fw01", kind: "FirewallApply", target: { kind: "HostConfig", name: "metal-test01" } }),
    ok({ ...actionAt("Succeeded"), id: "act-fw01", kind: "FirewallApply", target: { kind: "HostConfig", name: "metal-test01" } }),
  ],
  "GET /api/v1/actions/act-pk01": [
    ok({ ...actionAt("Running"), id: "act-pk01", kind: "UpgradePackages", target: { kind: "HostConfig", name: "metal-test01" } }),
    ok({
      ...actionAt("Succeeded", { before: { "pve-manager": "9.1.2" }, after: { "pve-manager": "9.1.4" }, rebootRequired: true, pveVersion: "9.1.4" }),
      id: "act-pk01",
      kind: "UpgradePackages",
      target: { kind: "HostConfig", name: "metal-test01" },
    }),
  ],
  "GET /api/v1/actions/act-rb01": ok({ ...actionAt("Running"), id: "act-rb01", kind: "Reboot", target: { kind: "HostConfig", name: "metal-test01" } }),
};
