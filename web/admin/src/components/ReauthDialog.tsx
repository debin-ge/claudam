// The box that asks for the one-time code again (11 §3.7). Root passwords,
// login keys and every third-tier operation want a code entered in the last
// 5 minutes; claudam-control answers 403 ReauthRequired otherwise. The
// client (src/api/client.ts) then waits on this box and sends the request
// again once it closes with a code taken. It is not the confirm box of 11 §6:
// that one comes first, this one only when the request was refused.
import { useId, useState, useSyncExternalStore, type FormEvent } from "react";
import { CircleAlertIcon, KeyRoundIcon } from "lucide-react";
import { ApiError } from "../api/client";
import { reauth } from "../api/session";
import { codeInput, codePattern, waitText } from "../lib/otp";
import { Alert, AlertTitle } from "./ui/alert";
import { AlertDialog, AlertDialogContent, AlertDialogDescription, AlertDialogTitle } from "./ui/alert-dialog";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Spinner } from "./ui/spinner";

/** Opens the box and learns how it closed; one per app. */
export interface ReauthPrompt {
  /** For setReauthHandler: true once a code was taken, false on cancel. */
  ask(): Promise<boolean>;
  /** Closes the box as given up (the session was lost meanwhile). */
  cancel(): void;
  subscribe(listener: () => void): () => void;
  isOpen(): boolean;
  /** Called by the box. */
  finish(ok: boolean): void;
}

export function createReauthPrompt(): ReauthPrompt {
  let waiting: ((ok: boolean) => void)[] = [];
  const listeners = new Set<() => void>();
  const emit = () => listeners.forEach((l) => l());
  const finish = (ok: boolean) => {
    const done = waiting;
    waiting = [];
    emit();
    done.forEach((w) => w(ok));
  };
  return {
    ask() {
      return new Promise<boolean>((resolve) => {
        waiting.push(resolve);
        if (waiting.length === 1) emit();
      });
    },
    cancel: () => finish(false),
    finish,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    isOpen: () => waiting.length > 0,
  };
}

export function reauthErrorText(err: unknown): string {
  if (!(err instanceof ApiError)) return "没验证上";
  switch (err.code) {
    case "Unauthorized":
      return "一次性码不对";
    case "RateLimited":
      return waitText(err);
    case "Network":
      return "连不上控制面";
    default:
      return `没验证上：${err.message}`;
  }
}

export function ReauthDialog({ prompt }: { prompt: ReauthPrompt }) {
  const open = useSyncExternalStore(prompt.subscribe, prompt.isOpen);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const id = useId();

  const close = (ok: boolean) => {
    setCode("");
    setError(null);
    setBusy(false);
    prompt.finish(ok);
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || !codePattern.test(code)) return;
    setBusy(true);
    setError(null);
    try {
      await reauth(code);
      close(true);
    } catch (err) {
      // Stays open: a wrong code is tried again or given up with 取消.
      setCode("");
      setError(reauthErrorText(err));
      setBusy(false);
    }
  };

  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (!next && open) close(false);
      }}
    >
      <AlertDialogContent aria-label="重新验证" className="gap-0 p-0 data-[size=default]:sm:max-w-md">
        <form onSubmit={(e) => void submit(e)} aria-label="重新验证" className="flex flex-col text-sm" data-testid="reauth-box">
          <div className="flex items-start gap-3 px-6 pt-6">
            <span aria-hidden className="grid size-9 shrink-0 place-items-center rounded-full bg-muted text-foreground">
              <KeyRoundIcon className="size-4.5" />
            </span>
            <div className="min-w-0 space-y-1">
              <AlertDialogTitle className="text-base font-semibold">再输一次一次性码</AlertDialogTitle>
              <AlertDialogDescription className="text-xs text-muted-foreground">
                这一步要在 5 分钟内输过验证器上的码。输对了就接着发刚才的请求；取消就不做了。
              </AlertDialogDescription>
            </div>
          </div>
          <div className="space-y-3 px-6 py-4">
            <div className="space-y-1.5">
              <label htmlFor={id} className="block text-sm font-medium">
                一次性码
              </label>
              <Input
                id={id}
                inputMode="numeric"
                autoComplete="one-time-code"
                autoCapitalize="off"
                spellCheck={false}
                placeholder="6 位数字"
                value={code}
                onChange={(e) => setCode(codeInput(e.target.value))}
                disabled={busy}
                className="font-mono tracking-widest"
              />
            </div>
            {error && (
              <Alert variant="danger">
                <CircleAlertIcon />
                <AlertTitle>{error}</AlertTitle>
              </Alert>
            )}
          </div>
          <div className="flex justify-end gap-2 border-t bg-canvas px-6 py-3">
            <Button type="button" variant="outline" onClick={() => close(false)}>
              取消
            </Button>
            <Button type="submit" disabled={busy || !codePattern.test(code)}>
              {busy && <Spinner aria-hidden />}
              验证
            </Button>
          </div>
        </form>
      </AlertDialogContent>
    </AlertDialog>
  );
}
