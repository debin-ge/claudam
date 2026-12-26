// The confirm box of the second tier (11 §6 "界面上的确认"): the name is
// typed by hand, the consequences are written out, the input is never
// prefilled, and nothing is sent until the typed name matches — also for
// routes whose API asks for no confirm. Since M9-10 it is a dialog over the
// page (shadcn/ui's AlertDialog on Base UI).
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { TriangleAlertIcon } from "lucide-react";
import { cn } from "../lib/utils";
import { Alert, AlertDescription } from "./ui/alert";
import { AlertDialog, AlertDialogContent } from "./ui/alert-dialog";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { OpLine, type Gate, type Ops, type Outcome } from "./ops";

export interface ConfirmBoxProps {
  /** What the box does, as on its send button. */
  label: string;
  /** The box's title when it is not the send button's word ("修改备份上传" over "保存"). */
  heading?: string;
  /** What has to be typed: the tenant id, the host name, the template name. */
  name: string;
  /** What the name is called: "组编号", "宿主机名", "模板名". */
  what: string;
  /** What happens, written out. */
  consequences: ReactNode;
  /** More fields of the request (template, grace, count…). */
  children?: ReactNode;
  /** Why the fields above cannot be sent as they are; null when they can. */
  invalid?: string | null;
  /** Greyed from outside (gate, a request on its way). */
  blocked?: boolean;
  /** The API it calls, shown small for searching 03 and 09 (11 §5 rule 13). */
  api?: string;
  /** More buttons left of the send button (a test that needs no typed name). */
  actions?: ReactNode;
  /** Shown under the buttons: what such a button answered. */
  below?: ReactNode;
  onConfirm: (typed: string) => void;
  onCancel: () => void;
}

/** The box's form. The typed name is its own and goes when it closes. */
export function ConfirmBox({ label, heading, name, what, consequences, children, invalid, blocked, api, actions, below, onConfirm, onCancel }: ConfirmBoxProps) {
  const [typed, setTyped] = useState("");
  const id = useId();
  const matches = name !== "" && typed === name;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    // React sends it on through the portal: a box opened from a form would
    // submit that form too, and open again.
    e.stopPropagation();
    // The button is greyed already; this is the rule itself (11 §6).
    if (!matches || invalid || blocked) return;
    onConfirm(typed);
  };
  return (
    <form
      onSubmit={submit}
      onKeyDown={(e) => {
        if (e.key === "Escape") onCancel();
      }}
      aria-label={heading ?? label}
      className="flex min-h-0 flex-col text-sm"
      data-testid="confirm-box"
    >
      <div className="flex items-start gap-3 px-6 pt-6">
        <span aria-hidden className="grid size-9 shrink-0 place-items-center rounded-full bg-danger-soft text-destructive">
          <TriangleAlertIcon className="size-4.5" />
        </span>
        <div className="min-w-0 space-y-0.5">
          <div className="text-base font-semibold">
            {heading ?? label} <span className="font-mono text-sm font-medium">{name}</span>
          </div>
          <div className="text-xs text-muted-foreground">
            要输入{what}才会发{api && <> · 接口 <code className="font-mono">{api}</code></>}
          </div>
        </div>
      </div>
      <div className="min-h-0 space-y-4 overflow-y-auto px-6 py-4">
        {consequences !== null && consequences !== undefined && (
          <Alert variant="danger" className="text-foreground">
            <AlertDescription className="text-sm text-foreground" data-testid="consequences">
              {consequences}
            </AlertDescription>
          </Alert>
        )}
        {(consequences === null || consequences === undefined) && <div className="hidden" data-testid="consequences" />}
        {children}
        {invalid && <p className="text-xs text-danger-text">{invalid}</p>}
        <div className="space-y-1.5">
          <label htmlFor={id} className="block text-sm font-medium">
            输入{what} <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-foreground">{name}</code> 确认（区分大小写）
          </label>
          <Input
            id={id}
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
            autoComplete="off"
            spellCheck={false}
            data-1p-ignore
            aria-invalid={typed !== "" && !matches ? true : undefined}
            className="font-mono"
          />
          {typed !== "" && !matches && <p className="text-xs text-danger-text">和{what}对不上，不会发</p>}
        </div>
      </div>
      <div className="flex justify-end gap-2 border-t bg-canvas px-6 py-3">
        <Button type="button" variant="outline" onClick={onCancel}>
          取消
        </Button>
        {actions}
        <Button type="submit" variant="danger" disabled={!matches || !!invalid || blocked}>
          {label}
        </Button>
      </div>
      {below !== null && below !== undefined && below !== false && <div className="border-t px-6 py-3">{below}</div>}
    </form>
  );
}

/** The box as a dialog over the page; closing it (Esc, 取消) cancels. */
export function ConfirmDialog({ open, wide, ...box }: ConfirmBoxProps & { open: boolean; wide?: boolean }) {
  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (!next) box.onCancel();
      }}
    >
      <AlertDialogContent
        aria-label={box.heading ?? box.label}
        className={cn("flex max-h-[min(90vh,52rem)] flex-col gap-0 overflow-hidden p-0", wide ? "data-[size=default]:sm:max-w-3xl" : "data-[size=default]:sm:max-w-xl")}
      >
        <ConfirmBox {...box} />
      </AlertDialogContent>
    </AlertDialog>
  );
}

export interface ConfirmOpProps extends Omit<ConfirmBoxProps, "onConfirm" | "onCancel" | "blocked"> {
  ops: Ops;
  gate: Gate;
  /** Sent with the typed name, which equals `name`. */
  run: (typed: string) => Promise<Outcome>;
  disabled?: boolean;
  /** Why it is greyed when `disabled` is set by the page. */
  title?: string;
  /** Called when the box opens, to reset the page's extra fields. */
  onOpen?: () => void;
  /** One line on what happens: the operation is then a line of its own. */
  hint?: ReactNode;
  /** The word on the button of such a line ("删除"); the label otherwise. */
  verb?: string;
  /** A wider box (an editor inside). */
  wide?: boolean;
}

/**
 * A second-tier operation: a button that opens the box. The box closes
 * when the request goes out; the answer shows in the section's OpOutcome.
 */
export function ConfirmOp({ ops, gate, run, disabled, title, onOpen, label, hint, verb, wide, ...box }: ConfirmOpProps) {
  const [open, setOpen] = useState(false);
  const greyed = !!(gate.disabled || disabled);
  // Greyed while open (read-only, a write block): the box closes for good,
  // so it never comes back by itself with the fields filled before.
  const [wasGreyed, setWasGreyed] = useState(greyed);
  if (greyed !== wasGreyed) {
    setWasGreyed(greyed);
    if (greyed) setOpen(false);
  }
  const asLine = hint !== undefined && verb !== undefined;
  const button = (
    <Button
      type="button"
      size="sm"
      variant="outline-danger"
      aria-expanded={open}
      aria-label={asLine ? `${label}…` : undefined}
      disabled={greyed || ops.pending}
      title={gate.reason ?? title}
      onClick={() => {
        if (!open) onOpen?.();
        setOpen(!open);
      }}
    >
      {asLine ? verb : label}…
    </Button>
  );
  return (
    <>
      {hint === undefined ? (
        button
      ) : (
        <OpLine title={label} hint={hint} why={!gate.disabled && disabled ? title : undefined} tone="danger">
          {button}
        </OpLine>
      )}
      <ConfirmDialog
        {...box}
        open={open && !greyed}
        wide={wide}
        label={label}
        blocked={ops.pending}
        onCancel={() => setOpen(false)}
        onConfirm={(typed) => {
          setOpen(false);
          void ops.run(label, () => run(typed));
        }}
      />
    </>
  );
}

// ---------- what the two other retries do (11 §6) ----------

/** retry Flapping: check the cause first (09 §9.5). */
export function FlappingNote() {
  return (
    <>
      <li>同一项一小时内被自动纠正超过 5 次，agent 就停止纠正、只报告（原因 Flapping）；一小时没再偏会自己恢复。这一下让它马上恢复纠正</li>
      <li className="text-warning-text">先查清是什么在改它（09 第 9.5 节），不然很快又会停</li>
    </>
  );
}

/** retry DeleteQuota: deletes held by the quota go on. */
export function DeleteQuotaNote() {
  return (
    <>
      <li className="text-warning-text">这会让被删除额度挡住的删除继续（默认每台宿主机每小时最多开始 3 次删除、重装）：挡住的 VM 会真的删掉</li>
      <li>先看清挡住的是哪些（阶段 Blocked，原因 DeleteQuotaExceeded），确实要删再放行</li>
    </>
  );
}
