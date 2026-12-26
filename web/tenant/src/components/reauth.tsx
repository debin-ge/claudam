// Asking who it is again before what matters (12 §3.6): the password, or a
// code by mail for an account without one. Without either there is only
// logging in again.
import { useCallback, useRef, useState, type ReactNode } from "react";
import { KeyRoundIcon } from "lucide-react";
import { ReauthContext } from "../lib/reauth";
import { Box, BoxError, type Result } from "./dialogs";
import { TextField } from "./form";
import { Button } from "./ui/button";
import { Spinner } from "./ui/spinner";

export type ReauthMethod = "password" | "code" | "login";

const descriptions: Record<ReauthMethod, (email: string) => string> = {
  password: () => "输入登录密码。之后 10 分钟内不再问。",
  code: (email) => `6 位验证码发到 ${email}，10 分钟内有效。`,
  login: () => "现在发不出验证码邮件。退出再登录一次，之后 10 分钟内不用再确认。",
};

export function ReauthProvider({
  method,
  email,
  isVerified,
  verify,
  sendCode,
  children,
}: {
  method: ReauthMethod;
  email: string;
  /** The last proof still counts. */
  isVerified: () => boolean;
  verify: (secret: string) => Promise<Result>;
  sendCode: () => Promise<Result>;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const [secret, setSecret] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Result>(null);
  const [sent, setSent] = useState(false);
  const waiting = useRef<{ answer: Promise<boolean>; resolve: (ok: boolean) => void } | null>(null);

  const send = useCallback(async () => {
    setSent(false);
    const failed = await sendCode();
    setError(failed);
    setSent(failed === null);
  }, [sendCode]);

  const ask = useCallback(
    (again = false): Promise<boolean> => {
      if (!again && isVerified()) return Promise.resolve(true);
      // One question for everything that waits for it.
      if (waiting.current !== null) return waiting.current.answer;
      setSecret("");
      setError(null);
      setOpen(true);
      if (method === "code") void send();
      let resolve: (ok: boolean) => void = () => {};
      const answer = new Promise<boolean>((done) => {
        resolve = done;
      });
      waiting.current = { answer, resolve };
      return answer;
    },
    [isVerified, method, send],
  );

  function finish(ok: boolean) {
    setOpen(false);
    waiting.current?.resolve(ok);
    waiting.current = null;
  }

  async function submit() {
    if (busy || secret === "") return;
    setBusy(true);
    const failed = await verify(secret);
    setBusy(false);
    if (failed === null) {
      finish(true);
      return;
    }
    setError(failed);
    setSecret("");
  }

  return (
    <ReauthContext value={ask}>
      {children}
      <Box
        open={open}
        onClose={() => finish(false)}
        icon={KeyRoundIcon}
        title="先确认是你本人"
        description={descriptions[method](email)}
        onSubmit={() => void submit()}
        footer={
          <>
            {method === "code" && (
              <Button type="button" variant="ghost" className="mr-auto" onClick={() => void send()}>
                重新发送
              </Button>
            )}
            <Button type="button" variant="outline" onClick={() => finish(false)}>
              {method === "login" ? "知道了" : "取消"}
            </Button>
            {method !== "login" && (
              <Button type="submit" disabled={busy || secret === ""}>
                {busy && <Spinner aria-hidden />}
                继续
              </Button>
            )}
          </>
        }
      >
        {method === "password" && <TextField label="密码" type="password" autoComplete="current-password" value={secret} onValueChange={setSecret} />}
        {method === "code" && (
          <TextField
            label="验证码"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            mono
            value={secret}
            onValueChange={setSecret}
            hint={sent ? "已经发出。几分钟还没收到，看看垃圾邮件" : undefined}
            className="tracking-widest"
          />
        )}
        {error && <BoxError>{error}</BoxError>}
      </Box>
    </ReauthContext>
  );
}
