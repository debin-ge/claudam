// A host's operations (11 §6). First tier: cordon, pause and resume,
// checks, retry, and lifting the proxy-swap breaker. Second tier, behind
// the typed host name: the default templates, and the two other retries
// and allow-bulk-delete, shown with the third tier (HostTier3)
// under "危险操作".
import { useState, type FormEvent } from "react";
import { allowBulkDelete, hostAction, hostRetry, putDefaultTemplates } from "../api/ops";
import type { Host, TemplateRow } from "../api/types";
import { PauseIcon } from "lucide-react";
import { ConfirmDialog, ConfirmOp, DeleteQuotaNote, FlappingNote } from "../components/confirm";
import { ChooseField, TextField } from "../components/form";
import { OpBar, OpButton, OpLine, OpOutcome, useOps, useWriteGate, type Gate, type Ops, type Outcome } from "../components/ops";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";

const asAction = async (p: Promise<{ actionId: string }>): Promise<Outcome> => ({ kind: "action", actionId: (await p).actionId });

export function HostActions({ h }: { h: Host }) {
  const name = h.name ?? "";
  const gate = useWriteGate({ host: name });
  // Cordon only marks the host in the control plane: a write block does not
  // refuse it (hosts.go), so it is greyed only for the session or read-only.
  const cordonGate = useWriteGate();
  const ops = useOps();
  const paused = h.config?.status?.paused?.active === true;
  return (
    <div>
      <OpBar gate={gate}>
        {h.cordoned ? (
          <OpButton
            ops={ops}
            gate={cordonGate}
            label="解除封存"
            verb="解除"
            hint="这台宿主机重新可以放新的组。只改控制面的标记，不下发给 agent"
            run={async () => {
              await hostAction<{ cordoned: boolean }>(name, "uncordon");
              return { kind: "done", body: <p className="text-success-text">已解除封存：可以放新的组</p> };
            }}
          />
        ) : (
          <OpButton
            ops={ops}
            gate={cordonGate}
            label="封存（不再放新组）"
            verb="封存"
            hint="控制面不再往这台宿主机放新的组；已有的组照常，随时可以解除。宿主机停止写入时也能做"
            run={async () => {
              await hostAction<{ cordoned: boolean }>(name, "cordon");
              return { kind: "done", body: <p className="text-success-text">已封存：不再放新的组，已有的照常</p> };
            }}
          />
        )}
        <OpButton
          ops={ops}
          gate={gate}
          label="立即巡检宿主机"
          verb="巡检"
          hint="agent 马上把全部巡检跑一遍，结果更新到「宿主机配置」的条件里；只检查，不改任何东西"
          run={() => asAction(hostAction(name, "run-checks"))}
        />
        <OpButton
          ops={ops}
          gate={gate}
          label="重试失败的步骤"
          verb="重试"
          hint="让 agent 重新做宿主机配置里失败或卡住的那一步（防火墙、宿主机设置），不等下一次自动重试"
          run={() => asAction(hostAction(name, "retry", { scope: "Steps" }))}
        />
        {paused && (
          <OpButton
            ops={ops}
            gate={gate}
            label="恢复 agent 的改动"
            verb="恢复"
            hint="提前结束暂停：agent 接着按声明改宿主机和上面的组"
            run={() => asAction(hostAction(name, "resume"))}
          />
        )}
        <PauseForm host={name} ops={ops} disabled={gate.disabled} paused={paused} />
        <OpButton
          ops={ops}
          gate={gate}
          label="恢复自动换代理"
          verb="恢复"
          hint="连续几个代理都不通时控制面熔断，停止给这台宿主机上的组自动换代理；恢复后停住的组会再试着换"
          run={async () => {
            await hostAction(name, "resume-proxy-swap");
            return { kind: "done", body: <p className="text-success-text">已恢复：停住的组会再试着换代理</p> };
          }}
          disabled={!h.proxySwap?.suspended}
          title="没有熔断：自动换代理照常"
        />
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

/** The second tier of a host: each asks for the host name typed. */
export function HostTier2({ name, ops, gate }: { name: string; ops: Ops; gate: Gate }) {
  const [count, setCount] = useState("");
  const [minutes, setMinutes] = useState("");
  const c = count.trim();
  const m = minutes.trim();
  const invalid =
    !/^\d+$/.test(c) || Number(c) < 1 || Number(c) > 240
      ? "删除次数填 1 到 240"
      : !/^\d+$/.test(m) || Number(m) < 1 || Number(m) > 60
        ? "有效期填 1 到 60 分钟"
        : null;
  return (
    <>
      <ConfirmOp
        ops={ops}
        gate={gate}
        label="恢复自动纠正"
        verb="恢复"
        hint="同一项一小时内被纠正超过 5 次时 agent 停下只报告（Flapping）；这一下让它马上恢复纠正。先查清是什么在改它"
        api="POST /api/v1/hosts/{h}/actions/retry {scope: Flapping}"
        name={name}
        what="宿主机名"
        consequences={
          <ul className="list-disc pl-5">
            <FlappingNote />
            <li>作用在这台宿主机的 HostConfig 上（防火墙、宿主机设置）</li>
          </ul>
        }
        run={() => asAction(hostRetry(name, "Flapping"))}
      />
      <ConfirmOp
        ops={ops}
        gate={gate}
        label="放行被额度挡住的删除"
        verb="放行"
        hint="被删除额度（默认每小时 3 次）挡住的删除、重装接着做：挡住的 VM 会真的删掉"
        api="POST /api/v1/hosts/{h}/actions/retry {scope: DeleteQuota}"
        name={name}
        what="宿主机名"
        consequences={
          <ul className="list-disc pl-5">
            <DeleteQuotaNote />
          </ul>
        }
        run={() => asAction(hostRetry(name, "DeleteQuota"))}
      />
      <ConfirmOp
        ops={ops}
        gate={gate}
        label="临时放宽删除额度"
        verb="放宽"
        hint="在有效期内（最多 60 分钟），这台宿主机的删除、重装不受每小时 3 次的限制，最多填的次数；只在成批删除之前用"
        api="POST /api/v1/hosts/{h}/actions/allow-bulk-delete"
        name={name}
        what="宿主机名"
        invalid={invalid}
        onOpen={() => {
          setCount("");
          setMinutes("");
        }}
        consequences={
          <ul className="list-disc pl-5">
            <li>在有效期内，这台宿主机上的删除、重装工作 VM 不受删除额度（默认每小时最多 3 次）的限制，最多这么多次</li>
            <li className="text-warning-text">放宽之后发出的删除会一口气做完，删掉的不能恢复；只在要成批删除之前放宽，有效期给够用就行</li>
          </ul>
        }
        run={(typed) => asAction(allowBulkDelete(name, typed, Number(c), Number(m) * 60))}
      >
        <div className="grid grid-cols-2 gap-4">
          <TextField label="删除次数" value={count} onValueChange={setCount} inputMode="numeric" hint="1 到 240" />
          <TextField label="有效期（分钟）" value={minutes} onValueChange={setMinutes} inputMode="numeric" hint="1 到 60" />
        </div>
      </ConfirmOp>
    </>
  );
}

/** pause {durationSeconds 1..86400, note?}: asked in minutes. */
function PauseForm({ host, ops, disabled, paused }: { host: string; ops: Ops; disabled: boolean; paused: boolean }) {
  const [minutes, setMinutes] = useState("60");
  const [note, setNote] = useState("");
  const m = Number(minutes);
  const valid = /^\d+$/.test(minutes.trim()) && m >= 1 && m <= 1440;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!valid) return;
    const body = { durationSeconds: m * 60, ...(note.trim() && { note: note.trim() }) };
    void ops.run(`暂停 agent 的改动 ${m} 分钟`, () => asAction(hostAction(host, "pause", body)));
  };
  return (
    <OpLine
      title="暂停 agent 的改动"
      hint={`这段时间里 agent 只观察和回报，不改宿主机和上面的组；到点自己恢复${paused ? "（现在已经暂停：再发一次按新的时长算）" : ""}。防火墙回退和升级回滚不受影响`}
      warn={valid ? undefined : "分钟要填 1 到 1440"}
    >
      <form onSubmit={submit} className="flex flex-wrap items-center gap-2" aria-label="暂停 agent 的改动">
        <Input value={minutes} onChange={(e) => setMinutes(e.target.value)} inputMode="numeric" className="h-8 w-20" aria-label="暂停多少分钟" aria-invalid={valid ? undefined : true} />
        <span className="text-muted-foreground">分钟</span>
        <Input value={note} onChange={(e) => setNote(e.target.value)} autoComplete="off" className="h-8 w-48" aria-label="暂停备注" placeholder="备注（可不填）" />
        <Button type="submit" size="sm" variant="outline" disabled={disabled || ops.pending || !valid} aria-label="暂停 agent 的改动">
          <PauseIcon />
          暂停
        </Button>
      </form>
    </OpLine>
  );
}

/** PUT …/default-templates: the templates new tenants on the host are built from. */
export function DefaultTemplates({ host, templates }: { host: string; templates: TemplateRow[] }) {
  const gate = useWriteGate({ host });
  const ops = useOps();
  const current = (role: string) => templates.find((t) => t.role === role && t.default)?.name ?? "";
  // null: what the host has now, which follows the polled list.
  const [pickedGateway, setGateway] = useState<string | null>(null);
  const [pickedWork, setWork] = useState<string | null>(null);
  const gateway = pickedGateway ?? current("Gateway");
  const work = pickedWork ?? current("Work");
  const changed = gateway !== current("Gateway") || work !== current("Work");
  // The route takes both, every time (03 §4.6).
  const complete = gateway !== "" && work !== "";
  const [asking, setAsking] = useState(false);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (complete && changed && !gate.disabled) setAsking(true);
  };
  const send = () => {
    setAsking(false);
    void ops.run("设默认模板", async () => {
      await putDefaultTemplates(host, { gateway, work });
      setGateway(null);
      setWork(null);
      return { kind: "done", body: <p className="text-success-text">已设好：之后新开的组用这两个模板</p> };
    });
  };
  const pick = (role: "Gateway" | "Work", value: string, set: (v: string) => void) => (
    <ChooseField
      label={role === "Gateway" ? "默认网关模板" : "默认工作 VM 模板"}
      value={value}
      onValueChange={set}
      placeholder="还没设"
      triggerClassName="font-mono"
      items={templates
        .filter((t) => t.role === role && t.state !== "Absent")
        .map((t) => ({ value: t.name ?? "", label: `${t.name}${t.phase && t.phase !== "Ready" ? `（${t.phase}）` : ""}` }))}
    />
  );
  return (
    <form onSubmit={submit} className="space-y-3 text-sm" aria-label="默认模板">
      <div>
        <div className="font-medium">新组用的模板</div>
        <p className="text-xs text-muted-foreground">之后在这台宿主机上新开的组用这两个模板建；已有的组不变。两个每次都一起发</p>
      </div>
      <div className="flex flex-wrap gap-4">
        {pick("Gateway", gateway, setGateway)}
        {pick("Work", work, setWork)}
      </div>
      <OpBar gate={gate} inline>
        <Button type="submit" size="sm" variant="outline" disabled={gate.disabled || ops.pending || !changed || !complete}>
          设为默认…
        </Button>
        {!changed && <span className="text-xs text-muted-foreground">选了别的模板才能设</span>}
        {changed && !complete && <span className="text-xs text-muted-foreground">网关和工作 VM 两个都要选</span>}
      </OpBar>
      <OpOutcome ops={ops} />
      <ConfirmDialog
        open={asking && complete && changed && !gate.disabled}
        label="设为默认"
        heading="设默认模板"
        name={host}
        what="宿主机名"
        api="PUT /api/v1/hosts/{h}/default-templates"
        blocked={ops.pending}
        consequences={
          <ul className="list-disc space-y-1 pl-5">
            {([["网关", current("Gateway"), gateway], ["工作 VM", current("Work"), work]] as const).map(([role, from, to]) => (
              <li key={role}>
                {role}：{from === to ? <><code>{to}</code>，不变</> : <><code>{from || "还没设"}</code> 换成 <code>{to}</code></>}
              </li>
            ))}
            <li>之后在 {host} 上新开的组都用这两个模板建；已有的组不变</li>
          </ul>
        }
        onConfirm={send}
        onCancel={() => setAsking(false)}
      />
    </form>
  );
}
