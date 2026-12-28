// Queries shared by every page (11 §5 rule 7): polled, not pushed. The
// status bar every 15 s; overview, lists and details every 10 s; nothing
// while the tab is in the background; a longer interval after an error.
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { ApiError, request } from "./client";
import type {
  AccessPoint,
  ActionRecord,
  AdminCredentialState,
  Artifacts,
  BackupRemote,
  EventList,
  Host,
  HostList,
  Meta,
  ProxyList,
  ProxyRow,
  SoftwareItemFull,
  SoftwareList,
  Status,
  StatusBrief,
  TemplateList,
  TenantDetail,
  TenantHistory,
  TenantRow,
  WhoAmI,
  WorkMetrics,
} from "./types";

export const POLL_MS = 10_000;
export const POLL_ERROR_MS = 30_000;
/** While an operation is followed to its result (11 §5 rule 7). */
export const POLL_FOLLOW_MS = 3_000;

let following = 0;

/**
 * Marks an operation as followed until the returned function is called:
 * meanwhile the pages poll every 3 s. A query picks the new interval up
 * at its next answer; whoever starts following refetches what it follows.
 */
export function startFollowing(): () => void {
  following++;
  let done = false;
  return () => {
    if (done) return;
    done = true;
    following--;
  };
}

/** The refetch interval of a page's query: 10 s, 3 s while following, 30 s after an error. */
export function pagePoll(query: { state: { status: string } }): number {
  if (query.state.status === "error") return POLL_ERROR_MS;
  return following > 0 ? POLL_FOLLOW_MS : POLL_MS;
}

const polled = { refetchInterval: pagePoll, refetchIntervalInBackground: false } as const;

/** Every 15 s while the tab is in front; once a minute after an error. */
export function useStatusBrief() {
  return useQuery({
    queryKey: ["status", "brief"],
    queryFn: ({ signal }) => request<StatusBrief>("GET", "/api/v1/status/brief", { signal }),
    refetchInterval: (query) => (query.state.status === "error" ? 60_000 : 15_000),
    refetchIntervalInBackground: false,
  });
}

/** 02's tables as this control plane has them: fixed for a program version. */
export function useMeta() {
  return useQuery({
    queryKey: ["meta"],
    queryFn: ({ signal }) => request<Meta>("GET", "/api/v1/meta", { signal }),
    staleTime: 10 * 60_000,
  });
}

export function useStatus() {
  return useQuery({ queryKey: ["status"], queryFn: ({ signal }) => request<Status>("GET", "/api/v1/status", { signal }), ...polled });
}

function query(params: Record<string, string | number | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== "") q.set(k, String(v));
  const s = q.toString();
  return s === "" ? "" : `?${s}`;
}

/** The list endpoints answer at most this many per page (03 §4.6). */
export const PAGE = 1000;

export interface TenantFilter {
  phase?: string;
  host?: string;
  /** a portal user's id (03 §4.13). */
  owner?: string;
}

/** All tenants matching the filter, page after page. */
export function useTenants(filter: TenantFilter) {
  return useQuery({
    queryKey: ["tenants", filter],
    queryFn: async ({ signal }) => {
      const out: TenantRow[] = [];
      let after: string | undefined;
      for (;;) {
        const page = await request<{ tenants?: TenantRow[] }>("GET", `/api/v1/tenants${query({ ...filter, limit: PAGE, after })}`, { signal });
        const rows = page.tenants ?? [];
        out.push(...rows);
        if (rows.length < PAGE) return out;
        after = rows[rows.length - 1]?.id;
      }
    },
    ...polled,
  });
}

export function useTenant(id: string) {
  return useQuery({
    queryKey: ["tenant", id],
    queryFn: ({ signal }) => request<TenantDetail>("GET", `/api/v1/tenants/${encodeURIComponent(id)}`, { signal }),
    ...polled,
  });
}

export const HISTORY_PAGE = 50;

/**
 * The phase history newest first, a page at a time, fetched only once
 * asked for (11 §5 "往前翻另取"). It starts from the newest, not from the
 * detail's oldest entry: the detail's window of 20 moves as phases change,
 * and a page keyed by it would start over each time it moved. Not polled;
 * the detail's own latest 20 are.
 */
export function useTenantHistory(id: string, enabled: boolean) {
  return useInfiniteQuery({
    queryKey: ["tenant", id, "history"],
    enabled,
    initialPageParam: undefined as number | undefined,
    queryFn: ({ pageParam, signal }) =>
      request<TenantHistory>("GET", `/api/v1/tenants/${encodeURIComponent(id)}/history${query({ before: pageParam, limit: HISTORY_PAGE })}`, { signal }),
    getNextPageParam: (last) => {
      const items = last.items ?? [];
      return items.length < HISTORY_PAGE ? undefined : items[items.length - 1]?.id;
    },
    staleTime: Infinity,
  });
}

/**
 * The work VM history of one range (03 §4.6), only while the tab is open.
 * 30 minutes and an hour refresh every minute; the longer ranges change
 * slowly and refresh only when asked. Errors are not retried: AgentTooOld
 * or a host that is not connected will not change in a second.
 */
export function useWorkMetrics(id: string, range: string, enabled: boolean, every: number | false) {
  return useQuery({
    queryKey: ["tenant", id, "metrics", range],
    enabled,
    queryFn: ({ signal }) => request<WorkMetrics>("GET", `/api/v1/tenants/${encodeURIComponent(id)}/metrics/work${query({ range })}`, { signal }),
    refetchInterval: every,
    refetchIntervalInBackground: false,
    retry: false,
  });
}

export function useHosts(enabled = true) {
  return useQuery({ queryKey: ["hosts"], queryFn: ({ signal }) => request<HostList>("GET", "/api/v1/hosts", { signal }), enabled, ...polled });
}

/** The host without facts: polling never asks the agent (11 §5 rule 7). */
export function useHost(name: string, enabled = true) {
  return useQuery({
    queryKey: ["host", name],
    queryFn: ({ signal }) => request<Host>("GET", `/api/v1/hosts/${encodeURIComponent(name)}`, { signal }),
    enabled,
    ...polled,
  });
}

/** Hardware and PVE facts, read from the agent only when asked (up to 10 s). */
export function useHostFacts(name: string) {
  return useQuery({
    queryKey: ["host", name, "facts"],
    queryFn: ({ signal }) => request<Host>("GET", `/api/v1/hosts/${encodeURIComponent(name)}?facts=1`, { signal }),
    enabled: false,
    staleTime: Infinity,
    retry: false,
  });
}

/** The host's access point; null when it has none (404). */
export function useAccessPoint(host: string) {
  return useQuery({
    queryKey: ["host", host, "access-point"],
    queryFn: async ({ signal }) => {
      try {
        return await request<AccessPoint>("GET", `/api/v1/hosts/${encodeURIComponent(host)}/access-point`, { signal });
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null;
        throw err;
      }
    },
    ...polled,
  });
}

export function useTemplates() {
  return useQuery({ queryKey: ["templates"], queryFn: ({ signal }) => request<TemplateList>("GET", "/api/v1/templates", { signal }), ...polled });
}

/** The install items, without their scripts (03 §4.10). */
export function useSoftwareList() {
  return useQuery({ queryKey: ["software"], queryFn: ({ signal }) => request<SoftwareList>("GET", "/api/v1/software", { signal }), ...polled });
}

/** One item with its script: only while it is shown or edited, not polled. */
export function useSoftwareItem(name: string, enabled: boolean) {
  return useQuery({
    queryKey: ["software", name],
    queryFn: ({ signal }) => request<SoftwareItemFull>("GET", `/api/v1/software/${encodeURIComponent(name)}`, { signal }),
    enabled,
  });
}

/** The agent versions and this host's failed releases: only while the upgrade box is open. */
export function useArtifacts(host: string, enabled: boolean) {
  return useQuery({
    queryKey: ["artifacts", host],
    queryFn: ({ signal }) => request<Artifacts>("GET", `/api/v1/artifacts${query({ host })}`, { signal }),
    enabled,
    ...polled,
  });
}

/** All proxies in a state (or all), page after page. */
export function useProxies(state: string) {
  return useQuery({
    queryKey: ["proxies", state],
    queryFn: async ({ signal }) => {
      const out: ProxyRow[] = [];
      let after: number | undefined;
      for (;;) {
        const page = await request<ProxyList>("GET", `/api/v1/proxies${query({ state, limit: PAGE, after })}`, { signal });
        const rows = page.proxies ?? [];
        out.push(...rows);
        if (rows.length < PAGE) return out;
        after = rows[rows.length - 1]?.id;
      }
    },
    ...polled,
  });
}

export interface EventFilter {
  level?: string;
  host?: string;
  resource?: string;
  code?: string;
  /** RFC 3339 */
  since?: string;
  /** "false": only the events not marked seen; "true": only the marked ones (03 §4.9). */
  acknowledged?: string;
}

export const EVENT_PAGE = 100;

type EventPages = { state: { status: string; data?: { pages: unknown[] } } };
const firstPageOnly = (q: EventPages) => (q.state.data?.pages.length ?? 0) <= 1;

/**
 * Events newest first (by event time); more pages on request. Polled only
 * while one page is shown: react-query refetches every loaded page of an
 * infinite query, one after another, so once older pages are open the
 * list stays as it is until reset to the newest page (EventTable).
 */
export function useEvents(filter: EventFilter, enabled = true) {
  return useInfiniteQuery({
    queryKey: ["events", filter],
    enabled,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) =>
      request<EventList>("GET", `/api/v1/events${query({ ...filter, order: "desc", limit: EVENT_PAGE, cursor: pageParam })}`, { signal }),
    getNextPageParam: (last) => last.nextCursor ?? undefined,
    refetchInterval: (q) => (firstPageOnly(q) ? pagePoll(q) : false),
    refetchOnWindowFocus: firstPageOnly,
    refetchIntervalInBackground: false,
  });
}

export function useWhoAmI() {
  return useQuery({ queryKey: ["session"], queryFn: ({ signal }) => request<WhoAmI>("GET", "/api/v1/session", { signal }), ...polled });
}

/** The login credential's state: set, last change, whether the login wants a code (no secret). */
export function useAdminCredential() {
  return useQuery({
    queryKey: ["system", "admin-credential"],
    queryFn: ({ signal }) => request<AdminCredentialState>("GET", "/api/v1/system/admin-credential", { signal }),
    ...polled,
  });
}

export function useBackupRemote() {
  return useQuery({
    queryKey: ["system", "backup-remote"],
    queryFn: ({ signal }) => request<BackupRemote | null>("GET", "/api/v1/system/backup-remote", { signal }),
    ...polled,
  });
}

/** One line of text; it changes only with the keys directory. */
export function useSSHPublicKey() {
  return useQuery({
    queryKey: ["system", "ssh-public-key"],
    queryFn: ({ signal }) => request<string>("GET", "/api/v1/system/ssh-public-key", { signal, text: true }),
    staleTime: Infinity,
  });
}

/** The states after which an action does not change (02 §6.2; Lost, 03). */
export const ACTION_END = new Set(["Succeeded", "Failed", "Rejected", "Expired", "Lost"]);

/** An action, every 3 s until it ends. */
export function useAction(id: string) {
  return useQuery({
    queryKey: ["action", id],
    queryFn: ({ signal }) => request<ActionRecord>("GET", `/api/v1/actions/${encodeURIComponent(id)}`, { signal }),
    refetchInterval: (q) => {
      if (ACTION_END.has(q.state.data?.state ?? "")) return false;
      return q.state.status === "error" ? POLL_ERROR_MS : POLL_FOLLOW_MS;
    },
    refetchIntervalInBackground: false,
  });
}
