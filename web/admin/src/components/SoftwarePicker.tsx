// Choosing a tenant's install items and their order (11 §5): the opening
// form, the tenant's own list and the reset box. The order is the install
// order (02 §4.3). A chosen name that no longer exists stays in the list,
// marked, until taken out: claudam-control refuses it (400, details.unknown).
// Ticking an item brings what it requires along, in front of it; a list
// that lacks it afterwards says so and is not sent (03 §4.10).
import type { SoftwareItem } from "../api/types";
import { ArrowDownIcon, ArrowUpIcon } from "lucide-react";
import { withRequired } from "../lib/requires";
import { checkList, lacking, size } from "../lib/software";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Checkbox } from "./ui/checkbox";
import { FieldLegend, FieldSet } from "./ui/field";

/** Why the list would be refused as it is; null when it would not. Items undefined: not fetched yet. */
export function listProblem(items: SoftwareItem[] | undefined, chosen: string[]): string | null {
  if (items === undefined) return "正在取安装项的列表";
  const byName = new Map(items.map((i) => [i.name, i]));
  const unknown = chosen.filter((n) => !byName.has(n));
  if (unknown.length > 0) return `已经没有这几项：${unknown.join("、")}。去掉它们，或者先在安装项页建回来`;
  const lack = lacking(items, chosen);
  if (lack) return `${lack.name} 要先装 ${lack.requires.join("、")}：选上，排到它前面`;
  const picked = chosen.map((n) => byName.get(n)!);
  return checkList({
    count: picked.length,
    scriptBytes: picked.reduce((a, i) => a + i.scriptBytes, 0),
    timeoutSeconds: picked.reduce((a, i) => a + i.timeoutSeconds, 0),
  });
}

export const sameList = (a: string[], b: string[]) => a.length === b.length && a.every((n, i) => n === b[i]);

export function SoftwarePicker({ items, value, onChange }: { items: SoftwareItem[] | undefined; value: string[]; onChange: (v: string[]) => void }) {
  // Until the list is here, a chosen name is not known to be deleted.
  if (items === undefined)
    return (
      <FieldSet className="gap-2 text-sm" aria-label="安装项">
        <FieldLegend variant="label" className="mb-0">
          安装项
        </FieldLegend>
        <p className="text-muted-foreground">正在取安装项的列表…</p>
      </FieldSet>
    );
  const byName = new Map(items.map((i) => [i.name, i]));
  const rest = items.filter((i) => !value.includes(i.name));
  const move = (i: number, d: -1 | 1) => {
    const next = [...value];
    [next[i], next[i + d]] = [next[i + d]!, next[i]!];
    onChange(next);
  };
  const picked = value.map((n) => byName.get(n)).filter((i) => i !== undefined);
  const problem = listProblem(items, value);
  return (
    <FieldSet className="gap-2 text-sm" aria-label="安装项">
      <FieldLegend variant="label" className="mb-0">
        安装项
        <span className="ml-1.5 font-normal text-muted-foreground">交付之前在工作 VM 里按这个次序装；勾上就加到最后，要先装的排在它前面</span>
      </FieldLegend>
      <div className="overflow-hidden rounded-lg border">
        {value.length > 0 && (
          <ol className="divide-y" aria-label="选了的安装项">
            {value.map((n, i) => {
              const it = byName.get(n);
              return (
                <li key={n} className="flex flex-wrap items-center gap-x-3 gap-y-1 bg-background px-3 py-2">
                  <span className="w-5 text-right text-xs text-muted-foreground tabular-nums">{i + 1}.</span>
                  <label className="flex items-center gap-2">
                    <Checkbox checked onCheckedChange={() => onChange(value.filter((x) => x !== n))} />
                    <span className="font-mono">{n}</span>
                  </label>
                  {it ? (
                    <span className="min-w-0 flex-1 break-words text-muted-foreground">
                      第 {it.revision} 版{it.description && ` · ${it.description}`}
                    </span>
                  ) : (
                    <span className="flex-1 text-danger-text">已经没有这一项</span>
                  )}
                  <span className="ml-auto flex gap-0.5">
                    <Button type="button" size="icon-xs" variant="ghost" aria-label={`${n} 往前`} title="往前挪：先装" disabled={i === 0} onClick={() => move(i, -1)}>
                      <ArrowUpIcon />
                    </Button>
                    <Button
                      type="button"
                      size="icon-xs"
                      variant="ghost"
                      aria-label={`${n} 往后`}
                      title="往后挪：后装"
                      disabled={i === value.length - 1}
                      onClick={() => move(i, 1)}
                    >
                      <ArrowDownIcon />
                    </Button>
                  </span>
                </li>
              );
            })}
          </ol>
        )}
        {rest.length > 0 && (
          <ul className={cn("divide-y bg-canvas/60", value.length > 0 && "border-t")} aria-label="没选的安装项">
            {rest.map((it) => (
              <li key={it.name} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2">
                <span className="w-5" />
                <label className="flex items-center gap-2">
                  <Checkbox checked={false} onCheckedChange={() => onChange(withRequired(items, value, it.name))} />
                  <span className="font-mono">{it.name}</span>
                </label>
                <span className="min-w-0 flex-1 break-words text-muted-foreground">
                  {[it.description, it.requires.length > 0 && `要先装 ${it.requires.join("、")}`].filter(Boolean).join(" · ")}
                </span>
              </li>
            ))}
          </ul>
        )}
      </div>
      <p className="text-xs text-muted-foreground" data-testid="software-sums">
        {value.length === 0
          ? "一项都不选：不装"
          : `选了 ${value.length} 项，脚本合计 ${size(picked.reduce((a, i) => a + i.scriptBytes, 0))}，时限合计 ${picked.reduce((a, i) => a + i.timeoutSeconds, 0)} 秒`}
      </p>
      {problem && <p className="text-xs text-danger-text">{problem}</p>}
    </FieldSet>
  );
}
