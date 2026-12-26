import type { Options } from "../api/types";

/** Somebody can make an account now, if only a listed test account. */
export function canRegister(o: Options): boolean {
  return (o.registrationOpen || o.pilotEnabled) && (o.emailEnabled || o.googleEnabled);
}
