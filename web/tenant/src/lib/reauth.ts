import { createContext, use } from "react";

/**
 * Resolves to true once the user has proved who they are, false when given
 * up. Within 10 minutes of the last time it does not ask, unless `again`:
 * the server wants it.
 */
export const ReauthContext = createContext<(again?: boolean) => Promise<boolean>>(() => Promise.resolve(false));

export function useReauth(): (again?: boolean) => Promise<boolean> {
  return use(ReauthContext);
}
