// Hosts, the access point on metal-test01, and the templates on both hosts.
import type { AccessPoint, Host, HostConfigStatus, HostList, TemplateList } from "../api/types";
import { ago, conditions } from "./build";
import { hostile, unknownReason } from "./common";

function hostConfigStatus(generation: number, extra: Partial<HostConfigStatus> = {}): HostConfigStatus {
  return {
    observedGeneration: generation,
    phase: "Ready",
    conditions: conditions("HostConfig", { generation }),
    firewall: { state: "Confirmed", pendingChange: false, baselineDigest: "sha256:1111111111111111", transaction: null, lastTransaction: { id: "tx-0007", result: "Confirmed", reason: "" } },
    agent: { version: "a1b2c3d", schemaRevision: 9, state: "Running", lastConfirmed: "a1b2c3d" },
    boot: { id: "00000000-0000-4000-8000-000000000001", time: ago(9 * 24 * 60) },
    paused: { active: false, until: null },
    capacity: { cpu: { limitCores: 60, usedCores: 52 }, memory: { limitMiB: 245760, usedMiB: 212992 }, storage: { "local-zfs": { limitGiB: 3500, usedGiB: 2900 } } },
    deleteQuota: { usedInWindow: 0, grantRemaining: 0 },
    ...extra,
  };
}

/** A HostConfig.spec shaped as 02 §2.1 (values made up). */
export function hostSpec(name: string, n: number) {
  return {
    identity: { node: name, hostNumber: n, wanBridge: "vmbr0", publicAddress: `192.0.2.${10 + n}` },
    ssh: { exposure: "Public", passwordAuthentication: false, maxAuthTries: 3 },
    kernel: { smt: "Off", ipv6DefaultDisabled: true, ksm: false },
    services: { rpcbind: false },
    storage: { local: { content: ["images", "rootdir"] }, dataDisks: [] },
    firewall: { enabled: true, localNetwork: "198.51.100.0/24", extraRules: [{ iface: "vmbr0", proto: "tcp", dport: 443, comment: "web" }] },
    pools: ["claudam-tenants"],
    policies: { retryBudget: 5, backoffMaxSeconds: 600, deleteQuotaPerHour: 3, flapLimitPerHour: 5 },
  };
}

function host(name: string, n: number, extra: Partial<Host> = {}, status?: HostConfigStatus): Host {
  return {
    name,
    address: `192.0.2.${10 + n}`,
    sshPort: 22,
    hostNumber: n,
    wanBridge: "vmbr0",
    phase: status?.phase ?? "Ready",
    connection: "Online",
    cordoned: false,
    schedulable: true,
    unschedulableReasons: [],
    enrollment: { step: "Done", error: null, running: false },
    sshHostKeyFingerprints: ["SHA256:hostKeyExampleExampleExampleExampleExample00"],
    pveCertFingerprint: "AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99",
    agent: { version: "a1b2c3d", schemaRevision: 9, certPin: "sha256:2222222222222222", storeId: "store-example-1", lastContactAt: ago(0.2), bootId: "00000000-0000-4000-8000-000000000001", writeBlockedReason: null, tooOldFor: [] },
    writeBlocked: null,
    proxySwap: { suspended: false, failStreak: 0 },
    firewallConfirm: { running: false, attempt: 0, confirmedBy: "external" },
    agentUpgrade: { running: false, version: null },
    config: { generation: 7, spec: hostSpec(name, n), status: status ?? hostConfigStatus(7) },
    capacity: {
      cpu: { limit: 60, used: 48, pending: 4 },
      memory: { limit: 245760, used: 196608, pending: 16384 },
      storage: { "local-zfs": { limit: 3500, used: 2700, pending: 200 } },
      slotsFree: 2,
      tenantsFit: 2,
    },
    facts: null,
    ...extra,
  };
}

export const host1 = host("metal-test01", 1);
/** Write-blocked, with the proxy swap breaker tripped and a pending firewall change. */
export const host2 = host(
  "metal-test02",
  2,
  {
    writeBlocked: `reconcile conflict on Tenant zZ9yY8 ${hostile}`,
    proxySwap: { suspended: true, failStreak: 3 },
    connection: "Stale",
    schedulable: false,
    unschedulableReasons: ["phase is Degraded, not Ready", `writes are blocked: reconcile conflict on Tenant zZ9yY8 ${hostile}`],
    // CLAUDAM_EXTERNAL_CHECKS=off: the host probes itself (03 §3.3).
    firewallConfirm: { running: true, attempt: 2, confirmedBy: "local" },
  },
  hostConfigStatus(4, {
    phase: "Degraded",
    conditions: conditions("HostConfig", { generation: 4, unhealthy: { TimeSynced: "NotSynchronized", DisksHealthy: "WearHigh" } }),
    firewall: {
      state: "PendingConfirm",
      pendingChange: true,
      baselineDigest: "sha256:3333333333333333",
      transaction: { id: "tx-0012", state: "PendingConfirm", nonce: "n-example", canaryPort: 61234, rulesDigest: "sha256:4444444444444444", firstEnable: false },
      lastTransaction: { id: "tx-0011", result: "Reverted", reason: "ConfirmTimeout" },
    },
  }),
);

export const hosts: HostList = { hosts: [host1, host2] };

// ---------- access point ----------

export const accessPoint: AccessPoint = {
  name: "ap-1",
  generation: 3,
  spec: {
    state: "Present",
    template: "ap-2026-12",
    sizes: { cores: 2, memoryMiB: 2048, diskGiB: 4 },
    accounts: { count: 6, tenants: ["aB3xQ9", "dG7kLm", "uP2dTe", "pD4lTn", "uNkN0w", "hS7iLe"] },
    address: "192.0.2.11",
    exposure: { basePort: 20000 },
  },
  status: {
    observedGeneration: 3,
    phase: "Degraded",
    conditions: conditions("AccessPoint", { generation: 3, unhealthy: { SSHReachable: "Unreachable" } }),
    everReady: true,
    blocked: null,
    vm: { vmid: 900, incarnation: 2, power: "running", template: "ap-2026-12", configDigest: "sha256:5555555555555555" },
    forward: { ports: "20001:20240", inSync: true },
    accounts: [
      { tenant: "aB3xQ9", state: "Active", reason: "", accountDigest: "sha256:a1", port: 20001, sshd: "running", hostKeyVersion: 1, hostKeyFingerprint: "SHA256:apKeyA", relay: { result: "Pass", at: ago(5) } },
      { tenant: "dG7kLm", state: "Pending", reason: "WaitingForSecret", accountDigest: "sha256:a2", port: 20002, sshd: "", hostKeyVersion: 0, hostKeyFingerprint: "" },
      { tenant: "uP2dTe", state: "Failed", reason: "RelayUnreachable", accountDigest: "sha256:a3", port: 20003, sshd: "running", hostKeyVersion: 1, hostKeyFingerprint: "SHA256:apKeyC", relay: { result: "Unreachable", at: ago(3) } },
      { tenant: "pD4lTn", state: "Inactive", reason: "TenantDeleting", accountDigest: "", port: 20004, sshd: "", hostKeyVersion: 0, hostKeyFingerprint: "" },
      { tenant: "uNkN0w", state: "Failed", reason: unknownReason, accountDigest: "sha256:a5", port: 20005, sshd: "", hostKeyVersion: 1, hostKeyFingerprint: "SHA256:apKeyE" },
      { tenant: "hS7iLe", state: "Active", reason: "", accountDigest: "sha256:a6", port: 20006, sshd: "running", hostKeyVersion: 1, hostKeyFingerprint: "SHA256:apKeyF", relay: { result: "Pass", at: ago(5) } },
    ],
  },
  endpoint: { address: "192.0.2.11", ports: "20001:20240" },
  externalCheck: {
    at: ago(4),
    accounts: [
      { tenant: "aB3xQ9", port: 20001, result: "Pass" },
      { tenant: "uP2dTe", port: 20003, result: "Unreachable" },
      { tenant: "hS7iLe", port: 20006, result: "HostKeyMismatch" },
      { tenant: "uNkN0w", port: 20005, result: "Inconclusive" },
    ],
  },
};

// ---------- templates ----------

export const templates: TemplateList = {
  templates: [
    {
      host: "metal-test01", name: "gw-2026-12", role: "Gateway", vmid: 9001, state: "Present", generation: 1, observedGeneration: 1, phase: "Ready", default: true,
      usedBy: { tenants: 30, accessPoint: null },
      status: { observedGeneration: 1, phase: "Ready", conditions: conditions("Template", { generation: 1 }), referencedBy: 30 },
    },
    {
      host: "metal-test01", name: "work-2027-01", role: "Work", vmid: 9004, state: "Present", generation: 2, observedGeneration: 2, phase: "Installing", default: false,
      usedBy: { tenants: 0, accessPoint: null },
      status: { observedGeneration: 2, phase: "Installing", conditions: conditions("Template", { generation: 2, stoppedAt: "Installed", stepReason: "SelfTestFailed", stepMessage: hostile }), referencedBy: 0 },
    },
    {
      host: "metal-test01", name: "ap-2026-12", role: "Access", vmid: 9003, state: "Present", generation: 1, observedGeneration: 1, phase: "Ready", default: true,
      usedBy: { tenants: 0, accessPoint: "ap-1" },
      status: { observedGeneration: 1, phase: "Ready", conditions: conditions("Template", { generation: 1 }), referencedBy: 1 },
    },
    // Not yet seen by the agent: no status.
    { host: "metal-test02", name: "work-2027-01", role: "Work", vmid: 9004, state: "Present", generation: 1, phase: "", default: false, usedBy: { tenants: 0, accessPoint: null } },
  ],
};
