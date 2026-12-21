// The system page's 登录 (11 §3.8, proposals/login-otp-optional.md): the
// login credential's state, turning the one-time code on or off (tier 3,
// otp typed), and, while it is on, the authenticator's link and QR code
// (tier 2 with reauthentication, like the root password). The link is a
// secret: it lives only in this component's state, never in the query
// cache, and goes when the box closes or after a minute. Setting or
// replacing the password and the authenticator stays on SSH (09 §13.2).
import { useEffect, useState, type ReactNode } from "react";
import { otpAuthLink, setOTPRequired } from "../api/ops";
import { useAdminCredential } from "../api/queries";
import { ConfirmOp } from "../components/confirm";
import { OpBar, OpError, OpLine, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { QRCode } from "../components/QRCode";
import { Fields, Loaded, None, Section, Time } from "../components/status";
import { AlertDialog, AlertDialogContent } from "../components/ui/alert-dialog";
import { Button } from "../components/ui/button";
import { useDevMode } from "../lib/dev";

/** What has to be typed for the switch (03 §4.9). */
export const OTP_CONFIRM = "otp";
/** How long the link stays on the page. */
export const OTP_LINK_SHOWN_MS = 60_000;

/** The base32 secret inside an otpauth:// link, for typing it by hand. */
export function otpSecretOf(uri: string): string | null {
  try {
    return new URL(uri).searchParams.get("secret");
  } catch {
    return null;
  }
}

/** The secret in groups of four, as authenticator apps show it. */
export function grouped(secret: string): string {
  return secret.replace(/(.{4})(?=.)/g, "$1 ");
}

export function LoginSection() {
  const cred = useAdminCredential();
  // Works while read-only, like setting the credential (03 §4.9).
  const gate = useWriteGate({ readOnlyOK: true });
  const ops = useOps();
  return (
    <Section title="登录" description="界面的账号：只有一个，没有用户名。设、换密码和验证器只经 SSH 转发做（09 第 13.2 节）">
      <Loaded q={cred}>
        {(c) => (
          <>
            <Fields
              rows={[
                ["账号", c.set ? <span>设好了</span> : <span className="font-medium text-danger-text">还没设密码和验证器</span>],
                ["最后改的时间", c.updatedAt ? <Time at={c.updatedAt} /> : <None text="—" />],
                ...(c.pending ? ([["待确认", <span className="text-warning-text">有一份新的密码和验证器还没确认，确认之前旧的照常用</span>]] as [ReactNode, ReactNode][]) : []),
                [
                  "一次性码",
                  c.otpRequired ? (
                    <span className="text-success-text">开着：登录要密码和验证器上的码；看密钥和第三档之前 5 分钟内要输过码</span>
                  ) : (
                    <span className="font-medium text-warning-text">关着：登录只要密码，看密钥和第三档之前也不再问码</span>
                  ),
                ],
              ]}
            />
            <OpBar gate={gate}>
              {c.otpRequired && <AuthenticatorLink disabled={!c.set} />}
              <ConfirmOp
                ops={ops}
                gate={gate}
                disabled={!c.set}
                title={!c.set ? "还没设过密码和验证器：先按 09 第 13.2 节设好" : undefined}
                label={c.otpRequired ? "关掉登录的一次性码" : "打开登录的一次性码"}
                verb={c.otpRequired ? "关掉" : "打开"}
                hint={
                  c.otpRequired
                    ? "登录只要密码；看 root 密码、看登录私钥、改备份上传、第三档都不再问码。别的会话全部作废（第三档）"
                    : "登录又要密码和验证器上的码，手机上原来那一项照常能用。别的会话全部作废（第三档）"
                }
                name={OTP_CONFIRM}
                what="otp"
                api="PUT /api/v1/system/admin-credential/otp"
                consequences={
                  c.otpRequired ? (
                    <ul className="list-disc space-y-1 pl-5">
                      <li>登录只要密码：密码泄露、被钓走，别人就能登进来（界面在公网上）</li>
                      <li>看 root 密码、看登录私钥、改备份上传、第三档操作之前不再问一次性码：会话令牌被偷，别人就能直接做这些事</li>
                      <li>除了这个浏览器的会话，别的会话全部作废</li>
                      <li>验证器的密钥留着：再打开时手机上原来那一项照常能用</li>
                    </ul>
                  ) : (
                    <ul className="list-disc space-y-1 pl-5">
                      <li>之后登录要密码和验证器上的一次性码</li>
                      <li>看密钥和第三档之前，5 分钟内没输过码的要再输一次</li>
                      <li>除了这个浏览器的会话，别的会话全部作废</li>
                    </ul>
                  )
                }
                run={async (typed) => {
                  const r = await setOTPRequired(!c.otpRequired, typed);
                  return {
                    kind: "done",
                    body: (
                      <span>
                        {r.otpRequired ? "登录的一次性码打开了" : "登录的一次性码关掉了"}；作废了 {r.revokedSessions ?? 0} 个别的会话
                      </span>
                    ),
                  };
                }}
              />
            </OpBar>
            <OpOutcome ops={ops} />
          </>
        )}
      </Loaded>
    </Section>
  );
}

const LINK = "看验证器的二维码";

/**
 * The authenticator link and QR code, for a new phone or a second device.
 * No name to type: it changes nothing (11 §6); claudam-control asks for a
 * fresh code first when the last one is older than 5 minutes.
 */
function AuthenticatorLink({ disabled }: { disabled: boolean }) {
  const dev = useDevMode();
  const base = useWriteGate({ readOnlyOK: true });
  const gate = dev !== null && !base.disabled ? { disabled: true, reason: "开发环境不转发看验证器二维码的请求（11 第 8.1 节）" } : base;
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<unknown>(undefined);
  const [shown, setShown] = useState<{ uri: string; until: number } | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const hide = () => setShown(null);
  useEffect(() => {
    if (!shown) return;
    const tick = setInterval(() => {
      const n = Date.now();
      setNow(n);
      if (n >= shown.until) hide();
    }, 1000);
    const end = setTimeout(hide, Math.max(0, shown.until - Date.now()));
    return () => {
      clearInterval(tick);
      clearTimeout(end);
    };
  }, [shown]);
  const fetchIt = () => {
    setPending(true);
    setError(undefined);
    otpAuthLink().then(
      (r) => {
        setPending(false);
        setNow(Date.now());
        setShown({ uri: r.otpauthUri, until: Date.now() + OTP_LINK_SHOWN_MS });
      },
      (err: unknown) => {
        setPending(false);
        setError(err);
      },
    );
  };
  const secret = shown ? otpSecretOf(shown.uri) : null;
  return (
    <div className="space-y-2">
      <OpLine
        title={LINK}
        tone="danger"
        hint="换手机、加一台设备时用：扫码或手输密钥。显示 60 秒，每次看都记审计；5 分钟内没输过一次性码的先问一次（第二档）"
        why={gate.disabled ? undefined : disabled ? "还没设过密码和验证器" : pending ? "正在取…" : undefined}
      >
        <Button
          type="button"
          size="sm"
          variant="outline-danger"
          aria-label={`${LINK}…`}
          disabled={gate.disabled || disabled || pending || shown !== null}
          title={gate.reason}
          onClick={fetchIt}
        >
          显示…
        </Button>
      </OpLine>
      {error !== undefined && <OpError error={error} />}
      <AlertDialog
        open={shown !== null}
        onOpenChange={(next) => {
          if (!next) hide();
        }}
      >
        <AlertDialogContent aria-label="验证器的二维码" className="flex max-h-[min(90vh,52rem)] flex-col gap-4 overflow-y-auto p-6 data-[size=default]:sm:max-w-lg">
          {shown && (
            <div className="space-y-4 text-sm" data-testid="otp-link">
              <div>
                <div className="text-base font-semibold">验证器的二维码</div>
                <div className="text-xs text-muted-foreground">
                  接口 <code className="font-mono">GET /api/v1/system/admin-credential/otpauth</code>
                </div>
              </div>
              <p className="rounded-lg border border-warning-line bg-warning-soft px-3 py-2 text-warning-text">
                这是登录的第二个因素：别截图、别发给别人，注意身后和屏幕共享。{Math.max(0, Math.ceil((shown.until - now) / 1000))} 秒后自动关掉。
              </p>
              <div className="flex justify-center">
                <QRCode text={shown.uri} label="验证器的二维码：用验证器应用扫" />
              </div>
              <div className="space-y-1">
                <div className="text-xs text-muted-foreground">密钥（不能扫码时手输；时间型，30 秒，6 位）</div>
                <code className="block rounded bg-muted px-2 py-1.5 font-mono text-sm break-all select-all" data-testid="otp-secret">
                  {secret ? grouped(secret) : "—"}
                </code>
              </div>
              <div className="space-y-1">
                <div className="text-xs text-muted-foreground">链接（能导入链接的应用用）</div>
                <code className="block rounded bg-muted px-2 py-1.5 font-mono text-xs break-all select-all" data-testid="otp-uri">
                  {shown.uri}
                </code>
              </div>
              <div className="flex justify-end">
                <Button type="button" onClick={hide}>
                  关掉
                </Button>
              </div>
            </div>
          )}
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
