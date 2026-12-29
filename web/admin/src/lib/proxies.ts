import type { Status } from "../api/types";

/** Older controllers only report raw state totals. Prefer the counts
 * that exclude live tenant references when they're available. */
export function proxyCapacity(pool: Status["proxies"]) {
  return {
    free: pool?.available ?? pool?.byState?.Free ?? 0,
    used: pool?.reusable ?? pool?.byState?.Used ?? 0,
  };
}
