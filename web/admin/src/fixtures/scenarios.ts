// The scenarios of 11 §8.2: for each, what every /api/ request answers.
// Unit tests and Playwright (e2e/) use the same tables. A route is
// "METHOD /path" (the query is ignored unless a key with it exists); a list
// of replies is answered in order, the last one repeating, so a page can
// follow an action to its end.
import { NOW, ago, conditions, meta } from "./build";
import type { Reply, Scenario } from "./common";
import { down, err, hostile, ok } from "./common";
import { accessPoint, host1, host2, hosts, templates } from "./hosts";
import { metricsReads } from "./metrics";
import { actionAt, actionRef, second, tier1, tier2, tier3 } from "./operations";
import { portalMail, portalOffReads, portalReads, portalRefusals } from "./portal";
import { proxies } from "./proxies";
import { softwareFull, softwareList } from "./software";
import {
  adminCredential,
  adminCredentialOff,
  artifacts,
  backupRemote,
  backupRemoteNew,
  brief,
  events,
  operator,
  otpauthExample,
  remoteTestOK,
  remoteTestRefused,
  status,
  whoami,
} from "./system";
import { allTenants, longHistoryEntries, readyWithKey, tenantList } from "./tenants";

// Imported from here by the tests and e2e/.
export { encodeReply, hostile, unknownReason } from "./common";
export type { Reply, Scenario } from "./common";
export { logTail } from "./tenants";

/** All read routes of the overview data. */
const reads: Record<string, Reply | Reply[]> = {
  ...second.reads,
  ...portalReads,
  ...metricsReads(),
  "GET /api/v1/status/brief": ok(brief),
  "GET /api/v1/status": ok(status),
  "GET /api/v1/meta": ok(meta),
  "GET /api/v1/session": ok(whoami),
  "GET /api/v1/tenants": ok(tenantList),
  "GET /api/v1/hosts": ok(hosts),
  "GET /api/v1/hosts/metal-test01/access-point": ok(accessPoint),
  "GET /api/v1/hosts/metal-test02/access-point": err(404, "NotFound", "no access point"),
  // A host name that does not exist: 404 from both.
  "GET /api/v1/hosts/no-such-host/access-point": err(404, "NotFound", "no host no-such-host"),
  "GET /api/v1/hosts/no-such-host": err(404, "NotFound", "no host no-such-host"),
  "GET /api/v1/templates": ok(templates),
  "GET /api/v1/proxies": ok(proxies),
  "GET /api/v1/proxies?state=Free&limit=1000": ok({ proxies: (proxies.proxies ?? []).filter((p) => p.state === "Free") }),
  "GET /api/v1/events": ok(events),
  // Two pages of Info events, for paging back.
  "GET /api/v1/events?level=Info&order=desc&limit=100": ok({ items: [events.items![3]!], nextCursor: "c-older" }),
  "GET /api/v1/events?level=Info&order=desc&limit=100&cursor=c-older": ok({ items: [events.items![4]!], nextCursor: null }),
  "GET /api/v1/system/ssh-public-key": { status: 200, text: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIControlPlaneExampleExampleExampleExample claudam-control\n" },
  "GET /api/v1/system/backup-remote": ok(backupRemote),
  "GET /api/v1/system/admin-credential": ok(adminCredential),
  "GET /api/v1/session/login-options": ok({ otpRequired: true }),
  "GET /api/v1/artifacts?host=metal-test01": ok(artifacts),
  // The history route, newest first, 50 at a time; all 45 fit in one page.
  "GET /api/v1/tenants/aB3xQ9/history?limit=50": ok({ items: [...longHistoryEntries].reverse(), total: longHistoryEntries.length }),
  "GET /api/v1/hosts/metal-test01?facts=1": ok({ ...host1, facts: { cpu: { model: "Example CPU", cores: 64 }, memoryMiB: 262144, pveVersion: "9.1.2", note: hostile } }),
  "GET /api/v1/hosts/metal-test02?facts=1": ok({ ...host2, facts: null }),
  "POST /api/v1/session": ok({ sessionToken: "cls_" + "F".repeat(43), session: whoami.session }),
  "DELETE /api/v1/session": { status: 204 },
};
for (const t of allTenants) reads[`GET /api/v1/tenants/${t.id}`] = ok(t);
reads["GET /api/v1/software"] = ok(softwareList);
for (const it of softwareFull) reads[`GET /api/v1/software/${it.name}`] = ok(it);
for (const h of [host1, host2]) {
  reads[`GET /api/v1/hosts/${h.name}`] = { status: 200, body: h, headers: { ETag: `"${h.config?.generation}"` } };
}

/** The same data, read by an operate session. */
const operateReads: Record<string, Reply | Reply[]> = { ...reads, "GET /api/v1/session": ok(operator) };

export const scenarios = {
  overview: { title: "每种情形都摆出来的一套数据", routes: reads },
  readOnly: {
    title: "控制面只读，原因里带不可信内容（会话能操作）",
    routes: {
      ...operateReads,
      ...tier1,
      ...tier2,
      ...tier3,
      "GET /api/v1/status/brief": ok({ ...brief, controller: { ...brief.controller, readOnly: `epoch 6 is behind 7 ${hostile}` } }),
      "POST /api/v1/system/backup": ok({ path: "/backups/claudam-backup-20261216T120000Z-e6.tar.age", sha256: "0".repeat(64), sizeBytes: 123456, remote: null }),
    },
  },
  versionMismatch: {
    title: "界面和控制面版本不一致",
    routes: { ...reads, "GET /api/v1/status/brief": ok({ ...brief, controller: { ...brief.controller, version: "f00dfee" } }) },
  },
  noBackup: {
    title: "还没有成功的备份",
    routes: { ...reads, "GET /api/v1/status/brief": ok({ ...brief, backup: { lastOkAt: null } }) },
  },
  unauthorized: {
    title: "会话失效：每个请求都 401",
    routes: Object.fromEntries(Object.keys(reads).map((k) => [k, err(401, "Unauthorized", "session expired")])),
  },
  forbidden: {
    title: "会话调了没放开的接口：403",
    routes: {
      ...reads,
      "GET /api/v1/tenants/aB3xQ9/credentials": err(403, "Forbidden", "not open to sessions", { reason: "ReadScope" }),
      "GET /api/v1/tenants/aB3xQ9/credentials/access-key?confirm=aB3xQ9": err(403, "Forbidden", "not open to sessions", { reason: "ReadScope" }),
    },
  },
  proxyRound: {
    title: "代理本轮用完，下一次分配可复用",
    routes: {
      ...operateReads,
      ...tier1,
      // A legacy Free row with a live reference must not block the next round.
      "GET /api/v1/proxies": ok({ proxies: proxies.proxies?.map((p) => p.state === "Free" ? { ...p, inUse: true, tenantId: "uNsCh1" } : p) }),
      "GET /api/v1/status": ok({ ...status, proxies: { byState: status.proxies?.byState, available: 0, reusable: 1 } }),
    },
  },
  followUp: {
    title: "四种返回的跟进：动作号、版本号、新的状态、在后台跑",
    routes: {
      ...operateReads,
      ...tier1,
      ...tier2,
      // Action id: Pending, Running, then Succeeded.
      "POST /api/v1/tenants/aB3xQ9/actions/verify": ok(actionRef),
      "GET /api/v1/actions/act-0001": [ok(actionAt("Pending")), ok(actionAt("Running")), ok(actionAt("Succeeded", { checks: ["ok"] }))],
      // A tenant gone between the access point's report and the export.
      "GET /api/v1/tenants/uNkN0w": err(404, "NotFound", "no tenant uNkN0w"),
      // Generation: the PATCH answers 5; the agent adopts it on the third read.
      "PATCH /api/v1/tenants/aB3xQ9": ok({ generation: 5 }),
      "GET /api/v1/tenants/aB3xQ9": [
        ok({ ...readyWithKey, generation: 5 }),
        ok({ ...readyWithKey, generation: 5 }),
        ok({ ...readyWithKey, generation: 5, status: { ...readyWithKey.status, observedGeneration: 5, conditions: conditions("Tenant", { generation: 5 }) } }),
      ],
      // New state: the answer is the new object.
      "POST /api/v1/system/backup": ok({ path: "/backups/claudam-backup-20261216T120000Z-e6.tar.age", sha256: "0".repeat(64), sizeBytes: 123456, remote: { object: "claudam-backup-20261216T120000Z-e6.tar.age", result: "ok" } }),
      // Background: the upgrade runs, then the host shows it done.
      "PUT /api/v1/hosts/metal-test01/agent-release": { status: 202, body: { version: "b2c3d4e" } },
      "GET /api/v1/hosts/metal-test01": [
        ok({ ...host1, agentUpgrade: { running: true, version: "b2c3d4e" } }),
        ok({ ...host1, agent: { ...host1.agent, version: "b2c3d4e" }, agentUpgrade: { running: false, version: null } }),
      ],
    },
  },
  openRetry: {
    title: "开通时第一次没收到回答，重试",
    routes: {
      ...operateReads,
      "POST /api/v1/tenants": [down, { status: 201, body: { tenants: [{ id: "nEw001", phase: "Scheduled" }, { id: "nEw002", phase: "Scheduled" }], unschedulable: 0 } }],
    },
  },
  refused: {
    title: "操作被拒：档没开、值不对、冲突",
    routes: {
      ...operateReads,
      "POST /api/v1/tenants/aB3xQ9/actions/verify": err(403, "Forbidden", "tier 1 is not open to sessions", { reason: "NotOpenToSessions" }),
      "PUT /api/v1/tenants/aB3xQ9/access-key": err(400, "SchemaInvalidValue", "RSA keys are not accepted", { field: "publicKey", hint: "ssh-keygen -t ed25519" }),
      "PATCH /api/v1/tenants/aB3xQ9": err(409, "Conflict", `tenant is Updating ${hostile}`),
      "POST /api/v1/tenants/aB3xQ9/actions/rebuild-gateway": err(403, "Forbidden", "tier 2 is not open to sessions", { reason: "NotOpenToSessions" }),
      "PUT /api/v1/tenants/aB3xQ9/services": err(409, "Conflict", "the gateway was cloned from gw-2026-12, which cannot serve ports; rebuild it from a newer template", {
        reason: "GatewayTemplateTooOld",
        template: "gw-2026-12",
      }),
      "DELETE /api/v1/templates/work-2027-01?host=metal-test01": err(409, "TemplateInUse", "template work-2027-01 is used by tenant aB3xQ9", { tenant: "aB3xQ9" }),
      "PUT /api/v1/software": err(400, "SchemaInvalidValue", "order: uv is missing", { field: "order", missing: ["uv"] }),
      "PUT /api/v1/software/node": err(400, "SchemaInvalidValue", "script: looks like it holds a secret (AnthropicKey); keep secrets out of install items", {
        field: "script",
        pattern: "AnthropicKey",
      }),
      "PATCH /api/v1/tenants/sWiNst": err(409, "Conflict", "the agent on metal-test01 is at schema revision 2; install items need 3", { reason: "AgentTooOld" }),
      "POST /api/v1/tenants/aB3xQ9/actions/reset-work": err(409, "Conflict", "the agent on metal-test01 is at schema revision 2; install items need 3", { reason: "AgentTooOld" }),
      "PUT /api/v1/system/backup-remote": err(400, "SchemaInvalidValue", "bucket: Bucket name contains invalid characters", { field: "bucket" }),
      "POST /api/v1/system/backup-remote/test": err(400, "SchemaInvalidValue", "bucket: Bucket name contains invalid characters", { field: "bucket" }),
    },
  },
  portalOff: {
    title: "用户端还没打开，什么都没配置，也没有用户（09 第 16 节之前）",
    routes: {
      ...operateReads,
      ...tier2,
      ...portalOffReads,
      "GET /api/v1/status/brief": ok({ ...brief, portal: { enabled: false, issues: 0, outstanding: 0, suspended: 0, ending: 0 } }),
      "GET /api/v1/status": ok({ ...status, portal: { enabled: false, issues: 0, outstanding: 0, suspended: 0, ending: 0 } }),
      "PUT /api/v1/system/mail": [err(403, "Forbidden", "enter a one-time code again: POST /api/v1/session/reauth", { reason: "ReauthRequired" }), ok(portalMail)],
      "POST /api/v1/session/reauth": ok({ session: { ...operator.session, reauthUntil: ago(-5) } }),
    },
  },
  portalPilot: {
    title: "用户端在受限演练：不能打开注册",
    routes: { ...operateReads, ...tier1, "GET /api/v1/system/registration": ok({ open: false, pilotEnabled: true }) },
  },
  portalOpen: {
    title: "用户端开着注册，没有可供新购的空闲代理",
    routes: {
      ...operateReads,
      ...tier1,
      "GET /api/v1/system/registration": ok({ open: true, pilotEnabled: false }),
      "GET /api/v1/status": ok({ ...status, proxies: { byState: { ...status.proxies?.byState, Free: 0, Used: 0 } } }),
      "PUT /api/v1/system/registration": ok({ open: false, pilotEnabled: false }),
    },
  },
  portalRefused: {
    title: "用户端这边的改动被拒，各有原因（03 第 4.13 节）",
    routes: { ...operateReads, ...portalRefusals },
  },
  createAccessPoint: {
    title: "没有接入点的宿主机能改动，有 Access 模板：建一个",
    routes: {
      ...operateReads,
      ...tier2,
      "GET /api/v1/hosts": ok({ hosts: [host1, { ...host2, writeBlocked: null }] }),
      "GET /api/v1/hosts/metal-test02": ok({ ...host2, writeBlocked: null }),
      "GET /api/v1/templates": ok({
        templates: [
          ...(templates.templates ?? []),
          { host: "metal-test02", name: "ap-2027-01", role: "Access", vmid: 9003, state: "Present", generation: 1, observedGeneration: 1, phase: "Ready", default: false, usedBy: { tenants: 0, accessPoint: null } },
        ],
      }),
    },
  },
  tier3: {
    title: "第三档：改宿主机配置、防火墙、升级、重启、重装 agent，都收下",
    routes: { ...operateReads, ...tier3 },
  },
  secondBatch: {
    title: "第二批：标为已看、撤销别的会话、改备注，都收下",
    routes: { ...operateReads, ...second.tier1, "PATCH /api/v1/tenants/aB3xQ9": ok({ generation: 3, note: "客户乙" }) },
  },
  ifMatchConflict: {
    title: "改 HostConfig 时别处先改过：412",
    routes: {
      ...operateReads,
      "PATCH /api/v1/hosts/metal-test01/config": err(412, "PreconditionFailed", "the configuration is at generation 8 now; reload it", { generation: 8 }),
    },
  },
  networkDown: {
    title: "连不上控制面",
    routes: {},
  },
  login: {
    title: "登录：密码或码不对，再错被限速，然后登进去（03 第 4.9 节）",
    routes: {
      ...operateReads,
      "POST /api/v1/session": [
        err(401, "Unauthorized", "wrong password or one-time code"),
        { ...err(429, "RateLimited", "too many failed logins; try again later"), headers: { "Retry-After": "37" } },
        ok({ sessionToken: "cls_" + "F".repeat(43), session: operator.session }),
      ],
    },
  },
  loginLocalName: {
    title: "在本机名字上登录：403 PublicHostOnly",
    routes: {
      ...reads,
      "POST /api/v1/session": err(403, "Forbidden", "log in on the web admin's address; on a local name use POST /api/v1/session/read with the admin token", {
        reason: "PublicHostOnly",
      }),
    },
  },
  backupRemoteOff: {
    title: "备份上传没配置：在界面上配置，测试连接先被拒、再通过，保存时要重新验证（11 第 3.7 节）",
    routes: {
      ...operateReads,
      "GET /api/v1/system/backup-remote": ok(null),
      "GET /api/v1/status": ok({ ...status, backup: { ...status.backup, remote: { configured: false, lastAt: null, lastResult: null, lastObject: null } } }),
      "POST /api/v1/system/backup-remote/test": [ok(remoteTestRefused), ok(remoteTestOK)],
      "PUT /api/v1/system/backup-remote": [
        err(403, "Forbidden", "enter a one-time code again: POST /api/v1/session/reauth", { reason: "ReauthRequired" }),
        ok(backupRemoteNew),
      ],
      "POST /api/v1/session/reauth": ok({ session: { ...operator.session, reauthUntil: ago(-5) } }),
    },
  },
  otpOff: {
    title: "登录的一次性码关着：登录页只问密码，系统页能打开它（11 第 3.8 节）",
    routes: {
      ...operateReads,
      "GET /api/v1/session/login-options": ok({ otpRequired: false }),
      "GET /api/v1/system/admin-credential": ok(adminCredentialOff),
      "POST /api/v1/session": ok({ sessionToken: "cls_" + "F".repeat(43), session: operator.session }),
      "PUT /api/v1/system/admin-credential/otp": ok({ otpRequired: true, revokedSessions: 1 }),
    },
  },
  otpLink: {
    title: "看验证器的二维码：先要重新验证，再显示；关掉一次性码（11 第 3.8 节）",
    routes: {
      ...operateReads,
      "GET /api/v1/system/admin-credential/otpauth": [
        err(403, "Forbidden", "enter a one-time code again: POST /api/v1/session/reauth", { reason: "ReauthRequired" }),
        ok({ otpauthUri: otpauthExample }),
      ],
      "POST /api/v1/session/reauth": ok({ session: { ...operator.session, reauthUntil: ago(-5) } }),
      "PUT /api/v1/system/admin-credential/otp": ok({ otpRequired: false, revokedSessions: 2 }),
    },
  },
  reauth: {
    title: "第三档要重新验证：先 403 ReauthRequired，码输错一次，输对后重发就收下（11 第 3.7 节）",
    routes: {
      ...operateReads,
      ...tier3,
      "POST /api/v1/hosts/metal-test01/actions/firewall-apply": [
        err(403, "Forbidden", "enter a one-time code again: POST /api/v1/session/reauth", { reason: "ReauthRequired" }),
        { status: 202, body: { actionId: "act-fw01" } },
      ],
      "POST /api/v1/session/reauth": [err(401, "Unauthorized", "wrong one-time code"), ok({ session: { ...operator.session, reauthUntil: ago(-5) } })],
    },
  },
} satisfies Record<string, Scenario>;

export type ScenarioName = keyof typeof scenarios;

/** Every tenant of the overview, for tests that check coverage. */
export const fixtureTenants = allTenants;
export const fixtureHosts = [host1, host2];
export const fixtureAccessPoint = accessPoint;
export const fixtureNow = NOW;

/**
 * The reply for a request, or null when the scenario has none (the
 * browser then sees a network failure). `count` is how many times this
 * route was asked before.
 */
export function answer(s: Scenario, method: string, url: string, count: number): Reply | null {
  const u = new URL(url, "http://fixture.invalid");
  const r = s.routes[`${method} ${u.pathname}${u.search}`] ?? s.routes[`${method} ${u.pathname}`];
  if (r === undefined) return null;
  const reply = Array.isArray(r) ? r[Math.min(count, r.length - 1)] : r;
  return reply === undefined || reply.status === 0 ? null : reply;
}
