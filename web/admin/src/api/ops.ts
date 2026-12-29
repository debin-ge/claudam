// The operations of 11 §6, tier by tier: the requests and what each answers.
// How a page follows an answer to its result is in components/ops.tsx.
import { request } from "./client";
import type { paths } from "./schema";

type JSONBody<P extends keyof paths, M extends "post" | "put" | "patch"> = paths[P][M] extends {
  requestBody: { content: { "application/json": infer B } };
}
  ? B
  : never;
type JSONAnswer<P extends keyof paths, M extends "post" | "put" | "patch", S extends number> = paths[P][M] extends {
  responses: { [K in S]: { content: { "application/json": infer T } } };
}
  ? T
  : never;

export type OpenTenantsBody = JSONBody<"/api/v1/tenants", "post">;
export type OpenTenantsAnswer = JSONAnswer<"/api/v1/tenants", "post", 201>;
export type TenantPatch = JSONBody<"/api/v1/tenants/{id}", "patch">;
export type AccessKeyAnswer = JSONAnswer<"/api/v1/tenants/{id}/access-key", "put", 200>;
export type ImportAnswer = JSONAnswer<"/api/v1/proxies/import", "post", 200>;
export type CreateTemplateBody = JSONBody<"/api/v1/templates", "post">;
export type CreateTemplateAnswer = JSONAnswer<"/api/v1/templates", "post", 201>;
export type DefaultTemplates = JSONBody<"/api/v1/hosts/{h}/default-templates", "put">;
export type BackupAnswer = JSONAnswer<"/api/v1/system/backup", "post", 200>;
export type SoftwareBody = JSONBody<"/api/v1/software/{name}", "put">;
export type SoftwareAnswer = JSONAnswer<"/api/v1/software/{name}", "put", 200>;
export type BackupRemoteBody = JSONBody<"/api/v1/system/backup-remote", "put">;
export type BackupRemoteAnswer = JSONAnswer<"/api/v1/system/backup-remote", "put", 200>;
export type BackupRemoteTestAnswer = JSONAnswer<"/api/v1/system/backup-remote/test", "post", 200>;

/** 202 of every action route: follow it at GET /api/v1/actions/{id}. */
export interface ActionAnswer {
  actionId: string;
}

const e = encodeURIComponent;

// ---------- tenants ----------

/** The key is the UI's, reused when the same submission is retried (11 §5 rule 8). */
export const openTenants = (body: OpenTenantsBody, idempotencyKey: string) =>
  request<OpenTenantsAnswer>("POST", "/api/v1/tenants", { body, headers: { "Idempotency-Key": idempotencyKey } });

export const tenantAction = (id: string, action: "verify" | "restart-gateway-services" | "retry", body?: object) =>
  request<ActionAnswer>("POST", `/api/v1/tenants/${e(id)}/actions/${action}`, { body: body ?? {} });

export const undeleteTenant = (id: string) => request<{ id: string; phase: string }>("POST", `/api/v1/tenants/${e(id)}/actions/undelete`, { body: {} });

/** Only work.power, diskLimits and limits in the first tier; the answer is the new generation. */
export const patchTenant = (id: string, body: Pick<TenantPatch, "work" | "diskLimits" | "limits">) =>
  request<{ generation: number }>("PATCH", `/api/v1/tenants/${e(id)}`, { body });

/**
 * Replaces the tenant's install items (first tier). The answer is the new
 * generation, or null when the tenant is not scheduled yet: its list then
 * waits for the scheduler, with nothing for an agent to adopt.
 */
export const patchTenantSoftware = (id: string, software: string[]) =>
  request<{ generation: number }>("PATCH", `/api/v1/tenants/${e(id)}`, { body: { software } });

export const putAccessKey = (id: string, publicKey: string) =>
  request<AccessKeyAnswer>("PUT", `/api/v1/tenants/${e(id)}/access-key`, { body: { publicKey } });

// ---------- hosts ----------

export type HostActionName = "cordon" | "uncordon" | "pause" | "resume" | "run-checks" | "retry" | "resume-proxy-swap";

export const hostAction = <T = ActionAnswer>(host: string, action: HostActionName, body?: object) =>
  request<T>("POST", `/api/v1/hosts/${e(host)}/actions/${action}`, { body: body ?? {} });

export const accessPointRetry = (host: string) =>
  request<ActionAnswer>("POST", `/api/v1/hosts/${e(host)}/access-point/actions/retry`, { body: { scope: "Steps" } });

export const putDefaultTemplates = (host: string, body: DefaultTemplates) =>
  request<void>("PUT", `/api/v1/hosts/${e(host)}/default-templates`, { body });

// ---------- templates ----------

export const createTemplate = (body: CreateTemplateBody) => request<CreateTemplateAnswer>("POST", "/api/v1/templates", { body });

export const templateRetry = (name: string, host: string) =>
  request<ActionAnswer>("POST", `/api/v1/templates/${e(name)}/actions/retry?host=${e(host)}`, { body: { scope: "Steps" } });

// ---------- proxies ----------

/**
 * The text carries proxy passwords: it is sent as it is and kept nowhere
 * else (no mutation cache). A text starting with "[" is the JSON form.
 */
export const importProxies = (text: string) =>
  request<ImportAnswer>("POST", "/api/v1/proxies/import", {
    raw: { body: text, type: text.trimStart().startsWith("[") ? "application/json" : "text/csv" },
  });

export type ProxyPatch = JSONBody<"/api/v1/proxies/{id}", "patch">;
export type ProxyCheck = JSONAnswer<"/api/v1/proxies/{id}/test", "post", 200>;

export const editProxy = (id: number, body: ProxyPatch) =>
  request<JSONAnswer<"/api/v1/proxies/{id}", "patch", 200>>("PATCH", `/api/v1/proxies/${id}`, { body });
export const checkProxy = (id: number, mode: "test" | "quality") => request<ProxyCheck>("POST", `/api/v1/proxies/${id}/${mode}`);
export const deleteProxy = (id: number, confirm: string) => request<void>("DELETE", `/api/v1/proxies/${id}?confirm=${e(confirm)}`);

// ---------- system ----------

export const backupNow = () => request<BackupAnswer>("POST", "/api/v1/system/backup");

// ---------- the second tier ----------
// Each is sent only after the name is typed (components/confirm.tsx); the
// routes that ask for `confirm` get the typed name.

export type RetryScope = "Flapping" | "DeleteQuota";
type MergePatch<P extends keyof paths> = paths[P]["patch"] extends {
  requestBody: { content: { "application/merge-patch+json": infer B } };
}
  ? B
  : never;
export type AccessPointPatch = MergePatch<"/api/v1/hosts/{h}/access-point">;
export type AccessPointAnswer = JSONAnswer<"/api/v1/hosts/{h}/access-point", "patch", 200>;
export interface DeleteTenantAnswer {
  id: string;
  phase: string;
  deleteAfter: string | null;
}

/** grace in seconds; undefined takes the control plane's default (CLAUDAM_DELETE_GRACE). */
export const deleteTenant = (id: string, confirm: string, grace?: number) =>
  request<DeleteTenantAnswer>(
    "DELETE",
    `/api/v1/tenants/${e(id)}?confirm=${e(confirm)}${grace !== undefined ? `&grace=${grace}` : ""}`,
  );

/** The work VM gets all install items as they are then (08 §5.24). */
export const resetWork = (id: string, confirm: string, template?: string) =>
  request<{ generation: number }>("POST", `/api/v1/tenants/${e(id)}/actions/reset-work`, {
    body: { confirm, ...(template && { template }) },
  });

export const rebuildGateway = (id: string, template?: string) =>
  request<{ generation: number }>("POST", `/api/v1/tenants/${e(id)}/actions/rebuild-gateway`, { body: template ? { template } : {} });

/** "auto" takes the lowest Free proxy, starting a new round if necessary. */
export const swapProxy = (id: string, proxy: "auto" | { id: number }) =>
  request<{ generation: number }>("PATCH", `/api/v1/tenants/${e(id)}`, { body: { proxy } });

export type ServicesBody = JSONBody<"/api/v1/tenants/{id}/services", "put">;
export type ServicesAnswer = JSONAnswer<"/api/v1/tenants/{id}/services", "put", 200>;

/** Replaces the ports open to the outside, all of them (02 §4.4). */
export const putServices = (id: string, ports: ServicesBody["ports"]) =>
  request<ServicesAnswer>("PUT", `/api/v1/tenants/${e(id)}/services`, { body: { ports } });

export type FrozenAnswer = JSONAnswer<"/api/v1/tenants/{id}/meridian/frozen", "put", 200>;

/** Stops the way to a tenant's Meridian, or opens it again; the keys stay (13 §5). */
export const setMeridianFrozen = (id: string, frozen: boolean) =>
  request<FrozenAnswer>("PUT", `/api/v1/tenants/${e(id)}/meridian/frozen`, { body: { frozen } });

export const revokeAccessKey = (id: string) => request<void>("DELETE", `/api/v1/tenants/${e(id)}/access-key`);

/**
 * The work VM's root password. Not a query: the answer stays in the one
 * component that shows it and goes when it hides (11 §4.1).
 */
export const tenantCredentials = (id: string, confirm: string) =>
  request<{ id: string; user: string; password: string }>("GET", `/api/v1/tenants/${e(id)}/credentials?confirm=${e(confirm)}`);

/**
 * The login private key the platform generated (08 rule 5.18). Like the
 * root password, not a query: it stays in the one component that shows it.
 */
export const tenantLoginKey = (id: string, confirm: string) =>
  request<{ id: string; fingerprint: string; fileName: string; privateKey: string }>(
    "GET",
    `/api/v1/tenants/${e(id)}/credentials/access-key?confirm=${e(confirm)}`,
  );

/** Drops the stored login private key; the registered key stays. */
export const dropLoginKey = (id: string, confirm: string) =>
  request<void>("DELETE", `/api/v1/tenants/${e(id)}/credentials/access-key?confirm=${e(confirm)}`);

/** A new login key replaces the registered one; answers {access}, never the private key. */
export const generateAccessKey = (id: string, confirm: string) =>
  request<AccessKeyAnswer>("POST", `/api/v1/tenants/${e(id)}/actions/generate-access-key`, { body: { confirm } });

export const tenantRetry = (id: string, scope: RetryScope) =>
  request<ActionAnswer>("POST", `/api/v1/tenants/${e(id)}/actions/retry`, { body: { scope } });

export const hostRetry = (host: string, scope: RetryScope) => hostAction(host, "retry", { scope });

export const allowBulkDelete = (host: string, confirm: string, count: number, validSeconds: number) =>
  request<ActionAnswer>("POST", `/api/v1/hosts/${e(host)}/actions/allow-bulk-delete`, { body: { count, validSeconds, confirm } });

export const accessPointScopedRetry = (host: string, scope: RetryScope) =>
  request<ActionAnswer>("POST", `/api/v1/hosts/${e(host)}/access-point/actions/retry`, { body: { scope } });

/** JSON Merge Patch: only the fields given change; the first one needs template. */
export const patchAccessPoint = (host: string, body: AccessPointPatch) =>
  request<AccessPointAnswer>("PATCH", `/api/v1/hosts/${e(host)}/access-point`, {
    raw: { body: JSON.stringify(body), type: "application/merge-patch+json" },
  });

export const rebuildAccessPoint = (host: string, template?: string) =>
  request<{ name: string; generation: number }>("POST", `/api/v1/hosts/${e(host)}/access-point/actions/rebuild`, {
    body: template ? { template } : {},
  });

export const deleteAccessPoint = (host: string, confirm: string) =>
  request<{ name: string; generation: number }>("DELETE", `/api/v1/hosts/${e(host)}/access-point?confirm=${e(confirm)}`);

export const deleteTemplate = (name: string, host: string) =>
  request<{ generation: number }>("DELETE", `/api/v1/templates/${e(name)}?host=${e(host)}`);

/** Create or replace an install item; the answer is the item as it is now (without the script). */
export const putSoftware = (name: string, body: SoftwareBody) => request<SoftwareAnswer>("PUT", `/api/v1/software/${e(name)}`, { body });

/** The install order: all items, each once; the answer is the list in it. */
export const orderSoftware = (order: string[]) => request<JSONAnswer<"/api/v1/software", "put", 200>>("PUT", "/api/v1/software", { body: { order } });

export const deleteSoftware = (name: string, confirm: string) => request<void>("DELETE", `/api/v1/software/${e(name)}?confirm=${e(confirm)}`);

// The backup upload (03 §4.2; second tier with reauthentication, 11 §6).
// The body may carry the secret access key: these are plain requests, not
// react-query mutations, so it is kept in no cache (11 §5 "系统"). An
// absent secretAccessKey keeps (PUT) or uses (test) the stored one.

/** Saves the configuration; the newest backup is then uploaded in the background. */
export const putBackupRemote = (body: BackupRemoteBody) => request<BackupRemoteAnswer>("PUT", "/api/v1/system/backup-remote", { body });

/** Writes the fixed test object and reads it back; saves nothing. A storage failure is a 200 with the result. */
export const testBackupRemote = (body: BackupRemoteBody) => request<BackupRemoteTestAnswer>("POST", "/api/v1/system/backup-remote/test", { body });

/** Turns uploads off; the objects in the bucket stay. */
export const deleteBackupRemote = (confirm: string) => request<void>("DELETE", `/api/v1/system/backup-remote?confirm=${e(confirm)}`);

// ---------- the third tier ----------
// The host name is typed for each (components/confirm.tsx), also where the
// API asks for no confirm (11 §6).

export type HostConfigAnswer = JSONAnswer<"/api/v1/hosts/{h}/config", "patch", 200>;
export type ReinstallOptions = { renewCertificate: boolean; resetStore: boolean; bundledVersion: boolean };

/**
 * A JSON Merge Patch on HostConfig.spec, bound to the generation the edit
 * started from (If-Match; 412 PreconditionFailed when changed since, and
 * the UI does not retry: 11 §5 rule 11). A host with no HostConfig yet is
 * generation 0.
 */
export const patchHostConfig = (host: string, patch: object, generation: number) =>
  request<HostConfigAnswer>("PATCH", `/api/v1/hosts/${e(host)}/config`, {
    raw: { body: JSON.stringify(patch), type: "application/merge-patch+json" },
    headers: { "If-Match": `"${generation}"` },
  });

export const firewallApply = (host: string) => request<ActionAnswer>("POST", `/api/v1/hosts/${e(host)}/actions/firewall-apply`, { body: {} });

export const bootAction = (host: string, action: "reboot" | "upgrade-packages", confirm: string) =>
  request<ActionAnswer>("POST", `/api/v1/hosts/${e(host)}/actions/${action}`, { body: { confirm } });

export const putAgentRelease = (host: string, version: string, force: boolean) =>
  request<{ version: string; sha256: string }>("PUT", `/api/v1/hosts/${e(host)}/agent-release`, {
    body: force ? { version, force } : { version },
  });

export const reinstallAgent = (host: string, confirm: string, o: ReinstallOptions) =>
  request<{ name: string; reinstall: string; version: string }>("POST", `/api/v1/hosts/${e(host)}/actions/reinstall-agent`, {
    body: { confirm, ...o },
  });

// ---------- moving a host's agent layout to the new names (M11-06) ----------

/** Starts the layout migration over SSH (03 §4.3, 04 §15.5); follow host.enrollment. */
export const migrateLayout = (host: string, confirm: string) =>
  request<{ name: string; migrateLayout: string }>("POST", `/api/v1/hosts/${e(host)}/migrate-layout`, { body: { confirm } });

// ---------- moving a host's PVE objects to the new names (M11-07) ----------

export type MigrateObjectsAnswer = JSONAnswer<"/api/v1/hosts/{h}/migrate-objects", "post", 200>;

/** The next HostConfig generation in the new naming family (03 §4.3, 04 §15.4). */
export const migrateObjects = (host: string, confirm: string) =>
  request<MigrateObjectsAnswer>("POST", `/api/v1/hosts/${e(host)}/migrate-objects`, { body: { confirm } });

// ---------- the login's one-time code (2026-12-20, 11 §3.8) ----------

export type OTPSwitchBody = JSONBody<"/api/v1/system/admin-credential/otp", "put">;
export type OTPSwitchAnswer = JSONAnswer<"/api/v1/system/admin-credential/otp", "put", 200>;

/** Turns the one-time code on or off (tier 3; ends every other session). */
export const setOTPRequired = (required: boolean, confirm: string) =>
  request<OTPSwitchAnswer>("PUT", "/api/v1/system/admin-credential/otp", { body: { required, confirm: confirm as OTPSwitchBody["confirm"] } });

/** The authenticator's otpauth:// link (tier 2, reauthenticated); a secret, never cached. */
export const otpAuthLink = () => request<{ otpauthUri: string }>("GET", "/api/v1/system/admin-credential/otpauth");
