// Moving a host's PVE objects to the new names (M11-07, 11 §5, §6; 09
// §10.3): third tier, the host name typed. Shown only while the host's
// HostConfig is in the old naming family (sdn.zone cczone).
import { migrateObjects } from "../api/ops";
import { useHost } from "../api/queries";
import type { Host } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { FollowGeneration, useFollowing, useWriteGate, type Ops } from "../components/ops";
import { Code } from "../components/status";
import { PreChecks } from "./HostTier3";

/** sdn.zone of a host set up before the rename (02 §2.1). */
export const LEGACY_ZONE = "cczone";

/** The three HostConfig steps the migration goes through (04 §15.4). */
export const MIGRATION_STEPS = ["SDNReady", "PoolsReady", "ObjectsMigrated"] as const;

/** The HostConfig's sdn.zone, when the spec says. */
function zoneOf(h: Host): string | undefined {
  const spec = h.config?.spec as { sdn?: { zone?: unknown } } | null | undefined;
  return typeof spec?.sdn?.zone === "string" ? spec.sdn.zone : undefined;
}

/** Whether the host's PVE objects still have the old names. */
export const legacyFamily = (h: Host) => zoneOf(h) === LEGACY_ZONE;

/** The button, or nothing on a host already in the new family. */
export function MigrateObjects({ h, ops, gate }: { h: Host; ops: Ops; gate: ReturnType<typeof useWriteGate> }) {
  const name = h.name ?? "";
  if (!legacyFamily(h)) return null;
  const st = h.config?.status;
  const notTrue = (st?.conditions ?? []).filter((c) => c.class === "Step" && c.status !== "True").map((c) => c.type ?? "");
  const converged = st?.observedGeneration === h.config?.generation && notTrue.length === 0;
  const why = !converged ? "宿主机配置还没收敛：步骤条件都为真之后再迁" : h.agentUpgrade?.running ? "agent 正在升级" : undefined;
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="把 PVE 上的对象迁到新名字"
      verb="迁移"
      hint="SDN 区域、平台 VNet、资源池、VM 的标记和名字、VM 防火墙的备注从 cc 换成 claudam；只做一次，迁过不能迁回"
      api="POST /api/v1/hosts/{h}/migrate-objects"
      name={name}
      what="宿主机名"
      disabled={why !== undefined}
      title={why}
      consequences={
        <>
          <ul className="list-disc pl-5">
            <li>
              控制面给这台宿主机发下一版配置：SDN 区域 <code className="font-mono">cczone</code> 换成 <code className="font-mono">claudam</code>、平台 VNet{" "}
              <code className="font-mono">ccplat</code> 换成 <code className="font-mono">plat</code>、资源池换成 <code className="font-mono">claudam-*</code>
              ，其余不变；agent 照常收敛（04 第 15.4 节）
            </li>
            <li className="text-warning-text">只做一次，迁过不能迁回</li>
            <li className="text-warning-text">接入点断一会儿：它的网卡从 ccplat 换到 plat 之后，agent 再应用一次 SDN 才通（沙箱里十几二十秒）；各组走 gwout，不断</li>
            <li>已交付的工作 VM 不改名（名字是租户机器的主机名），只改归属标记；网关、模板、接入点改名</li>
            <li>控制面先查：agent 的结构修订号不低于 5 且升级已确认、这台宿主机的配置已收敛、上面没有在开通、更新、删除的组和接入点、没有在建的模板；不满足就不发</li>
            <li>之后看 SDN、资源池、PVE 对象迁到新名字三个条件，都为真后再点「应用防火墙规则」，把宿主机防火墙规则的备注换成新前缀（09 第 10.3 节）</li>
          </ul>
          <PreChecks h={h} />
        </>
      }
      run={async (typed) => {
        const a = await migrateObjects(name, typed);
        return { kind: "done", body: <MigrationFollow host={name} generation={a.generation ?? 0} /> };
      }}
    />
  );
}

/** The new generation followed until the three steps are true. */
export function MigrationFollow({ host, generation }: { host: string; generation: number }) {
  const h = useHost(host);
  const st = h.data?.config?.status;
  const adopted = (st?.observedGeneration ?? 0) >= generation;
  const conds = MIGRATION_STEPS.map((t) => ({ type: t, c: (st?.conditions ?? []).find((c) => c.type === t) }));
  const done = adopted && conds.every((x) => x.c?.status === "True");
  useFollowing(adopted && !done);
  return (
    <div className="space-y-1" data-testid="migration-follow">
      <p className="text-success-text">已存为第 {generation} 版（新名字）</p>
      <FollowGeneration sent={generation} observed={st?.observedGeneration} />
      {adopted && (
        <ul className="space-y-0.5">
          {conds.map(({ type, c }) => (
            <li key={type} data-status={c?.status ?? "Unknown"}>
              <Code code={type} kind="condition" />：{c?.status === "True" ? "做完了" : <Code code={c?.reason ?? "InProgress"} kind="reason" />}
              {c?.status !== "True" && c?.message && <span className="ml-1 text-xs text-muted-foreground">{c.message}</span>}
            </li>
          ))}
        </ul>
      )}
      {done && <p className="text-warning-text">三段都做完了：点「应用防火墙规则（带自动回退）」，把宿主机防火墙规则的备注换成新前缀</p>}
    </div>
  );
}
