// The second tier of an access point (11 §6), each behind the typed host
// name (not the access point's name): its settings (which set it up when
// there is none), rebuild, delete, and the two other retries.
import { useState } from "react";
import { accessPointScopedRetry, deleteAccessPoint, patchAccessPoint, rebuildAccessPoint, type AccessPointPatch } from "../api/ops";
import { useTemplates } from "../api/queries";
import type { AccessPoint } from "../api/types";
import { ConfirmOp, DeleteQuotaNote, FlappingNote } from "../components/confirm";
import { ChooseField, TextField } from "../components/form";
import { OpBar, OpOutcome, useOps, useWriteGate, type Gate, type Ops } from "../components/ops";

type APSpec = {
  state?: string;
  template?: string;
  sizes?: { cores?: number; memoryMiB?: number; diskGiB?: number };
  exposure?: { basePort?: number };
};

/** Present Access templates of the host. */
function useAccessTemplates(host: string): string[] {
  const templates = useTemplates();
  return (templates.data?.templates ?? []).filter((x) => x.host === host && x.role === "Access" && x.state === "Present").map((x) => x.name ?? "");
}

export function AccessPointTier2({ host, a }: { host: string; a: AccessPoint }) {
  const gate = useWriteGate({ host });
  const ops = useOps();
  const spec = (a.spec ?? {}) as APSpec;
  const deleting = spec.state === "Absent" ? "接入点正在删；删完以后可以用「设置接入点」建一个新的" : undefined;
  const templates = useAccessTemplates(host);
  const [template, setTemplate] = useState("");
  const asAction = (scope: "Flapping" | "DeleteQuota") => async () => ({
    kind: "action" as const,
    actionId: (await accessPointScopedRetry(host, scope)).actionId,
  });
  return (
    <div>
      <OpBar gate={gate}>
        <Settings host={host} spec={spec} ops={ops} gate={gate} disabled={deleting} />
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="重建接入点"
          verb="重建"
          hint="接入点的 VM 删掉重建，所有组的会话全断，租户重连即可；端口和主机公钥不变，发给租户的内容不用改"
          api="POST /api/v1/hosts/{h}/access-point/actions/rebuild"
          name={host}
          what="宿主机名"
          disabled={!!deleting}
          title={deleting}
          onOpen={() => setTemplate("")}
          consequences={
            <ul className="list-disc pl-5">
              <li>接入点代次加一：VM 删掉重建，所有组的会话全断，租户重连即可</li>
              <li>各组的端口、主机公钥、端口转发不变，发给租户的内容不用改</li>
            </ul>
          }
          run={async () => ({ kind: "generation", generation: (await rebuildAccessPoint(host, template || undefined)).generation })}
        >
          <ChooseField
            label="重建用的模板"
            value={template}
            onValueChange={setTemplate}
            triggerClassName="font-mono"
            hint="不换就用现在的模板重建"
            items={[{ value: "", label: `不换（现在是 ${spec.template || "—"}）` }, ...templates.filter((n) => n !== spec.template).map((n) => ({ value: n, label: n }))]}
          />
        </ConfirmOp>
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="删除接入点"
          verb="删除"
          hint="先删端口转发、再删接入点的 VM：所有租户都连不进来。以后再设置回来，端口和主机公钥都不变"
          api="DELETE /api/v1/hosts/{h}/access-point"
          name={host}
          what="宿主机名"
          disabled={!!deleting}
          title={deleting}
          consequences={
            <ul className="list-disc pl-5">
              <li className="text-danger-text">先删端口转发、再删接入点的 VM：所有租户都连不进来，正在进行的会话全断</li>
              <li>各组本身不受影响；不计入删除额度</li>
              <li>以后再「设置接入点」建回来，端口（basePort 没改的话）和各组的主机公钥都不变，租户那边不用改（09 第 9.4 节）</li>
            </ul>
          }
          run={async (typed) => ({ kind: "generation", generation: (await deleteAccessPoint(host, typed)).generation })}
        />
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="恢复自动纠正"
          verb="恢复"
          hint="端口转发一小时内被纠正太多次时 agent 停下只报告（Flapping）；这一下让它马上恢复纠正。先查清是什么在改 nat 表"
          api="POST /api/v1/hosts/{h}/access-point/actions/retry {scope: Flapping}"
          name={host}
          what="宿主机名"
          consequences={
            <ul className="list-disc pl-5">
              <FlappingNote />
              <li>端口转发 Flapping 多半是别的东西在改宿主机的 nat 表</li>
            </ul>
          }
          run={asAction("Flapping")}
        />
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="放行被额度挡住的删除"
          verb="放行"
          hint="被删除额度（默认每小时 3 次）挡住的删除、重建接着做：挡住的 VM 会真的删掉"
          api="POST /api/v1/hosts/{h}/access-point/actions/retry {scope: DeleteQuota}"
          name={host}
          what="宿主机名"
          consequences={
            <ul className="list-disc pl-5">
              <DeleteQuotaNote />
            </ul>
          }
          run={asAction("DeleteQuota")}
        />
      </OpBar>
      <OpOutcome ops={ops} observed={a.status?.observedGeneration} />
    </div>
  );
}

/** A host without an access point: set one up. */
export function CreateAccessPoint({ host }: { host: string }) {
  const gate = useWriteGate({ host });
  const ops = useOps();
  return (
    <div>
      <OpBar gate={gate}>
        <Settings host={host} spec={null} ops={ops} gate={gate} />
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

const FIELDS = [
  ["basePort", "端口段起点 basePort", "第 n 号位的组用 basePort + n"],
  ["cores", "CPU 核数", undefined],
  ["memoryMiB", "内存 MiB", undefined],
  ["diskGiB", "磁盘 GiB", "要和模板的一样"],
] as const;
type Field = (typeof FIELDS)[number][0];

function current(spec: APSpec | null, k: Field): string {
  const v = k === "basePort" ? spec?.exposure?.basePort : spec?.sizes?.[k];
  return v != null ? String(v) : "";
}

/**
 * PATCH …/access-point as a JSON Merge Patch: only what was changed is
 * sent. With spec null it sets the access point up: the template is
 * needed, the rest takes the control plane's defaults when left empty.
 */
function Settings({ host, spec, ops, gate, disabled }: { host: string; spec: APSpec | null; ops: Ops; gate: Gate; disabled?: string }) {
  const create = spec === null;
  const templates = useAccessTemplates(host);
  const initial = () => ({
    template: create ? "" : (spec.template ?? ""),
    ...(Object.fromEntries(FIELDS.map(([k]) => [k, current(spec, k)])) as Record<Field, string>),
  });
  const [v, setV] = useState(initial);
  const patch: AccessPointPatch = {};
  let bad: string | null = null;
  if (v.template !== (create ? "" : (spec.template ?? ""))) patch.template = v.template;
  for (const [k, label] of FIELDS) {
    const text = v[k].trim();
    if (text === current(spec, k)) continue;
    if (text === "") {
      if (!create) bad = `${label} 不能空着`;
      continue;
    }
    if (!/^\d+$/.test(text)) {
      bad = `${label} 要填正整数`;
      continue;
    }
    const n = Number(text);
    if (k === "basePort") patch.exposure = { basePort: n };
    else patch.sizes = { ...patch.sizes, [k]: n };
  }
  const portChanged = patch.exposure !== undefined;
  const invalid = bad ?? (create && !patch.template ? "要选一个 Access 模板" : !create && Object.keys(patch).length === 0 ? "没改任何一项" : null);
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label={create ? "设置接入点" : "改接入点设置"}
      verb={create ? undefined : "修改"}
      hint={create ? undefined : "改端口段、模板和规格。改端口段会让所有租户原来的登录方式失效；模板和规格到下一次重建才用上"}
      api="PATCH /api/v1/hosts/{h}/access-point"
      name={host}
      what="宿主机名"
      disabled={!!disabled}
      title={disabled}
      onOpen={() => setV(initial())}
      invalid={invalid}
      consequences={
        <ul className="list-disc pl-5">
          {create ? (
            <>
              <li>在这台宿主机上建平台接入点（一台 VM），名字由控制面定（ap-n）</li>
              <li>端口段不填用 20000 起（第 n 号位的组用 20000 + n）；规格不填用 2 核、2048 MiB、4 GiB</li>
              <li>建好以后已登记公钥的组自动开通账号；外面通不通要等测过</li>
            </>
          ) : (
            <>
              {portChanged ? (
                <li className="text-danger-text">改端口段：所有组的端口都变，租户原来的登录方式全部失效，要把新的登录方式和 known_hosts 一行重新发给每个租户（接入点页「导出发给各组的内容」）</li>
              ) : (
                <li>端口段不变，租户那边不受影响</li>
              )}
              {(patch.template !== undefined || patch.sizes !== undefined) && <li>模板和规格到下一次「重建接入点」时才用上</li>}
            </>
          )}
        </ul>
      }
      run={async () => {
        const r = await patchAccessPoint(host, patch);
        if (create)
          return {
            kind: "done",
            body: (
              <p className="text-success-text">
                已设置 <code>{r.name}</code>（第 {r.generation} 版），端口 <code>{r.endpoint?.ports}</code>；等它的阶段到 Ready
              </p>
            ),
          };
        return { kind: "generation", generation: r.generation ?? 0 };
      }}
    >
      <div className="space-y-4">
        <ChooseField
          label="接入点模板"
          value={v.template}
          onValueChange={(template) => setV({ ...v, template })}
          placeholder="选一个 Access 模板"
          triggerClassName="font-mono"
          items={[
            ...(create ? [] : [{ value: spec.template ?? "", label: `${spec.template || "—"}（现在的）` }]),
            ...templates.filter((n) => create || n !== spec.template).map((n) => ({ value: n, label: n })),
          ]}
        />
        <div className="grid grid-cols-2 gap-4">
          {FIELDS.map(([k, label, hint]) => (
            <TextField
              key={k}
              label={label}
              value={v[k]}
              onValueChange={(text) => setV({ ...v, [k]: text })}
              inputMode="numeric"
              placeholder={create ? "默认" : undefined}
              hint={hint}
            />
          ))}
        </div>
      </div>
    </ConfirmOp>
  );
}
