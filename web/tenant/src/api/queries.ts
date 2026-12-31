// What the pages read. Everything of a user is kept under the user's ID, so
// that another login in the same browser never shows it.
import { QueryClient, useQuery, type UseQueryResult } from "@tanstack/react-query";
import { ApiError, get } from "./client";
import type { Activity, Announcement, ApiKey, Environment, Order, Me, Meridian, Options, PendingGoogle, Session, SoftwareItem, Subscriptions } from "./types";

export function newQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 10_000,
        // A refusal stays one; no answer or a fault may pass.
        retry: (times, err) => times < 2 && (!(err instanceof ApiError) || err.status === 0 || err.status >= 500),
      },
    },
  });
}

export const keys = {
  options: ["options"] as const,
  me: ["me"] as const,
  pendingGoogle: ["pending-google"] as const,
  of: (user: string) => ["of", user] as const,
  overview: (user: string) => ["of", user, "overview"] as const,
  sessions: (user: string) => ["of", user, "sessions"] as const,
  activity: (user: string) => ["of", user, "activity"] as const,
  announcements: (user: string) => ["of", user, "announcements"] as const,
  software: (user: string) => ["of", user, "software"] as const,
  subscriptions: (user: string, env: string) => ["of", user, "subscriptions", env] as const,
  apiKeys: (user: string, env: string) => ["of", user, "api-keys", env] as const,
};

export function useOptions(): UseQueryResult<Options> {
  return useQuery({ queryKey: keys.options, queryFn: () => get<Options>("/options") });
}

/** null: nobody is logged in. */
export function useMe(): UseQueryResult<Me | null> {
  return useQuery({
    queryKey: keys.me,
    queryFn: async () => {
      try {
        return await get<Me>("/me", { login: true });
      } catch (err) {
        if (err instanceof ApiError && err.status === 401) return null;
        throw err;
      }
    },
  });
}

/** The step that is left after Google; null: nothing is pending any more. */
export function usePendingGoogle(on: boolean): UseQueryResult<PendingGoogle | null> {
  return useQuery({
    queryKey: keys.pendingGoogle,
    enabled: on,
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    queryFn: async () => {
      try {
        return await get<PendingGoogle>("/google/pending", { login: true });
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null;
        throw err;
      }
    },
  });
}

export interface Overview {
  /** The oldest first. */
  environments: Environment[];
}

const list = async <T>(path: string) => (await get<{ items: T[] }>(path)).items;

/** Something is about to change on its own. */
function moving({ state, access, term }: Environment): boolean {
  if (term?.state === "Restoring") return true;
  if (state === "Ready") return access.state === "Preparing";
  return state !== "Problem" && state !== "Closing";
}

export function useOrders(user: string, before = "") {
  return useQuery({
    queryKey: ["of", user, "orders", before],
    queryFn: () => get<{ items: Order[]; nextBefore: string }>("/orders" + (before ? "?before=" + encodeURIComponent(before) : "")),
    staleTime: 0,
    refetchInterval: ({ state }) => (state.data?.items.some(outstanding) ? 10000 : false),
  });
}
export const outstanding = (o: Order) => o.state !== "Closed" && o.progress !== "Delivered";
export function useOverview(user: string): UseQueryResult<Overview> {
  return useQuery({
    queryKey: keys.overview(user),
    queryFn: async (): Promise<Overview> => {
      return { environments: await list<Environment>("/environments") };
    },
    refetchOnWindowFocus: "always",
    refetchInterval: ({ state }) => (state.data?.environments.some(moving) ? 5_000 : 60_000),
  });
}

export const useSessions = (user: string) =>
  useQuery({ queryKey: keys.sessions(user), queryFn: () => list<Session>("/sessions"), refetchOnWindowFocus: "always" });
export const useActivity = (user: string) => useQuery({ queryKey: keys.activity(user), queryFn: () => list<Activity>("/activity"), staleTime: 0 });
export const useAnnouncements = (user: string) =>
  useQuery({ queryKey: keys.announcements(user), queryFn: () => list<Announcement>("/announcements"), staleTime: 60_000 });
export const useSoftware = (user: string) => useQuery({ queryKey: keys.software(user), queryFn: () => list<SoftwareItem>("/software"), staleTime: 60_000 });

/** While the entrance opens, often; else once a minute, and only while the page is seen (12 §8.1). */
const whileOpening = (state: Meridian["state"] | undefined) => (state === "Preparing" ? 5_000 : 60_000);

export interface CurrentSubscriptions {
  entrance: Meridian["state"];
  /** null: the Meridian did not answer, or nothing leads to it. */
  subscriptions: Subscriptions | null;
}

export function useSubscriptions(user: string, env: string): UseQueryResult<CurrentSubscriptions> {
  return useQuery({
    queryKey: keys.subscriptions(user, env),
    queryFn: async (): Promise<CurrentSubscriptions> => {
      const path = `/environments/${env}`;
      const { state: entrance } = await get<Meridian>(`${path}/meridian`);
      if (entrance === "NotSet" || entrance === "Closed") return { entrance, subscriptions: null };
      try {
        return { entrance, subscriptions: await get<Subscriptions>(`${path}/subscriptions`) };
      } catch (err) {
        if (err instanceof ApiError && err.reason === "MeridianUnavailable") return { entrance, subscriptions: null };
        throw err;
      }
    },
    staleTime: 0,
    refetchInterval: ({ state }) => whileOpening(state.data?.entrance),
  });
}

export interface KeysOfMeridian {
  meridian: Meridian;
  /** The newest first; without their values. */
  apiKeys: ApiKey[];
}

export function useApiKeys(user: string, env: string): UseQueryResult<KeysOfMeridian> {
  return useQuery({
    queryKey: keys.apiKeys(user, env),
    queryFn: async (): Promise<KeysOfMeridian> => {
      const path = `/environments/${env}`;
      const [meridian, apiKeys] = await Promise.all([get<Meridian>(`${path}/meridian`), list<ApiKey>(`${path}/api-keys`)]);
      return { meridian, apiKeys };
    },
    staleTime: 0,
    refetchInterval: ({ state }) => whileOpening(state.data?.meridian.state),
  });
}
