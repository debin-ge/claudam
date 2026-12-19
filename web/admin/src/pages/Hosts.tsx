// Hosts (11 §5): the list, and one host's detail. The detail's polling
// never reads facts from the agent; that is a button (rule 7).
import type { ReactNode } from "react";
import { Link, useParams } from "react-router";
import { RadioTowerIcon, ServerIcon, ShieldAlertIcon } from "lucide-react";
import { useHost, useHostFacts, useHosts, useMeta, useTemplates } from "../api/queries";
import type { Host, Meta, TemplateRow } from "../api/types";
import { ActionList } from "../components/ActionList";
import { EventTable } from "../components/EventTable";
import { Code, Conditions, Fields, Loaded, None, PageHeader, Phase, RawJSON, Section, Time } from "../components/status";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Badge } from "../components/ui/badge";
import { Button, buttonVariants } from "../components/ui/button";
import { Card } from "../components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../components/ui/empty";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { roleLabels } from "../lib/labels";
import { DefaultTemplates, HostActions } from "./HostOps";
import { HostTier3 } from "./HostTier3";

export function HostsPage() {
  const hosts = useHosts();
  return (
    <>
      <PageHeader title="宿主机" description="每台 PVE 宿主机跑一个 agent，按控制面的声明自己收敛。点名字看详情和操作；登记和接入不在界面里做（09 第 1 节）。" />
      <Loaded q={hosts}>
        {(l) =>
          (l.hosts ?? []).length === 0 ? (
            <Card>
              <Empty>
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <ServerIcon />
                  </EmptyMedia>
                  <EmptyTitle>还没有登记的宿主机</EmptyTitle>
                  <EmptyDescription>登记和接入不进界面，按 09 第 1 节做</EmptyDescription>
                </EmptyHeader>
              </Empty>
            </Card>
          ) : (
            <Card className="py-0">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="pl-6">名字</TableHead>
                    <TableHead>地址</TableHead>
                    <TableHead>阶段</TableHead>
                    <TableHead>连接</TableHead>
                    <TableHead>防火墙</TableHead>
                    <TableHead>调度</TableHead>
                    <TableHead>还能放</TableHead>
                    <TableHead>agent</TableHead>
                    <TableHead className="pr-6">自动换代理</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {(l.hosts ?? []).map((h) => (
                    <TableRow key={h.name}>
                      <TableCell className="pl-6">
                        <div className="flex items-center gap-2">
                          <Link to={`/hosts/${encodeURIComponent(h.name ?? "")}`} className="font-medium underline-offset-2 hover:underline">
                            {h.name}
                          </Link>
                          {h.writeBlocked && (
                            <Badge variant="danger" title={h.writeBlocked}>
                              停止写入
                            </Badge>
                          )}
                        </div>
                      </TableCell>
                      <TableCell className="font-mono text-xs">{h.address}</TableCell>
                      <TableCell>
                        <Phase code={h.phase} />
                      </TableCell>
                      <TableCell>
                        <Phase code={h.connection} kind="state" />
                      </TableCell>
                      <TableCell>
                        <Phase code={h.config?.status?.firewall?.state} kind="state" />
                      </TableCell>
                      <TableCell>
                        <div className="flex items-center gap-2">
                          {h.cordoned && <Badge variant="warning">已封存</Badge>}
                          {h.schedulable ? "可调度" : <span className="text-muted-foreground">不可调度</span>}
                        </div>
                      </TableCell>
                      <TableCell className="tabular-nums">{h.capacity ? `${h.capacity.tenantsFit ?? 0} 组` : "—"}</TableCell>
                      <TableCell className="py-1.5 leading-tight">
                        <code className="block font-mono text-xs">{h.agent?.version || "—"}</code>
                        <span className="text-xs text-muted-foreground">
                          <Time at={h.agent?.lastContactAt} />
                        </span>
                      </TableCell>
                      <TableCell className="pr-6">
                        {h.proxySwap?.suspended ? <Badge variant="danger">已熔断</Badge> : <span className="text-muted-foreground">正常</span>}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </Card>
          )
        }
      </Loaded>
    </>
  );
}

export function HostDetailPage() {
  const { name = "" } = useParams();
  const host = useHost(name);
  const meta = useMeta();
  const templates = useTemplates();
  return (
    <Loaded q={host}>{(h) => <HostDetail key={name} h={h} meta={meta.data} templates={(templates.data?.templates ?? []).filter((t) => t.host === name)} />}</Loaded>
  );
}

function usage(u: { limit?: number; used?: number; pending?: number } | null | undefined, unit: string) {
  if (!u) return "—";
  const free = (u.limit ?? 0) - (u.used ?? 0) - (u.pending ?? 0);
  return `上限 ${u.limit ?? 0} ${unit}，已用 ${u.used ?? 0}，待建 ${u.pending ?? 0}，余 ${free}`;
}

function HostDetail({ h, meta, templates }: { h: Host; meta: Meta | undefined; templates: TemplateRow[] }) {
  const name = h.name ?? "";
  const st = h.config?.status;
  const fw = st?.firewall;
  return (
    <>
      <PageHeader
        title={<span className="font-mono">{name}</span>}
        description={
          <>
            <Phase code={h.phase} />
            <Phase code={h.connection} kind="state" />
            {h.cordoned && <Badge variant="warning">已封存</Badge>}
            <span>
              地址 <code className="font-mono">{h.address}:{h.sshPort}</code> · 编号 {h.hostNumber} · 外网网桥 <code className="font-mono">{h.wanBridge}</code>
            </span>
          </>
        }
        actions={
          <Link to={`/hosts/${encodeURIComponent(name)}/access-point`} className={buttonVariants({ variant: "outline", size: "sm" })}>
            <RadioTowerIcon />
            看接入点
          </Link>
        }
      />
      {h.writeBlocked && (
        <Alert variant="danger">
          <ShieldAlertIcon />
          <AlertTitle>这台宿主机停止写入</AlertTitle>
          <AlertDescription>
            <span className="break-all">{h.writeBlocked}</span>
            <span>
              涉及这台宿主机的改动都会被拒绝（409 <code className="font-mono">HostWriteBlocked</code>，03 第 4.1 节「只读模式」）；封存和重装 agent 程序不受影响。
            </span>
          </AlertDescription>
        </Alert>
      )}

      <Section title="操作" description="一键就发，不用确认；每一项写了会做什么。发出之后在下面跟到结果。">
        <HostActions h={h} />
      </Section>

      <div className="grid gap-6 lg:grid-cols-2">
        <Section title="调度" description="控制面往哪台宿主机放新组时看的东西">
          <Fields
            rows={[
              ["封存", h.cordoned ? <span className="text-warning-text">已封存：不放新的组</span> : "没封存"],
              [
                "可调度",
                h.schedulable ? (
                  "是"
                ) : (
                  <div>
                    否
                    <ul className="text-muted-foreground">
                      {(h.unschedulableReasons ?? []).map((r) => (
                        <li key={r} className="break-all">
                          <Code code={r} kind="reason" />
                        </li>
                      ))}
                    </ul>
                  </div>
                ),
              ],
              ["还能放", h.capacity ? `${h.capacity.tenantsFit ?? 0} 组（空号位 ${h.capacity.slotsFree ?? 0}）` : "—"],
              ["CPU", usage(h.capacity?.cpu, "核")],
              ["内存", usage(h.capacity?.memory, "MiB")],
              ...Object.entries(h.capacity?.storage ?? {}).map(([k, u]): [string, string] => [`存储 ${k}`, usage(u, "GiB")]),
              [
                "自动换代理",
                h.proxySwap?.suspended ? (
                  <span className="text-danger-text">已熔断（连续失败 {h.proxySwap.failStreak ?? 0} 次）</span>
                ) : (
                  `没有熔断（连续失败 ${h.proxySwap?.failStreak ?? 0} 次）`
                ),
              ],
              ["默认模板", templates.filter((t) => t.default).map((t) => `${roleLabels[t.role ?? ""] ?? t.role} ${t.name}`).join("，") || "—"],
            ]}
          />
          <div className="mt-4 border-t pt-4">
            <DefaultTemplates host={name} templates={templates} />
          </div>
        </Section>

        <Section title="agent" description="宿主机上的 agent 程序：版本、联系、升级和接入的进度">
          <Fields
            rows={[
              ["版本", <code className="font-mono">{h.agent?.version || "—"}</code>],
              ["库结构版本", h.agent?.schemaRevision ?? "—"],
              ["最后联系", <Time at={h.agent?.lastContactAt} relative />],
              ["库标识", <code className="font-mono text-xs break-all">{h.agent?.storeId || "—"}</code>],
              ["启动标识", <code className="font-mono text-xs break-all">{h.agent?.bootId || "—"}</code>],
              ["升级", h.agentUpgrade?.running ? <span className="text-progress-text">在跑：升到 {h.agentUpgrade.version}</span> : "没在跑"],
              ["状态里的升级", st?.agent ? `${st.agent.state ?? ""}${st.agent.target ? ` → ${st.agent.target}` : ""}` : "—"],
              [
                "装 agent",
                h.enrollment?.running ? (
                  <span className="text-progress-text">在跑：{h.enrollment.step}</span>
                ) : h.enrollment?.error ? (
                  <span className="break-all text-danger-text">
                    停在 {h.enrollment.step}：{h.enrollment.error}
                  </span>
                ) : (
                  <code className="font-mono">{h.enrollment?.step || "—"}</code>
                ),
              ],
              ...((h.agent?.tooOldFor ?? []).length > 0
                ? [
                    [
                      "agent 太旧",
                      <ul>
                        {(h.agent?.tooOldFor ?? []).map((t, i) => (
                          <li key={i}>
                            <code className="font-mono">{t.kind}</code> {t.name} 要第 {t.minSchemaRevision} 版
                          </li>
                        ))}
                      </ul>,
                    ] as [string, ReactNode],
                  ]
                : []),
            ]}
          />
        </Section>
      </div>

      <Section
        title="宿主机配置"
        description="agent 按这份声明配宿主机（防火墙、内核、存储、SSH）。改它在下面的「危险操作」里"
        aside={
          st && (
            <span className="inline-flex items-center gap-1.5 text-xs">
              agent 报的阶段 <Phase code={st.phase} />
            </span>
          )
        }
      >
        {h.config ? (
          st ? (
            <div className="space-y-4">
              <Conditions meta={meta} kind="HostConfig" conditions={st.conditions} generation={h.config.generation} observed={st.observedGeneration} />
              <Fields
                rows={[
                  ["暂停开关", st.paused?.active ? <span className="text-warning-text">生效{st.paused.until && <>，到 <Time at={st.paused.until} /></>}</span> : "没生效"],
                  ["删除额度", `窗口内已删 ${st.deleteQuota?.usedInWindow ?? 0}，放行余 ${st.deleteQuota?.grantRemaining ?? 0}`],
                  ["开机于", <Time at={st.boot?.time} relative />],
                ]}
              />
            </div>
          ) : (
            <None text={`agent 还没报状态（已下发第 ${h.config.generation} 版）`} />
          )
        ) : (
          <None text="还没下发宿主机配置" />
        )}
      </Section>

      <div className="grid gap-6 lg:grid-cols-2">
        <Section title="防火墙" description="宿主机防火墙只经事务改：应用后要从外面确认，不确认 agent 到点自己回退">
          {fw ? (
            <Fields
              rows={[
                ["状态", <Phase code={fw.state} kind="state" />],
                ["待应用的改动", fw.pendingChange ? <span className="text-warning-text">有：要「应用防火墙规则」才生效</span> : "没有"],
                [
                  "进行中的事务",
                  fw.transaction ? (
                    <span className="inline-flex flex-wrap items-center gap-1.5">
                      <code className="font-mono">{fw.transaction.id}</code> <Phase code={fw.transaction.state} kind="state" />
                      {fw.transaction.firstEnable && " · 第一次启用"}
                    </span>
                  ) : (
                    "没有"
                  ),
                ],
                [
                  "上一次事务",
                  fw.lastTransaction ? (
                    <span className="inline-flex flex-wrap items-center gap-1.5">
                      <code className="font-mono">{fw.lastTransaction.id}</code> <Phase code={fw.lastTransaction.result} kind="state" />
                      {fw.lastTransaction.reason && <code className="font-mono text-xs text-muted-foreground">{fw.lastTransaction.reason}</code>}
                    </span>
                  ) : (
                    "—"
                  ),
                ],
                ["确认流程", h.firewallConfirm?.running ? <span className="text-progress-text">在跑（第 {h.firewallConfirm.attempt} 次）</span> : "没在跑"],
                [
                  "确认方式",
                  // CLAUDAM_EXTERNAL_CHECKS=off: the probes run from the host itself (03 §3.3).
                  h.firewallConfirm?.confirmedBy === "local" ? (
                    <span className="text-warning-text" data-testid="firewall-confirmed-by">
                      本机确认：外部确认关着，测不出把外面锁在门外
                    </span>
                  ) : h.firewallConfirm?.confirmedBy === "external" ? (
                    "从外面确认"
                  ) : (
                    "—"
                  ),
                ],
              ]}
            />
          ) : (
            <None text="agent 还没报防火墙的状态" />
          )}
        </Section>

        <Section title="指纹" description="接入时核对过、之后固定的身份">
          <Fields
            rows={[
              [
                "SSH 主机公钥",
                <ul>
                  {(h.sshHostKeyFingerprints ?? []).map((f) => (
                    <li key={f}>
                      <code className="font-mono text-xs break-all">{f}</code>
                    </li>
                  ))}
                </ul>,
              ],
              ["PVE 证书", <code className="font-mono text-xs break-all">{h.pveCertFingerprint || "—"}</code>],
              ["agent 证书", <code className="font-mono text-xs break-all">{h.agent?.certPin || "—"}</code>],
            ]}
          />
        </Section>
      </div>

      <Facts name={name} />

      <Section
        title="危险操作"
        description="每一项都要输入宿主机名确认（区分大小写）。改配置、防火墙、升级和重启之前，弹框里先列出 09 第 5 节要查的事；一次只动一台宿主机。"
        className="ring-danger-line"
      >
        <HostTier3 h={h} />
      </Section>

      <Section title="事件">
        <EventTable filter={{ host: name }} />
      </Section>

      <Section title="动作记录" description="发给这台宿主机 agent 的动作，新的在前">
        <ActionList filter={{ host: name }} />
      </Section>

      <Section title="原文" description="控制面存的声明和 agent 报的状态，原样">
        <div className="space-y-2">
          <RawJSON label="spec" value={h.config?.spec} />
          <RawJSON label="status" value={h.config?.status} />
        </div>
      </Section>
    </>
  );
}

/** Facts only on request: up to 10 s, from the agent (11 §5 rule 7). */
function Facts({ name }: { name: string }) {
  const facts = useHostFacts(name);
  const value = facts.data?.facts;
  return (
    <Section
      title="硬件和 PVE"
      description="默认不取：点按钮时向 agent 现取，最多等 10 秒"
      actions={
        <Button variant="outline" size="sm" disabled={facts.isFetching} onClick={() => void facts.refetch()}>
          {facts.isFetching ? "正在向 agent 取…" : facts.data ? "重新取" : "取硬件信息"}
        </Button>
      }
    >
      {facts.isError ? (
        <p className="text-sm text-danger-text">没取到</p>
      ) : facts.data === undefined ? (
        <None text="还没取" />
      ) : value ? (
        <RawJSON label="facts" value={value} open />
      ) : (
        <p className="text-sm text-muted-foreground">agent 没连上或没答，没取到</p>
      )}
    </Section>
  );
}
