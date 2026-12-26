// The pages before a session (12 §3.3, §3.4): sign in, forgotten password,
// register, and the steps Google sign-in may need; and the new terms, which
// come before everything else.
import { useState, type ReactNode } from "react";
import { CheckIcon, CircleAlertIcon, FlaskConicalIcon, InfoIcon, MailCheckIcon } from "lucide-react";
import { Link } from "react-router";
import type { Options, PendingGoogle } from "../api/types";
import type { Result } from "../components/dialogs";
import { CheckField, TextField } from "../components/form";
import { GoogleButton, Or } from "../components/google";
import { AuthPage } from "../components/layout";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import { Spinner } from "../components/ui/spinner";
import { canRegister } from "../lib/options";
import { useSubmit } from "../lib/submit";

const MIN_PASSWORD = 12;
const link = "font-medium text-foreground underline underline-offset-4";

function Form({ onSubmit, children }: { onSubmit: () => void; children: ReactNode }) {
  return (
    <form
      className="flex flex-col gap-5"
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
    >
      {children}
    </form>
  );
}

function Submit({ busy, disabled, children }: { busy: boolean; disabled?: boolean; children: ReactNode }) {
  return (
    <Button type="submit" size="lg" disabled={busy || disabled}>
      {busy && <Spinner aria-hidden />}
      {children}
    </Button>
  );
}

function ErrorNote({ error }: { error: Result }) {
  return (
    error !== null && (
      <Alert variant="danger">
        <CircleAlertIcon />
        <AlertTitle>{error}</AlertTitle>
      </Alert>
    )
  );
}

/** Only the addresses on the list can register for now (09 §16.3). */
export function PilotNote() {
  return (
    <Alert>
      <FlaskConicalIcon />
      <AlertTitle>仅限测试账号</AlertTitle>
      <AlertDescription>现在只有事先登记过的邮箱能注册。</AlertDescription>
    </Alert>
  );
}

function AgreeToTerms({ checked, onChange }: { checked: boolean; onChange: (on: boolean) => void }) {
  return (
    <CheckField
      checked={checked}
      onCheckedChange={onChange}
      label={
        <>
          我同意
          <Link to="/terms" target="_blank" className={link}>
            使用条款
          </Link>
          和
          <Link to="/privacy" target="_blank" className={link}>
            隐私政策
          </Link>
        </>
      }
    />
  );
}

function CodeField({ value, onValueChange, email }: { value: string; onValueChange: (v: string) => void; email: string }) {
  return (
    <TextField
      label="验证码"
      inputMode="numeric"
      autoComplete="one-time-code"
      maxLength={6}
      mono
      value={value}
      onValueChange={onValueChange}
      hint={`已经发到 ${email}，10 分钟内有效`}
      className="tracking-widest"
    />
  );
}

export function LoginPage({
  origin,
  options,
  error: initialError = null,
  notice,
  email: initialEmail = "",
  onLogin,
  onGoogle,
}: {
  origin: string;
  options: Options;
  error?: Result;
  /** What just went well. */
  notice?: string;
  email?: string;
  onLogin: (email: string, password: string) => Promise<Result>;
  onGoogle: () => Promise<Result>;
}) {
  const [email, setEmail] = useState(initialEmail);
  const [password, setPassword] = useState("");
  const { busy, error, run } = useSubmit(initialError);
  return (
    <AuthPage
      origin={origin}
      title="登录"
      below={
        canRegister(options) && (
          <>
            还没有账号？
            <Link to="/register" className={link}>
              注册
            </Link>
          </>
        )
      }
    >
      {notice && error === null && (
        <Alert variant="success">
          <CheckIcon />
          <AlertTitle>{notice}</AlertTitle>
        </Alert>
      )}
      <ErrorNote error={error} />
      {options.googleEnabled && (
        <>
          <GoogleButton disabled={busy} onClick={() => void run(onGoogle)} />
          <Or />
        </>
      )}
      <Form onSubmit={() => void run(() => onLogin(email.trim(), password))}>
        <TextField label="邮箱" type="email" autoComplete="username" value={email} onValueChange={setEmail} />
        <TextField label="密码" type="password" autoComplete="current-password" value={password} onValueChange={setPassword} />
        <Submit busy={busy} disabled={email.trim() === "" || password === ""}>
          登录
        </Submit>
      </Form>
      {options.emailEnabled && (
        <Link to="/forgot" className="self-center text-sm text-muted-foreground hover:text-foreground">
          忘了密码？
        </Link>
      )}
    </AuthPage>
  );
}

const backToLogin = (
  <Link to="/login" className={link}>
    回到登录
  </Link>
);

export function ForgotPage({ origin, onSubmit }: { origin: string; onSubmit: (email: string) => Promise<Result> }) {
  const [email, setEmail] = useState("");
  const { busy, error, run } = useSubmit();
  return (
    <AuthPage origin={origin} title="找回密码" description="我们发一个链接到你的邮箱，点开设新密码。一直用 Google 登录、没设过密码的，也用这个来设。" below={backToLogin}>
      <ErrorNote error={error} />
      <Form onSubmit={() => void run(() => onSubmit(email.trim()))}>
        <TextField label="邮箱" type="email" autoComplete="email" value={email} onValueChange={setEmail} />
        <Submit busy={busy} disabled={!email.includes("@")}>
          发链接给我
        </Submit>
      </Form>
    </AuthPage>
  );
}

export function RegisterPage({ origin, options, onSubmit, onGoogle }: { origin: string; options: Options; onSubmit: (email: string) => Promise<Result>; onGoogle: () => Promise<Result> }) {
  const [email, setEmail] = useState("");
  const [agreed, setAgreed] = useState(false);
  const { busy, error, run } = useSubmit();
  if (!canRegister(options))
    return (
      <AuthPage origin={origin} title="注册账号" below={backToLogin}>
        <Alert>
          <InfoIcon />
          <AlertTitle>现在不接受新注册</AlertTitle>
          <AlertDescription>已经有账号的照常登录。</AlertDescription>
        </Alert>
      </AuthPage>
    );
  return (
    <AuthPage
      origin={origin}
      title="注册账号"
      below={
        <>
          已经有账号？
          <Link to="/login" className={link}>
            登录
          </Link>
        </>
      }
    >
      {options.pilotEnabled && <PilotNote />}
      <ErrorNote error={error} />
      {options.googleEnabled && <GoogleButton disabled={busy} onClick={() => void run(onGoogle)} />}
      {options.googleEnabled && options.emailEnabled && <Or />}
      {options.emailEnabled && (
        <Form onSubmit={() => void run(() => onSubmit(email.trim()))}>
          <TextField label="邮箱" type="email" autoComplete="email" value={email} onValueChange={setEmail} hint="先发一个链接到这里，点开再设密码" />
          <AgreeToTerms checked={agreed} onChange={setAgreed} />
          <Submit busy={busy} disabled={!agreed || !email.includes("@")}>
            发链接给我
          </Submit>
        </Form>
      )}
    </AuthPage>
  );
}

/** Says the same whether or not the address has an account (12 §3.3). */
export function CheckMailPage({ origin, email, purpose }: { origin: string; email: string; purpose: "register" | "reset" }) {
  const again = purpose === "register" ? "/register" : "/forgot";
  return (
    <AuthPage origin={origin} title="去邮箱里看一下">
      <Alert>
        <MailCheckIcon />
        <AlertTitle className="wrap-anywhere">{email}</AlertTitle>
        <AlertDescription>{purpose === "register" ? "如果这个地址可以注册，链接已经发出。" : "如果这个地址有账号，链接已经发出。"}链接只能用一次，30 分钟内有效。</AlertDescription>
      </Alert>
      <p className="text-sm text-muted-foreground">
        几分钟还没收到，看看垃圾邮件，或者
        <Link to={again} className={link}>
          换一个地址再试
        </Link>
        。
      </p>
    </AuthPage>
  );
}

/** Behind the link of a mail. Without `onSubmit` the link was not whole. */
export function SetPasswordPage({ origin, purpose, onSubmit }: { origin: string; purpose: "register" | "reset"; onSubmit?: (password: string) => Promise<Result> }) {
  const [password, setPassword] = useState("");
  const { busy, error, run } = useSubmit(onSubmit ? null : "链接没有复制全。回到邮件里再点一次，或者重新要一个。");
  const short = password.length > 0 && password.length < MIN_PASSWORD;
  return (
    <AuthPage
      origin={origin}
      title="设密码"
      below={
        <Link to={purpose === "register" ? "/register" : "/forgot"} className={link}>
          重新要一个链接
        </Link>
      }
    >
      <ErrorNote error={error} />
      {onSubmit && (
        <Form onSubmit={() => void run(() => onSubmit(password))}>
          <TextField label="密码" type="password" autoComplete="new-password" value={password} onValueChange={setPassword} hint={short ? `还差 ${MIN_PASSWORD - password.length} 个字符` : `至少 ${MIN_PASSWORD} 个字符，别的不限`} />
          <Submit busy={busy} disabled={password.length < MIN_PASSWORD}>
            {purpose === "register" ? "建账号并登录" : "保存，去登录"}
          </Submit>
        </Form>
      )}
    </AuthPage>
  );
}

function OtherAccount({ onCancel }: { onCancel: () => void }) {
  return (
    <button type="button" className={link} onClick={onCancel}>
      换一种方式登录
    </button>
  );
}

/**
 * A new account through Google: the terms come before the account, and,
 * for an address Google cannot vouch for, a code by mail.
 */
export function GoogleTermsPage({
  origin,
  email,
  sendCode,
  onSubmit,
  onCancel,
}: {
  origin: string;
  email: string;
  sendCode?: () => Promise<Result>;
  onSubmit: (code: string | undefined) => Promise<Result>;
  onCancel: () => void;
}) {
  const [agreed, setAgreed] = useState(false);
  const [sent, setSent] = useState(false);
  const [code, setCode] = useState("");
  const { busy, error, run } = useSubmit();
  const description = `用 Google 账号 ${email} 建一个新账号`;
  if (sendCode && !sent)
    return (
      <AuthPage origin={origin} title="先确认邮箱是你的" description={description} below={<OtherAccount onCancel={onCancel} />}>
        <ErrorNote error={error} />
        <Form onSubmit={() => void run(sendCode).then((ok) => ok && setSent(true))}>
          <Submit busy={busy}>发验证码到这个邮箱</Submit>
        </Form>
      </AuthPage>
    );
  return (
    <AuthPage origin={origin} title="还差一步" description={description} below={<OtherAccount onCancel={onCancel} />}>
      <ErrorNote error={error} />
      <Form onSubmit={() => void run(() => onSubmit(sendCode && code))}>
        {sendCode && <CodeField value={code} onValueChange={setCode} email={email} />}
        <AgreeToTerms checked={agreed} onChange={setAgreed} />
        <Submit busy={busy} disabled={!agreed || (sendCode !== undefined && code === "")}>
          建账号并登录
        </Submit>
      </Form>
    </AuthPage>
  );
}

/** The address already has an account: prove it is theirs, then link. */
export function GoogleLinkPage({
  origin,
  pending: { email, passwordAvailable, codeAvailable },
  onSubmit,
  onSendCode,
  onCancel,
}: {
  origin: string;
  pending: Pick<PendingGoogle, "email" | "passwordAvailable" | "codeAvailable">;
  onSubmit: (proof: { password: string } | { code: string }) => Promise<Result>;
  onSendCode: () => Promise<Result>;
  onCancel: () => void;
}) {
  const [byCode, setByCode] = useState(false);
  const [secret, setSecret] = useState("");
  const { busy, error, run } = useSubmit();
  const mail = () =>
    void run(onSendCode).then((ok) => {
      if (!ok) return;
      setSecret("");
      setByCode(true);
    });
  return (
    <AuthPage
      origin={origin}
      title="这个邮箱已经有账号"
      description={`${email} 注册过。确认一次是你本人，以后两种方式都能登录。`}
      below={<OtherAccount onCancel={onCancel} />}
    >
      <ErrorNote error={error} />
      <Form onSubmit={() => void run(() => onSubmit(byCode ? { code: secret } : { password: secret }))}>
        {byCode ? (
          <CodeField value={secret} onValueChange={setSecret} email={email} />
        ) : (
          passwordAvailable && <TextField label="密码" type="password" autoComplete="current-password" value={secret} onValueChange={setSecret} />
        )}
        {(byCode || passwordAvailable) && (
          <Submit busy={busy} disabled={secret === ""}>
            绑定 Google 并登录
          </Submit>
        )}
        {!byCode && codeAvailable && (
          <Button type="button" variant={passwordAvailable ? "ghost" : "default"} disabled={busy} onClick={mail}>
            {passwordAvailable ? "忘了密码，发验证码到邮箱" : "发验证码到邮箱"}
          </Button>
        )}
      </Form>
    </AuthPage>
  );
}

/** The terms are a new version: nothing else before they are agreed to. */
export function NewTermsPage({ origin, outdated, onAgree, onLogout }: { origin: string; outdated: boolean; onAgree: () => Promise<Result>; onLogout: () => void }) {
  const [agreed, setAgreed] = useState(false);
  const { busy, error, run } = useSubmit();
  return (
    <AuthPage
      origin={origin}
      title="条款更新了"
      description="看过新的一版，同意了再继续。不同意就先退出，你的环境照常运行。"
      below={
        <button type="button" className={link} onClick={onLogout}>
          退出
        </button>
      }
    >
      <ErrorNote error={error} />
      {outdated ? (
        <>
          <p className="text-sm text-muted-foreground">这个页面是旧的，还没有新的正文。刷新一下。</p>
          <Button size="lg" onClick={() => window.location.reload()}>
            刷新页面
          </Button>
        </>
      ) : (
        <Form onSubmit={() => void run(onAgree)}>
          <AgreeToTerms checked={agreed} onChange={setAgreed} />
          <Submit busy={busy} disabled={!agreed}>
            同意，继续
          </Submit>
        </Form>
      )}
    </AuthPage>
  );
}
