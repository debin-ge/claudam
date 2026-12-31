// Templates on each host (11 §5 "模板"): role, phase, the step it is on,
// who uses it and whether it is a default (usedBy, default); declaring a
// template, retrying a stuck one and retiring one (TemplateOps).
import { useMeta, useTemplates } from "../api/queries";
import type { Condition, Meta, TemplateRow } from "../api/types";
import { Code, conditionRunning, Conditions, Fold, Loaded, None, PageHeader, Phase, RawJSON, Section } from "../components/status";
import { Badge } from "../components/ui/badge";
import { roleLabels } from "../lib/labels";
import { CreateTemplate, TemplateDelete, TemplateRetry } from "./TemplateOps";

/** The first step condition that is not done, for "卡在哪一步". */
function stuckAt(t: TemplateRow): Condition | undefined {
  const st = t.status;
  if (!st || st.observedGeneration !== t.generation) return undefined;
  return (st.conditions ?? []).find((c) => c.class === "Step" && c.status !== "True");
}

export function TemplatesPage() {
  const templates = useTemplates();
  const meta = useMeta();
  return (
    <>
      <PageHeader title="模板" description="建 VM 用的镜像模板，每台宿主机各有一套。被组或接入点用着、或是默认模板的，不能删。" />
      <Section title="建模板" description="控制面定名字、VMID 和构建地址；agent 下载镜像、校验、装好后转成模板，在下面的列表里等它变成「正常」。">
        <CreateTemplate />
      </Section>
      <Loaded q={templates}>
        {(l) => {
          const rows = l.templates ?? [];
          if (rows.length === 0)
            return (
              <Section title="模板">
                <None text="还没有模板" />
              </Section>
            );
          const hosts = [...new Set(rows.map((t) => t.host ?? ""))];
          return hosts.map((h) => {
            const mine = rows.filter((t) => t.host === h);
            return (
              <Section key={h} title={h} aside={`${mine.length} 个模板`}>
                <ul className="divide-y">
                  {mine.map((t) => (
                    <TemplateItem key={`${t.name}`} t={t} meta={meta.data} />
                  ))}
                </ul>
              </Section>
            );
          });
        }}
      </Loaded>
    </>
  );
}

function TemplateItem({ t, meta }: { t: TemplateRow; meta: Meta | undefined }) {
  const stuck = stuckAt(t);
  const behind = t.generation != null && (t.observedGeneration == null || t.observedGeneration < t.generation);
  const used = t.usedBy?.tenants ?? 0;
  const ap = t.usedBy?.accessPoint ?? null;
  const live = t.state !== "Absent";
  const failed = (stuck?.status === "False" && !conditionRunning(stuck)) || t.phase === "Failed" || t.phase === "Blocked";
  return (
    <li className="grid gap-x-6 gap-y-2 py-3.5 text-sm first:pt-0 last:pb-0 md:grid-cols-[minmax(0,1fr)_auto]">
      <div className="min-w-0 space-y-1.5">
        <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          <span className="font-mono font-semibold">{t.name}</span>
          <Badge variant="outline" title={t.role}>
            {roleLabels[t.role ?? ""] ?? t.role}
          </Badge>
          {t.default && <Badge variant="secondary">默认模板</Badge>}
          {t.phase ? <Phase code={t.phase} /> : <span className="text-muted-foreground">agent 还没报</span>}
          {t.state === "Absent" && <span className="text-muted-foreground">（已声明删除）</span>}
          <span className="text-xs text-muted-foreground tabular-nums">VM {t.vmid}</span>
        </div>
        {behind && <p className="text-progress-text">等 agent 采纳第 {t.generation} 版</p>}
        {stuck && (
          <p className={stuck.status === "False" && !conditionRunning(stuck) ? "text-danger-text" : "text-progress-text"}>
            卡在 <Code code={stuck.type} kind="condition" />：<Code code={stuck.reason} kind="reason" />
            {stuck.message && <span className="ml-1 break-all whitespace-pre-wrap">{stuck.message}</span>}
          </p>
        )}
        <p className="text-muted-foreground">
          {used > 0 ? `${used} 组用着` : "没有组用"}
          {ap ? `，接入点 ${ap} 用着` : ""}
          {t.default ? "，是默认模板" : ""}
          {used === 0 && ap === null && !t.default ? "：可以删" : ""}
        </p>
        {t.status && (
          <Fold label="看每一步的条件和清单">
            <Conditions meta={meta} kind="Template" conditions={t.status.conditions} generation={t.generation} observed={t.status.observedGeneration} />
            <RawJSON label="manifest" value={t.status.manifest} />
          </Fold>
        )}
      </div>
      {live && (
        <div className="flex flex-col items-start gap-2 md:max-w-sm md:items-end">
          {failed && <TemplateRetry t={t} />}
          <TemplateDelete t={t} />
        </div>
      )}
    </li>
  );
}
