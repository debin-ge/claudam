// Install items that need others in front of them (03 §4.10). The same
// file in both web apps (make tenant-same).

/**
 * The list with name at its end and what name requires in front of it, as
 * far as it is not in the list yet. The same list when name is in it, or
 * when there is no such item.
 */
export function withRequired(items: { name: string; requires: string[] }[], list: string[], name: string): string[] {
  const out = [...list];
  const add = (n: string, above: string[]) => {
    const item = items.find((i) => i.name === n);
    if (!item || out.includes(n) || above.includes(n)) return;
    for (const r of item.requires) add(r, [...above, n]);
    out.push(n);
  };
  add(name, []);
  return out;
}
