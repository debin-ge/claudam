import { useState } from "react";
import { KeyRoundIcon, LinkIcon } from "lucide-react";
import type { Me, Session } from "../api/types";
import { WriteToUs } from "../components/contact";
import { Box, BoxError, ConfirmButton, type Result } from "../components/dialogs";
import { TextField } from "../components/form";
import { PageHeader, Row, Rows, Section, Time, ToneBadge } from "../components/page";
import { Button } from "../components/ui/button";
import { Spinner } from "../components/ui/spinner";
import { useReauth } from "../lib/reauth";
import { useSubmit } from "../lib/submit";

const MIN_PASSWORD = 12;

export interface AccountActions {
  setPassword: (password: string) => Promise<Result>;
  linkGoogle: () => Promise<Result>;
  unlinkGoogle: () => Promise<Result>;
  revokeSession: (id: string) => Promise<Result>;
  deleteAccount: () => Promise<Result>;
}

function PasswordButton({ me, save }: { me: Me; save: (password: string) => Promise<Result> }) {
  const reauth = useReauth();
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Result>(null);
  const label = me.hasPassword ? "改密码" : "设密码";

  async function submit() {
    if (password.length < MIN_PASSWORD || busy) return;
    setBusy(true);
    const failed = await save(password);
    setBusy(false);
    setError(failed);
    if (failed === null) setOpen(false);
  }

  return (
    <>
      <Button
        type="button"
        size="sm"
        variant="outline"
        onClick={() =>
          void reauth().then((ok) => {
            if (!ok) return;
            setPassword("");
            setError(null);
            setOpen(true);
          })
        }
      >
        {label}
      </Button>
      <Box
        open={open}
        onClose={() => setOpen(false)}
        icon={KeyRoundIcon}
        title={label}
        description="改好以后，别的设备上都要重新登录，这台不用。"
        onSubmit={() => void submit()}
        footer={
          <>
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              取消
            </Button>
            <Button type="submit" disabled={password.length < MIN_PASSWORD || busy}>
              {busy && <Spinner aria-hidden />}
              保存
            </Button>
          </>
        }
      >
        <TextField label="新密码" type="password" autoComplete="new-password" value={password} onValueChange={setPassword} hint={`至少 ${MIN_PASSWORD} 个字符，别的不限`} />
        {error && <BoxError>{error}</BoxError>}
      </Box>
    </>
  );
}

function LinkButton({ link }: { link: () => Promise<Result> }) {
  const reauth = useReauth();
  const { busy, error, run } = useSubmit();
  return (
    <>
      <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => void reauth().then((ok) => ok && run(link))}>
        绑定
      </Button>
      {error && <span className="text-xs text-danger-text">{error}</span>}
    </>
  );
}

/** Back from Google while logged in: one more click links it (12 §3.4). */
export function ConfirmGoogle({ email, confirm, onClose }: { email: string; confirm: () => Promise<Result>; onClose: () => void }) {
  const { busy, error, run } = useSubmit();
  return (
    <Box
      open
      onClose={onClose}
      icon={LinkIcon}
      title="绑定刚才选的 Google 账号？"
      description={`以后用它也能登录 ${email}。`}
      onSubmit={() => void run(confirm).then((ok) => ok && onClose())}
      footer={
        <>
          <Button type="button" variant="outline" onClick={onClose}>
            取消
          </Button>
          <Button type="submit" disabled={busy}>
            {busy && <Spinner aria-hidden />}
            绑定
          </Button>
        </>
      }
    >
      {error && <BoxError>{error}</BoxError>}
    </Box>
  );
}

export function AccountPage({
  me,
  sessions,
  owns,
  contact,
  googleEnabled,
  actions,
}: {
  me: Me;
  sessions: Session[];
  /** What keeps the account from being closed. */
  owns: "environment" | "request" | null;
  contact: string | null;
  googleEnabled: boolean;
  actions: AccountActions;
}) {
  const reauth = useReauth();
  const guarded = (run: () => Promise<Result>) => async () => ((await reauth()) ? run() : "没有确认是你本人，什么都没改");
  return (
    <>
      <PageHeader title="账号" description={me.email} />
      <Section title="登录方式">
        <Rows label="登录方式">
          <Row title="邮箱" description={me.email} />
          <Row title="密码" description={me.hasPassword ? "已经设了" : "还没设，现在只能用 Google 登录"} actions={<PasswordButton me={me} save={actions.setPassword} />} />
          <Row
            title="Google"
            description={me.googleLinked ? (me.hasPassword ? "已经绑定，两种方式都能登录" : "已经绑定。要解绑，先设一个密码") : "没有绑定"}
            actions={
              me.googleLinked ? (
                <ConfirmButton label="解绑" disabled={!me.hasPassword} title="解绑 Google？" confirmLabel="解绑" run={guarded(actions.unlinkGoogle)}>
                  <p>以后用邮箱和密码登录。</p>
                </ConfirmButton>
              ) : (
                googleEnabled && <LinkButton link={actions.linkGoogle} />
              )
            }
          />
        </Rows>
      </Section>
      <Section title="登录中的设备" description="有不认识的，先让它退出，再改密码。">
        <Rows label="登录中的设备">
          {sessions.map((s) => (
            <Row
              key={s.id}
              title={
                <>
                  {s.client}
                  {s.current && <ToneBadge tone="success">这台</ToneBadge>}
                </>
              }
              description={
                <>
                  <span className="font-mono text-xs">{s.address}</span> · 最近用过 <Time at={s.lastUsedAt} />
                </>
              }
              actions={
                !s.current && (
                  <ConfirmButton label="退出" title={`让 ${s.client} 退出？`} confirmLabel="退出" run={() => actions.revokeSession(s.id)}>
                    <p>那台设备马上要重新登录。</p>
                  </ConfirmButton>
                )
              }
            />
          ))}
        </Rows>
      </Section>
      <Section title="危险操作" danger>
        <Rows>
          <Row
            title="注销账号"
            description={
              owns === "environment" ? (
                <>
                  你名下还有环境。先
                  <WriteToUs contact={contact} />
                  ，关掉它再来注销。
                </>
              ) : owns === "request" ? (
                "你还有一份申请在等批准。先在「我的环境」里撤回，再来注销。"
              ) : (
                "账号、登录方式和申请里写的用途都删掉，不能恢复。"
              )
            }
            actions={
              <ConfirmButton
                label="注销"
                variant="outline-danger"
                danger
                disabled={owns !== null}
                title="注销账号？"
                confirmLabel="注销账号"
                typeToConfirm={{ what: "邮箱", value: me.email }}
                run={guarded(actions.deleteAccount)}
              >
                <p>马上退出所有设备。以后想再用，要重新注册、重新申请。</p>
              </ConfirmButton>
            }
          />
        </Rows>
      </Section>
    </>
  );
}
