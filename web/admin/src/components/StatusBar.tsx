// The bar on top of every page (11 §5): where you are on the left; on the
// right writable or read-only, the last successful backup, both versions and
// the epoch. Read-only adds a banner under it with the reason and what to do.
import type { ReactNode } from "react";
import { CircleAlertIcon, DatabaseIcon, ShieldAlertIcon, WifiOffIcon } from "lucide-react";
import type { StatusBrief } from "../api/types";
import { ago, olderThanADay, utcTitle } from "../lib/time";
import { cn } from "../lib/utils";
import { Dot } from "./status";

export interface StatusBarProps {
  brief: StatusBrief | undefined;
  /** The query failed; the last answer, if any, is still shown. */
  failed: boolean;
  /** null in the dev server: the page is the working tree, not a build. */
  uiVersion: string | null;
  now?: Date;
  /** The left side: where the page is. */
  children?: ReactNode;
}

const chip = "inline-flex h-7 items-center gap-1.5 rounded-full border bg-background px-2.5 text-xs whitespace-nowrap";

export function StatusBar({ brief, failed, uiVersion, now = new Date(), children }: StatusBarProps) {
  const controller = brief?.controller;
  const readOnly = controller?.readOnly ?? null;
  const lastOk = brief?.backup?.lastOkAt ?? null;
  const mismatch = uiVersion !== null && controller?.version !== undefined && controller.version !== uiVersion;
  const oldBackup = lastOk !== null && olderThanADay(lastOk, now);

  return (
    <div role="status" className={cn("sticky top-0 z-30 border-b backdrop-blur", readOnly ? "bg-danger-soft/95" : "bg-background/95")}>
      <div className="flex h-13 items-center gap-3 px-8 text-sm">
        <div className="min-w-0 flex-1">{children}</div>
        {failed && (
          <span className={cn(chip, "border-warning-line bg-warning-soft font-medium text-warning-text")}>
            <WifiOffIcon className="size-3.5" />
            连不上控制面，显示的是上一次取到的
          </span>
        )}
        {brief !== undefined && (
          <span
            className={cn(chip, "font-medium", readOnly ? "border-danger-line bg-danger-soft text-danger-text" : "border-success-line bg-success-soft text-success-text")}
            title={readOnly ? "控制面只读：对资源的改动都会被拒绝" : "控制面接受改动"}
          >
            <Dot tone={readOnly ? "bad" : "good"} />
            {readOnly ? "只读" : "可写"}
          </span>
        )}
        <span className={cn(chip, brief !== undefined && (lastOk === null || oldBackup) && "border-warning-line bg-warning-soft")}>
          <DatabaseIcon className="size-3.5 text-muted-foreground" />
          {brief === undefined ? (
            "—"
          ) : lastOk === null ? (
            <span className="font-medium text-danger-text">还没有成功的备份</span>
          ) : (
            <span title={utcTitle(lastOk)} className={cn(oldBackup && "font-medium text-warning-text")}>
              上次备份成功 {ago(lastOk, now)}
            </span>
          )}
        </span>
        <span
          className={cn(chip, "text-muted-foreground", mismatch && "border-warning-line bg-warning-soft text-warning-text")}
          title="界面和控制面出自同一个发布包、一起换（09 第 13.7 节）；不一致多半是这一页是升级之前打开的"
        >
          界面 <code className="font-mono">{uiVersion ?? "工作区"}</code>
          <span aria-hidden>·</span>
          控制面 <code className="font-mono">{controller?.version ?? "—"}</code>
          <span aria-hidden>·</span>
          代际 <code className="font-mono">{controller?.epochLabel ?? "—"}</code>
          {mismatch && (
            <span className="inline-flex items-center gap-1 font-medium">
              <CircleAlertIcon className="size-3.5" />
              版本不一致：这一页是旧的，刷新一下；刷新后还不一致，两边要按同一个版本升级（09 第 13.7 节）
              <button type="button" className="ml-1 rounded-full border border-warning-line px-2 py-0.5 hover:bg-background" onClick={() => window.location.reload()}>
                刷新
              </button>
            </span>
          )}
        </span>
      </div>
      {readOnly && (
        <div className="flex items-start gap-2 border-t border-danger-line px-8 py-2.5 text-sm text-danger-text">
          <ShieldAlertIcon className="mt-0.5 size-4 shrink-0" />
          <div>
            <span className="font-medium">控制面只读：{readOnly}</span>
            <span className="text-foreground/80">。对资源的改动都会被拒绝，登录、退出和备份照常。处理办法见 09 第 3.1 节（接管）。</span>
          </div>
        </div>
      )}
    </div>
  );
}
