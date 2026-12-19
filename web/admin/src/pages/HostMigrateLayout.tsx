// The layout migration of a host enrolled before the rename to claudam
// (11 §6, 04 §15.5): a tier-3 operation over SSH, followed on the host's
// enrollment like a reinstall.
import { useState, type ReactNode } from "react";
import { migrateLayout } from "../api/ops";
import { useHost } from "../api/queries";
import type { Host } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { useFollowing, type Ops, type useWriteGate } from "../components/ops";

/** The lowest agent schema revision that runs on both layouts (04 §15.5 step 1). */
export const MIN_LAYOUT_REVISION = 4;

export function MigrateLayout({
  h,
  ops,
  gate,
  disabled,
  title,
  checks,
}: {
  h: Host;
  ops: Ops;
  gate: ReturnType<typeof useWriteGate>;
  disabled: boolean;
  title?: string;
  checks?: ReactNode;
}) {
  const name = h.name ?? "";
  const rev = h.agent?.schemaRevision ?? 0;
  const tooOld = rev < MIN_LAYOUT_REVISION;
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="迁移到新布局"
      verb="迁移"
      hint="改名之前接入的宿主机（/etc/cc-agent、cc-agent.service）迁到 claudam-agent 的布局；已经是新布局的点了也不改什么"
      api="POST /api/v1/hosts/{h}/migrate-layout"
      name={name}
      what="宿主机名"
      disabled={disabled || tooOld}
      title={disabled ? title : tooOld ? `agent 的修订号是 ${rev}，要先升级到 ${MIN_LAYOUT_REVISION} 或更高` : undefined}
      consequences={
        <>
          <ul className="list-disc pl-5">
            <li>控制面用自己的 SSH 密钥登上宿主机，把目录、程序、单元和 PVE 用户换成新名字，再删掉旧的 PVE 用户和角色（04 第 15.5 节）</li>
            <li>中间停 agent 一会儿；宿主机上的 VM 照常跑，防火墙不变</li>
            <li>第 3 到 7 步失败的，控制面退回旧布局、起旧 agent；断在半路的，再点一次从断的地方往前做完</li>
            <li>宿主机上在试用期、有未决的防火墙事务、有在跑的升级或待应用的网络改动的，停在第一步，什么都不动</li>
          </ul>
          {checks}
        </>
      }
      run={async (typed) => {
        await migrateLayout(name, typed);
        return { kind: "done", body: <MigrateLayoutFollow host={name} /> };
      }}
    />
  );
}

/** The migration runs over SSH in the background: its steps show on the host. */
export function MigrateLayoutFollow({ host }: { host: string }) {
  const h = useHost(host);
  const e = h.data?.enrollment;
  // As for a reinstall: only once it has been seen running does "not
  // running" mean it ended.
  const [seen, setSeen] = useState(false);
  if (e?.running && !seen) setSeen(true);
  useFollowing(!seen || e?.running === true);
  return (
    <div className="space-y-1" data-testid="migrate-layout-follow">
      <p>已发出布局迁移；结果是事件 CP_HOST_LAYOUT_MIGRATED 或 CP_HOST_LAYOUT_MIGRATION_FAILED</p>
      <p className={!seen || e?.running ? "text-progress-text" : e?.error ? "break-all text-danger-text" : "text-success-text"}>
        {!seen ? "等迁移开始…" : e?.running ? `在跑：${e.step ?? ""}` : e?.error ? `停在 ${e.step ?? ""}：${e.error}` : `迁移完：${e?.step ?? ""}`}
      </p>
    </div>
  );
}
