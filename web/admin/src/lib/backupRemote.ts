// The backup upload's form (11 §5 "系统", 03 §4.2): the fields as typed,
// what the page checks before sending, and the body it sends. The checks
// follow claudam-control's (internal/control/backup/remote.go); it still
// decides, and its refusal shows under the field it names.
import type { BackupRemoteBody } from "../api/ops";
import type { BackupRemote } from "../api/types";

export const DEFAULT_REGION = "us-east-1";
export const DEFAULT_PREFIX = "claudam/";
/** What has to be typed to save or turn uploads off; also the DELETE's confirm. */
export const CONFIRM_NAME = "backup-remote";

/** Everything but the secret, which stays in the dialog's own state. */
export interface RemoteFields {
  endpoint: string;
  region: string;
  bucket: string;
  prefix: string;
  pathStyle: boolean;
  accessKeyId: string;
}

export type RemoteField = keyof RemoteFields | "secretAccessKey";

export const REMOTE_FIELDS: readonly RemoteField[] = ["endpoint", "region", "bucket", "prefix", "pathStyle", "accessKeyId", "secretAccessKey"];

export const emptyRemote: RemoteFields = { endpoint: "", region: DEFAULT_REGION, bucket: "", prefix: DEFAULT_PREFIX, pathStyle: false, accessKeyId: "" };

/** The six fields as the control plane has them, for a change. */
export function fromRemote(r: BackupRemote): RemoteFields {
  return {
    endpoint: r.endpoint ?? "",
    region: r.region ?? DEFAULT_REGION,
    bucket: r.bucket ?? "",
    prefix: r.prefix ?? DEFAULT_PREFIX,
    pathStyle: r.pathStyle === true,
    accessKeyId: r.accessKeyId ?? "",
  };
}

const regionRe = /^[a-z0-9-]{1,32}$/;
const prefixRe = /^([A-Za-z0-9!_.*'()-]+\/)*$/;
const keyIdRe = /^[\x21-\x7e]{1,128}$/;
const secretRe = /^[\x21-\x7e]{1,256}$/;

/** https://host[:port] or http://host[:port], nothing else; a lone trailing "/" is taken (03 §4.2). */
export function endpointProblem(s: string): string | null {
  const bad = "要以 https:// 或 http:// 开头，只写主机名和端口（如 https://s3.example.com:9000），不带路径、?、#、用户名";
  const scheme = /^(https?):\/\//i.exec(s);
  if (!scheme || /[\s?#\\]/.test(s)) return bad;
  let u: URL;
  try {
    u = new URL(s);
  } catch {
    return bad;
  }
  // "https://host" and "https://host/" both parse to pathname "/"; a path is
  // anything after the authority beyond that one slash.
  const rest = s.slice(scheme[0].length);
  const slash = rest.indexOf("/");
  if (slash !== -1 && slash !== rest.length - 1) return bad;
  if ((u.protocol !== "https:" && u.protocol !== "http:") || u.hostname === "" || u.username !== "" || u.password !== "" || rest.includes("@")) return bad;
  return null;
}

/** An http:// address: the upload goes in the clear (08 §2.16, 09 §8). */
export function isPlainHTTP(endpoint: string): boolean {
  return /^http:\/\//i.test(endpoint.trim());
}

/** What going over http means, shown wherever an http:// address is (11 §5 "系统"). */
export const PLAIN_HTTP_RISK =
  "明文 http：线路上看得到访问密钥 ID、对象名和大小，能改包的中间人可以假装上传成功；秘密访问密钥不上线路，备份内容本身是加密的，不会泄露（09 第 8 节）";

/**
 * What is wrong with each field; a field missing from the answer is fine.
 * `firstTime`: no configuration is stored, so the secret is required.
 */
export function checkRemote(f: RemoteFields, secret: string, firstTime: boolean): Partial<Record<RemoteField, string>> {
  const p: Partial<Record<RemoteField, string>> = {};
  if (f.endpoint === "") p.endpoint = "地址要填";
  else {
    const e = endpointProblem(f.endpoint);
    if (e) p.endpoint = e;
  }
  if (!regionRe.test(f.region)) p.region = `区域是 1 到 32 个小写字母、数字、连字符（缺省 ${DEFAULT_REGION}）`;
  if (f.bucket === "") p.bucket = "存储桶要填";
  else if (/\s/.test(f.bucket)) p.bucket = "存储桶的名字里不能有空格";
  if (f.prefix.length > 200 || !prefixRe.test(f.prefix) || f.prefix.includes(".."))
    p.prefix = "前缀空着，或者是以 / 结尾的几段（如 claudam/），每段只用字母、数字和 !_.*'()-，最长 200";
  if (f.accessKeyId === "") p.accessKeyId = "访问密钥 ID 要填";
  else if (!keyIdRe.test(f.accessKeyId)) p.accessKeyId = "访问密钥 ID 是可打印字符、不带空格，最长 128";
  if (secret === "") {
    if (firstTime) p.secretAccessKey = "第一次配置要填秘密访问密钥";
  } else if (!secretRe.test(secret)) p.secretAccessKey = "秘密访问密钥是可打印字符、不带空格，最长 256";
  return p;
}

/** The first thing wrong, in the order of the form; null when it can be sent. */
export function firstRemoteProblem(p: Partial<Record<RemoteField, string>>): string | null {
  for (const k of REMOTE_FIELDS) if (p[k]) return p[k];
  return null;
}

/** The body of PUT and test: the secret only when typed, otherwise the stored one is kept or used. */
export function remoteBody(f: RemoteFields, secret: string): BackupRemoteBody {
  return { ...f, ...(secret !== "" && { secretAccessKey: secret }) };
}
