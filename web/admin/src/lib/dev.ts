// The dev environment (11 §8.1): the dev server adds the session token to
// every /api/ request, so the page has no token, no login page and no log
// out. When the session ends the page says to restart `make web-dev`.
import { createContext, useContext, useSyncExternalStore, type ComponentType } from "react";

/**
 * The dev server's setup, null outside it. main.tsx builds it behind
 * __CC_DEV__, so a production build carries no banner (check-dist.mjs).
 */
export interface DevSetup {
  mode: "read" | "write";
  Banner: ComponentType<{ mode: "read" | "write"; expired: boolean }>;
}

let expired = false;
const listeners = new Set<() => void>();

/** Called on a 401 in dev mode. */
export function markDevSessionExpired(): void {
  if (expired) return;
  expired = true;
  listeners.forEach((l) => l());
}

/** For tests: a fresh page. */
export function resetDevSessionExpired(): void {
  expired = false;
}

export function useDevSessionExpired(): boolean {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => expired,
  );
}

/** "read" or "write" in the dev server, null outside it (App provides it). */
export const DevModeContext = createContext<"read" | "write" | null>(null);

export function useDevMode(): "read" | "write" | null {
  return useContext(DevModeContext);
}
