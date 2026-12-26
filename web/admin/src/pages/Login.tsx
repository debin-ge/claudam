// The login page inside the app (08 §8.11, 11 §3.2, §5 item 12): the
// password and a one-time code are exchanged for a session token and then
// forgotten. There is no form submission, so the browser has nothing to
// offer to save. Since 2026-12-20 the one-time code can be off (11 §3.8):
// the page asks login-options first, and asks for the code unless it is
// told it is off.
import { useState, type KeyboardEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "react-router";
import { ApiError } from "../api/client";
import { login, loginOptions } from "../api/session";
import { CircleAlertIcon } from "lucide-react";
import { Alert, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";
import { Field, FieldDescription, FieldLabel } from "../components/ui/field";
import { Input } from "../components/ui/input";
import { Spinner } from "../components/ui/spinner";
import { codeInput, codePattern, waitText } from "../lib/otp";

export function loginErrorText(err: unknown, askCode = true): string {
  if (!(err instanceof ApiError)) return "登录失败";
  switch (err.code) {
    case "Unauthorized":
      // Never which of the two (03 §4.9).
      return askCode ? "密码或一次性码不对" : "密码不对";
    case "RateLimited":
      return waitText(err);
    case "Unavailable":
      // Too many passwords computed at once (03 §4.9): not a wrong one.
      return "登录的人太多，几秒后再试";
    case "Forbidden":
      return err.details.reason === "PublicHostOnly"
        ? "这个地址不收登录：在管理界面的地址上登录（本机名字上只能用管理令牌换只读会话）"
        : `登录被拒：${err.message}`;
    case "SchemaInvalidValue":
      return err.details.field === "label" ? "名字最长 40 个字符，不能有控制字符" : `请求不对：${err.message}`;
    case "Network":
      return "连不上控制面";
    default:
      return `登录失败：${err.code}`;
  }
}

export function LoginPage() {
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [label, setLabel] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const navigate = useNavigate();
  const location = useLocation();
  const queryClient = useQueryClient();
  const from = (location.state as { from?: string } | null)?.from ?? "/";
  const options = useQuery({ queryKey: ["login-options"], queryFn: ({ signal }) => loginOptions(signal), retry: false, staleTime: 0 });
  // Asked for unless the control plane said it is off.
  const askCode = options.data?.otpRequired !== false;

  const ready = password !== "" && (!askCode || codePattern.test(code));

  async function submit() {
    if (busy || !ready) return;
    setBusy(true);
    setError(null);
    try {
      await login(password, askCode ? code : null, label.trim());
      setPassword("");
      setCode("");
      queryClient.clear();
      navigate(from.startsWith("/") && !from.startsWith("//") ? from : "/", { replace: true });
    } catch (err) {
      // A code is used once: the next try needs the next one.
      setCode("");
      setError(loginErrorText(err, askCode));
    } finally {
      setBusy(false);
    }
  }

  function onKeyDown(e: KeyboardEvent<HTMLInputElement>) {
    if (e.key === "Enter") void submit();
  }

  return (
    <div className="flex min-h-screen flex-col items-center justify-center gap-6 bg-canvas p-4 text-foreground">
      <div className="flex items-center gap-2.5">
        <span aria-hidden className="grid size-9 place-items-center rounded-lg bg-primary text-sm font-bold tracking-tight text-primary-foreground">
          cl
        </span>
        <div className="leading-tight">
          <div className="font-semibold">claudam</div>
          <div className="text-xs text-muted-foreground">管理界面</div>
        </div>
      </div>
      <Card className="w-full max-w-md">
        <CardHeader>
          <CardTitle render={<h1 />} className="text-lg font-semibold">
            登录
          </CardTitle>
          <CardDescription>
            {askCode
              ? "用密码和验证器上的一次性码换一个登录会话。两样都只用这一次，不存在浏览器里；关掉浏览器就要重新登录。"
              : "用密码换一个登录会话（登录的一次性码关着）。密码只用这一次，不存在浏览器里；关掉浏览器就要重新登录。"}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-5">
          <Field className="gap-1.5">
            <FieldLabel htmlFor="login-password">密码</FieldLabel>
            <Input
              id="login-password"
              type="password"
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              onKeyDown={onKeyDown}
              disabled={busy}
            />
          </Field>
          {askCode && (
          <Field className="gap-1.5">
            <FieldLabel htmlFor="login-code">一次性码</FieldLabel>
            <Input
              id="login-code"
              inputMode="numeric"
              autoComplete="one-time-code"
              autoCapitalize="off"
              spellCheck={false}
              placeholder="6 位数字"
              value={code}
              onChange={(e) => setCode(codeInput(e.target.value))}
              onKeyDown={onKeyDown}
              disabled={busy}
              className="font-mono tracking-widest"
            />
            <FieldDescription className="text-xs">验证器上现在显示的那 6 位，每个码只能用一次</FieldDescription>
          </Field>
          )}
          <Field className="gap-1.5">
            <FieldLabel htmlFor="session-label">这个会话的名字（可省）</FieldLabel>
            <Input
              id="session-label"
              autoComplete="off"
              maxLength={40}
              placeholder="比如：家里的笔记本"
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              onKeyDown={onKeyDown}
              disabled={busy}
            />
            <FieldDescription className="text-xs">在系统页的会话列表里认出它，撤销时用得上</FieldDescription>
          </Field>
          {error && (
            <Alert variant="danger">
              <CircleAlertIcon />
              <AlertTitle>{error}</AlertTitle>
            </Alert>
          )}
          <Button onClick={() => void submit()} disabled={busy || !ready}>
            {busy && <Spinner aria-hidden />}
            {busy ? "登录中…" : "登录"}
          </Button>
        </CardContent>
      </Card>
    </div>
  );
}
