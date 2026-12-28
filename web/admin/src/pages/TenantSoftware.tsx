// A tenant's install items (11 §5 "组详情", M10-07): what its declaration
// holds of each (revision, script SHA-256), the
// progress the agent reports, the failure with the log's tail, and
// changing the list (first tier, 11 §6), only to get a tenant going whose
// install is stuck: every tenant gets all items (08 §5.24). The log's tail is a third-party
// program's output in the work VM: text only, never markup (11 §4.1).
import { useState } from "react";
import { patchTenantSoftware } from "../api/ops";
import { useSoftwareList } from "../api/queries";
import type { Condition, SoftwareItem, SoftwareProgress, TenantDetail } from "../api/types";
import { listProblem, SoftwarePicker } from "../components/SoftwarePicker";
import { OpBar, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { Code, None } from "../components/status";
import { Button } from "../components/ui/button";
import { sameList } from "../lib/software";
import { cn } from "../lib/utils";
import { PencilIcon } from "lucide-react";

/** An item as copied into spec.work.software (03 §4.6: scriptSha256 instead of script). */
interface Declared {
  name: string;
  revision: number;
  scriptSha256?: string;
  verify?: string;
  timeoutSeconds?: number;
}

export const STEP = "WorkSoftwareInstalled";

const DELETING = new Set(["PendingDeletion", "Deleting", "Deleted", "Purged"]);

/**
 * Why PATCH with software would be refused (tenants.Apply): from
 * PendingDeletion on, and before there is a spec: the items are taken
 * when the tenant is scheduled.
 */
export function softwareUnchangeable(t: TenantDetail): string | undefined {
  if (DELETING.has(t.phase ?? "")) return `${t.phase} 的组不能改`;
  if (t.spec == null) return "还没放到宿主机上，调度时自动装那时的全部安装项";
  return undefined;
}

export function declaredSoftware(t: TenantDetail): Declared[] {
  const work = (t.spec as { work?: { software?: Declared[] } } | null | undefined)?.work;
  return work?.software ?? [];
}

const progressText: Record<SoftwareProgress["state"], [string, string]> = {
  Pending: ["text-muted-foreground", "等着装"],
  Running: ["text-progress-text", "正在装"],
  Done: ["text-success-text", "装好了"],
  Failed: ["text-danger-text", "失败"],
};

function Progress({ p }: { p: SoftwareProgress | undefined }) {
  if (!p) return null;
  const [tone, zh] = progressText[p.state] ?? ["", p.state];
  const secs = p.seconds !== undefined ? `${p.state === "Running" ? "已" : "用时"} ${p.seconds} 秒` : "";
  return (
    <span className={cn("inline-flex items-baseline gap-1 font-medium", tone)} data-testid="software-progress">
      {zh} <code className="font-mono text-xs font-normal text-muted-foreground">{p.state}</code>
      {secs && <span className="font-normal">{`（${secs}）`}</span>}
    </span>
  );
}

export function TenantSoftware({ t }: { t: TenantDetail }) {
  const list = useSoftwareList();
  const items = list.data ? (list.data.items ?? []) : undefined;
  const current = new Map((items ?? []).map((i) => [i.name, i]));
  const chosen = t.software ?? [];
  const declared = declaredSoftware(t);
  const progress = new Map((t.status?.work?.software ?? []).map((p) => [p.name, p]));
  const cond = (t.status?.conditions ?? []).find((c) => c.type === STEP);
  return (
    <div className="space-y-3 text-sm">
      {t.spec == null ? (
        <None text="还没调度：调度时自动装那时的全部安装项" />
      ) : declared.length === 0 ? (
        <None text="这一组的声明里没有安装项" />
      ) : (
        <ol className="divide-y rounded-lg border" aria-label="这一组的安装项">
          {declared.map((d, i) => (
            <Row key={d.name} n={i + 1} d={d} now={current.get(d.name)} listed={list.isSuccess} p={progress.get(d.name)} />
          ))}
        </ol>
      )}
      <Failure cond={cond} generation={t.generation} />
      <EditSoftware t={t} items={items} chosen={chosen} installed={cond?.status === "True" && cond.observedGeneration === t.generation} />
    </div>
  );
}

function Row({ n, d, now, listed, p }: { n: number; d: Declared; now: SoftwareItem | undefined; listed: boolean; p: SoftwareProgress | undefined }) {
  return (
    <li className="space-y-1 px-3 py-2.5">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <span className="w-5 text-right text-xs text-muted-foreground tabular-nums">{n}.</span>
        <span className="font-mono font-medium">{d.name}</span>
        <span>声明里第 {d.revision} 版</span>
        {listed && !now && <span className="text-warning-text">安装项已删除</span>}
        {now && now.revision !== d.revision && <span className="text-muted-foreground">（安装项现在第 {now.revision} 版）</span>}
        {d.timeoutSeconds !== undefined && <span className="text-muted-foreground">时限 {d.timeoutSeconds} 秒</span>}
        <span className="ml-auto">
          <Progress p={p} />
        </span>
      </div>
      <div className="space-y-0.5 pl-8 text-xs text-muted-foreground">
        {d.verify !== undefined && (
          <div>
            核对 <code className="break-all text-foreground">{d.verify}</code>
          </div>
        )}
        {d.scriptSha256 !== undefined && (
          <div>
            脚本 SHA-256 <code className="break-all">{d.scriptSha256}</code>
          </div>
        )}
      </div>
    </li>
  );
}

/**
 * The step's latest failure, kept on the condition while the agent backs
 * off and in Failed (02 §7.2): the item, where it stopped, and the log's
 * last KiB as it came.
 */
function Failure({ cond, generation }: { cond: Condition | undefined; generation: number | null | undefined }) {
  if (!cond) return null;
  const d = (cond.details ?? {}) as { item?: unknown; revision?: unknown; stage?: unknown; exit?: unknown; seconds?: unknown; logTail?: unknown };
  const running = cond.status === "Unknown" && cond.reason === "InProgress";
  const failed = cond.status === "False" || typeof d.logTail === "string";
  if (!running && !failed) return null;
  const stale = generation != null && cond.observedGeneration !== generation;
  return (
    <div className={cn("space-y-1.5 rounded-lg border p-3", failed ? "border-danger-line bg-danger-soft/40" : "border-progress-line bg-progress-soft/40")} data-testid="software-step">
      <div className={failed ? "text-danger-text" : "text-progress-text"}>
        <Code code={STEP} kind="condition" />：<Code code={cond.reason} kind="reason" />
        {cond.message && <span className="ml-1 break-all whitespace-pre-wrap">{cond.message}</span>}
        {stale && <span className="ml-1 text-xs text-muted-foreground">（第 {cond.observedGeneration} 版的结果）</span>}
      </div>
      {failed && (typeof d.item === "string" || d.exit !== undefined || d.seconds !== undefined) && (
        <div className="text-xs text-muted-foreground">
          {typeof d.item === "string" && (
            <>
              安装项 <code className="text-foreground">{d.item}</code>
              {typeof d.revision === "number" && ` 第 ${d.revision} 版`}
            </>
          )}
          {typeof d.stage === "string" && (
            <>
              {" "}
              · 停在 <code>{d.stage}</code>
            </>
          )}
          {typeof d.exit === "number" && ` · 退出码 ${d.exit}`}
          {typeof d.seconds === "number" && ` · ${d.seconds} 秒`}
        </div>
      )}
      {typeof d.logTail === "string" && (
        <div className="space-y-1">
          <div className="text-xs text-muted-foreground">日志的最后 1 KiB（工作 VM 里安装程序的输出，原样显示）</div>
          <pre className="max-h-80 overflow-auto rounded-lg border bg-canvas p-3 font-mono text-xs whitespace-pre-wrap" data-testid="software-log-tail">
            {d.logTail}
          </pre>
        </div>
      )}
    </div>
  );
}

/** PATCH {software}; `installed`: the step is done for this generation, a change comes too late. */
function EditSoftware({ t, items, chosen, installed }: { t: TenantDetail; items: SoftwareItem[] | undefined; chosen: string[]; installed: boolean }) {
  const id = t.id ?? "";
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  const why = softwareUnchangeable(t);
  const [editing, setEditing] = useState(false);
  const [value, setValue] = useState<string[]>(chosen);
  const problem = value.length > 0 || items === undefined ? listProblem(items, value) : null;
  const unchanged = sameList(value, chosen);
  return (
    <div className="space-y-2">
      <OpBar gate={gate} inline>
        <Button
          type="button"
          size="sm"
          variant="outline"
          aria-expanded={editing}
          disabled={gate.disabled || !!why}
          title={gate.reason ?? why}
          onClick={() => {
            setValue(chosen);
            setEditing(!editing);
          }}
        >
          <PencilIcon />
          改安装项
        </Button>
        {why ? <span className="text-xs text-muted-foreground">现在不能改：{why}</span> : <span className="text-xs text-muted-foreground">只在这一组卡在装安装项时用：去掉装不上的一项，或者改好脚本之后再存一次</span>}
      </OpBar>
      {editing && !gate.disabled && !why && (
        <div className="space-y-3 rounded-lg border bg-canvas/60 p-3">
          <SoftwarePicker items={items} value={value} onChange={setValue} />
          <ul className="list-disc space-y-0.5 pl-5 text-xs">
            {installed ? (
              <li className="text-warning-text">这一组已经装完：改了不会进它的工作 VM。重装工作 VM 时又是自动装全部安装项，不用这里的列表</li>
            ) : (
              <li>下一次做这一步时按新列表装；已经装好的项不会卸掉</li>
            )}
            <li>只改这一组，别的组和以后开通的组照旧装全部安装项</li>
            <li>每一项按它现在的内容抄进声明，同样的列表再存一次也会抄</li>
          </ul>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              disabled={ops.pending || problem !== null}
              onClick={() => {
                const sent = value;
                setEditing(false);
                void ops.run("改安装项", async () => {
                  const r = await patchTenantSoftware(id, sent);
                  return { kind: "generation", generation: r.generation };
                });
              }}
            >
              {value.length === 0 ? "存为不装" : "存安装项"}
            </Button>
            <Button type="button" size="sm" variant="ghost" onClick={() => setEditing(false)}>
              取消
            </Button>
            {unchanged && <span className="text-xs text-muted-foreground">和现在的一样：存的话按各项现在的内容重新抄一遍</span>}
          </div>
        </div>
      )}
      <OpOutcome ops={ops} observed={t.status?.observedGeneration} />
    </div>
  );
}
