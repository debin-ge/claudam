// The user portal's side of the admin pages (M14, 03 §4.13): users, their
// requests, announcements, and the settings of the system page. Addresses
// are of example.com, some of them and most free text untrusted (11 §4.1).
import type { Announcement, EnvironmentRequest, PortalGoogle, PortalMail, PortalRegistration, PortalUser } from "../api/portal";
import type { AuditEntry, Page } from "../api/secondbatch";
import { ago } from "./build";
import type { Reply } from "./common";
import { err, hostile, ok } from "./common";
import { address, anna, ben, ownedByAnna, handedToBen, takenFromAnna, withMeridian } from "./tenants";

const page = <T,>(items: T[], nextBefore: string | null = null): Page<T> => ({ items, nextBefore });

export const users: PortalUser[] = [
  {
    ...anna,
    hasPassword: true,
    googleLinked: true,
    disabledAt: null,
    tenantLimit: 3,
    tenants: [
      { id: ownedByAnna.id, phase: ownedByAnna.phase, ownershipState: "Assigned" },
      { id: handedToBen.id, phase: handedToBen.phase, ownershipState: "Transferring" },
      { id: takenFromAnna.id, phase: takenFromAnna.phase, ownershipState: "Transferring" },
      { id: withMeridian.id, phase: withMeridian.phase, ownershipState: "Assigned" },
    ],
    createdAt: ago(20 * 24 * 60),
    lastLoginAt: ago(45),
  },
  { ...ben, hasPassword: false, googleLinked: true, disabledAt: null, tenantLimit: 1, tenants: [], createdAt: ago(12 * 24 * 60), lastLoginAt: ago(26 * 60) },
  { id: "usr_hostile000000000000000", email: address(hostile), hasPassword: true, googleLinked: false, disabledAt: null, tenantLimit: 1, tenants: [], createdAt: ago(3 * 24 * 60), lastLoginAt: ago(3 * 24 * 60) },
  { id: "usr_disabled00000000000000", email: address("chris"), hasPassword: true, googleLinked: false, disabledAt: ago(24 * 60), tenantLimit: 0, tenants: [], createdAt: ago(8 * 24 * 60), lastLoginAt: ago(25 * 60) },
];
/** On the second page: neither a password nor Google, never logged in. */
export const lockedOut: PortalUser = {
  id: "usr_nomethod00000000000000",
  email: address("dora"),
  hasPassword: false,
  googleLinked: false,
  disabledAt: null,
  tenantLimit: 1,
  tenants: [],
  createdAt: ago(40 * 24 * 60),
  lastLoginAt: null,
};

export const requests: EnvironmentRequest[] = [
  { id: "req_ben", user: ben, purpose: "跑一个小的 Node 服务，\n再用命令行写点东西。", software: ["node"], state: "Pending", reason: "", tenant: null, createdAt: ago(35), decidedAt: null, decidedBy: "" },
  { id: "req_hostile", user: { id: users[2]!.id, email: users[2]!.email }, purpose: hostile, software: [], state: "Pending", reason: "", tenant: null, createdAt: ago(5 * 60), decidedAt: null, decidedBy: "" },
  // An install item that was deleted since.
  { id: "req_oldtool", user: anna, purpose: "再要一个测试用的", software: ["node", "old-tool"], state: "Pending", reason: "", tenant: null, createdAt: ago(26 * 60), decidedAt: null, decidedBy: "" },
  { id: "req_approved", user: anna, purpose: "第一个环境", software: ["node", "meridian"], state: "Approved", reason: "", tenant: ownedByAnna.id, createdAt: ago(19 * 24 * 60), decidedAt: ago(19 * 24 * 60 - 30), decidedBy: "session:s-laptop" },
  { id: "req_rejected", user: { id: users[3]!.id, email: users[3]!.email }, purpose: "先看看", software: [], state: "Rejected", reason: `写清楚用来做什么 ${hostile}`, tenant: null, createdAt: ago(7 * 24 * 60), decidedAt: ago(6 * 24 * 60), decidedBy: "token" },
  { id: "req_withdrawn", user: ben, purpose: "点错了", software: [], state: "Withdrawn", reason: "", tenant: null, createdAt: ago(11 * 24 * 60), decidedAt: ago(11 * 24 * 60 - 2), decidedBy: `user:${ben.id}` },
  // The account was deleted: neither who nor what for.
  { id: "req_closed", user: null, purpose: "", software: ["node"], state: "Approved", reason: "", tenant: "gOnE01", createdAt: ago(60 * 24 * 60), decidedAt: ago(60 * 24 * 60 - 20), decidedBy: "session:s-gone" },
];
const inState = (s: EnvironmentRequest["state"]) => requests.filter((r) => r.state === s);
export const waiting = inState("Pending");

export const announcements: Announcement[] = [
  { id: "ann_later", title: "元旦期间照常", body: "有事发邮件。", startsAt: ago(-3 * 24 * 60), endsAt: ago(-10 * 24 * 60), createdAt: ago(60), updatedAt: ago(60) },
  { id: "ann_now", title: `今晚维护 ${hostile}`, body: `晚上十点到十一点断一次网。\n\n说明：https://example.com/notice\n${hostile}`, startsAt: ago(5 * 60), endsAt: null, createdAt: ago(6 * 60), updatedAt: ago(2 * 60) },
  { id: "ann_over", title: "上周的维护做完了", body: "都恢复了。", startsAt: ago(9 * 24 * 60), endsAt: ago(7 * 24 * 60), createdAt: ago(9 * 24 * 60), updatedAt: ago(9 * 24 * 60) },
];

/** What anna did, by the portal's audit log (03 §4.12). */
const annaLog: AuditEntry[] = [
  { id: 990, at: ago(44), actor: `user:${anna.id}`, source: "198.51.100.77", method: "PUT", path: `/api/user/v1/tenants/${ownedByAnna.id}/access-key`, target: { kind: "Tenant", name: ownedByAnna.id ?? "" }, status: 200, errorCode: null, summary: { source: "registered" }, digest: "7".repeat(64) },
  { id: 989, at: ago(45), actor: `user:${anna.id}`, source: "198.51.100.77", method: "POST", path: "/api/user/v1/session", target: null, status: 401, errorCode: "Unauthorized", summary: {}, digest: "8".repeat(64) },
];

export const portalMail: PortalMail = { host: "smtp.example.com", port: 465, security: "tls", username: address("notify"), passwordSet: true, from: address("notify"), fromName: `claudam ${hostile}` };
export const portalGoogle: PortalGoogle = { clientId: "1234567890-example.apps.googleusercontent.com", secretSet: true, redirectUri: "https://claudam.example/api/user/v1/google/callback" };
export const registrationClosed: PortalRegistration = { open: false, pilotEnabled: false };

const enc = encodeURIComponent;

export const portalReads: Record<string, Reply | Reply[]> = {
  "GET /api/v1/users": ok(page(users)),
  "GET /api/v1/users?limit=50": ok(page(users, "older")),
  "GET /api/v1/users?before=older&limit=50": ok(page([lockedOut])),
  "GET /api/v1/users?state=Disabled&limit=50": ok(page(users.filter((u) => u.disabledAt))),
  "GET /api/v1/users?q=nobody&limit=50": ok(page([])),
  "GET /api/v1/users?q=nobody&limit=10": ok(page([])),
  "GET /api/v1/environment-requests": ok(page(requests)),
  "GET /api/v1/environment-requests?state=Pending&limit=50": ok(page(waiting)),
  "GET /api/v1/environment-requests?state=Approved&limit=50": ok(page(inState("Approved"))),
  "GET /api/v1/environment-requests?state=Rejected&limit=50": ok(page(inState("Rejected"))),
  "GET /api/v1/environment-requests?state=Withdrawn&limit=50": ok(page(inState("Withdrawn"))),
  "GET /api/v1/announcements": ok({ items: announcements, recipients: users.length }),
  "GET /api/v1/system/mail": ok(portalMail),
  "GET /api/v1/system/google-login": ok(portalGoogle),
  "GET /api/v1/system/registration": ok(registrationClosed),
  "GET /api/v1/users/usr_nosuchuser000000000000": err(404, "NotFound", "no such user"),
};
for (const u of [...users, lockedOut]) {
  portalReads[`GET /api/v1/users/${u.id}`] = ok(u);
  portalReads[`GET /api/v1/environment-requests?user=${enc(u.id ?? "")}&limit=50`] = ok(page(requests.filter((r) => r.user?.id === u.id)));
  portalReads[`GET /api/v1/audit?actor=${enc(`user:${u.id}`)}&limit=50`] = ok(page(u.id === anna.id ? annaLog : []));
}

/** Its first-tier changes, taken (11 §6). */
export const portalTier1: Record<string, Reply | Reply[]> = {
  [`PATCH /api/v1/users/${anna.id}`]: ok({ ...users[0], disabledAt: ago(0) }),
  [`PATCH /api/v1/users/${ben.id}`]: ok({ ...users[1], tenantLimit: 2 }),
  [`PATCH /api/v1/users/${users[3]!.id}`]: ok({ ...users[3], disabledAt: null }),
  "POST /api/v1/environment-requests/req_ben/approve": { status: 201, body: { tenant: { id: "nEw001", phase: "Scheduled" } } },
  "POST /api/v1/environment-requests/req_oldtool/approve": { status: 201, body: { tenant: { id: "nEw002", phase: "Unschedulable" } } },
  "POST /api/v1/environment-requests/req_hostile/reject": ok({ ...waiting[1], state: "Rejected", decidedAt: ago(0), decidedBy: "session:s-example" }),
  "POST /api/v1/announcements": { status: 201, body: { ...announcements[0], id: "ann_new" } },
  "PATCH /api/v1/announcements/ann_now": ok(announcements[1]),
  "DELETE /api/v1/announcements/ann_now": ok({ deleted: true }),
  "PUT /api/v1/system/registration": ok({ open: true, pilotEnabled: false }),
};

/** Its second-tier changes, taken (11 §6). */
export const portalTier2: Record<string, Reply | Reply[]> = {
  [`DELETE /api/v1/users/${ben.id}?confirm=${ben.id}`]: ok({ deleted: true }),
  "PUT /api/v1/tenants/aB3xQ9/owner": ok({ owner: ben, ownership: { state: "Assigned", version: 1, startedAt: null, nextOwner: null, cleanup: null } }),
  [`PUT /api/v1/tenants/${ownedByAnna.id}/owner`]: { status: 202, body: { owner: anna, ownership: { ...handedToBen.ownership, version: 2 } } },
  [`PUT /api/v1/tenants/${handedToBen.id}/owner`]: { status: 202, body: { owner: anna, ownership: { ...handedToBen.ownership, nextOwner: null } } },
  "PUT /api/v1/system/mail": ok(portalMail),
  "POST /api/v1/system/mail/test": ok({ result: "ok" }),
  "DELETE /api/v1/system/mail?confirm=mail": { status: 204 },
  "PUT /api/v1/system/google-login": ok(portalGoogle),
  "DELETE /api/v1/system/google-login?confirm=google-login": { status: 204 },
};

/** Nothing set up and nobody there: the portal before 09 §16. */
export const portalOffReads: Record<string, Reply | Reply[]> = {
  "GET /api/v1/users": ok(page([])),
  "GET /api/v1/users?limit=50": ok(page([])),
  "GET /api/v1/environment-requests": ok(page([])),
  "GET /api/v1/environment-requests?state=Pending&limit=50": ok(page([])),
  "GET /api/v1/announcements": ok({ items: [], recipients: 0 }),
  "GET /api/v1/system/mail": ok(null),
  "GET /api/v1/system/google-login": ok({ clientId: null, secretSet: false, redirectUri: null }),
};

/** The changes refused, each with its reason (03 §4.13). */
export const portalRefusals: Record<string, Reply | Reply[]> = {
  [`DELETE /api/v1/users/${ben.id}?confirm=${ben.id}`]: err(409, "Conflict", "the user has a pending request", { reason: "OwnershipPending" }),
  "POST /api/v1/environment-requests/req_ben/approve": err(409, "Conflict", "the user has 1 of 1 tenants", { reason: "TenantLimitReached" }),
  "POST /api/v1/environment-requests/req_oldtool/approve": err(400, "SchemaInvalidValue", "software: no install item old-tool", { field: "software", unknown: ["old-tool"] }),
  "POST /api/v1/environment-requests/req_hostile/reject": err(409, "Conflict", "the request was withdrawn", { reason: "AlreadyDecided", state: "Withdrawn" }),
  "PUT /api/v1/tenants/aB3xQ9/owner": err(409, "Conflict", "the user is disabled", { reason: "UserDisabled" }),
  "PUT /api/v1/system/registration": err(409, "Conflict", "a restricted trial is configured", { reason: "NotAvailable" }),
  "PUT /api/v1/system/mail": err(400, "SchemaInvalidValue", "from: not a mail address", { field: "from" }),
  "POST /api/v1/system/mail/test": ok({ result: "AuthFailed", code: 535 }),
  "PUT /api/v1/system/google-login": err(400, "SchemaInvalidValue", "clientSecret: enter the secret again for another client", { field: "clientSecret" }),
};
