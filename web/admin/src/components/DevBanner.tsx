// The dev environment's banner (11 §8.1): it is the real control plane.
import { TriangleAlertIcon } from "lucide-react";
import { cn } from "../lib/utils";

export function DevBanner({ mode, expired }: { mode: "read" | "write"; expired: boolean }) {
  return (
    <div
      role="alert"
      className={cn(
        "flex items-center gap-2 px-4 py-2 text-sm font-medium",
        mode === "write" ? "bg-destructive text-white" : "border-b border-warning-line bg-warning-soft text-warning-text",
      )}
    >
      <TriangleAlertIcon className="size-4 shrink-0" />
      开发环境 · 连的是真的控制面 · {mode === "write" ? "可写：按钮会真的改动在用的组" : "只读"}
      {expired && <span className="ml-3">会话失效：重新运行 make web-dev</span>}
    </div>
  );
}
