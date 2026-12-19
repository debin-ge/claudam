// Operations on a page (11 §6, first tier): one click, the error as the
// API gives it, buttons greyed with the reason when the change would be
// refused anyway, and the answer followed to its result (11 §5 "发出操作
// 之后怎么跟到结果"): an action id to its end, a generation until the
// agent adopts it, a new state shown at once with the page refreshed.
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { ApiError } from "../api/client";
import { ACTION_END, startFollowing, useAction, useHosts, useStatusBrief, useWhoAmI } from "../api/queries";
import { useDevMode } from "../lib/dev";
import { errorLabel } from "../lib/labels";
import { cn } from "../lib/utils";
import { AlertTriangleIcon, CheckIcon, InfoIcon, Loader2Icon, XIcon } from "lucide-react";
import { Code, Phase, RawJSON, Time } from "./status";
import { Alert, AlertDescription, AlertTitle } from "./ui/alert";
import { Button } from "./ui/button";
import { Item, ItemActions, ItemContent, ItemDescription, ItemTitle } from "./ui/item";

// ---------- whether a change can be sent ----------

export interface Gate {
  disabled: boolean;
  reason?: string;
}

export interface GateOptions {
  /** The host the change goes to: greyed while that host is write-blocked. */
  host?: string | null;
  /** Taken while read-only too (POST /system/backup). */
  readOnlyOK?: boolean;
}

/**
 * Whether the control plane would take a change now (06 M9 "只读"): not
 * with a read session, not while read-only (backup excepted), not to a
 * host whose writes are stopped. From what the page already polls; the
 * control plane still decides, and its refusal shows as the error.
 */
export function useWriteGate({ host, readOnlyOK = false }: GateOptions = {}): Gate {
  const brief = useStatusBrief();
  const who = useWhoAmI();
  const hosts = useHosts(Boolean(host));
  const dev = useDevMode();
  if (who.data?.session?.scope === "read")
    return {
      disabled: true,
      reason: dev !== null ? "开发环境的会话只能看：启动开发环境时没开写（11 第 8.1 节）" : "这个会话只能看：要操作，用 operate 范围重新登录",
    };
  const readOnly = brief.data?.controller?.readOnly;
  if (readOnly && !readOnlyOK) return { disabled: true, reason: `控制面只读：${readOnly}` };
  if (host) {
    const blocked = hosts.data?.hosts?.find((h) => h.name === host)?.writeBlocked;
    if (blocked) return { disabled: true, reason: `宿主机 ${host} 现在不接受改动：${blocked}` };
  }
  return { disabled: false };
}

// ---------- running an operation ----------

/**
 * Fetches the page's queries again after a change. Not the actions (they
 * poll themselves), and not a list paged back past its first page: those
 * stay as they are until taken back to the newest (EventTable, history).
 */
export function refreshAfterChange(qc: QueryClient): Promise<void> {
  return qc.invalidateQueries({
    predicate: (q) => {
      if (q.queryKey[0] === "action") return false;
      const pages = (q.state.data as { pages?: unknown } | undefined)?.pages;
      return !(Array.isArray(pages) && pages.length > 1);
    },
  });
}

/** What an operation answered, by how it is followed. */
export type Outcome =
  | { kind: "action"; actionId: string }
  | { kind: "generation"; generation: number }
  | { kind: "done"; body?: ReactNode };

interface OpsState {
  label: string;
  pending: boolean;
  outcome?: Outcome;
  error?: unknown;
}

export interface Ops extends OpsState {
  run: (label: string, fn: () => Promise<Outcome>) => Promise<void>;
  reset: () => void;
}

/**
 * One result area: the operations of a section share it, the latest one
 * shows. A second click while one is on its way is ignored. After an
 * answer the page's queries are fetched again.
 */
export function useOps(): Ops {
  const qc = useQueryClient();
  const [state, setState] = useState<OpsState>({ label: "", pending: false });
  const busy = useRef(false);
  const run = useCallback(
    async (label: string, fn: () => Promise<Outcome>) => {
      if (busy.current) return;
      busy.current = true;
      setState({ label, pending: true });
      try {
        const outcome = await fn();
        setState({ label, pending: false, outcome });
        void refreshAfterChange(qc);
      } catch (err) {
        setState({ label, pending: false, error: err });
      } finally {
        busy.current = false;
      }
    },
    [qc],
  );
  const reset = useCallback(() => setState({ label: "", pending: false }), []);
  return { ...state, run, reset };
}

/**
 * The operations of a section. Buttons in a row (`inline`) or, by default,
 * one operation per line with what it does (11 §5 rule 13). Why they are
 * greyed is written above them, not only on hover.
 */
export function OpBar({ gate, children, className, inline = false }: { gate: Gate; children: ReactNode; className?: string; inline?: boolean }) {
  return (
    <div className={cn("space-y-2", className)}>
      {gate.disabled && (
        <p className="flex items-start gap-1.5 text-xs text-muted-foreground" data-testid="gate">
          <InfoIcon className="mt-px size-3.5 shrink-0" />
          <span>按钮灰着：{gate.reason}</span>
        </p>
      )}
      <div className={inline ? "flex flex-wrap items-center gap-2" : "flex flex-col gap-2"}>{children}</div>
    </div>
  );
}

export interface OpButtonProps {
  ops: Ops;
  gate: Gate;
  /** What it does, in Chinese: the button's name (11 §5 rule 13). */
  label: string;
  run: () => Promise<Outcome>;
  /** One line on what happens: what it interrupts, how long, can it be undone. */
  hint?: ReactNode;
  /** The word on the button when the line has a title; the label otherwise. */
  verb?: string;
  /** What it interrupts (11 §6: one click, the interruption written out). */
  warn?: string;
  variant?: "default" | "outline" | "secondary" | "danger" | "outline-danger";
  disabled?: boolean;
  /** Why it is greyed when `disabled` is set by the page. */
  title?: string;
  icon?: ReactNode;
}

/**
 * A first-tier operation: one click. With `hint` it is a line of its own:
 * the label as a title, what happens under it, the button on the right
 * (its accessible name is still the label). Without, a plain button.
 */
export function OpButton({ ops, gate, label, run, hint, verb, warn, variant = "outline", disabled, title, icon }: OpButtonProps) {
  const greyed = gate.disabled || ops.pending || !!disabled;
  const why = gate.reason ?? title;
  const button = (
    <Button
      type="button"
      size="sm"
      variant={variant}
      disabled={greyed}
      title={why}
      aria-label={hint !== undefined && verb !== undefined ? label : undefined}
      onClick={() => void ops.run(label, run)}
    >
      {icon}
      {hint !== undefined && verb !== undefined ? verb : label}
    </Button>
  );
  if (hint === undefined)
    return (
      <span className="inline-flex flex-wrap items-center gap-1.5">
        {button}
        {warn && <span className="text-xs text-warning-text">{warn}</span>}
      </span>
    );
  return (
    <OpLine title={label} hint={hint} warn={warn} why={!gate.disabled && disabled ? title : undefined}>
      {button}
    </OpLine>
  );
}

/** One operation on a line: title, what happens, and the button. */
export function OpLine({ title, hint, warn, why, children, tone }: { title: ReactNode; hint?: ReactNode; warn?: ReactNode; why?: ReactNode; children: ReactNode; tone?: "danger" }) {
  return (
    <Item variant="outline" size="sm" className={cn("bg-background", tone === "danger" && "border-danger-line/70")}>
      <ItemContent className="min-w-0">
        <ItemTitle className="line-clamp-none">{title}</ItemTitle>
        {hint !== undefined && <ItemDescription className="line-clamp-none text-[0.8125rem]">{hint}</ItemDescription>}
        {warn && <p className="text-xs text-warning-text">{warn}</p>}
        {why && <p className="text-xs text-muted-foreground">现在不能做：{why}</p>}
      </ItemContent>
      <ItemActions>{children}</ItemActions>
    </Item>
  );
}

// ---------- the answer ----------

/** An error from claudam-control as it came: message, code, its Chinese, details. */
export function OpError({ error }: { error: unknown }) {
  const dev = useDevMode();
  if (!(error instanceof ApiError))
    return (
      <Alert variant="danger" className="text-destructive">
        <XIcon />
        <AlertTitle>{error instanceof Error ? error.message : String(error)}</AlertTitle>
      </Alert>
    );
  const { hint, reason, ...rest } = error.details as { hint?: unknown; reason?: unknown; [k: string]: unknown };
  return (
    <Alert variant="danger" className="text-destructive">
      <XIcon />
      <AlertTitle className="flex flex-wrap items-baseline gap-x-1.5">
        {error.code === "Network" ? (
          <>没收到回答：不知道控制面做了没有。先看页面上的状态，再决定要不要重做</>
        ) : (
          <>
            被拒：<span className="break-all whitespace-pre-wrap">{error.message}</span>
            {errorLabel(error.code) && <span className="text-xs font-normal">{errorLabel(error.code)}</span>}
            <code className="font-mono text-xs font-normal">{error.code}</code>
          </>
        )}
      </AlertTitle>
      <AlertDescription className="space-y-1 text-xs">
        {error.status === 403 && <div>{forbidden(reason, dev !== null)}</div>}
        {error.status !== 403 && typeof reason === "string" && (
          <div>
            原因 <Code code={reason} kind="reason" />
          </div>
        )}
        {error.code === "PreconditionFailed" && (
          <div>
            别处先改过{typeof rest.generation === "number" && `（现在是第 ${rest.generation} 版）`}，这次没改：重新打开编辑框，载入最新的再改。不会自动重试（11 第 5 节第 11 条）
          </div>
        )}
        {typeof hint === "string" && <div className="whitespace-pre-wrap">{hint}</div>}
        {error.retryAfter !== null && <div>{error.retryAfter} 秒后再试</div>}
        {Object.keys(rest).length > 0 && <RawJSON label="details" value={rest} />}
      </AlertDescription>
    </Alert>
  );
}

function forbidden(reason: unknown, dev: boolean): string {
  switch (reason) {
    case "ReauthRequired":
      // The dev environment has no dialog for the code (11 §8.1).
      return dev ? "开发环境里做不了要重新验证的操作" : "这一步要在 5 分钟内输过一次性码（11 第 3.7 节）；没输，所以没做";
    case "NotOpenToSessions":
      return "这一档操作还没对会话开放（11 第 6 节）";
    case "ReadScope":
      return "这个会话只能看";
    case "DevServer":
      return "开发环境没转发";
    default:
      return "";
  }
}

/** The latest operation of a section and where it stands. */
export function OpOutcome({ ops, observed }: { ops: Ops; observed?: number | null }) {
  if (!ops.label) return null;
  return (
    <div className="mt-3 space-y-2 rounded-lg border bg-canvas p-3 text-sm" data-testid="op-outcome">
      <div className="flex items-center gap-2">
        <span className="text-xs text-muted-foreground">刚才的操作</span>
        <span className="font-medium">{ops.label}</span>
        {ops.pending && (
          <span className="inline-flex items-center gap-1 text-progress-text">
            <Loader2Icon className="size-3.5 animate-spin" />
            正在发…
          </span>
        )}
        {!ops.pending && (
          <Button type="button" variant="ghost" size="xs" className="ml-auto text-muted-foreground" onClick={ops.reset}>
            收起
          </Button>
        )}
      </div>
      {ops.error !== undefined && <OpError error={ops.error} />}
      {ops.outcome?.kind === "action" && <FollowAction key={ops.outcome.actionId} id={ops.outcome.actionId} />}
      {ops.outcome?.kind === "generation" && <FollowGeneration sent={ops.outcome.generation} observed={observed} />}
      {ops.outcome?.kind === "done" && (ops.outcome.body ?? <p className="text-success-text">已完成</p>)}
    </div>
  );
}

/** While `active`, the pages poll every 3 s. */
export function useFollowing(active: boolean) {
  useEffect(() => (active ? startFollowing() : undefined), [active]);
}

/** An action, polled until Succeeded, Failed, Rejected, Expired or Lost. */
export function FollowAction({ id }: { id: string }) {
  const qc = useQueryClient();
  const a = useAction(id);
  const state = a.data?.state ?? "";
  const ended = ACTION_END.has(state);
  useFollowing(!ended);
  useEffect(() => {
    if (ended) void refreshAfterChange(qc);
  }, [ended, qc]);
  return (
    <div className="space-y-1.5" data-testid="follow-action">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="text-muted-foreground">动作</span>
        <code className="font-mono text-xs">{id}</code>
        {a.data ? <Phase code={state} kind="state" /> : a.isError ? <span className="text-warning-text">取不到动作的状态，在重试</span> : <span>正在取…</span>}
        {state === "Pending" && <span className="text-xs text-muted-foreground">还没发给 agent</span>}
        {a.data?.reason && <Code code={a.data.reason} kind="reason" />}
      </div>
      {!ended && a.data?.expiresAt && (
        <div className="text-xs text-muted-foreground">
          到 <Time at={a.data.expiresAt} /> 还没结果就作废
        </div>
      )}
      {a.data?.result != null && <RawJSON label="结果" value={a.data.result} open={state !== "Succeeded"} />}
    </div>
  );
}

/** How long a new version is followed at 3 s before the pages go back to 10 s. */
export const FOLLOW_GENERATION_MS = 10 * 60_000;

/**
 * A new generation, until the agent's status is for it. An agent that
 * does not adopt it within 10 minutes (offline, waiting on a lock) is
 * still shown as awaited, but the pages go back to polling every 10 s.
 */
export function FollowGeneration({ sent, observed }: { sent: number; observed: number | null | undefined }) {
  const adopted = observed != null && observed >= sent;
  const [late, setLate] = useState(false);
  useEffect(() => {
    if (adopted) return;
    const t = setTimeout(() => setLate(true), FOLLOW_GENERATION_MS);
    return () => clearTimeout(t);
  }, [adopted]);
  useFollowing(!adopted && !late);
  return (
    <p
      className={cn("flex items-start gap-1.5", adopted ? "text-success-text" : late ? "text-warning-text" : "text-progress-text")}
      data-testid="follow-generation"
    >
      {adopted ? <CheckIcon className="mt-0.5 size-4 shrink-0" /> : late ? <AlertTriangleIcon className="mt-0.5 size-4 shrink-0" /> : <Loader2Icon className="mt-0.5 size-4 shrink-0 animate-spin" />}
      <span>
        {adopted ? `agent 已采纳第 ${sent} 版` : `已发出第 ${sent} 版，等 agent 采纳${observed != null ? `（现在是第 ${observed} 版）` : ""}`}
        {!adopted && late && "：10 分钟还没采纳，看宿主机连没连着、组在等什么；页面回到 10 秒刷新一次"}
      </span>
    </p>
  );
}
