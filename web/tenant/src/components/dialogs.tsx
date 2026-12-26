// The boxes that ask before something happens, looking like the web admin's
// confirm box: an icon, what happens, and the buttons on a grey foot.
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { CircleAlertIcon, TriangleAlertIcon, type LucideIcon } from "lucide-react";
import { cn } from "../lib/utils";
import { Alert, AlertTitle } from "./ui/alert";
import { AlertDialog, AlertDialogContent, AlertDialogDescription, AlertDialogTitle } from "./ui/alert-dialog";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Spinner } from "./ui/spinner";

export function Box({
  open,
  onClose,
  icon: Icon,
  danger,
  title,
  description,
  children,
  footer,
  onSubmit,
}: {
  open: boolean;
  onClose: () => void;
  icon: LucideIcon;
  danger?: boolean;
  title: ReactNode;
  description?: ReactNode;
  children?: ReactNode;
  footer: ReactNode;
  onSubmit?: () => void;
}) {
  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <AlertDialogContent className="flex max-h-[min(90dvh,52rem)] max-w-[calc(100%-2rem)]! flex-col gap-0 overflow-hidden p-0 sm:max-w-lg!">
        <form
          className="flex min-h-0 flex-col text-sm"
          onSubmit={(e: FormEvent) => {
            e.preventDefault();
            onSubmit?.();
          }}
        >
          <div className="flex items-start gap-3 px-5 pt-5 sm:px-6 sm:pt-6">
            <span aria-hidden className={cn("grid size-9 shrink-0 place-items-center rounded-full", danger ? "bg-danger-soft text-destructive" : "bg-muted text-foreground")}>
              <Icon className="size-4.5" />
            </span>
            <div className="min-w-0 space-y-1 self-center">
              <AlertDialogTitle className="text-base font-semibold wrap-anywhere">{title}</AlertDialogTitle>
              {description && <AlertDialogDescription className="text-left text-sm text-muted-foreground">{description}</AlertDialogDescription>}
            </div>
          </div>
          <div className="min-h-0 space-y-4 overflow-y-auto px-5 py-4 sm:px-6">{children}</div>
          <div className="flex flex-wrap justify-end gap-2 border-t bg-canvas px-5 py-3 sm:px-6">{footer}</div>
        </form>
      </AlertDialogContent>
    </AlertDialog>
  );
}

export function BoxError({ children }: { children: ReactNode }) {
  return (
    <Alert variant="danger">
      <CircleAlertIcon />
      <AlertTitle>{children}</AlertTitle>
    </Alert>
  );
}

/** What an action answers: null when done, else the words to show. */
export type Result = string | null;

/** A button that asks first. */
export function ConfirmButton({
  label,
  icon,
  variant = "outline",
  size = "sm",
  disabled,
  danger,
  title,
  confirmLabel,
  typeToConfirm,
  onOpen,
  run,
  children,
}: {
  label: ReactNode;
  icon?: ReactNode;
  variant?: "default" | "outline" | "outline-danger" | "ghost";
  size?: "sm" | "default";
  disabled?: boolean;
  danger?: boolean;
  title: ReactNode;
  confirmLabel: string;
  /** Has to be typed, upper and lower case as it is. */
  typeToConfirm?: { what: string; value: string };
  onOpen?: () => void;
  run: () => Promise<Result>;
  children: ReactNode;
}) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Result>(null);
  const ready = !busy && (typeToConfirm === undefined || typed === typeToConfirm.value);

  async function submit() {
    if (!ready) return;
    setBusy(true);
    setError(null);
    const failed = await run();
    setBusy(false);
    if (failed === null) setOpen(false);
    else setError(failed);
  }

  return (
    <>
      <Button
        type="button"
        variant={variant}
        size={size}
        disabled={disabled}
        onClick={() => {
          setTyped("");
          setError(null);
          onOpen?.();
          setOpen(true);
        }}
      >
        {icon}
        {label}
      </Button>
      <Box
        open={open}
        onClose={() => setOpen(false)}
        icon={TriangleAlertIcon}
        danger={danger}
        title={title}
        onSubmit={() => void submit()}
        footer={
          <>
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              取消
            </Button>
            <Button type="submit" variant={danger ? "danger" : "default"} disabled={!ready}>
              {busy && <Spinner aria-hidden />}
              {confirmLabel}
            </Button>
          </>
        }
      >
        {children}
        {typeToConfirm && (
          <div className="space-y-1.5">
            <label htmlFor={id} className="block text-sm font-medium">
              输入{typeToConfirm.what} <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{typeToConfirm.value}</code> 确认（区分大小写）
            </label>
            <Input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" autoCapitalize="off" spellCheck={false} className="font-mono" />
          </div>
        )}
        {error && <BoxError>{error}</BoxError>}
      </Box>
    </>
  );
}
