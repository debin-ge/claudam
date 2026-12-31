// The system page's 用户端 (11 §5 M14, 03 §4.13): whether the portal is on,
// registration (first tier), and its SMTP account and Google client (second
// tier with reauthentication; removing one has its name typed). The SMTP
// password and the client secret are write-only: password boxes never
// prefilled, only in the dialog's own state, emptied when a save goes out
// (as BackupRemote).
import { useState, type ReactNode } from "react";
import { CheckIcon, CopyIcon } from "lucide-react";
import { ApiError } from "../api/client";
import {
  deletePortalGoogle,
  deletePortalMail,
  putPortalGoogle,
  putPortalMail,
  setRegistration,
  testPortalMail,
  usePortalGoogle,
  usePortalMail,
  useRegistration,
  type MailTestAnswer,
  type PortalGoogle,
  type PortalMail,
  type PortalRegistration,
} from "../api/portal";
import { useStatus } from "../api/queries";
import { ConfirmOp } from "../components/confirm";
import { ChooseField, TextField } from "../components/form";
import { FormDialog } from "../components/FormDialog";
import { OpBar, OpButton, OpError, OpOutcome, useOps, useWriteGate, type Gate, type Ops } from "../components/ops";
import { Fields, Loaded, None, Section } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Spinner } from "../components/ui/spinner";
import { addressProblem, checkMail, emptyMail, fromMail, MAIL_FIELDS, mailBody, mailResults, usualPort, wantsPassword, type MailField, type MailFields } from "../lib/portal";

export function PortalSettings() {
  const enabled = useStatus().data?.portal?.enabled;
  return (
    <Section title="用户端" description="给外部用户用的网站：注册和登录、看自己的环境、购买和续费。下面三样在它打开之前就能配置（09 第 16 节）">
      <div className="space-y-6">
        {enabled === false && (
          <p className="text-sm text-warning-text" data-testid="portal-off">
            用户端还没打开：外面访问不到。打开用部署工具的 <code className="font-mono">portal-on</code>（09 第 16.3 节）
          </p>
        )}
        <Registration />
        <Mail />
        <Google />
      </div>
    </Section>
  );
}

function Part({ title, note, children }: { title: string; note: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="space-y-3 border-t pt-5 first:border-0 first:pt-0">
      <div>
        <h3 className="text-sm font-semibold">{title}</h3>
        <p className="text-xs text-muted-foreground">{note}</p>
      </div>
      {children}
    </section>
  );
}

// ---------- registration ----------

function RegistrationState({ r }: { r: PortalRegistration }) {
  if (r.pilotEnabled)
    return (
      <span>
        <Badge variant="progress">受限演练</Badge> 只有名单上的邮箱能注册。名单在宿主机上，这里不显示；结束演练用部署工具的 <code className="font-mono">portal-pilot --off</code>
      </span>
    );
  return r.open ? (
    <span>
      <Badge variant="success">开着</Badge> 任何人都能注册
    </span>
  ) : (
    <span>
      <Badge variant="neutral">关着</Badge> 不能注册新账号，已有的照常登录
    </span>
  );
}

function Registration() {
  const reg = useRegistration();
  const gate = useWriteGate();
  const ops = useOps();
  const turn = (open: boolean) => async () => {
    await setRegistration(open);
    return { kind: "done" as const, body: <p className="text-success-text">{open ? "已打开注册" : "已关掉注册"}</p> };
  };
  return (
    <Part title="注册" note="只管新账号，不影响已有的">
      <Loaded q={reg}>
        {(r) => (
          <div className="space-y-3">
            <Fields rows={[["现在", <RegistrationState r={r} />]]} />
            <OpBar gate={gate}>
              {r.open ? (
                <OpButton ops={ops} gate={gate} label="关掉注册" verb="关掉" hint="马上不能注册新账号，已经发出去、还没点的注册链接也用不了；已有的账号照常用" run={turn(false)} />
              ) : (
                <OpButton
                  ops={ops}
                  gate={gate}
                  label="打开注册"
                  verb="打开"
                  hint="任何人都能用邮箱或 Google 注册。注册后可选购产品，付款成功自动开通"
                  disabled={r.pilotEnabled}
                  title={r.pilotEnabled ? "受限演练还没结束" : undefined}
                  run={turn(true)}
                />
              )}
            </OpBar>
          </div>
        )}
      </Loaded>
      <OpOutcome ops={ops} />
    </Part>
  );
}

// ---------- SMTP ----------

const securityLabels = { tls: "TLS（一般是 465）", starttls: "STARTTLS（一般是 587）" } as const;

function Mail() {
  const mail = usePortalMail();
  const gate = useWriteGate();
  const ops = useOps();
  return (
    <Part title="邮件（SMTP）" note="注册、找回密码、验证码和通知都靠它。没配置时，这些在用户端不显示">
      <Loaded q={mail}>
        {(m) => (
          <div className="space-y-3">
            {m === null ? (
              <p>
                <None text="没配置" />
              </p>
            ) : (
              <Fields
                rows={[
                  ["服务器", <code className="font-mono break-all">{`${m.host}:${m.port}`}</code>],
                  ["加密", securityLabels[m.security]],
                  ["用户名", <span className="break-all">{m.username}</span>],
                  ["密码", m.passwordSet ? <Badge variant="neutral">已设（不显示）</Badge> : <span className="font-medium text-danger-text">没设</span>],
                  [
                    "发件人",
                    <span className="break-all">
                      {m.fromName && <>{m.fromName} · </>}
                      {m.from}
                    </span>,
                  ],
                ]}
              />
            )}
            <OpBar gate={gate} inline>
              <EditButton label={m === null ? "配置邮件" : "修改邮件"} ops={ops} gate={gate}>
                {(close) => <MailDialog stored={m} close={close} ops={ops} />}
              </EditButton>
              {m !== null && (
                <ConfirmOp
                  ops={ops}
                  gate={gate}
                  label="删掉邮件配置"
                  api="DELETE /api/v1/system/mail"
                  name="mail"
                  what="配置的名字"
                  consequences={
                    <ul className="list-disc pl-5">
                      <li className="text-danger-text">邮箱注册、找回密码、邮件验证码都用不了；已有的账号还能用密码或 Google 登录，忘了密码的登不进来</li>
                      <li>排着的通知最多等 24 小时，这段时间里没重新配好就不发了</li>
                      <li>存着的 SMTP 密码一起删掉</li>
                    </ul>
                  }
                  run={async (typed) => {
                    await deletePortalMail(typed);
                    return { kind: "done", body: <p className="text-success-text">已删掉邮件配置</p> };
                  }}
                />
              )}
            </OpBar>
          </div>
        )}
      </Loaded>
      <OpOutcome ops={ops} />
    </Part>
  );
}

/** A button and what it opens; mounted only while open, so closing drops the secret. */
function EditButton({ label, ops, gate, children }: { label: string; ops: Ops; gate: Gate; children: (close: () => void) => ReactNode }) {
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

const refusedField = (err: unknown): string | null => (err instanceof ApiError && typeof err.details.field === "string" ? err.details.field : null);

function Hint({ children, bad }: { children?: ReactNode; bad?: string | null }) {
  return (
    <div className="flex flex-wrap gap-x-3">
      {children && <span>{children}</span>}
      {bad && <span className="text-danger-text">{bad}</span>}
    </div>
  );
}

function MailDialog({ stored, close, ops }: { stored: PortalMail | null; close: () => void; ops: Ops }) {
  const [f, setF] = useState<MailFields>(() => (stored === null ? emptyMail : fromMail(stored)));
  const [password, setPassword] = useState("");
  const [to, setTo] = useState("");
  const [testing, setTesting] = useState(false);
  const [tested, setTested] = useState<MailTestAnswer | null>(null);
  const [refused, setRefused] = useState<unknown>(undefined);
  const p = checkMail(f, password, stored);
  const problem = Object.keys(p).length > 0 ? "还有没填好的" : null;
  const field = refusedField(refused);
  const named = field !== null && (MAIL_FIELDS as readonly string[]).includes(field) ? (field as MailField) : null;

  const changed = () => {
    setTested(null);
    setRefused(undefined);
  };
  const set =
    <K extends keyof MailFields>(k: K) =>
    (v: MailFields[K]) => {
      setF({ ...f, [k]: v });
      changed();
    };
  /** What the page finds wrong once something is typed, else what claudam-control refused. */
  const bad = (k: MailField, typed: boolean) => (typed && p[k]) || (named === k && refused instanceof ApiError ? `被拒：${refused.message}` : null);

  const test = async () => {
    if (testing || problem || addressProblem(to)) return;
    setTesting(true);
    changed();
    try {
      setTested(await testPortalMail({ ...mailBody(f, password), to: to.trim() }));
    } catch (err) {
      setRefused(err);
    }
    setTesting(false);
  };

  return (
    <FormDialog
      wide
      title={stored === null ? "配置邮件" : "修改邮件"}
      api="PUT /api/v1/system/mail"
      submit="保存"
      description="保存后马上用这一份发。密码只写不读，保存后不再显示。"
      invalid={problem}
      blocked={testing}
      onClose={close}
      shownElsewhere={(err) => refusedField(err) !== null}
      onSubmit={async () => {
        changed();
        const body = mailBody(f, password);
        // Emptied as the request goes out, whatever it answers.
        setPassword("");
        try {
          const m = await putPortalMail(body);
          close();
          void ops.run(stored === null ? "配置邮件" : "修改邮件", async () => ({
            kind: "done",
            body: (
              <p className="text-success-text">
                已保存：从 {m.host}:{m.port} 发，发件人 {m.from}
              </p>
            ),
          }));
        } catch (err) {
          // The rest of them the dialog shows itself.
          if (refusedField(err) !== null) setRefused(err);
          throw err;
        }
      }}
    >
      <div className="grid gap-4 sm:grid-cols-[1fr_auto_auto]">
        <TextField
          label="服务器"
          value={f.host}
          onValueChange={set("host")}
          mono
          placeholder="smtp.example.com"
          aria-invalid={bad("host", f.host !== "") ? true : undefined}
          hint={<Hint bad={bad("host", f.host !== "")} />}
        />
        <ChooseField
          label="加密"
          value={f.security}
          onValueChange={(v) => {
            const security = v === "starttls" ? "starttls" : "tls";
            // The usual port follows, a port of one's own stays.
            const port = f.port === "" || f.port === usualPort[f.security] ? usualPort[security] : f.port;
            setF({ ...f, security, port });
            changed();
          }}
          items={[
            { value: "tls", label: securityLabels.tls },
            { value: "starttls", label: securityLabels.starttls },
          ]}
        />
        <TextField
          label="端口"
          value={f.port}
          onValueChange={set("port")}
          inputMode="numeric"
          fieldClassName="w-28"
          aria-invalid={bad("port", true) ? true : undefined}
          hint={<Hint bad={bad("port", true)} />}
        />
      </div>
      <div className="grid gap-4 sm:grid-cols-2">
        <TextField label="用户名" value={f.username} onValueChange={set("username")} aria-invalid={named === "username" ? true : undefined} hint={<Hint bad={bad("username", false)}>一般就是邮箱地址</Hint>} />
        <TextField
          label="密码"
          type="password"
          autoComplete="new-password"
          data-1p-ignore
          value={password}
          onValueChange={(v) => {
            setPassword(v);
            changed();
          }}
          placeholder={wantsPassword(f, stored) ? "要填" : "留空：沿用原来的"}
          aria-invalid={named === "password" ? true : undefined}
          hint={<Hint bad={bad("password", stored !== null)}>很多邮箱要用单独的「应用密码」</Hint>}
        />
        <TextField label="发件地址" value={f.from} onValueChange={set("from")} aria-invalid={bad("from", f.from !== "") ? true : undefined} hint={<Hint bad={bad("from", f.from !== "")} />} />
        <TextField label="发件人名称（可不填）" value={f.fromName} onValueChange={set("fromName")} aria-invalid={bad("fromName", true) ? true : undefined} hint={<Hint bad={bad("fromName", true)}>收件人看到的名字</Hint>} />
      </div>
      <div className="space-y-2 rounded-lg border bg-canvas p-3">
        <div className="flex flex-wrap items-end gap-3">
          <TextField
            label="发一封测试邮件到"
            value={to}
            onValueChange={(v) => {
              setTo(v);
              changed();
            }}
            fieldClassName="min-w-56 flex-1"
          />
          <Button type="button" variant="outline" size="sm" disabled={testing || problem !== null || addressProblem(to) !== null} onClick={() => void test()}>
            {testing && <Spinner aria-hidden />}
            发测试邮件
          </Button>
        </div>
        <div className="text-xs text-muted-foreground" data-testid="mail-test">
          {testing ? (
            "正在发…（最多等 30 秒）"
          ) : tested ? (
            <span className={tested.result === "ok" ? "text-success-text" : "text-danger-text"}>
              {mailResults[tested.result] ?? tested.result}
              {tested.result !== "ok" && <code className="ml-1.5 font-mono">{tested.result}</code>}
              {tested.code !== undefined && <>，服务器回的是 {tested.code}</>}
              {tested.result === "ok" && "：到收件箱里看看，垃圾箱也看一下"}
            </span>
          ) : (
            "用上面填的发，不保存"
          )}
        </div>
        {named === "to" && refused instanceof ApiError && <p className="text-xs text-danger-text">被拒：{refused.message}</p>}
      </div>
      {refused !== undefined && field === null && !testing && <TestRefusal error={refused} />}
    </FormDialog>
  );
}

/** A test refused for no field of the form: a lost connection, a code not entered again. */
function TestRefusal({ error }: { error: unknown }) {
  return (
    <div data-testid="mail-refused">
      <OpError error={error} />
    </div>
  );
}

// ---------- Google ----------

function Google() {
  const google = usePortalGoogle();
  const gate = useWriteGate();
  const ops = useOps();
  return (
    <Part title="Google 登录" note="没配置时，用户端不显示 Google 按钮">
      <Loaded q={google}>
        {(g) => (
          <div className="space-y-3">
            <Fields
              rows={[
                ["客户端标识", g.clientId ? <code className="font-mono text-xs break-all">{g.clientId}</code> : <None text="没配置" />],
                ...(g.clientId ? [["客户端密钥", g.secretSet ? <Badge variant="neutral">已设（不显示）</Badge> : <span className="text-danger-text">没设</span>] as [string, ReactNode]] : []),
                ["回调地址", g.redirectUri ? <Callback uri={g.redirectUri} /> : <None text="用户端打开之后才有" />],
              ]}
            />
            <OpBar gate={gate} inline>
              <EditButton label={g.clientId ? "修改 Google 登录" : "配置 Google 登录"} ops={ops} gate={gate}>
                {(close) => <GoogleDialog stored={g} close={close} ops={ops} />}
              </EditButton>
              {g.clientId && (
                <ConfirmOp
                  ops={ops}
                  gate={gate}
                  label="删掉 Google 登录"
                  api="DELETE /api/v1/system/google-login"
                  name="google-login"
                  what="配置的名字"
                  consequences={
                    <ul className="list-disc pl-5">
                      <li className="text-danger-text">不能再用 Google 登录和注册。只绑了 Google、没设密码的用户，要先用「忘记密码」设一个密码才进得来</li>
                      <li>用户和 Google 的绑定留着：以后配回同一个客户端，又能用</li>
                    </ul>
                  }
                  run={async (typed) => {
                    await deletePortalGoogle(typed);
                    return { kind: "done", body: <p className="text-success-text">已删掉 Google 登录</p> };
                  }}
                />
              )}
            </OpBar>
          </div>
        )}
      </Loaded>
      <OpOutcome ops={ops} />
    </Part>
  );
}

function Callback({ uri }: { uri: string }) {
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
      <span className="block text-xs text-muted-foreground">在 Google 那边的「已获授权的重定向 URI」里登记这一条，一个字都不能差</span>
    </span>
  );
}

function GoogleDialog({ stored, close, ops }: { stored: PortalGoogle; close: () => void; ops: Ops }) {
  const [clientId, setClientId] = useState(stored.clientId ?? "");
  const [secret, setSecret] = useState("");
  const [refused, setRefused] = useState<unknown>(undefined);
  const id = clientId.trim();
  const needed = !stored.secretSet || id !== stored.clientId;
  const problem = !/^[A-Za-z0-9._-]{1,200}$/.test(id)
    ? "客户端标识照 Google 给的填"
    : secret !== "" && !/^[\x21-\x7e]{1,256}$/.test(secret)
      ? "客户端密钥里不能有空格"
      : secret === "" && needed
        ? stored.secretSet
          ? "换了客户端标识，密钥要重新填"
          : "客户端密钥要填"
        : null;
  const field = refusedField(refused);
  const text = refused instanceof ApiError ? `被拒：${refused.message}` : null;
  return (
    <FormDialog
      title={stored.clientId ? "修改 Google 登录" : "配置 Google 登录"}
      api="PUT /api/v1/system/google-login"
      submit="保存"
      description="保存后用户端马上显示 Google 按钮。密钥只写不读，保存后不再显示。先在 Google 那边建好「网页应用」的客户端，登记回调地址（09 第 16.1 节）。"
      invalid={problem}
      onClose={close}
      shownElsewhere={(err) => refusedField(err) !== null}
      onSubmit={async () => {
        setRefused(undefined);
        const body = { clientId: id, ...(secret !== "" && { clientSecret: secret }) };
        // Emptied as the request goes out, whatever it answers.
        setSecret("");
        try {
          await putPortalGoogle(body);
          close();
          void ops.run("保存 Google 登录", async () => ({ kind: "done", body: <p className="text-success-text">已保存：用户端现在有 Google 按钮</p> }));
        } catch (err) {
          setRefused(err);
          throw err;
        }
      }}
    >
      <TextField
        label="客户端标识"
        value={clientId}
        onValueChange={setClientId}
        mono
        placeholder="….apps.googleusercontent.com"
        hint={<Hint bad={field === "clientId" ? text : null} />}
      />
      <TextField
        label="客户端密钥"
        type="password"
        autoComplete="new-password"
        data-1p-ignore
        value={secret}
        onValueChange={setSecret}
        mono
        placeholder={needed ? "要填" : "留空：沿用原来的"}
        hint={<Hint bad={field === "clientSecret" ? text : null}>{needed ? "只写不读" : "留空就沿用原来的"}</Hint>}
      />
    </FormDialog>
  );
}
