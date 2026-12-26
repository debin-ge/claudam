import { createContext, use } from "react";
import type { Me, Options } from "../api/types";

export interface User {
  me: Me;
  options: Options;
  logout: () => void;
  /** Why logging out did not work. */
  logoutError: string | null;
}

export const UserContext = createContext<User | null>(null);

/** Who is logged in; only inside SignedIn. */
export function useUser(): User {
  const user = use(UserContext);
  if (user === null) throw new Error("useUser outside SignedIn");
  return user;
}
