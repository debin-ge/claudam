import { useEffect, useRef, useState } from "react";
import { CheckIcon, CopyIcon } from "lucide-react";
import { Button } from "./ui/button";

type State = "idle" | "copied" | "failed";

/** Copies a text and says so for two seconds. */
export function CopyButton({ text, what, iconOnly = false, variant = "outline", size = "sm" }: { text: string; what: string; iconOnly?: boolean; variant?: "outline" | "ghost"; size?: "sm" | "default" }) {
  const [state, setState] = useState<State>("idle");
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);

  async function copy() {
    let next: State = "copied";
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      next = "failed";
    }
    setState(next);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setState("idle"), 2000);
  }

  const said = state === "copied" ? "已复制" : state === "failed" ? "复制不了，请手动选" : "复制";
  return (
    <Button type="button" size={iconOnly && state !== "failed" ? "icon-sm" : size} variant={variant} aria-label={`${said}：${what}`} title={said} onClick={() => void copy()}>
      {state === "copied" ? <CheckIcon className="text-success" /> : <CopyIcon />}
      {(!iconOnly || state === "failed") && said}
    </Button>
  );
}

/** One command, whole, with its copy button. */
export function Command({ text, what }: { text: string; what: string }) {
  return (
    <div className="flex items-start gap-2 rounded-lg border bg-muted/50 py-1.5 pr-1.5 pl-3">
      <code className="min-w-0 flex-1 py-1.5 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere">{text}</code>
      <CopyButton iconOnly variant="ghost" text={text} what={what} />
    </div>
  );
}
