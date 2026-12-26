// The second batch of 03 §4.9 (M9-09): the audit log, backup records, the
// action list, a proxy's history, the session list, and the three changes
// that go with them (mark events seen, revoke a session, change a note).
// Every list is newest first and pages with before/limit/nextBefore.
import { useInfiniteQuery, useQuery, type InfiniteData } from "@tanstack/react-query";
import { request } from "./client";
import { pagePoll } from "./queries";
import type { components, paths } from "./schema";
import type { EventList } from "./types";

export type AuditEntry = components["schemas"]["AuditEntry"];
export type BackupRecord = components["schemas"]["BackupRecord"];
export type ActionListItem = components["schemas"]["ActionRecord"];
export type ProxyHistoryEntry = components["schemas"]["ProxyHistoryEntry"];
export type SessionListItem = components["schemas"]["SessionListItem"];
export type NoteAnswer = paths["/api/v1/tenants/{id}"]["patch"]["responses"][200]["content"]["application/json"];

/** One page of a second-batch list. */
export interface Page<T> {
  items?: T[];
  nextBefore?: number | string | null;
}

/** How many each list asks for at a time (03 §4.9 allows up to 200). */
export const LIST_PAGE = 50;

const e = encodeURIComponent;

function query(params: Record<string, string | number | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== "") q.set(k, String(v));
  const s = q.toString();
  return s === "" ? "" : `?${s}`;
}

type Pages = { state: { status: string; data?: { pages: unknown[] } } };
const firstPageOnly = (q: Pages) => (q.state.data?.pages.length ?? 0) <= 1;

/**
 * A list newest first, a page at a time. Polled like the events (useEvents)
 * only while one page is shown, or not at all.
 */
export function usePaged<T>(key: unknown[], path: string, params: Record<string, string | undefined>, opts: { enabled?: boolean; poll?: boolean } = {}) {
  const { enabled = true, poll = true } = opts;
  return useInfiniteQuery<Page<T>, Error, InfiniteData<Page<T>, string | undefined>, unknown[], string | undefined>({
    queryKey: key,
    enabled,
    initialPageParam: undefined,
    queryFn: ({ pageParam, signal }) => request<Page<T>>("GET", `${path}${query({ ...params, before: pageParam, limit: LIST_PAGE })}`, { signal }),
    getNextPageParam: (last) => (last.nextBefore == null ? undefined : String(last.nextBefore)),
    refetchInterval: (q) => (poll && firstPageOnly(q) ? pagePoll(q) : false),
    refetchOnWindowFocus: (q) => poll && firstPageOnly(q),
    refetchIntervalInBackground: false,
  });
}

export interface AuditFilter {
  target?: string;
  actor?: string;
}

export function useAudit(filter: AuditFilter) {
  return usePaged<AuditEntry>(["audit", filter], "/api/v1/audit", { ...filter });
}

export function useBackups() {
  return usePaged<BackupRecord>(["system", "backups"], "/api/v1/system/backups", {});
}

export interface ActionFilter {
  host?: string;
  target?: string;
}

/** The action records of a host or an object. Not under "action": those poll themselves. */
export function useActionList(filter: ActionFilter) {
  return usePaged<ActionListItem>(["actions", filter], "/api/v1/actions", { ...filter });
}

/** A proxy's history, fetched only once opened, not polled. */
export function useProxyHistory(id: number, enabled: boolean) {
  return usePaged<ProxyHistoryEntry>(["proxy", id, "history"], `/api/v1/proxies/${id}/history`, {}, { enabled, poll: false });
}

export function useSessions() {
  return useQuery({
    queryKey: ["sessions"],
    queryFn: ({ signal }) => request<{ items?: SessionListItem[] }>("GET", "/api/v1/sessions", { signal }),
    refetchInterval: pagePoll,
    refetchIntervalInBackground: false,
  });
}

/** How many unacknowledged critical events the overview lists (11 §5 rule 9). */
export const UNSEEN_CRITICAL = 20;

/** The newest unacknowledged critical events, however old (11 §5 rule 9). */
export function useUnseenCritical() {
  return useQuery({
    queryKey: ["events", "unseen-critical"],
    // One more than shown: a full page has a next cursor even when nothing follows.
    queryFn: ({ signal }) =>
      request<EventList>("GET", `/api/v1/events${query({ level: "Critical", acknowledged: "false", order: "desc", limit: UNSEEN_CRITICAL + 1 })}`, { signal }),
    refetchInterval: pagePoll,
    refetchIntervalInBackground: false,
  });
}

// ---------- changes (first tier, 11 §6) ----------

/** What marking events seen did, also when it stopped part way. */
export interface AckResult {
  /** How many were newly marked. */
  acknowledged: number;
  /** The ids in the requests that went through. */
  done: number[];
  /** The time claudam-control wrote (the last request's). */
  at: string | null;
  /** Why the rest were not sent; the ones in done stay marked. */
  error?: unknown;
}

/**
 * Marks events seen, at most 200 ids a request. When the first request
 * fails it throws; when a later one fails, the earlier ones are marked and
 * the result says so instead of losing them.
 */
export async function ackEvents(ids: number[]): Promise<AckResult> {
  const out: AckResult = { acknowledged: 0, done: [], at: null };
  for (let i = 0; i < ids.length; i += 200) {
    const chunk = ids.slice(i, i + 200);
    try {
      const r = await request<{ acknowledged?: number; at?: string }>("POST", "/api/v1/events/ack", { body: { ids: chunk } });
      out.acknowledged += r.acknowledged ?? 0;
      out.at = r.at ?? out.at;
      out.done.push(...chunk);
    } catch (err) {
      if (i === 0) throw err;
      out.error = err;
      break;
    }
  }
  return out;
}

/** Revokes another session; one's own is logout's job. */
export const revokeSession = (id: string) => request<void>("DELETE", `/api/v1/sessions/${e(id)}`);

/** The longest note PATCH takes, in characters (03 §4.9). */
export const NOTE_MAX = 200;

/** Why a note would be refused, or null. Characters, not UTF-16 units. */
export function noteProblem(note: string): string | null {
  const chars = [...note];
  if (chars.length > NOTE_MAX) return `最多 ${NOTE_MAX} 个字，现在 ${chars.length} 个`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(note)) return "不能有换行、制表符这类控制字符";
  return null;
}

/** Changes only the note: no generation, nothing sent to the agent. */
export const patchTenantNote = (id: string, note: string) => request<NoteAnswer>("PATCH", `/api/v1/tenants/${e(id)}`, { body: { note } });
