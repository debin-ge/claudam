// A tenant's operations (11 §6). First tier: the actions and the power of
// the work VM (the 操作 card), the limits, the access key and the text sent
// to the tenant. Second tier, each behind a typed tenant id: in 接入, the
// login key (show and copy, generate, drop the stored private key); in the
// 危险操作 card, swap the proxy, rebuild the gateway, reset the work VM,
// revoke the key, the two other retries, the work VM's root password, and
// delete.
import { useEffect, useId, useState, type FormEvent, type ReactNode } from "react";
import { ClipboardCopyIcon, KeyRoundIcon, PowerIcon, PowerOffIcon, RotateCcwIcon, ShieldCheckIcon } from "lucide-react";
import {
  deleteTenant,
  dropLoginKey,
  generateAccessKey,
  patchTenant,
  putAccessKey,
  rebuildGateway,
  resetWork,
  revokeAccessKey,
  swapProxy,
  tenantAction,
  tenantCredentials,
  tenantLoginKey,
  tenantRetry,
  undeleteTenant,
} from "../api/ops";
import { useProxies, useTemplates } from "../api/queries";
import type { TenantDetail } from "../api/types";
import { AutoSoftware } from "../components/AutoSoftware";
import { ConfirmDialog, ConfirmOp, DeleteQuotaNote, FlappingNote } from "../components/confirm";
import { ChooseField, TextField } from "../components/form";
import { OpBar, OpButton, OpError, OpLine, OpOutcome, useOps, useWriteGate, type Gate, type Ops } from "../components/ops";
import { Fold } from "../components/status";
import { Button } from "../components/ui/button";
import { Field, FieldDescription, FieldLabel } from "../components/ui/field";
import { Textarea } from "../components/ui/textarea";
import { useDevMode } from "../lib/dev";
import { loginKeyFile, tenantMessage } from "../lib/tenantMessage";

/** Phases from which the tenant can no longer be changed (03 §4.5 PATCH, access-key). */
const DELETING = new Set(["PendingDeletion", "Deleting", "Deleted", "Purged"]);

/** Why PATCH, rebuild-gateway and reset-work would be refused (tenants.changeable). */
export function unchangeable(t: TenantDetail): string | undefined {
  if (t.spec == null) return "还没放到宿主机上";
  if (t.phase === "Unschedulable" || DELETING.has(t.phase ?? "")) return `${t.phase} 的组不能改`;
  return undefined;
}

function onHost(t: TenantDetail): string | undefined {
  if (!t.host || t.purgedAt) return "还没放到宿主机上";
  return undefined;
}

type Spec = {
  gateway?: { limits?: Record<string, number> };
  work?: { power?: string; diskLimits?: Record<string, number> };
};

const POWER: Record<string, string> = { Running: "开机", Stopped: "关机", Unmanaged: "不管" };

/**
 * The first tier, one operation a line: verify (two ways), restart the
 * gateway's services, retry the failed steps, undelete, and the work VM's
 * power (a generation, followed until adopted).
 */
export function TenantActions({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  const notOnHost = onHost(t);
  const why = unchangeable(t);
  const power = ((t.spec ?? {}) as Spec).work?.power ?? "";
  // A paid term that ran out: only a renewal starts the VM. The operator can
  // still lift their own stop, which otherwise keeps the user from renewing.
  const paused = !!t.term && !["Active", "PendingDelivery"].includes(t.term.state);
  const action = (name: "verify" | "restart-gateway-services" | "retry", body?: object) => async () => {
    const r = await tenantAction(id, name, body);
    return { kind: "action" as const, actionId: r.actionId };
  };
  const setPower = (p: "Running" | "Stopped" | "Unmanaged") => async () => {
    const r = await patchTenant(id, { work: { power: p } });
    return { kind: "generation" as const, generation: r.generation };
  };
  const powerButton = (p: "Running" | "Stopped" | "Unmanaged", label: string, icon?: ReactNode) => (
    <OpButton
      ops={ops}
      gate={gate}
      label={label}
      icon={icon}
      run={setPower(p)}
      disabled={!!why || power === p}
      title={why ?? (power === p ? `现在就是${POWER[p]}` : undefined)}
    />
  );
  return (
    <div>
      <OpBar gate={gate}>
        <OpButton
          ops={ops}
          gate={gate}
          label="自检网关和代理"
          verb="自检"
          icon={<ShieldCheckIcon />}
          hint="在网关 VM 里重跑一遍自检：服务、代理连不连得上、出口 IP。不打断租户，结果在下面跟到"
          run={action("verify")}
          disabled={!!notOnHost}
          title={notOnHost}
        />
        <OpButton
          ops={ops}
          gate={gate}
          label="自检（含工作 VM 出口）"
          verb="自检"
          icon={<ShieldCheckIcon />}
          hint="同上，再从工作 VM 里探测一次出口，这一项只当参考。不打断租户"
          run={action("verify", { includeWork: true })}
          disabled={!!notOnHost}
          title={notOnHost}
        />
        <OpButton
          ops={ops}
          gate={gate}
          label="重启网关里的服务"
          verb="重启"
          icon={<RotateCcwIcon />}
          hint="重启网关 VM 里的代理和转发服务，几秒钟；VM 本身不重启"
          warn="这一组的网络会断一下"
          run={action("restart-gateway-services")}
          disabled={!!notOnHost}
          title={notOnHost}
        />
        <OpButton
          ops={ops}
          gate={gate}
          label="重试失败的步骤"
          verb="重试"
          icon={<RotateCcwIcon />}
          hint="清掉失败计数，agent 从失败的那一步接着做；做好的步骤不重做"
          run={action("retry", { scope: "Steps" })}
          disabled={!!notOnHost}
          title={notOnHost}
        />
        {t.phase === "PendingDeletion" && (
          <OpButton
            ops={ops}
            gate={gate}
            label="取消删除（保留期内）"
            verb="取消删除"
            icon={<RotateCcwIcon />}
            hint={
              "组回到删除之前的样子，工作 VM 的电源恢复为之前的设置；保留期一过就删了，不能再取消" + (paused ? "。用户重新有 7 天续费期，并收到邮件" : "")
            }
            run={async () => {
              const r = await undeleteTenant(id);
              return { kind: "done", body: <p className="text-success-text">已撤销，现在是 {r.phase}</p> };
            }}
          />
        )}
        <OpLine
          title="工作 VM 的电源"
          hint={
            <>
              现在声明的是：<span className="font-medium text-foreground">{POWER[power] ?? "—"}</span>
              {power && <code className="ml-1 font-mono text-xs">{power}</code>}。关机时租户会断开，数据不动；「不管电源」就是 agent 不再替它开关机
            </>
          }
          why={
            gate.disabled
              ? undefined
              : (why ??
                (!paused
                  ? undefined
                  : t.term?.countdownPaused
                    ? "服务已到期。解除停机限制后机器仍关着，用户重新有 7 天续费期并收到邮件，续费后自动开机"
                    : "服务已到期，用户续费后自动开机"))
          }
        >
          {!paused ? (
            <>
              {powerButton("Running", "开机", <PowerIcon />)}
              {powerButton("Stopped", "关机（租户会断开）", <PowerOffIcon />)}
              {powerButton("Unmanaged", "不管电源")}
            </>
          ) : (
            t.term?.countdownPaused && <OpButton ops={ops} gate={gate} label="解除停机限制" run={setPower("Unmanaged")} disabled={!!why} title={why} />
          )}
        </OpLine>
      </OpBar>
      <OpOutcome ops={ops} observed={t.status?.observedGeneration} />
    </div>
  );
}

const LIMITS: [string, string][] = [
  ["maxConnections", "最多连接（64 到 8192）"],
  ["newTcpPerSecond", "每秒新 TCP 连接"],
  ["newUdpPerSecond", "每秒新 UDP 会话"],
];

const DISK_LIMITS: [string, string][] = [
  ["iopsRead", "读 IOPS"],
  ["iopsWrite", "写 IOPS"],
  ["mbpsRead", "读 MB/s"],
  ["mbpsWrite", "写 MB/s"],
  ["burstIopsRead", "突发读 IOPS"],
  ["burstIopsWrite", "突发写 IOPS"],
  ["burstMbpsRead", "突发读 MB/s"],
  ["burstMbpsWrite", "突发写 MB/s"],
  ["burstSeconds", "突发秒数"],
];

/** The gateway's limits and the work VM's disk limits: each answers a generation. */
export function TenantLimits({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const spec = (t.spec ?? {}) as Spec;
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  const why = unchangeable(t);
  return (
    <div>
      <OpBar gate={gate}>
        {why && <p className="text-xs text-muted-foreground">现在不能改：{why}</p>}
        <div className="grid gap-4 lg:grid-cols-2">
          <LimitsForm
            name="网关限额（gateway.limits）"
            title="网关限额"
            code="gateway.limits"
            note="租户经网关能开多少连接；改了就地生效"
            fields={LIMITS}
            current={spec.gateway?.limits}
            disabled={gate.disabled || ops.pending || !!why}
            onSubmit={(v) =>
              void ops.run("改网关限额", async () => ({ kind: "generation", generation: (await patchTenant(id, { limits: v })).generation }))
            }
          />
          <LimitsForm
            name="磁盘限速（work.diskLimits）"
            title="工作 VM 的磁盘限速"
            code="work.diskLimits"
            note="突发值不能小于持续值；就地改，不重做步骤"
            fields={DISK_LIMITS}
            current={spec.work?.diskLimits}
            disabled={gate.disabled || ops.pending || !!why}
            onSubmit={(v) =>
              void ops.run("改磁盘限速", async () => ({ kind: "generation", generation: (await patchTenant(id, { diskLimits: v })).generation }))
            }
          />
        </div>
      </OpBar>
      <OpOutcome ops={ops} observed={t.status?.observedGeneration} />
    </div>
  );
}

/**
 * The whole object (PATCH replaces it), prefilled from the spec. Values
 * are checked to be whole numbers here; ranges are the control plane's.
 */
function LimitsForm({
  name,
  title,
  code,
  note,
  fields,
  current,
  disabled,
  onSubmit,
}: {
  /** The form's accessible name. */
  name: string;
  title: string;
  code: string;
  note?: string;
  fields: [string, string][];
  current: Record<string, number> | undefined;
  disabled: boolean;
  onSubmit: (v: Record<string, number>) => void;
}) {
  const initial = () => Object.fromEntries(fields.map(([k]) => [k, current?.[k] != null ? String(current[k]) : ""]));
  const [values, setValues] = useState<Record<string, string>>(initial);
  const [bad, setBad] = useState<string | null>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const out: Record<string, number> = {};
    for (const [k, label] of fields) {
      const text = (values[k] ?? "").trim();
      if (!/^\d+$/.test(text)) return setBad(`${label} 要填正整数`);
      out[k] = Number(text);
    }
    setBad(null);
    onSubmit(out);
  };
  const changed = fields.some(([k]) => (values[k] ?? "") !== (current?.[k] != null ? String(current[k]) : ""));
  return (
    <form onSubmit={submit} className="space-y-3 rounded-lg border bg-canvas/40 p-4" aria-label={name}>
      <div className="space-y-0.5">
        <div className="flex flex-wrap items-baseline gap-2 text-sm font-medium">
          {title}
          <code className="font-mono text-xs font-normal text-muted-foreground">{code}</code>
        </div>
        {note && <p className="text-xs text-muted-foreground">{note}</p>}
      </div>
      <div className="grid gap-x-4 gap-y-3 sm:grid-cols-2">
        {fields.map(([k, label]) => (
          <TextField
            key={k}
            label={
              <>
                {label}
                <code className="font-mono text-[0.7rem] font-normal text-muted-foreground">{k}</code>
              </>
            }
            inputMode="numeric"
            value={values[k] ?? ""}
            onValueChange={(v) => setValues({ ...values, [k]: v })}
            className="h-8 tabular-nums"
          />
        ))}
      </div>
      {bad && <p className="text-sm text-danger-text">{bad}</p>}
      <div className="flex flex-wrap items-center gap-2">
        <Button type="submit" size="sm" disabled={disabled || !changed}>
          保存
        </Button>
        <Button type="button" size="sm" variant="ghost" disabled={!changed} onClick={() => setValues(initial())}>
          还原
        </Button>
        {!changed && <span className="text-xs text-muted-foreground">没改过；改了才能保存</span>}
      </div>
    </form>
  );
}

/** Register (or replace) the tenant's key, and copy the text for the tenant. */
export function AccessOps({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  const [key, setKey] = useState("");
  const field = useId();
  const has = Boolean(t.access?.key);
  const why = DELETING.has(t.phase ?? "") ? `${t.phase} 的组不能登记公钥` : undefined;
  const label = has ? "换租户公钥" : "登记租户公钥";
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const line = key.trim();
    if (line === "") return;
    void ops.run(label, async () => {
      const r = await putAccessKey(id, line);
      setKey("");
      return {
        kind: "done",
        body: (
          <p className="text-success-text">
            已登记 <code>{r.access?.key?.fingerprint}</code>，接入状态 <code>{r.access?.state}</code>；等它变成 Active，再等从外面测 Pass
          </p>
        ),
      };
    });
  };
  return (
    <div className="space-y-4 border-t pt-4">
      <form onSubmit={submit} className="space-y-2" aria-label="登记公钥">
        <Field className="gap-1.5">
          <FieldLabel htmlFor={field}>{has ? "换一把公钥" : "登记公钥"}</FieldLabel>
          <Textarea
            id={field}
            value={key}
            onChange={(e) => setKey(e.target.value)}
            rows={2}
            spellCheck={false}
            autoComplete="off"
            placeholder="ssh-ed25519 AAAA… alice@laptop"
            className="min-h-14 font-mono text-xs"
          />
          <FieldDescription className="text-xs">
            租户从接入点登录用的 SSH 公钥：一行 OpenSSH 格式，不收 RSA。{has && "换了以后旧的那把立即失效。"}
            {t.access?.key?.source === "generated" && "现在登记的是平台生成的那把；换成租户自己的以后，存着的私钥一起删掉。"}
          </FieldDescription>
        </Field>
        <OpBar gate={gate} inline>
          <Button type="submit" size="sm" variant="outline" disabled={gate.disabled || ops.pending || !!why || key.trim() === ""} title={gate.reason ?? why}>
            <KeyRoundIcon />
            {label}
          </Button>
          {why ? (
            <span className="text-xs text-muted-foreground">现在不能登记：{why}</span>
          ) : (
            key.trim() === "" && <span className="text-xs text-muted-foreground">先把公钥贴进上面的框</span>
          )}
        </OpBar>
      </form>
      <OpOutcome ops={ops} />
      <LoginKeyOps t={t} />
      <CopyMessage t={t} />
    </div>
  );
}

/**
 * The login key in 接入 (11 §5, 08 rule 5.18): show and copy the stored
 * private key, generate or regenerate the pair, drop the stored private
 * key. All second tier, each behind the typed tenant id.
 */
function LoginKeyOps({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  return (
    <div className="space-y-2" aria-label="登录密钥">
      <LoginKey t={t} />
      <OpBar gate={gate}>
        <GenerateLoginKey t={t} ops={ops} gate={gate} />
        {t.access?.key?.privateKeyStored && (
          <ConfirmOp
            ops={ops}
            gate={gate}
            label="删掉存着的登录私钥"
            verb="删掉"
            hint="交给租户之后可以删：控制面不再存这把私钥，之后这里看不到；公钥和接入都不受影响"
            api="DELETE /api/v1/tenants/{id}/credentials/access-key"
            name={id}
            what="组编号"
            consequences={
              <ul className="list-disc pl-5">
                <li>控制面删掉这一组平台生成的登录私钥，之后这一页看不到它，删了取不回</li>
                <li>登记的公钥和接入不受影响，租户手里的私钥照样能用</li>
                <li>租户丢了私钥只能重新生成，再把新的发给他</li>
              </ul>
            }
            run={async (typed) => {
              await dropLoginKey(id, typed);
              return { kind: "done", body: <p className="text-success-text">已删掉存着的登录私钥</p> };
            }}
          />
        )}
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

/** 09 §9.3, filled with this tenant's login and host key. */
function CopyMessage({ t }: { t: TenantDetail }) {
  const text = tenantMessage(t.access, t.id ?? undefined, t.services?.ports);
  const generated = t.access?.key?.source === "generated";
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);
  if (text === null)
    return <p className="text-xs text-muted-foreground">接入点给出登录方式和主机公钥之后，这里可以复制发给租户的内容</p>;
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          size="sm"
          variant="outline"
          onClick={() => {
            // Absent outside a secure context (plain http to an address).
            const clipboard = (navigator as { clipboard?: Clipboard }).clipboard;
            if (!clipboard) return setCopied("failed");
            clipboard.writeText(text).then(
              () => setCopied("ok"),
              () => setCopied("failed"),
            );
          }}
        >
          <ClipboardCopyIcon />
          复制发给租户的内容
        </Button>
        {copied === "ok" && <span className="text-xs text-success-text">已复制</span>}
        {copied === "failed" && <span className="text-xs text-warning-text">没复制上，从下面选中复制</span>}
        {t.access?.state !== "Active" && <span className="text-xs text-warning-text">接入还不是 Active，先别发</span>}
      </div>
      {generated && (
        <p className="text-xs text-muted-foreground">
          公钥是平台生成的：这段内容里没有私钥，私钥在「危险操作」里看、复制，和这段分两条发，最好走两个渠道（09 第 9.2 节）
        </p>
      )}
      <Fold label="看内容（用户名区分大小写，照原样发）">
        <pre className="overflow-auto rounded-lg border bg-canvas p-3 font-mono text-xs" data-testid="tenant-message">
          {text}
        </pre>
      </Fold>
    </div>
  );
}

// ---------- the second tier ----------

/** Present templates of a role on the tenant's host, to rebuild with. */
function TemplatePick({
  host,
  role,
  current,
  value,
  onChange,
}: {
  host: string | null | undefined;
  role: "Gateway" | "Work";
  current: string | undefined;
  value: string;
  onChange: (v: string) => void;
}) {
  const templates = useTemplates();
  const names = (templates.data?.templates ?? []).filter((x) => x.host === host && x.role === role && x.state === "Present").map((x) => x.name ?? "");
  return (
    <ChooseField
      label={role === "Gateway" ? "网关模板" : "工作 VM 模板"}
      value={value}
      onValueChange={onChange}
      items={[
        { value: "", label: `不换（现在是 ${current || "—"}）` },
        ...names.filter((n) => n !== current).map((n) => ({ value: n, label: <span className="font-mono">{n}</span> })),
      ]}
      hint="只列这台宿主机上做好了的模板"
    />
  );
}

type TenantSpec = { templates?: { gateway?: string; work?: string } };

/**
 * Rebuilds the gateway VM, from another template if one is picked. A line
 * of 危险操作 with `hint` and `verb`; a plain button where 服务 needs a
 * newer template first.
 */
export function RebuildGateway({ t, ops, gate, hint, verb }: { t: TenantDetail; ops: Ops; gate: Gate; hint?: ReactNode; verb?: string }) {
  const id = t.id ?? "";
  const why = unchangeable(t);
  const spec = (t.spec ?? {}) as TenantSpec;
  const [template, setTemplate] = useState("");
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="重建网关 VM"
      verb={verb}
      hint={hint}
      api="POST /api/v1/tenants/{id}/actions/rebuild-gateway"
      name={id}
      what="组编号"
      disabled={!!why}
      title={why}
      onOpen={() => setTemplate("")}
      consequences={
        <ul className="list-disc pl-5">
          <li>网关代次加一：网关 VM 删掉重建，这一组的网络中断几分钟</li>
          <li>代理、出口 IP、工作 VM 和上面的数据不动</li>
        </ul>
      }
      run={async () => ({ kind: "generation", generation: (await rebuildGateway(id, template || undefined)).generation })}
    >
      <TemplatePick host={t.host} role="Gateway" current={spec.templates?.gateway} value={template} onChange={setTemplate} />
    </ConfirmOp>
  );
}

/**
 * The 危险操作 card: each behind the typed tenant id, one a line, in one
 * result area. Each answers as 11 §5 says: a generation, a new state
 * (delete, revoke), an action id (the two retries).
 */
export function TenantTier2({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  const why = unchangeable(t);
  const notOnHost = onHost(t);
  const spec = (t.spec ?? {}) as TenantSpec;
  const [workTemplate, setWorkTemplate] = useState("");
  const [graceHours, setGraceHours] = useState("");
  const gone = t.phase === "Deleting" || t.phase === "Deleted" || t.phase === "Purged";
  const grace = graceHours.trim();
  const graceBad = grace !== "" && (!/^\d+$/.test(grace) || Number(grace) > 720) ? "保留期填 0 到 720 小时，空着用控制面的默认" : null;
  const retry = (scope: "Flapping" | "DeleteQuota") => async () => ({ kind: "action" as const, actionId: (await tenantRetry(id, scope)).actionId });
  return (
    <div>
      <OpBar gate={gate}>
        <SwapProxy t={t} ops={ops} gate={gate} />
        <RebuildGateway t={t} ops={ops} gate={gate} hint="网关 VM 删掉重建，这一组断网几分钟；代理、出口 IP、工作 VM 和上面的数据都不动" verb="重建" />
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="重装工作 VM（清空数据）"
          verb="重装"
          hint="工作 VM 删掉重装，上面的数据全部清掉、不能恢复；生成新的 root 密码，交付前自动装全部安装项"
          api="POST /api/v1/tenants/{id}/actions/reset-work"
          name={id}
          what="组编号"
          wide
          disabled={!!why}
          title={why}
          onOpen={() => setWorkTemplate("")}
          consequences={
            <ul className="list-disc pl-5">
              <li className="font-medium text-danger-text">工作 VM 删掉重装，上面的数据全部清掉，不能恢复</li>
              <li>生成新的 root 密码；计入删除额度</li>
              <li>接入点上这一组的账号先撤掉，租户的会话断开；新的工作 VM 交付后自动加回，公钥不用重新登记，发给租户的内容不变</li>
              <li>交付之前自动装当时的全部安装项，各项用那时的内容；这一组单独改过的安装项不沿用</li>
            </ul>
          }
          run={async (typed) => ({ kind: "generation", generation: (await resetWork(id, typed, workTemplate || undefined)).generation })}
        >
          <TemplatePick host={t.host} role="Work" current={spec.templates?.work} value={workTemplate} onChange={setWorkTemplate} />
          <AutoSoftware />
        </ConfirmOp>
        {t.access?.key && (
          <ConfirmOp
            ops={ops}
            gate={gate}
            label="撤销租户公钥"
            verb="撤销"
            hint="接入点上这一组的账号撤掉，租户正在进行的会话立即断开；组本身不受影响，重新登记公钥就能恢复"
            api="DELETE /api/v1/tenants/{id}/access-key"
            name={id}
            what="组编号"
            consequences={
              <ul className="list-disc pl-5">
                <li>接入点上这一组的账号撤掉，租户正在进行的会话立即断开</li>
                <li>组本身不受影响；以后要恢复，重新登记公钥（09 第 9.4 节）</li>
              </ul>
            }
            run={async () => {
              await revokeAccessKey(id);
              return { kind: "done", body: <p className="text-success-text">已撤销：账号从接入点撤掉，会话断开</p> };
            }}
          />
        )}
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="恢复自动纠正"
          verb="恢复"
          hint="同一项被反复改回、agent 停了自动纠正（原因 Flapping）时，让它马上恢复；先查清是什么在改它"
          api="POST /api/v1/tenants/{id}/actions/retry · scope Flapping"
          name={id}
          what="组编号"
          disabled={!!notOnHost}
          title={notOnHost}
          consequences={
            <ul className="list-disc pl-5">
              <FlappingNote />
            </ul>
          }
          run={retry("Flapping")}
        />
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="放行被额度挡住的删除"
          verb="放行"
          hint="被删除额度挡住（DeleteQuotaExceeded）的删除和重装马上继续：挡住的 VM 会真的删掉"
          api="POST /api/v1/tenants/{id}/actions/retry · scope DeleteQuota"
          name={id}
          what="组编号"
          disabled={!!notOnHost}
          title={notOnHost}
          consequences={
            <ul className="list-disc pl-5">
              <DeleteQuotaNote />
            </ul>
          }
          run={retry("DeleteQuota")}
        />
        <RootPassword t={t} />
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="删除这一组"
          verb="删除"
          hint="默认有保留期：工作 VM 先关机，到期才删，期间可以取消；保留期填 0 就马上删、不能撤销"
          api="DELETE /api/v1/tenants/{id}"
          name={id}
          what="组编号"
          disabled={gone}
          title={gone ? `已经在删（${t.phase}）` : undefined}
          onOpen={() => setGraceHours("")}
          invalid={graceBad}
          consequences={
            t.phase === "Unschedulable" ? (
              <ul className="list-disc pl-5">
                <li>这一组还没放到宿主机上：直接清除，不用保留期，宿主机上没有要删的东西</li>
              </ul>
            ) : (
              <ul className="list-disc pl-5">
                <li>
                  有保留期：工作 VM 关机，组进 <code>PendingDeletion</code>，到期才删，期间可以「取消删除」
                </li>
                <li className="font-medium text-danger-text">保留期填 0：马上删，网关、工作 VM 和上面的数据都删掉，不能撤销</li>
                <li>接入点上这一组的账号撤掉；代理标为本轮已用，下一轮可复用；计入删除额度</li>
                {t.phase === "PendingDeletion" && <li>已经在保留期里：这次的保留期从现在重新算，填 0 就是马上删</li>}
              </ul>
            )
          }
          run={async (typed) => {
            const r = await deleteTenant(id, typed, grace === "" ? undefined : Number(grace) * 3600);
            return {
              kind: "done",
              body: (
                <p className="text-success-text">
                  现在是 <code>{r.phase}</code>
                  {r.deleteAfter && r.phase === "PendingDeletion" && <>，保留到 {new Date(r.deleteAfter).toLocaleString()}</>}
                </p>
              ),
            };
          }}
        >
          {t.phase !== "Unschedulable" && (
            <TextField
              label="保留几小时"
              inputMode="numeric"
              value={graceHours}
              onValueChange={setGraceHours}
              placeholder="默认"
              fieldClassName="max-w-xs"
              className="w-28"
              hint={grace === "" ? "用控制面的默认保留期（CLAUDAM_DELETE_GRACE，一般是 24 小时）" : grace === "0" ? "马上删" : graceBad ? "" : `保留 ${grace} 小时`}
            />
          )}
        </ConfirmOp>
      </OpBar>
      <OpOutcome ops={ops} observed={t.status?.observedGeneration} />
    </div>
  );
}

/** How long the root password stays on the page (11 §4.1). */
export const PASSWORD_SHOWN_MS = 30_000;

const PASSWORD = "显示工作 VM 的 root 密码";

/**
 * The work VM's root password, behind the typed tenant id. It lives only
 * in this component's state, never in the query cache, and goes after 30
 * seconds, on 隐藏, or when the page is left. No copy button: the
 * clipboard would keep it after the page hides it.
 */
function RootPassword({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const dev = useDevMode();
  // A GET: taken while read-only and from a write-blocked host, not with a read session.
  const base = useWriteGate({ readOnlyOK: true });
  const devOnly = dev !== null && !base.disabled;
  const gate = devOnly ? { disabled: true, reason: "开发环境不转发看密码的请求（11 第 8.1 节）" } : base;
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<unknown>(undefined);
  const [shown, setShown] = useState<{ password: string; until: number } | null>(null);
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
  const greyed = gate.disabled || t.spec == null;
  const fetchIt = (typed: string) => {
    setOpen(false);
    setPending(true);
    setError(undefined);
    tenantCredentials(id, typed).then(
      (r) => {
        setPending(false);
        setNow(Date.now());
        setShown({ password: r.password, until: Date.now() + PASSWORD_SHOWN_MS });
      },
      (err: unknown) => {
        setPending(false);
        setError(err);
      },
    );
  };
  return (
    <div className="space-y-2">
      <OpLine
        title={PASSWORD}
        tone="danger"
        hint="只在 PVE 控制台上应急登录时用：明文在这一页上显示 30 秒，每次看都记审计。只读时也能看（它是读接口）"
        why={
          devOnly ? (
            <span data-testid="gate">{gate.reason}</span>
          ) : !gate.disabled && t.spec == null ? (
            "还没放到宿主机上"
          ) : pending ? (
            "正在取…"
          ) : undefined
        }
      >
        <Button
          type="button"
          size="sm"
          variant="outline-danger"
          aria-expanded={open}
          aria-label={`${PASSWORD}…`}
          disabled={greyed || pending || shown !== null}
          title={gate.reason ?? (t.spec == null ? "还没放到宿主机上" : undefined)}
          onClick={() => setOpen(!open)}
        >
          显示…
        </Button>
      </OpLine>
      <ConfirmDialog
        open={open && !greyed}
        label={PASSWORD}
        name={id}
        what="组编号"
        api="GET /api/v1/tenants/{id}/credentials"
        consequences={
          <ul className="list-disc pl-5">
            <li>工作 VM 的 root 密码明文显示在这一页上，30 秒后隐藏</li>
            <li>这次查看记进审计日志；注意身后和屏幕共享</li>
          </ul>
        }
        onCancel={() => setOpen(false)}
        onConfirm={fetchIt}
      />
      {error !== undefined && <OpError error={error} />}
      {shown && (
        <div className="flex flex-wrap items-center gap-3 rounded-lg border border-warning-line bg-warning-soft px-3 py-2.5 text-sm">
          <span className="text-muted-foreground">root 密码</span>
          <code className="rounded bg-background px-2 py-0.5 font-mono select-all" data-testid="root-password">
            {shown.password}
          </code>
          <span className="text-xs text-warning-text">
            {Math.max(0, Math.ceil((shown.until - now) / 1000))} 秒后隐藏；不放复制按钮，免得它在剪贴板里留得比页面上久
          </span>
          <Button type="button" size="sm" variant="outline" className="ml-auto" onClick={hide}>
            隐藏
          </Button>
        </div>
      )}
    </div>
  );
}

/** Generate a login key (08 rule 5.18), replacing the registered key. */
function GenerateLoginKey({ t, ops, gate }: { t: TenantDetail; ops: Ops; gate: Gate }) {
  const id = t.id ?? "";
  const generated = t.access?.key?.source === "generated";
  const label = generated ? "重新生成登录密钥" : "生成登录密钥";
  const why = DELETING.has(t.phase ?? "") || t.purgedAt ? `${t.phase} 的组不能换公钥` : undefined;
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label={label}
      verb={generated ? "重新生成" : "生成"}
      hint={
        t.access?.key
          ? "平台生成一对新的登录密钥，替换现在登记的公钥：租户手里的私钥从此登不进新连接"
          : "平台生成一对登录密钥，公钥登记为这一组的租户公钥，私钥在下面看、复制"
      }
      api="POST /api/v1/tenants/{id}/actions/generate-access-key"
      name={id}
      what="组编号"
      disabled={!!why}
      title={why}
      consequences={
        <ul className="list-disc pl-5">
          <li>平台生成一对新的 ed25519 登录密钥，公钥替换现在登记的那把，私钥加密存在控制面</li>
          {t.access?.key && <li className="text-warning-text">租户手里的私钥从此登不进新连接；已经连着的会话不断，怀疑泄露请先撤销公钥</li>}
          <li>新的私钥要再发给租户：在「显示登录私钥」里看、复制</li>
        </ul>
      }
      run={async (typed) => {
        const r = await generateAccessKey(id, typed);
        return {
          kind: "done",
          body: (
            <p className="text-success-text">
              已生成 <code>{r.access?.key?.fingerprint}</code>，接入状态 <code>{r.access?.state}</code>；私钥在「显示登录私钥」里看
            </p>
          ),
        };
      }}
    />
  );
}

/** How long the login private key stays on the page (11 §4.1). */
export const LOGIN_KEY_SHOWN_MS = 60_000;

const LOGIN_KEY = "显示登录私钥";

/**
 * The login private key the platform generated (08 rule 5.18), behind the
 * typed tenant id, like the root password: only in this component's state,
 * never in the query cache, gone after 60 seconds, on 隐藏, or when the
 * page is left. It has a copy button because it is meant to be passed on;
 * the clipboard keeps it, which 11 §4.1 accepts and the box says.
 */
function LoginKey({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const dev = useDevMode();
  // A GET: taken while read-only and from a write-blocked host, not with a read session.
  const base = useWriteGate({ readOnlyOK: true });
  const devOnly = dev !== null && !base.disabled;
  const gate = devOnly ? { disabled: true, reason: "开发环境不转发看私钥的请求（11 第 8.1 节）" } : base;
  const stored = t.access?.key?.privateKeyStored === true;
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<unknown>(undefined);
  const [shown, setShown] = useState<{ key: string; fingerprint: string; fileName: string; until: number } | null>(null);
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const hide = () => {
    setShown(null);
    setCopied(null);
  };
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
  const notStored = t.access?.key ? "控制面没存着这一组的登录私钥（是登记的公钥，或已经删掉）" : "这一组没有登记公钥";
  const greyed = gate.disabled || !stored;
  const fetchIt = (typed: string) => {
    setOpen(false);
    setPending(true);
    setError(undefined);
    tenantLoginKey(id, typed).then(
      (r) => {
        setPending(false);
        setNow(Date.now());
        setCopied(null);
        setShown({ key: r.privateKey, fingerprint: r.fingerprint, fileName: r.fileName, until: Date.now() + LOGIN_KEY_SHOWN_MS });
      },
      (err: unknown) => {
        setPending(false);
        setError(err);
      },
    );
  };
  const copy = () => {
    if (!shown) return;
    // Absent outside a secure context (plain http to an address).
    const clipboard = (navigator as { clipboard?: Clipboard }).clipboard;
    if (!clipboard) return setCopied("failed");
    clipboard.writeText(shown.key).then(
      () => setCopied("ok"),
      () => setCopied("failed"),
    );
  };
  return (
    <div className="space-y-2">
      <OpLine
        title={LOGIN_KEY}
        tone="danger"
        hint="平台替这一组生成的登录私钥，转给租户用：显示 60 秒，可以复制，每次看都记审计。只读时也能看（它是读接口）"
        why={
          devOnly ? (
            <span data-testid="gate">{gate.reason}</span>
          ) : !gate.disabled && !stored ? (
            notStored
          ) : pending ? (
            "正在取…"
          ) : undefined
        }
      >
        <Button
          type="button"
          size="sm"
          variant="outline-danger"
          aria-expanded={open}
          aria-label={`${LOGIN_KEY}…`}
          disabled={greyed || pending || shown !== null}
          title={gate.reason ?? (!stored ? notStored : undefined)}
          onClick={() => setOpen(!open)}
        >
          显示…
        </Button>
      </OpLine>
      <ConfirmDialog
        open={open && !greyed}
        label={LOGIN_KEY}
        name={id}
        what="组编号"
        api="GET /api/v1/tenants/{id}/credentials/access-key"
        consequences={
          <ul className="list-disc pl-5">
            <li>这一组的登录私钥显示在这一页上，60 秒后隐藏</li>
            <li className="text-warning-text">点「复制私钥」后它留在这台电脑的剪贴板里，页面清不掉；发完复制一段别的内容把它盖掉</li>
            <li>这次查看记进审计日志；注意身后和屏幕共享</li>
          </ul>
        }
        onCancel={() => setOpen(false)}
        onConfirm={fetchIt}
      />
      {error !== undefined && <OpError error={error} />}
      {shown && (
        <div className="space-y-2 rounded-lg border border-warning-line bg-warning-soft px-3 py-2.5 text-sm">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-muted-foreground">登录私钥</span>
            <code className="font-mono text-xs">{shown.fingerprint}</code>
            <span className="text-xs text-muted-foreground">
              让租户存成 <code className="font-mono">~/.ssh/{shown.fileName || loginKeyFile(id)}</code>，<code className="font-mono">chmod 600</code>
            </span>
          </div>
          <pre className="overflow-auto rounded bg-background p-2 font-mono text-xs select-all" data-testid="login-key">
            {shown.key}
          </pre>
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" size="sm" variant="outline" onClick={copy}>
              <ClipboardCopyIcon />
              复制私钥
            </Button>
            {copied === "ok" && <span className="text-xs text-success-text">已复制；发完把剪贴板盖掉</span>}
            {copied === "failed" && <span className="text-xs text-warning-text">没复制上，从上面选中复制</span>}
            <span className="text-xs text-warning-text">{Math.max(0, Math.ceil((shown.until - now) / 1000))} 秒后隐藏</span>
            <Button type="button" size="sm" variant="outline" className="ml-auto" onClick={hide}>
              隐藏
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}

/** Swap the proxy: the lowest Free one, or one picked from the Free list. */
function SwapProxy({ t, ops, gate }: { t: TenantDetail; ops: Ops; gate: Gate }) {
  const id = t.id ?? "";
  const why = unchangeable(t);
  const [pick, setPick] = useState("auto");
  const [noneFree, setNoneFree] = useState(false);
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="换一个代理（出口 IP 会变）"
      verb="换代理"
      hint="网络中断几十秒，出口 IP 会变；旧代理在下一轮可复用"
      api="PATCH /api/v1/tenants/{id} · proxy"
      name={id}
      what="组编号"
      disabled={!!why}
      title={why}
      onOpen={() => {
        setPick("auto");
        setNoneFree(false);
      }}
      invalid={pick === "auto" && noneFree ? "代理池里没有空闲或可复用的代理" : null}
      consequences={
        <ul className="list-disc pl-5">
          <li>网络中断几十秒，出口 IP 会变</li>
          <li className="text-warning-text">
            旧代理{t.proxy ? <> #{t.proxy.id}</> : null} 标为本轮已用，下一轮可复用
          </li>
        </ul>
      }
      run={async () => ({
        kind: "generation",
        generation: (await swapProxy(id, pick === "auto" ? "auto" : { id: Number(pick) })).generation,
      })}
    >
      <ProxyPick value={pick} onChange={setPick} onNoneFree={setNoneFree} />
    </ConfirmOp>
  );
}

/** Show the next round only when this one is exhausted. The server rechecks at assignment. */
function ProxyPick({ value, onChange, onNoneFree }: { value: string; onChange: (v: string) => void; onNoneFree: (none: boolean) => void }) {
  const pool = useProxies("");
  const available = (pool.data ?? []).filter((p) => !p.inUse && p.state === "Free");
  const nextRound = pool.isSuccess && available.length === 0;
  const rows = nextRound ? pool.data.filter((p) => !p.inUse && p.state === "Used") : available;
  const none = pool.isSuccess && rows.length === 0;
  useEffect(() => onNoneFree(none), [none, onNoneFree]);
  return (
    <ChooseField
      label="换成哪个代理"
      value={value}
      onValueChange={onChange}
      items={[
        { value: "auto", label: nextRound ? "自动开启下一轮，取编号最小的可复用代理" : "自动：编号最小的空闲代理" },
        ...rows.map((p) => ({ value: String(p.id), label: <span className="font-mono">{`#${p.id} ${p.address}:${p.port}`}</span> })),
      ]}
      hint={nextRound ? `本轮已用完，下一轮可复用 ${rows.length} 个` : `空闲 ${pool.isSuccess ? rows.length : "…"} 个`}
    />
  );
}
