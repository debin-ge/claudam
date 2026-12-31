// Pieces every read-only page uses (11 §5): codes with their Chinese, the
// phase, times, the two rows of conditions, what a resource waits on, and
// the raw JSON. Text from the API is always rendered as text. Chinese comes
// first and the code of 02 after it, both shown (11 §5 rules 5 and 13).
import { useState, type ReactNode } from "react";
import { AlertTriangleIcon, CheckIcon, ChevronDownIcon, ChevronRightIcon, HourglassIcon, Loader2Icon, MinusIcon, XIcon } from "lucide-react";
import { ApiError } from "../api/client";
import type { Condition, Meta, WaitingInfo } from "../api/types";
import { conditionLabel, eventLabel, phaseLabel, reasonLabel, stateLabel } from "../lib/labels";
import { ago, localTime, utcTitle } from "../lib/time";
import { cn } from "../lib/utils";
import { Alert, AlertDescription, AlertTitle } from "./ui/alert";
import { Badge } from "./ui/badge";
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "./ui/collapsible";
import { Skeleton } from "./ui/skeleton";

type CodeKind = "phase" | "condition" | "reason" | "state" | "event";
const explain: Record<CodeKind, (code: string) => string | undefined> = {
  phase: phaseLabel,
  condition: conditionLabel,
  reason: reasonLabel,
  state: stateLabel,
  event: eventLabel,
};

/** A dash for "nothing": muted, with words for screen readers. */
export function None({ text = "没有" }: { text?: string }) {
  return <span className="text-muted-foreground">{text}</span>;
}

/**
 * A code of 02: its Chinese, then the code itself in grey monospace. A code
 * the table lacks shows alone, as it is.
 */
export function Code({ code, kind, className }: { code: string | null | undefined; kind: CodeKind; className?: string }) {
  if (code === null || code === undefined || code === "") return <span className="text-muted-foreground">—</span>;
  const zh = explain[kind](code);
  if (zh === undefined)
    return (
      <span className={className}>
        <code className="font-mono text-[0.92em]">{code}</code>
      </span>
    );
  return (
    <span className={cn("inline-flex flex-wrap items-baseline gap-x-1.5", className)}>
      <span>{zh}</span>
      <code className="font-mono text-xs text-muted-foreground">{code}</code>
    </span>
  );
}

export type Tone = "good" | "progress" | "warn" | "bad" | "muted";

/** Text colour of a tone (conditions, inline notes). */
export const toneText: Record<Tone, string> = {
  good: "text-success-text",
  progress: "text-progress-text",
  warn: "text-warning-text",
  bad: "text-danger-text",
  muted: "text-muted-foreground",
};

const toneBadge: Record<Tone, "success" | "progress" | "warning" | "danger" | "neutral"> = {
  good: "success",
  progress: "progress",
  warn: "warning",
  bad: "danger",
  muted: "neutral",
};

const toneDot: Record<Tone, string> = {
  good: "bg-success",
  progress: "bg-progress",
  warn: "bg-warning",
  bad: "bg-destructive",
  muted: "bg-neutral",
};

const phaseTone: Record<string, Tone> = {
  Ready: "good",
  Confirmed: "good",
  Online: "good",
  Active: "good",
  Pass: "good",
  Free: "good",
  Succeeded: "good",
  Degraded: "warn",
  Maintenance: "warn",
  Paused: "warn",
  Stale: "warn",
  Suspect: "warn",
  PendingConfirm: "warn",
  Inconclusive: "warn",
  Pending: "progress",
  Provisioning: "progress",
  Updating: "progress",
  Requested: "progress",
  Scheduled: "progress",
  Declared: "progress",
  Converging: "progress",
  ProxySwapping: "progress",
  PendingDeletion: "progress",
  Deleting: "progress",
  Enrolling: "progress",
  Downloading: "progress",
  Building: "progress",
  Installing: "progress",
  Sealing: "progress",
  Armed: "progress",
  Accepted: "progress",
  Running: "progress",
  Blocked: "bad",
  Failed: "bad",
  Unschedulable: "bad",
  EnrollFailed: "bad",
  Offline: "bad",
  Bad: "bad",
  Duplicate: "bad",
  Drifted: "bad",
  Reverted: "bad",
  Unreachable: "bad",
  HostKeyMismatch: "bad",
  Rejected: "bad",
  Expired: "bad",
  Lost: "bad",
};

export function toneOf(code: string | null | undefined): Tone {
  return (code && phaseTone[code]) || "muted";
}

/** A coloured dot for a tone, for places too narrow for a badge. */
export function Dot({ tone, className }: { tone: Tone; className?: string }) {
  return <span aria-hidden className={cn("inline-block size-2 shrink-0 rounded-full", toneDot[tone], className)} />;
}

/**
 * A phase or state: a badge in its tone with the Chinese in it, the code
 * after it in grey. A code without Chinese is the badge's text itself.
 */
export function Phase({ code, kind = "phase", tone }: { code: string | null | undefined; kind?: "phase" | "state"; tone?: Tone }) {
  if (code === null || code === undefined || code === "") return <span className="text-muted-foreground">—</span>;
  const zh = explain[kind](code);
  const t = tone ?? toneOf(code);
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <Badge variant={toneBadge[t]} data-tone={t}>
        <Dot tone={t} className="size-1.5" />
        {zh ?? <code className="font-mono">{code}</code>}
      </Badge>
      {zh !== undefined && <code className="font-mono text-xs text-muted-foreground">{code}</code>}
    </span>
  );
}

/** Local time, UTC on hover (11 §5 rule 6). */
export function Time({ at, relative = false }: { at: string | null | undefined; relative?: boolean }) {
  if (!at) return <span className="text-muted-foreground">—</span>;
  return (
    <time dateTime={at} title={utcTitle(at)} className="whitespace-nowrap tabular-nums">
      {localTime(at)}
      {relative && <span className="ml-1 text-muted-foreground">（{ago(at)}）</span>}
    </time>
  );
}

/** Any JSON as text, folded (spec, status, details). */
export function RawJSON({ label, value, open = false }: { label: string; value: unknown; open?: boolean }) {
  return (
    <Collapsible defaultOpen={open} className="text-sm">
      <CollapsibleTrigger className="group/raw inline-flex items-center gap-1 rounded-sm text-muted-foreground outline-none select-none hover:text-foreground focus-visible:ring-3 focus-visible:ring-ring/50">
        <ChevronRightIcon className="size-3.5 transition-transform group-data-[panel-open]/raw:rotate-90" />
        {label}
      </CollapsibleTrigger>
      <CollapsibleContent>
        <pre className="mt-1.5 max-h-[32rem] overflow-auto rounded-lg border bg-canvas p-3 font-mono text-xs leading-relaxed">
          {JSON.stringify(value ?? null, null, 2)}
        </pre>
      </CollapsibleContent>
    </Collapsible>
  );
}

/** More of something, folded: a line to open it, the content under it. */
export function Fold({ label, children, open = false, className }: { label: ReactNode; children: ReactNode; open?: boolean; className?: string }) {
  return (
    <Collapsible defaultOpen={open} className={cn("text-sm", className)}>
      <CollapsibleTrigger className="group/fold inline-flex items-center gap-1 rounded-sm text-muted-foreground outline-none select-none hover:text-foreground focus-visible:ring-3 focus-visible:ring-ring/50">
        <ChevronRightIcon className="size-3.5 transition-transform group-data-[panel-open]/fold:rotate-90" />
        {label}
      </CollapsibleTrigger>
      <CollapsibleContent className="mt-2 space-y-3">{children}</CollapsibleContent>
    </Collapsible>
  );
}

/**
 * A titled part of a page: a card that is a <section> with an <h2>.
 * `description` is a line under the title saying what the part is for.
 */
export function Section({
  title,
  children,
  className,
  aside,
  description,
  actions,
}: {
  title: ReactNode;
  children: ReactNode;
  className?: string;
  /** Next to the title: counts, notes. */
  aside?: ReactNode;
  description?: ReactNode;
  /** On the right of the header: buttons for the whole part. */
  actions?: ReactNode;
}) {
  return (
    <Card render={<section />} className={cn("gap-4", className)}>
      <CardHeader>
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
          <CardTitle render={<h2 />} className="text-[0.95rem] font-semibold">
            {title}
          </CardTitle>
          {aside && <div className="text-sm text-muted-foreground">{aside}</div>}
        </div>
        {description && <CardDescription>{description}</CardDescription>}
        {actions && <CardAction className="flex items-center gap-2">{actions}</CardAction>}
      </CardHeader>
      <CardContent>{children}</CardContent>
    </Card>
  );
}

/** The title of a page, a line saying what it is, and its main buttons. */
export function PageHeader({ title, description, actions, children }: { title: ReactNode; description?: ReactNode; actions?: ReactNode; children?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-start gap-x-6 gap-y-3">
      <div className="min-w-0 space-y-1">
        <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
        {description && <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted-foreground">{description}</div>}
        {children}
      </div>
      {actions && <div className="ml-auto flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  );
}

/** Label and value pairs. */
export function Fields({ rows }: { rows: [ReactNode, ReactNode][] }) {
  return (
    <dl className="grid grid-cols-[max-content_1fr] items-baseline gap-x-6 gap-y-2.5 text-sm">
      {rows.map(([k, v], i) => (
        <div key={i} className="contents">
          <dt className="text-muted-foreground">{k}</dt>
          <dd className="min-w-0 break-words">{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function errorText(err: unknown): string {
  if (err instanceof ApiError) return err.code === "Network" ? err.message : `${err.message}（${err.code}）`;
  return err instanceof Error ? err.message : String(err);
}

/**
 * Loading and error around a query. With data from an earlier answer the
 * page still shows it, with a note that it is the last one fetched.
 */
export function Loaded<T>({ q, children }: { q: { data: T | undefined; error: unknown; isError: boolean }; children: (data: T) => ReactNode }) {
  if (q.data === undefined) {
    if (q.isError)
      return (
        <Alert variant="danger">
          <XIcon />
          <AlertTitle>取不到</AlertTitle>
          <AlertDescription>{errorText(q.error)}</AlertDescription>
        </Alert>
      );
    return (
      <div className="space-y-2" aria-busy="true">
        <p className="text-sm text-muted-foreground">正在取…</p>
        <Skeleton className="h-4 w-2/3" />
        <Skeleton className="h-4 w-1/2" />
      </div>
    );
  }
  return (
    <>
      {q.isError && (
        <Alert variant="warning" className="mb-3">
          <AlertTriangleIcon />
          <AlertTitle>这次没取到（{errorText(q.error)}）</AlertTitle>
          <AlertDescription>显示的是上一次取到的</AlertDescription>
        </Alert>
      )}
      {children(q.data)}
    </>
  );
}

// ---------- conditions ----------

type ConditionKind = "Tenant" | "HostConfig" | "Template" | "AccessPoint";

export interface ConditionsProps {
  meta: Meta | undefined;
  kind: ConditionKind;
  conditions: Condition[] | undefined;
  /** The version the control plane declared. */
  generation: number | null | undefined;
  /** status.observedGeneration: the version the agent's status is for. */
  observed: number | null | undefined;
}

/**
 * The step is being worked on. The agent reports a step it is on as False
 * with reason InProgress (02 §7.2 lists InProgress among the reasons for
 * False; 02 §7 also allows Unknown): in progress, not failed (11 §5 rule 3).
 */
export function conditionRunning(c: Pick<Condition, "status" | "reason"> | undefined): boolean {
  return c !== undefined && c.status !== "True" && c.reason === "InProgress";
}

function conditionTone(c: Condition, current: boolean): Tone {
  if (!current) return "muted";
  if (c.status === "True") return "good";
  if (conditionRunning(c)) return "progress";
  if (c.status === "False") return c.class === "Health" ? "warn" : "bad";
  return "muted";
}

const iconFrame: Record<Tone, string> = {
  good: "border-success-line bg-success-soft text-success",
  progress: "border-progress-line bg-progress-soft text-progress",
  warn: "border-warning-line bg-warning-soft text-warning-text",
  bad: "border-danger-line bg-danger-soft text-destructive",
  muted: "border-dashed border-ring bg-background text-neutral",
};

function ConditionIcon({ status, tone, inProgress, running }: { status: string | undefined; tone: Tone; inProgress: boolean; running: boolean }) {
  // A step being worked on never shows a cross, also when its result is for
  // an older version (muted): a spinner when current, an hourglass otherwise.
  const Icon = status === "True" ? CheckIcon : inProgress ? Loader2Icon : running ? HourglassIcon : status === "False" ? XIcon : status === undefined ? MinusIcon : HourglassIcon;
  return (
    <span aria-hidden className={cn("grid size-5 shrink-0 place-items-center rounded-full border", iconFrame[tone])}>
      <Icon className={cn("size-3", inProgress && "animate-spin")} strokeWidth={3} />
    </span>
  );
}

/**
 * The step conditions and the health conditions in two columns (11 §5
 * rule 1), types, classes and order from meta. A condition counts as current
 * only when both the status and the condition are for the declared version
 * (CLAUDE.md "observedGeneration"); while the agent has not adopted it the
 * columns say so and nothing shows as done (rule 2).
 */
export function Conditions({ meta, kind, conditions, generation, observed }: ConditionsProps) {
  const [open, setOpen] = useState<string | null>(null);
  const table = meta?.resources?.[kind]?.conditions ?? [];
  const byType = new Map((conditions ?? []).map((c) => [c.type ?? "", c]));
  const known = new Set(table.map((t) => t.type ?? ""));
  const stale = generation != null && (observed == null || observed < generation);
  // The agent reports a version the control plane has not declared: its
  // record is older than the agent's (e.g. restored from an older backup).
  const ahead = generation != null && observed != null && observed > generation;

  const column = (cls: "Step" | "Health") => {
    const listed = table.filter((t) => t.class === cls).map((t) => byType.get(t.type ?? "") ?? { type: t.type, class: cls });
    // A condition meta does not list (a newer agent): shown as it is, at the end.
    const extra = (conditions ?? []).filter((c) => c.class === cls && !known.has(c.type ?? ""));
    return [...listed, ...extra];
  };

  return (
    <div className="space-y-3 text-sm">
      {stale && (
        <Alert variant="progress" data-testid="not-adopted">
          <Loader2Icon className="animate-spin" />
          <AlertTitle>等 agent 采纳第 {generation} 版</AlertTitle>
          {observed != null && <AlertDescription>下面是第 {observed} 版的结果，不是现状</AlertDescription>}
        </Alert>
      )}
      {ahead && (
        <Alert variant="warning" data-testid="ahead">
          <AlertTriangleIcon />
          <AlertTitle>
            agent 报的是第 {observed} 版，控制面这边只到第 {generation} 版
          </AlertTitle>
          <AlertDescription>两边对不上，下面不当现状</AlertDescription>
        </Alert>
      )}
      <div className="grid gap-x-8 gap-y-4 md:grid-cols-2">
        {(["Step", "Health"] as const).map((cls) => {
          const items = column(cls);
          if (items.length === 0) return null;
          const counted = items.filter((c) => "status" in c && c.status !== undefined);
          const done = counted.filter((c) => !stale && (c as Condition).observedGeneration === generation && (c as Condition).status === "True").length;
          return (
            <div key={cls} className="min-w-0">
              <div className="mb-1.5 flex items-center gap-2 font-medium">
                {cls === "Step" ? "开通步骤" : "健康检查"}
                <span className="text-xs font-normal text-muted-foreground tabular-nums">
                  {done} / {items.length} 通过
                </span>
              </div>
              <ul className="-mx-2" aria-label={cls === "Step" ? "步骤条件" : "健康条件"}>
                {items.map((c) => {
                  const type = c.type ?? "";
                  const has = "status" in c && c.status !== undefined;
                  const cond = c as Condition;
                  const current = has && !stale && cond.observedGeneration === generation;
                  const tone = has ? conditionTone(cond, current) : "muted";
                  const reason = has && c.status !== "True" ? cond.reason : undefined;
                  const zh = conditionLabel(type);
                  const isOpen = open === type;
                  return (
                    <li key={type}>
                      <button
                        type="button"
                        aria-expanded={isOpen}
                        onClick={() => setOpen(isOpen ? null : type)}
                        className={cn(
                          "flex min-h-9 w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left outline-none hover:bg-muted focus-visible:ring-3 focus-visible:ring-ring/50",
                          toneText[tone],
                          isOpen && "bg-muted",
                        )}
                        title={zh}
                      >
                        <ConditionIcon status={has ? cond.status : undefined} tone={tone} inProgress={tone === "progress"} running={has && conditionRunning(cond)} />
                        <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-1.5">
                          {zh && <span className="text-foreground">{zh}</span>}
                          <code className={cn("font-mono text-xs", zh ? "text-muted-foreground" : "text-foreground")}>{type}</code>
                          {!has && <span className="text-xs text-muted-foreground">还没报</span>}
                          {reason && reason !== "NotEvaluated" && <code className="font-mono text-xs">{reason}</code>}
                        </span>
                        {has && cond.lastTransitionTime && (
                          <span className="shrink-0 text-xs text-muted-foreground tabular-nums">{localTime(cond.lastTransitionTime)}</span>
                        )}
                        <ChevronDownIcon className={cn("size-3.5 shrink-0 text-muted-foreground transition-transform", isOpen && "rotate-180")} />
                      </button>
                      {isOpen && <ConditionDetail c={cond} generation={generation} />}
                    </li>
                  );
                })}
              </ul>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function ConditionDetail({ c, generation }: { c: Condition; generation: number | null | undefined }) {
  if (c.status === undefined)
    return (
      <div className="my-1 ml-9 rounded-lg border bg-background p-3 text-sm">
        <Code code={c.type} kind="condition" />：agent 还没报这一条
      </div>
    );
  return (
    <div className="my-1 ml-9 space-y-3 rounded-lg border bg-background p-3">
      <Fields
        rows={[
          ["条件", <Code code={c.type} kind="condition" />],
          ["结果", <code className="font-mono">{c.status}</code>],
          ["原因", <Code code={c.reason} kind="reason" />],
          ["说明", c.message ? <span className="whitespace-pre-wrap">{c.message}</span> : <None />],
          [
            "针对",
            <span>
              第 {c.observedGeneration ?? "?"} 版
              {generation != null && c.observedGeneration !== generation && <span className="ml-1 text-progress-text">（现在是第 {generation} 版）</span>}
            </span>,
          ],
          ["变化于", <Time at={c.lastTransitionTime} relative />],
        ]}
      />
      {c.details && Object.keys(c.details).length > 0 && <RawJSON label="details" value={c.details} open />}
    </div>
  );
}

/**
 * What the resource waits on: in progress, not a failure (11 §5 rule 3).
 * Only overdue (another's task or lock for 5 minutes) needs attention.
 */
export function Waiting({ waiting }: { waiting: WaitingInfo | null | undefined }) {
  if (!waiting) return <None />;
  return (
    <Alert variant={waiting.overdue ? "warning" : "progress"} data-testid="waiting">
      {waiting.overdue ? <AlertTriangleIcon /> : <Loader2Icon className="animate-spin" />}
      <AlertTitle className="whitespace-pre-wrap">在等：{waiting.message || "VM 带锁或有活动任务"}</AlertTitle>
      <AlertDescription className="space-y-1 text-xs">
        <div>
          {waiting.step && (
            <>
              步骤 <Code code={waiting.step} kind="condition" /> ·{" "}
            </>
          )}
          {waiting.vmid !== undefined && <>VM {waiting.vmid} · </>}
          {waiting.lock && (
            <>
              锁 <code className="font-mono">{waiting.lock}</code> ·{" "}
            </>
          )}
          {waiting.foreign ? "别人的任务" : "agent 自己的任务"} · 从 <Time at={waiting.since} relative /> 起
        </div>
        {(waiting.tasks ?? []).length > 0 && (
          <ul>
            {(waiting.tasks ?? []).map((t, i) => (
              <li key={i}>
                <code className="font-mono">{t.type}</code> · {t.user} · <Time at={t.since} />
                {t.own && " · agent 自己的"}
              </li>
            ))}
          </ul>
        )}
        {waiting.overdue && <div className="font-medium text-warning-text">等别人的任务超过 5 分钟，需要关注（09 第 6 节：开着的控制台要关掉）</div>}
      </AlertDescription>
    </Alert>
  );
}
