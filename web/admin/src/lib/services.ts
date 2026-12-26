// The services a tenant's work VM offers to the outside (02 §4.4, 03 §4.6
// `services`): the rules a list of ports has to follow, checked while it is
// typed, and what a changed list does. The control plane decides; these
// only save a round trip.
import type { TenantServicePort } from "../api/types";

export type Protocol = NonNullable<TenantServicePort["protocol"]>;

/** One line of the editor: the port as typed. */
export interface PortRow {
  key: number;
  port: string;
  protocol: Protocol;
  plainHttp: boolean;
  note: string;
  /** Requests need one of the tenant's keys (13 §2). */
  meridian: boolean;
  /** It was marked already: there is no way back but closing it. */
  marked: boolean;
  /** Closed since a restore or a takeover, until somebody says what it is (13 §5). */
  held: boolean;
  /** "Not a Meridian": opens it as it was. */
  release: boolean;
}

/** What PUT /tenants/{id}/services takes for one port. */
export interface PortSetting {
  port: number;
  protocol: Protocol;
  plainHttp: boolean;
  note: string;
  /** Only ever true: left out, a port stays as it is. */
  meridian?: true;
  /** Only ever false, which opens it. */
  held?: false;
}

export const MAX_PORTS = 8;
export const MIN_PORT = 1024;
/** Taken on the gateway or by the platform itself (02 §4.4). */
export const RESERVED_PORTS = [1080, 2222, 5353, 7890, 7891];
export const MAX_NOTE = 100;

export const protocols: { value: Protocol; label: string; hint: string }[] = [
  { value: "http", label: "http", hint: "一般选它：网页、接口、WebSocket 都行" },
  { value: "h2c", label: "h2c", hint: "gRPC：不加密的 HTTP/2" },
  { value: "https", label: "https", hint: "服务自己带证书；平台不核它" },
];

/** Why the port of row i cannot be sent, or null. */
export function portProblem(rows: PortRow[], i: number): string | null {
  const text = rows[i]!.port.trim();
  if (text === "") return "填端口号";
  if (!/^[1-9]\d*$/.test(text)) return "端口号只写数字";
  const n = Number(text);
  if (n < MIN_PORT || n > 65535) return `端口号要在 ${MIN_PORT} 到 65535 之间`;
  if (RESERVED_PORTS.includes(n)) return `${n} 平台自己要用，换一个`;
  if (rows.some((r, j) => j < i && Number(r.port.trim()) === n)) return `${n} 前面已经有了`;
  return null;
}

/** Why the note cannot be sent, or null (characters, not UTF-16 units). */
export function noteProblem(note: string): string | null {
  if ([...note].length > MAX_NOTE) return `备注最多 ${MAX_NOTE} 个字`;
  if (/\p{Cc}/u.test(note)) return "备注里有控制字符";
  return null;
}

/** The first problem of the whole list, or null. */
export function rowsProblem(rows: PortRow[]): string | null {
  if (rows.length > MAX_PORTS) return `一组最多开 ${MAX_PORTS} 个端口`;
  for (let i = 0; i < rows.length; i++) {
    const p = portProblem(rows, i) ?? noteProblem(rows[i]!.note);
    if (p) return `第 ${i + 1} 行：${p}`;
  }
  if (rows.filter((r) => r.meridian).length > 1) return "一组最多一个 Meridian：换一个端口的话，在这一次里去掉原来那一行";
  return null;
}

/** A new line. */
export const emptyRow = (key: number): PortRow => ({ key, port: "", protocol: "http", plainHttp: false, note: "", meridian: false, marked: false, held: false, release: false });

export const toSettings = (rows: PortRow[]): PortSetting[] =>
  rows
    .map((r) => ({
      port: Number(r.port.trim()),
      // The platform reads what it lets through (13 §2).
      ...(r.meridian ? { protocol: "http" as const, plainHttp: false } : { protocol: r.protocol, plainHttp: r.plainHttp }),
      note: r.note,
      ...(r.meridian && { meridian: true as const }),
      ...(r.held && !r.meridian && r.release && { held: false as const }),
    }))
    .sort((a, b) => a.port - b.port);

export const toRows = (ports: TenantServicePort[]): PortRow[] =>
  ports.map((p, i) => ({
    key: i,
    port: String(p.port ?? ""),
    protocol: p.protocol ?? "http",
    plainHttp: p.plainHttp ?? false,
    note: p.note ?? "",
    meridian: p.meridian ?? false,
    marked: p.meridian ?? false,
    held: p.held ?? false,
    release: false,
  }));

export interface Change {
  /** New, a Meridian too. */
  added: number[];
  /** New, and open to anybody: a new Meridian is in `marked`. */
  opened: number[];
  closed: number[];
  /** Ports that take http:// after the change and did not before. */
  plain: number[];
  /** Newly marked as the Meridian, open before or not. */
  marked: number[];
  /** Closed since a restore, now open again to anybody. */
  released: number[];
  /** The Meridian that closes, and with it every key; null when none does. */
  keysOf: number | null;
  /** The list of ports itself changes: the gateway has to follow. */
  moves: boolean;
  /** Anything different at all. */
  any: boolean;
  /** The tenant's existing connections are cut once: the first port, or one closed (04 §6.2). */
  cuts: boolean;
}

/** What sending `after` changes on what is open now. */
export function changeOf(before: TenantServicePort[], after: PortSetting[]): Change {
  const was = new Map(before.map((p) => [p.port, p]));
  const is = new Set(after.map((p) => p.port));
  const added = after.filter((p) => !was.has(p.port)).map((p) => p.port);
  const opened = after.filter((p) => !was.has(p.port) && !p.meridian).map((p) => p.port);
  const marked = after.filter((p) => p.meridian && !was.get(p.port)?.meridian).map((p) => p.port);
  const released = after.filter((p) => p.held === false).map((p) => p.port);
  const closed = before.flatMap((p) => (p.port !== undefined && !is.has(p.port) ? [p.port] : []));
  const plain = after.filter((p) => p.plainHttp && !was.get(p.port)?.plainHttp).map((p) => p.port);
  const other = after.some((p) => {
    const w = was.get(p.port);
    return w !== undefined && (w.protocol !== p.protocol || (w.plainHttp ?? false) !== p.plainHttp || (w.note ?? "") !== p.note);
  });
  const moves = added.length + closed.length > 0;
  return {
    added,
    opened,
    closed,
    plain,
    marked,
    released,
    keysOf: before.find((p) => p.meridian && closed.includes(p.port ?? 0))?.port ?? null,
    moves,
    any: moves || marked.length + released.length > 0 || other,
    cuts: closed.length > 0 || (before.length === 0 && added.length > 0),
  };
}
