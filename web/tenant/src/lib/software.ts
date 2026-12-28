import type { SoftwareItem } from "../api/types";
import { withRequired } from "./requires";

/** The names to send: what was ticked and what that requires, in the order of the list, an item after the ones it requires. */
export function installOrder(items: SoftwareItem[], chosen: string[]): string[] {
  return items.reduce<string[]>((list, i) => (chosen.includes(i.name) ? withRequired(items, list, i.name) : list), []);
}
