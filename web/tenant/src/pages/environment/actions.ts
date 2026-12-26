import type { Result } from "../../components/dialogs";
import type { ServiceSetting } from "../../api/types";

/** For later (08 §1.20): the API refuses these for now. */
export interface ManageActions {
  start: () => Promise<Result>;
  stop: () => Promise<Result>;
  reset: (software: string[]) => Promise<Result>;
  putServices: (services: ServiceSetting[]) => Promise<Result>;
}

/** What the user can do to an environment (12 §7); each answers null or what went wrong. */
export interface EnvironmentActions {
  /** The private key the platform made; shown once asked for, never kept. */
  readKey: () => Promise<{ key: string } | { error: string }>;
  deleteKeyCopy: () => Promise<Result>;
  generateKey: () => Promise<Result>;
  setPublicKey: (key: string) => Promise<Result>;
  revokeKey: () => Promise<Result>;
  manage?: ManageActions;
}
