// One tenant (11 §5 "组详情"): phase, the two rows of conditions, what it
// waits on, proxy and egress, the way in, the services reachable from
// outside, whose it is (TenantOwner), history, its events, and the raw spec and status; the first tier
// in the 操作 card and the second in the 危险操作 card at the foot
// (TenantOps); the work VM's monitoring in a tab of 记录 (TenantMetrics).
import { useState } from "react";
import { Link, useParams } from "react-router";
import { BanIcon, XIcon } from "lucide-react";
import { useMeta, useTenant, useTenantHistory } from "../api/queries";
import type { HistoryEntry, Meta, TenantDetail } from "../api/types";
import { ActionList } from "../components/ActionList";
import { EventTable } from "../components/EventTable";
import { Code, Conditions, Fields, Loaded, None, PageHeader, Phase, RawJSON, Section, Time, Waiting } from "../components/status";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import { Table, TableBody, TableCell, TableRow } from "../components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "../components/ui/tabs";
import { AccessOps, TenantActions, TenantLimits, TenantTier2 } from "./TenantOps";
import { TenantMetrics } from "./TenantMetrics";
import { TenantNote } from "./TenantNote";
import { TenantOwner } from "./TenantOwner";
import { TenantServices } from "./TenantServices";
import { TenantSoftware } from "./TenantSoftware";

export function TenantDetailPage() {
  const { id = "" } = useParams();
  const tenant = useTenant(id);
  const meta = useMeta();
  // Keyed by id: nothing opened on one tenant stays open on the next.
  return <Loaded q={tenant}>{(t) => <Tenant key={id} t={t} meta={meta.data} />}</Loaded>;
}

function Tenant({ t, meta }: { t: TenantDetail; meta: Meta | undefined }) {
  const s = t.status;
  const id = t.id ?? "";
  return (
    <>
      <PageHeader
        title={<span className="font-mono">{id}</span>}
        description={
          <>
            <Phase code={t.phase} />
            <span aria-hidden>·</span>
            {t.host ? (
              <span>
                在{" "}
                <Link to={`/hosts/${encodeURIComponent(t.host)}`} className="font-mono text-foreground underline-offset-2 hover:underline">
                  {t.host}
                </Link>
                {t.slot != null && <> 的号位 {t.slot}</>}
              </span>
            ) : (
              <span>还没放到宿主机上</span>
            )}
            <span aria-hidden>·</span>
            {t.deliveredAt ? (
              <span>
                交付于 <Time at={t.deliveredAt} />
              </span>
            ) : (
              <span>还没交付</span>
            )}
          </>
        }
      >
        {t.reason && (
          <p className="text-sm">
            <span className="text-muted-foreground">原因：</span>
            <Code code={t.reason} kind="reason" className="break-all" />
          </p>
        )}
      </PageHeader>

      {s?.waiting && <Waiting waiting={s.waiting} />}
      {s?.blocked && (
        <Alert variant="warning">
          <BanIcon />
          <AlertTitle className="flex flex-wrap items-baseline gap-x-1">
            被挡住
            <Code code={s.blocked.reason} kind="reason" />
          </AlertTitle>
          <AlertDescription>
            {s.blocked.step && (
              <>
                在 <Code code={s.blocked.step} kind="condition" /> ·{" "}
              </>
            )}
            从 <Time at={s.blocked.since} relative /> 起
          </AlertDescription>
        </Alert>
      )}
      {s?.failed?.reason && (
        <Alert variant="danger">
          <XIcon />
          <AlertTitle className="flex flex-wrap items-baseline gap-x-1">
            失败
            <Code code={s.failed.step} kind="condition" /> · <Code code={s.failed.reason} kind="reason" />
          </AlertTitle>
          <AlertDescription className="space-y-1">
            <div>
              从 <Time at={s.failed.since} relative /> 起
            </div>
            {s.failed.message && <div className="break-all whitespace-pre-wrap">{s.failed.message}</div>}
          </AlertDescription>
        </Alert>
      )}

      <Section
        title="开通进度和健康"
        aside={
          s && (
            <span className="inline-flex items-center gap-1.5 text-xs">
              agent 报的阶段 <Phase code={s.phase} />
            </span>
          )
        }
        description="左边是开通的每一步，右边是交付后一直在查的健康项；点一条看细节"
      >
        {s ? (
          <Conditions meta={meta} kind="Tenant" conditions={s.conditions} generation={t.generation} observed={s.observedGeneration} />
        ) : (
          <p className="text-sm text-muted-foreground">agent 还没报状态{t.generation != null && `（已下发第 ${t.generation} 版）`}</p>
        )}
      </Section>

      <Section title="操作" description="一点就发，不用确认；结果在这张卡片下面跟到">
        <TenantActions t={t} />
      </Section>

      <div className="grid gap-6 lg:grid-cols-2">
        <Section title="代理和出口" description="租户的流量经网关、从这个代理出去">
          <Fields
            rows={[
              [
                "代理",
                t.proxy ? (
                  <span className="inline-flex flex-wrap items-center gap-2">
                    <span className="tabular-nums">#{t.proxy.id}</span>
                    <span className="font-mono">
                      {t.proxy.address}:{t.proxy.port}
                    </span>
                    <Phase code={t.proxy.state} kind="state" />
                  </span>
                ) : (
                  <None />
                ),
              ],
              ["出口 IP", s?.egressIP ? <span className="font-mono">{s.egressIP}</span> : <None />],
              ["换过代理", `${t.proxySwaps ?? 0} 次`],
              ["网关 VM", s?.gateway ? <VM vm={s.gateway} /> : <None />],
              ["工作 VM", s?.work ? <VM vm={s.work} /> : <None />],
            ]}
          />
        </Section>
        <Section title="接入" description="租户经接入点 SSH 登录工作 VM；接入点的状态不算进组的阶段">
          <Access t={t} />
          <AccessOps t={t} />
        </Section>
      </div>

      <Section title="服务" description="从外面经 https:// 的网址用工作 VM 里的服务；网址经 Cloudflare 和这台宿主机转到网关">
        <TenantServices t={t} />
      </Section>

      {t.term && (
        <Section title="服务期限">
          <Fields
            rows={[
              [
                "状态",
                { PendingDelivery: "待交付", Active: "使用中", Suspended: "已暂停", Restoring: "恢复中", Ending: "待销毁", Ended: "已结束" }[t.term.state],
              ],
              ["停机回报", t.term.state === "Suspended" || t.term.state === "Ending" ? (t.term.stopConfirmed ? "已确认" : "等待对应版本回报") : "—"],
              ["最近续费生效", <Time at={t.term.lastRenewedAt} />],
              ["到期", <Time at={t.term.expiresAt} />],
              ["保留至", t.term.countdownPaused ? "管理员停机中，不计时。解除后重新给 7 天" : <Time at={t.term.retainUntil} />],
              [
                "记录",
                <Link className="underline" to={"/orders?tenant=" + t.id}>
                  查看相关订单
                </Link>,
              ],
            ]}
          />
        </Section>
      )}
      <Section title="归属" description="这一组归用户端的哪位用户：用户在用户端能看到它、换登录密钥；开关机、重装、服务端口仍由你来做">
        <TenantOwner t={t} />
      </Section>

      <Section title="安装项" description="交付之前在工作 VM 里装；交付后不再进工作 VM">
        <TenantSoftware t={t} />
      </Section>

      <Section title="限额" description="网关的连接数和工作 VM 的磁盘限速；保存后下发新的一版，就地生效">
        <TenantLimits t={t} />
      </Section>

      <Section title="备注和时间">
        <Fields
          rows={[
            ["备注", <TenantNote t={t} />],
            ["创建于", <Time at={t.createdAt} />],
            ["删除于", t.deleteAfter ? <Time at={t.deleteAfter} relative /> : <None />],
            ["清除于", t.purgedAt ? <Time at={t.purgedAt} /> : <None />],
            ["版本", t.generation != null ? `第 ${t.generation} 版，agent 采纳到第 ${s?.observedGeneration ?? "—"} 版` : <None />],
          ]}
        />
      </Section>

      <Section title="记录">
        <Tabs defaultValue="history">
          <TabsList>
            <TabsTrigger value="history">阶段历史 ({t.historyTotal ?? 0})</TabsTrigger>
            <TabsTrigger value="events">事件</TabsTrigger>
            <TabsTrigger value="actions">动作记录</TabsTrigger>
            <TabsTrigger value="raw">原文（spec、status）</TabsTrigger>
            <TabsTrigger value="metrics">工作 VM 监控</TabsTrigger>
          </TabsList>
          {/* Kept mounted: each tab fetches and refreshes as the parts did. */}
          <TabsContent value="history" keepMounted className="pt-2">
            <History id={id} latest={t.history ?? []} total={t.historyTotal ?? 0} />
          </TabsContent>
          <TabsContent value="events" keepMounted className="pt-2">
            <EventTable filter={{ resource: id }} />
          </TabsContent>
          <TabsContent value="actions" keepMounted className="pt-2">
            <ActionList filter={{ target: id }} />
          </TabsContent>
          <TabsContent value="raw" keepMounted className="space-y-2 pt-2">
            <RawJSON label="spec" value={t.spec} />
            <RawJSON label="status" value={t.status} />
          </TabsContent>
          {/* Not kept mounted: the agent reads PVE only while this tab is open. */}
          <TabsContent value="metrics" className="pt-2">
            <TenantMetrics t={t} />
          </TabsContent>
        </Tabs>
      </Section>

      <Section title="危险操作" description="每一项都要输入组编号确认；会断网、删数据或改出口，看清后果再做" className="ring-danger-line">
        <TenantTier2 t={t} />
      </Section>
    </>
  );
}

function VM({ vm }: { vm: { vmid?: number | null; power?: string | null; template?: string | null } }) {
  return (
    <span className="inline-flex flex-wrap items-center gap-x-2">
      <span className="tabular-nums">VM {vm.vmid}</span>
      {vm.power && <Code code={vm.power} kind="state" />}
      {vm.template && (
        <span className="text-muted-foreground">
          模板 <span className="font-mono">{vm.template}</span>
        </span>
      )}
    </span>
  );
}

function Access({ t }: { t: TenantDetail }) {
  const a = t.access;
  if (!a) return <None />;
  return (
    <Fields
      rows={[
        [
          "状态",
          <span className="inline-flex flex-wrap items-center gap-2">
            <Phase code={a.state} kind="state" />
            {a.reason && <Code code={a.reason} kind="reason" />}
          </span>,
        ],
        ["端口", a.port ?? <None />],
        ["登录", a.login ? <code className="font-mono text-xs break-all">{a.login}</code> : <None />],
        [
          "从外面测",
          a.externalCheck ? (
            <span className="inline-flex flex-wrap items-center gap-2">
              <Phase code={a.externalCheck.result} kind="state" /> <Time at={a.externalCheck.at} relative />
            </span>
          ) : (
            <None />
          ),
        ],
        [
          "公钥",
          a.key ? (
            <span className="break-all">
              <code className="font-mono text-xs">{a.key.type}</code> <code className="font-mono text-xs">{a.key.fingerprint}</code>{" "}
              {a.key.comment && <span>{a.key.comment}</span>}
              <span className="ml-1 text-xs text-muted-foreground">
                {a.key.source === "generated" ? (a.key.privateKeyStored ? "平台生成，私钥存着" : "平台生成，私钥已删") : "登记的"} ·{" "}
                {a.key.source === "generated" ? "生成于" : "登记于"} <Time at={a.key.setAt} />
              </span>
            </span>
          ) : (
            <span className="text-warning-text">没登记：租户还登不进来</span>
          ),
        ],
        ["主机公钥", a.knownHosts ? <code className="font-mono text-xs break-all">{a.knownHosts}</code> : <None />],
      ]}
    />
  );
}

function History({ id, latest, total }: { id: string; latest: HistoryEntry[]; total: number }) {
  const [older, setOlder] = useState(false);
  // The detail has the latest 20, oldest first, and is polled: show those
  // newest first, then what the history route gave that is older still.
  const shown = [...latest].reverse();
  const oldest = latest[0]?.id ?? Number.MAX_SAFE_INTEGER;
  const more = useTenantHistory(id, older);
  const pages = (more.data?.pages ?? []).flatMap((p) => p.items ?? []).filter((h) => (h.id ?? 0) < oldest);
  const all = [...shown, ...pages];
  return (
    <div className="space-y-3">
      {all.length === 0 ? (
        <None />
      ) : (
        <Table>
          <TableBody>
            {all.map((h) => (
              <TableRow key={h.id}>
                <TableCell className="w-44">
                  <Time at={h.at} />
                </TableCell>
                <TableCell>
                  <span className="inline-flex items-center gap-2">
                    <code className="font-mono text-xs text-muted-foreground">{h.from || "—"}</code>
                    <span aria-hidden className="text-muted-foreground">
                      →
                    </span>
                    <Phase code={h.to} />
                  </span>
                </TableCell>
                <TableCell className="whitespace-normal break-all">
                  <Code code={h.reason} kind="reason" />
                </TableCell>
                <TableCell className="text-right text-muted-foreground">{h.generation != null && `第 ${h.generation} 版`}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {more.isError && <p className="text-sm text-danger-text">往前的没取到</p>}
      <div className="flex items-center gap-3">
        <span className="text-xs text-muted-foreground">
          显示 {all.length} / {total} 条，新的在上
        </span>
        {all.length < total &&
          (!older || more.data === undefined ? (
            <Button variant="outline" size="sm" disabled={more.isFetching} onClick={() => (older ? void more.refetch() : setOlder(true))}>
              往前翻
            </Button>
          ) : (
            more.hasNextPage && (
              <Button variant="outline" size="sm" disabled={more.isFetchingNextPage} onClick={() => void more.fetchNextPage()}>
                再往前
              </Button>
            )
          ))}
      </div>
    </div>
  );
}
