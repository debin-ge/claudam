// The limits of an install item and of a tenant's list (02 §4.3), checked
// as the operator types so a bad script is marked before the request goes
// (11 §5 "安装项"). claudam-control checks the same and has the last word; the
// secret patterns (03 §4.10) are checked there only.

export const NAME_RE = /^[a-z][a-z0-9-]{0,31}$/;
export const SCRIPT_MAX = 16 * 1024;
export const VERIFY_MAX = 512;
export const DESCRIPTION_MAX = 200;
export const TIMEOUT_MIN = 60;
export const TIMEOUT_MAX = 1800;
export const TIMEOUT_DEFAULT = 600;
export const LIST_MAX = 16;
export const LIST_SCRIPT_MAX = 64 * 1024;
export const LIST_TIMEOUT_MAX = 3600;

/** A character the script or verify may not hold, where it is (1-based). */
export interface BadChar {
  line: number;
  column: number;
  /** U+XXXX. */
  code: string;
  /** How to show it: the character, or a name for the invisible ones. */
  shown: string;
}

const INVISIBLE: Record<number, string> = { 0x0d: "回车符 \\r", 0x00: "空字符", 0x7f: "DEL", 0xa0: "不换行空格", 0xfeff: "BOM", 0x200b: "零宽空格", 0x3000: "全角空格" };

function describe(cp: number): string {
  if (INVISIBLE[cp] !== undefined) return INVISIBLE[cp];
  if (cp < 0x20 || (cp >= 0x7f && cp < 0xa0)) return "控制字符";
  return String.fromCodePoint(cp);
}

/**
 * The characters outside printable ASCII and tab (and newline when
 * allowed), at most `limit` of them, in order. Non-ASCII typed in the
 * script would change on its way into the VM (07 §2.1).
 */
export function badChars(s: string, newlines: boolean, limit = 5): { found: BadChar[]; total: number } {
  const found: BadChar[] = [];
  let total = 0;
  let line = 1;
  let column = 0;
  for (const ch of s) {
    const cp = ch.codePointAt(0)!;
    if (cp === 0x0a && newlines) {
      line++;
      column = 0;
      continue;
    }
    column++;
    if ((cp >= 0x20 && cp <= 0x7e) || cp === 0x09) continue;
    total++;
    if (found.length < limit) found.push({ line, column, code: `U+${cp.toString(16).toUpperCase().padStart(4, "0")}`, shown: cp === 0x0a ? "换行" : describe(cp) });
  }
  return { found, total };
}

export const utf8Bytes = (s: string) => new TextEncoder().encode(s).length;

export interface ItemFields {
  name: string;
  description: string;
  /** Items that must be in a list in front of this one. */
  requires: string[];
  script: string;
  verify: string;
  /** As typed; empty takes the default. */
  timeoutSeconds: string;
}

export type Field = keyof ItemFields;

/** What is wrong with each field, as the operator should read it; empty when nothing is. */
export function checkItem(f: ItemFields): Partial<Record<Field, string>> {
  const out: Partial<Record<Field, string>> = {};
  if (!NAME_RE.test(f.name)) out.name = "名字 1 到 32 个字符：小写字母、数字、连字符，字母开头";

  const desc = utf8Bytes(f.description);
  // Cc, as unicode.IsControl on the Go side: C0, DEL and C1.
  if (desc > DESCRIPTION_MAX) out.description = `说明最长 ${DESCRIPTION_MAX} 字节，现在 ${desc} 字节（一个汉字 3 字节）`;
  else if (/\p{Cc}/u.test(f.description)) out.description = "说明里不能有换行、制表符这类控制字符";

  const script = utf8Bytes(f.script);
  const sb = badChars(f.script, true);
  if (f.script === "") out.script = "脚本不能是空的";
  else if (sb.total > 0) out.script = `脚本里有 ${sb.total} 个不收的字符：只能是可打印的 ASCII、制表符、换行`;
  else if (script > SCRIPT_MAX) out.script = `脚本最长 ${SCRIPT_MAX} 字节（16 KiB），现在 ${script} 字节`;

  const verify = utf8Bytes(f.verify);
  const vb = badChars(f.verify, false);
  if (f.verify === "") out.verify = "核对命令不能是空的";
  else if (/[\r\n]/.test(f.verify)) out.verify = "核对命令只能是一行";
  else if (vb.total > 0) out.verify = `核对命令里有 ${vb.total} 个不收的字符：只能是可打印的 ASCII、制表符`;
  else if (verify > VERIFY_MAX) out.verify = `核对命令最长 ${VERIFY_MAX} 字节，现在 ${verify} 字节`;

  const t = f.timeoutSeconds.trim();
  if (t !== "" && (!/^\d+$/.test(t) || Number(t) < TIMEOUT_MIN || Number(t) > TIMEOUT_MAX)) out.timeoutSeconds = `时限填 ${TIMEOUT_MIN} 到 ${TIMEOUT_MAX} 秒，空着是 ${TIMEOUT_DEFAULT}`;
  return out;
}

interface Requiring {
  name: string;
  requires: string[];
}

/** The first item of a list without everything it requires in front of it, and what it lacks there; null when there is none. */
export function lacking(items: Requiring[], list: string[]): Requiring | null {
  for (const [i, name] of list.entries()) {
    const late = (items.find((it) => it.name === name)?.requires ?? []).filter((r) => !list.slice(0, i).includes(r));
    if (late.length > 0) return { name, requires: late };
  }
  return null;
}

/** Whether an item requires another one, directly or through others. */
export function leadsTo(items: Requiring[], from: string, to: string, above: string[] = []): boolean {
  if (above.includes(from)) return false;
  const requires = items.find((it) => it.name === from)?.requires ?? [];
  return requires.includes(to) || requires.some((r) => leadsTo(items, r, to, [...above, from]));
}

/** The sums of a tenant's list, from the items as listed now. */
export interface ListSums {
  count: number;
  scriptBytes: number;
  timeoutSeconds: number;
}

/** Why a tenant's list would be refused for its size; null when it fits. */
export function checkList(s: ListSums): string | null {
  if (s.count > LIST_MAX) return `一组最多 ${LIST_MAX} 项，选了 ${s.count} 项`;
  if (s.scriptBytes > LIST_SCRIPT_MAX) return `各项脚本合计最多 64 KiB，现在 ${s.scriptBytes} 字节`;
  if (s.timeoutSeconds > LIST_TIMEOUT_MAX) return `各项时限合计最多 ${LIST_TIMEOUT_MAX} 秒，现在 ${s.timeoutSeconds} 秒`;
  return null;
}

/** 2048 → "2.0 KiB"; under a KiB in bytes. */
export function size(bytes: number): string {
  return bytes < 1024 ? `${bytes} 字节` : `${(bytes / 1024).toFixed(1)} KiB`;
}
