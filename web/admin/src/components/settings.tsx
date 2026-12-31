// What the forms for the accounts at other services share (11 §5): Google
// and mail on the system page, Stripe on the products page.
import { useState, type ReactNode } from "react";
import { CheckIcon, CopyIcon } from "lucide-react";
import { ApiError } from "../api/client";
import type { Gate, Ops } from "./ops";
import { Button } from "./ui/button";

export function EditButton({ label, ops, gate, children }: { label: string; ops: Ops; gate: Gate; children: (close: () => void) => ReactNode }) {
  const [open, setOpen] = useState(false);
  const [wasGreyed, setWasGreyed] = useState(gate.disabled);
  if (gate.disabled !== wasGreyed) {
    setWasGreyed(gate.disabled);
    if (gate.disabled) setOpen(false);
  }
  return (
    <>
      <Button type="button" size="sm" variant="outline" aria-expanded={open} disabled={gate.disabled || ops.pending} title={gate.reason} onClick={() => setOpen(true)}>
        {label}…
      </Button>
      {open && !gate.disabled && children(() => setOpen(false))}
    </>
  );
}

/** The field a refusal names. */
export const refusedField = (err: unknown): string | null => (err instanceof ApiError && typeof err.details.field === "string" ? err.details.field : null);

export function Hint({ children, bad }: { children?: ReactNode; bad?: string | null }) {
  return (
    <div className="flex flex-wrap gap-x-3">
      {children && <span>{children}</span>}
      {bad && <span className="text-danger-text">{bad}</span>}
    </div>
  );
}

/** The callback address to register elsewhere. */
export function CopyAddress({ uri, hint }: { uri: string; hint: string }) {
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(uri);
      setCopied("ok");
    } catch {
      setCopied("failed");
    }
  };
  return (
    <span className="space-y-1">
      <span className="flex flex-wrap items-center gap-2">
        <code className="font-mono text-xs break-all">{uri}</code>
        <Button type="button" size="xs" variant="outline" aria-label="复制回调地址" onClick={() => void copy()}>
          {copied === "ok" ? <CheckIcon /> : <CopyIcon />}
          复制
        </Button>
        {copied === "failed" && <span className="text-xs text-danger-text">浏览器不让复制，请手动选中</span>}
      </span>
      <span className="block text-xs text-muted-foreground">{hint}</span>
    </span>
  );
}
