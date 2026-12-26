// A form over the page for changes that want more than a click but no
// typed name: the reason of a refusal, an announcement, the portal's SMTP
// and Google settings (11 §5, §6). It sends, stays open with the refusal
// when there is one, and closes when it went through. What is typed is the
// caller's, who mounts it only while it is open: closing drops all of it.
import { useState, type FormEvent, type ReactNode } from "react";
import { cn } from "../lib/utils";
import { OpError } from "./ops";
import { Button } from "./ui/button";
import { Dialog, DialogContent, DialogTitle } from "./ui/dialog";
import { Spinner } from "./ui/spinner";

export interface FormDialogProps {
  title: string;
  /** What sending does, written out. */
  description?: ReactNode;
  /** The word on the send button. */
  submit: string;
  /** The API it calls, for searching 03 and 09 (11 §5 rule 13). */
  api?: string;
  children: ReactNode;
  /** Why it cannot be sent as it is; null when it can. */
  invalid?: string | null;
  /** Something else is on its way (a test). */
  blocked?: boolean;
  /** Sends; a rejection is shown here and the dialog stays. */
  onSubmit: () => Promise<void>;
  onClose: () => void;
  /** A refusal the caller shows itself, next to the field it names. */
  shownElsewhere?: (error: unknown) => boolean;
  /** More buttons left of the send button. */
  actions?: ReactNode;
  /** Under the fields: what such a button answered. */
  below?: ReactNode;
  wide?: boolean;
}

export function FormDialog({ title, description, submit, api, children, invalid, blocked, onSubmit, onClose, shownElsewhere, actions, below, wide }: FormDialogProps) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(undefined);
  const send = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || blocked || invalid) return;
    setBusy(true);
    setError(undefined);
    try {
      await onSubmit();
    } catch (err) {
      setError(err);
    }
    setBusy(false);
  };
  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <DialogContent showCloseButton={false} className={cn("flex max-h-[min(90vh,52rem)] flex-col gap-0 overflow-hidden p-0", wide ? "sm:max-w-2xl" : "sm:max-w-xl")}>
        <form onSubmit={(e) => void send(e)} aria-label={title} className="flex min-h-0 flex-col text-sm">
          <div className="space-y-1 px-6 pt-6">
            <DialogTitle className="text-base font-semibold">{title}</DialogTitle>
            {api && (
              <div className="text-xs text-muted-foreground">
                接口 <code className="font-mono">{api}</code>
              </div>
            )}
          </div>
          <div className="min-h-0 space-y-4 overflow-y-auto px-6 py-4">
            {description && <div className="text-muted-foreground">{description}</div>}
            {children}
            {error !== undefined && !shownElsewhere?.(error) && <OpError error={error} />}
            {below}
          </div>
          <div className="flex flex-wrap items-center justify-end gap-2 border-t bg-canvas px-6 py-3">
            {invalid && <span className="mr-auto text-xs text-muted-foreground">{invalid}</span>}
            <Button type="button" variant="outline" onClick={onClose}>
              取消
            </Button>
            {actions}
            <Button type="submit" disabled={busy || blocked || !!invalid}>
              {busy && <Spinner aria-hidden />}
              {submit}
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
