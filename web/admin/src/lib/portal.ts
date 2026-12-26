// What the pages about the user portal check before sending, and the words
// for its states (11 §5 M14, 03 §4.13). claudam-control checks again.
import type { Announcement, OwnershipCleanup, PortalMail, RequestState } from "../api/portal";
import type { Tone } from "../components/status";

export const TITLE_MAX = 100;
export const BODY_MAX = 5000;
export const REASON_MAX = 500;
export const TENANT_LIMIT_MAX = 20;

const chars = (s: string) => [...s].length;

// eslint-disable-next-line no-control-regex
const control = /[\u0000-\u001f\u007f-\u009f]/;
// eslint-disable-next-line no-control-regex
const controlButLines = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/;

/** One line of 1 to max characters. */
export function lineProblem(what: string, s: string, max: number): string | null {
  const v = s.trim();
  if (v === "") return `${what}要填`;
  if (chars(v) > max) return `${what}最多 ${max} 个字，现在 ${chars(v)} 个`;
  return control.test(v) ? `${what}只能是一行，不能有控制字符` : null;
}

/** Text with line breaks, up to max characters; empty only where allowed. */
export function textProblem(what: string, s: string, max: number, optional = false): string | null {
  const v = s.trim();
  if (v === "") return optional ? null : `${what}要填`;
  if (chars(v) > max) return `${what}最多 ${max} 个字，现在 ${chars(v)} 个`;
  return controlButLines.test(v) ? `${what}里有控制字符` : null;
}

export function limitProblem(s: string): string | null {
  return /^\d{1,2}$/.test(s.trim()) && Number(s) <= TENANT_LIMIT_MAX ? null : `填 0 到 ${TENANT_LIMIT_MAX}`;
}

// ---------- states ----------

export const requestStates: Record<RequestState, { label: string; tone: Tone }> = {
  Pending: { label: "待批", tone: "warn" },
  Approved: { label: "批准了", tone: "good" },
  Rejected: { label: "拒绝了", tone: "muted" },
  Withdrawn: { label: "用户撤回了", tone: "muted" },
};

export const cleanupLabels: Record<keyof OwnershipCleanup, string> = {
  ssh: "SSH",
  services: "服务端口",
  data: "数据",
};

/** What is still to do for each item of a handover that is Pending. */
export const cleanupPending: Record<keyof OwnershipCleanup, string> = {
  ssh: "等接入点把原来的公钥撤掉",
  services: "等网关把端口关掉",
  data: "要在下面「危险操作」里点「重装工作 VM」，装好才算",
};

export const mailResults: Record<string, string> = {
  ok: "发出去了",
  Unreachable: "连不上服务器",
  Timeout: "30 秒内没做完",
  TLSFailed: "证书不对，或加密握手失败",
  NoStartTLS: "服务器不给 STARTTLS：换 TLS，或换服务器",
  AuthFailed: "服务器不认用户名和密码，或没有能用的认证方式",
  Refused: "服务器拒收发件人、收件人或正文",
  ProtocolError: "回的不是 SMTP，或中途断开",
};

/** Whether users see an announcement now, by this computer's clock. */
export function shown(a: Pick<Announcement, "startsAt" | "endsAt">, now: Date = new Date()): "before" | "now" | "over" {
  if (a.endsAt && new Date(a.endsAt) <= now) return "over";
  return a.startsAt && new Date(a.startsAt) > now ? "before" : "now";
}

// ---------- times typed into <input type="datetime-local"> ----------

const two = (n: number) => String(n).padStart(2, "0");

/** An API time as the input wants it: this computer's time zone, to the minute. */
export function toInput(at: string | null | undefined): string {
  if (!at) return "";
  const d = new Date(at);
  return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}T${two(d.getHours())}:${two(d.getMinutes())}`;
}

/** The typed time for the API; undefined when it is empty or no time. */
export function fromInput(v: string): string | undefined {
  const d = v === "" ? null : new Date(v);
  return d === null || Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

// ---------- the SMTP account ----------

export interface MailFields {
  host: string;
  port: string;
  security: "tls" | "starttls";
  username: string;
  from: string;
  fromName: string;
}
export type MailField = keyof MailFields | "password" | "to";
export const MAIL_FIELDS: readonly MailField[] = ["host", "port", "security", "username", "password", "from", "fromName", "to"];

export const emptyMail: MailFields = { host: "", port: "465", security: "tls", username: "", from: "", fromName: "" };
export const fromMail = (m: PortalMail): MailFields => ({ ...m, port: String(m.port) });

/** The port that usually goes with a kind of encryption. */
export const usualPort = { tls: "465", starttls: "587" } as const;

export function addressProblem(s: string): string | null {
  return /^[^\s@<>,;"]+@[^\s@<>,;"]+$/.test(s.trim()) ? null : "填一个邮箱地址，不带名字和尖括号";
}

/** The password has to be given again when it would go to another server or account (03 §4.13). */
export function wantsPassword(f: MailFields, stored: PortalMail | null): boolean {
  return stored === null || !stored.passwordSet || f.host.trim().toLowerCase() !== stored.host || f.username.trim() !== stored.username;
}

export function checkMail(f: MailFields, password: string, stored: PortalMail | null): Partial<Record<MailField, string>> {
  const p: Partial<Record<MailField, string>> = {};
  if (!/^([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?|[0-9A-Fa-f:]*:[0-9A-Fa-f:.]*)$/.test(f.host.trim())) p.host = "填服务器的名字，不带端口和 smtp://";
  const port = Number(f.port);
  if (!/^\d{1,5}$/.test(f.port.trim()) || port < 1 || port > 65535) p.port = "填 1 到 65535";
  else if (port === 25) p.port = "25 是邮件服务器之间用的：用 465（TLS）或 587（STARTTLS）";
  if (f.username.trim() === "") p.username = "要填";
  if (password === "" && wantsPassword(f, stored)) p.password = stored === null ? "第一次配置要填" : "换了服务器或用户名，密码要重新填";
  const from = addressProblem(f.from);
  if (from) p.from = from;
  if (chars(f.fromName) > 100 || control.test(f.fromName)) p.fromName = "最多 100 个字，不能有控制字符";
  return p;
}

export const mailBody = (f: MailFields, password: string) => ({
  host: f.host.trim(),
  port: Number(f.port),
  security: f.security,
  username: f.username.trim(),
  ...(password !== "" && { password }),
  from: f.from.trim(),
  ...(f.fromName.trim() !== "" && { fromName: f.fromName.trim() }),
});
