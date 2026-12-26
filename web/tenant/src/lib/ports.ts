// The rules for service ports (02 §4.4); the control plane checks them again.
import type { Protocol } from "../api/types";

export const MAX_PORTS = 8;
export const MIN_PORT = 1024;
/** Taken on the gateway or by the platform itself. */
export const RESERVED_PORTS = [1080, 2222, 5353, 7890, 7891];
export const MAX_NOTE = 100;

export const protocols: { value: Protocol; label: string; hint: string }[] = [
  { value: "http", label: "HTTP", hint: "一般选它：网页、接口、WebSocket 都行" },
  { value: "h2c", label: "gRPC，不带证书（h2c）", hint: "不加密的 HTTP/2" },
  { value: "https", label: "HTTPS", hint: "服务自己带证书；我们不核对它" },
];

/** Why this port cannot be opened, or null. */
export function portProblem(text: string, open: number[]): string | null {
  const t = text.trim();
  if (!/^\d+$/.test(t)) return "端口号是一个数字";
  const n = Number(t);
  if (n < MIN_PORT || n > 65535) return `端口号要在 ${MIN_PORT} 到 65535 之间`;
  if (RESERVED_PORTS.includes(n)) return `${n} 平台自己要用，换一个`;
  if (open.includes(n)) return `${n} 已经开着`;
  return null;
}
