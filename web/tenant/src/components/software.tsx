import type { SoftwareItem } from "../api/types";

/** What every environment comes with, in install order (12 §6): only to read. */
export function SoftwareList({ items }: { items: SoftwareItem[] }) {
  return (
    <ul className="divide-y rounded-lg border">
      {items.map((s) => (
        <li key={s.name} className="px-3 py-2.5 text-sm">
          <span className="font-medium">{s.name}</span>
          {s.description && <span className="mt-0.5 block text-xs text-muted-foreground">{s.description}</span>}
        </li>
      ))}
    </ul>
  );
}
