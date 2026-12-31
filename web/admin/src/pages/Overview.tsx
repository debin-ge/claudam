// The overview (11 §5): the seven things of 09 §6 on one screen. On top,
// four cards with what needs a look, and a line for requests of the user
// portal that wait (M14); then the lists.
import type { ReactNode } from "react";
import { Link } from "react-router";
import { AlertTriangleIcon, ChevronRightIcon, InboxIcon } from "lucide-react";
import { useMeta, useStatus } from "../api/queries";
import { UNSEEN_CRITICAL, useUnseenCritical } from "../api/secondbatch";
import type { Meta, Status } from "../api/types";
import { Code, Dot, Fields, Loaded, None, PageHeader, Phase, Section, Time, type Tone } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Card } from "../components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { cleanupOffLabels } from "../lib/labels";
import { proxyCapacity } from "../lib/proxies";
import { ago, olderThanADay } from "../lib/time";
import { cn } from "../lib/utils";
import { BackupNow } from "./BackupNow";

type HostSummary = NonNullable<Status["hosts"]>[number];

export function OverviewPage() {
  const status = useStatus();
  const meta = useMeta();
  return (
    <>
      <PageHeader title="总览" description="一屏看全局：要人看一眼的组、各台宿主机、代理池、没看过的严重事件和备份（09 第 6 节）。" />
      <Loaded q={status}>{(s) => <Overview s={s} meta={meta.data} />}</Loaded>
    </>
  );
}

const statTone: Record<Tone, string> = {
  good: "text-success-text",
  progress: "text-progress-text",
  warn: "text-warning-text",
  bad: "text-danger-text",
  muted: "text-foreground",
};

/** A count that needs a look, as a card; a link to where it is handled. */
function Stat({ label, value, note, tone, to }: { label: string; value: ReactNode; note: ReactNode; tone: Tone; to?: string }) {
  const body = (
    <>
      <div className="flex items-center gap-2 text-sm text-muted-foreground">
        <Dot tone={tone} />
        {label}
        {to && <ChevronRightIcon className="ml-auto size-4 opacity-50 transition-opacity group-hover/card:opacity-100" />}
      </div>
      <div className={cn("text-3xl font-semibold tracking-tight tabular-nums", statTone[tone])}>{value}</div>
      <div className="text-xs text-muted-foreground">{note}</div>
    </>
  );
  const cls = "gap-1.5 px-5 py-4";
  if (to)
    return (
      <Card
        render={<Link to={to} />}
        className={cn(cls, "transition-shadow outline-none hover:ring-foreground/25 focus-visible:ring-2 focus-visible:ring-ring")}
      >
        {body}
      </Card>
    );
  return <Card className={cls}>{body}</Card>;
}

function Stats({ s }: { s: Status }) {
  const total = s.tenants?.attentionTotal ?? (s.tenants?.attention ?? []).length;
  const { free, used } = proxyCapacity(s.proxies);
  const lastOk = s.backup?.lastOkAt ?? null;
  const unseen = useUnseenCritical();
  const all = unseen.data?.items ?? [];
  const unseenCount = unseen.data === undefined ? "—" : all.length > UNSEEN_CRITICAL ? `${UNSEEN_CRITICAL}+` : String(all.length);
  return (
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4" aria-label="要看一眼的">
      <Stat
        label="要关注的组"
        value={total}
        tone={total > 0 ? "bad" : "good"}
        note={total > 0 ? "失败、被挡、降级、调度不上或等得太久，列在下面" : "都没问题"}
      />
      <Stat
        label="没看过的严重事件"
        value={unseenCount}
        tone={unseen.data === undefined ? "muted" : all.length > 0 ? "bad" : "good"}
        note={all.length > 0 ? "看过之后在事件页标为已看" : "都看过了"}
        to="/events?level=Critical&acknowledged=false"
      />
      <Stat
        label="空闲的代理"
        value={free}
        tone={free + used === 0 ? "bad" : "good"}
        note={free > 0 ? "新开的组和换代理从这里分" : used > 0 ? `下一次分配自动换轮，可复用 ${used} 个` : "没有可分配的代理"}
        to={free === 0 && used > 0 ? "/proxies?state=Used" : "/proxies?state=Free"}
      />
      <Stat
        label="上次备份成功"
        value={lastOk ? ago(lastOk) : "没有过"}
        tone={lastOk === null ? "bad" : olderThanADay(lastOk) ? "warn" : "good"}
        note={lastOk === null ? "一次都没成功过：在下面立即备份" : olderThanADay(lastOk) ? "超过一天了" : "一天之内"}
        to="/system"
      />
    </div>
  );
}

/** Surface payment or fulfillment exceptions first. */
function OrderIssues({ n }: { n: number }) {
  if (n === 0) return null;
  return (
    <Card
      render={<Link to="/orders?state=Attention" />}
      className="flex-row items-center gap-3 px-5 py-3 text-sm transition-shadow outline-none hover:ring-foreground/25 focus-visible:ring-2 focus-visible:ring-ring"
    >
      <InboxIcon className="size-4 shrink-0 text-warning-text" />
      <span>
        用户端有 <span className="font-semibold tabular-nums">{n}</span> 笔订单需要核对
      </span>
      <ChevronRightIcon className="ml-auto size-4 opacity-50 transition-opacity group-hover/card:opacity-100" />
    </Card>
  );
}

/** The deletion of expired tenants stays off until someone turns it on again. */
function CleanupOff({ why }: { why: string }) {
  if (!why) return null;
  return (
    <Card
      render={<Link to="/products" />}
      className="flex-row items-center gap-3 px-5 py-3 text-sm transition-shadow outline-none hover:ring-foreground/25 focus-visible:ring-2 focus-visible:ring-ring"
    >
      <AlertTriangleIcon className="size-4 shrink-0 text-warning-text" />
      <span>自动销毁已自动关闭：{cleanupOffLabels[why] ?? why}。核对后在产品页重新打开</span>
      <ChevronRightIcon className="ml-auto size-4 opacity-50 transition-opacity group-hover/card:opacity-100" />
    </Card>
  );
}

function Overview({ s, meta }: { s: Status; meta: Meta | undefined }) {
  const { free, used } = proxyCapacity(s.proxies);
  const attention = s.tenants?.attention ?? [];
  const total = s.tenants?.attentionTotal ?? attention.length;
  const held = s.held ?? [];
  const hosts = s.hosts ?? [];
  return (
    <>
      {s.controller?.readOnly && (
        <p className="flex items-center gap-2 text-sm text-danger-text">
          <AlertTriangleIcon className="size-4 shrink-0" />
          控制面只读：<span className="font-medium break-all">{s.controller.readOnly}</span>
        </p>
      )}
      <Stats s={s} />
      <OrderIssues n={s.portal?.issues ?? 0} />
      <CleanupOff why={s.portal?.cleanupOff ?? ""} />
      {s.portal?.enabled && (
        <div className="flex flex-wrap gap-4 text-sm text-muted-foreground">
          <Link className="underline" to="/orders">
            已付款待交付 {s.portal.outstanding ?? 0}
          </Link>
          <span>已暂停 {s.portal.suspended ?? 0}</span>
          <span>即将销毁 {s.portal.ending ?? 0}</span>
        </div>
      )}

      <Section
        title={`需要关注 (${total})`}
        description="失败、被挡住、降级、调度不上、删除卡住或等得太久的组；在等自己的任务的不算"
        aside={
          total > attention.length && (
            <span className="text-warning-text">
              共 {total} 组，这里列出前 {attention.length} 组；全部在组列表里筛选
            </span>
          )
        }
      >
        {attention.length === 0 ? (
          <None text="没有要关注的组" />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>组</TableHead>
                <TableHead>阶段</TableHead>
                <TableHead>原因</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {attention.map((t) => (
                <TableRow key={t.id}>
                  <TableCell>
                    <Link className="font-mono font-medium underline-offset-2 hover:underline" to={`/tenants/${encodeURIComponent(t.id ?? "")}`}>
                      {t.id}
                    </Link>
                  </TableCell>
                  <TableCell>
                    <Phase code={t.phase} />
                  </TableCell>
                  <TableCell className="break-all whitespace-normal">
                    <Code code={t.reason} kind="reason" />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>

      <Section title="宿主机" aside={hosts.length > 0 && `${hosts.length} 台`}>
        {hosts.length === 0 ? (
          <None text="还没有登记的宿主机" />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>宿主机</TableHead>
                <TableHead>状态</TableHead>
                <TableHead>防火墙</TableHead>
                <TableHead>agent</TableHead>
                <TableHead>组</TableHead>
                <TableHead>换代理</TableHead>
                <TableHead>接入点</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {hosts.map((h) => (
                <HostRows key={h.name} h={h} />
              ))}
            </TableBody>
          </Table>
        )}
      </Section>

      <div className="grid gap-6 md:grid-cols-2">
        <Section title="组" description="各阶段有几组；点一下看那些组">
          <Counts
            counts={s.tenants?.byPhase}
            order={meta?.resources?.Tenant?.controlPhases}
            kind="phase"
            link={(p) => `/tenants?phase=${encodeURIComponent(p)}`}
          />
        </Section>
        <Section title="代理池" description="各状态有几个代理；点一下看那些代理">
          <Counts counts={s.proxies?.byState} order={meta?.proxyStates} kind="state" link={(p) => `/proxies?state=${encodeURIComponent(p)}`} />
          {free + used === 0 && (
            <p className="flex items-center gap-1.5 text-sm text-warning-text">
              <AlertTriangleIcon className="size-4 shrink-0" />
              没有空闲或可复用的代理，暂时无法开组或换代理
            </p>
          )}
        </Section>
      </div>

      <UnseenCritical />

      <Section title="备份" description="控制面数据库的备份；没有成功的备份，控制面坏了就恢复不了（09 第 8 节）">
        <Backup b={s.backup} />
        <BackupNow />
      </Section>

      {held.length > 0 && (
        <Section title={`接管后暂不下发的资源 (${held.length})`} description="接管之后，这些资源的声明比 agent 手上的旧，先不下发，等人确认（09 第 3.1 节）">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>宿主机</TableHead>
                <TableHead>资源</TableHead>
                <TableHead>版本</TableHead>
                <TableHead>原因</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {held.map((r, i) => (
                <TableRow key={i}>
                  <TableCell>{r.host}</TableCell>
                  <TableCell>
                    <code className="text-xs text-muted-foreground">{r.kind}</code> <span className="font-mono">{r.name}</span>
                  </TableCell>
                  <TableCell className="tabular-nums">第 {r.generation} 版</TableCell>
                  <TableCell className="break-all whitespace-normal">
                    <Code code={r.reason} kind="reason" />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </Section>
      )}
    </>
  );
}

/** A host's row, and under it a row with why its writes are stopped. */
function HostRows({ h }: { h: HostSummary }) {
  const ap = h.accessPoint;
  const a = ap?.accounts;
  return (
    <>
      <TableRow className={cn(h.writeBlocked && "border-b-0")}>
        <TableCell>
          <div className="flex items-center gap-2">
            <Link to={`/hosts/${encodeURIComponent(h.name ?? "")}`} className="font-medium underline-offset-2 hover:underline">
              {h.name}
            </Link>
            {h.cordoned && <Badge variant="warning">已封存</Badge>}
            {h.schedulable === false && <Badge variant="neutral">不可调度</Badge>}
          </div>
        </TableCell>
        <TableCell>
          <div className="flex flex-col items-start gap-1">
            <Phase code={h.phase} />
            <Phase code={h.connection} kind="state" />
          </div>
        </TableCell>
        <TableCell>
          <Phase code={h.firewall} kind="state" />
        </TableCell>
        <TableCell>
          <code className="font-mono text-xs">{h.agentVersion || "—"}</code>
        </TableCell>
        <TableCell className="min-w-36 whitespace-normal">
          <div>
            已放 {h.tenants ?? 0} 组，还能放 {h.capacity?.tenantsFit ?? "?"} 组
          </div>
          <div className="text-xs text-muted-foreground">空号位 {h.capacity?.slotsFree ?? "?"}</div>
        </TableCell>
        <TableCell className="min-w-32 whitespace-normal">
          {h.proxySwap?.suspended ? (
            <span className="font-medium text-danger-text">换代理已熔断（连续失败 {h.proxySwap.failStreak ?? 0} 次）</span>
          ) : (
            <span className="text-muted-foreground">换代理没有熔断</span>
          )}
        </TableCell>
        <TableCell className="whitespace-normal">
          {ap ? (
            <div className="space-y-1">
              <Phase code={ap.phase || null} />
              <div className="text-xs text-muted-foreground">
                从外面测{" "}
                {ap.externalCheck ? (
                  <Phase code={ap.externalCheck.result} kind="state" tone={ap.externalCheck.result === "Failed" ? "bad" : undefined} />
                ) : (
                  "还没测"
                )}
                {(ap.externalCheck?.failed ?? []).length > 0 && <span className="ml-1 font-mono">{ap.externalCheck?.failed?.join(" ")}</span>}
              </div>
              <div className="text-xs text-muted-foreground">
                账号 {a?.active ?? 0} 个生效
                {(a?.pending ?? 0) > 0 && `，${a?.pending} 个待生效`}
                {(a?.failed ?? 0) > 0 && <span className="text-danger-text">，{a?.failed} 个失败</span>}
                {(a?.inactive ?? 0) > 0 && `，${a?.inactive} 个未生效`}
              </div>
            </div>
          ) : (
            <span className="text-muted-foreground">没有接入点</span>
          )}
        </TableCell>
      </TableRow>
      {h.writeBlocked && (
        <TableRow className="hover:bg-transparent">
          <TableCell colSpan={7} className="h-auto pt-0 pb-3 whitespace-normal">
            <div className="flex items-start gap-1.5 rounded-md border border-danger-line bg-danger-soft px-3 py-2 text-danger-text">
              <AlertTriangleIcon className="mt-0.5 size-4 shrink-0" />
              <span>
                停止写入：<span className="break-all">{h.writeBlocked}</span>
              </span>
            </div>
          </TableCell>
        </TableRow>
      )}
    </>
  );
}

function Counts({
  counts,
  order,
  kind,
  link,
}: {
  counts: Record<string, number> | undefined;
  order: string[] | undefined;
  kind: "phase" | "state";
  link: (code: string) => string;
}) {
  const entries = Object.entries(counts ?? {}).filter(([, n]) => n > 0);
  if (entries.length === 0) return <None />;
  const rank = (code: string) => {
    const i = (order ?? []).indexOf(code);
    return i < 0 ? Number.MAX_SAFE_INTEGER : i;
  };
  entries.sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b));
  return (
    <ul className="flex flex-wrap gap-2 text-sm">
      {entries.map(([code, n]) => (
        <li key={code}>
          <Link to={link(code)} className="inline-flex h-8 items-center gap-2 rounded-md border bg-background px-2.5 hover:bg-muted">
            <Phase code={code} kind={kind} />
            <span className="font-semibold tabular-nums">{n}</span>
          </Link>
        </li>
      ))}
    </ul>
  );
}

function Backup({ b }: { b: Status["backup"] }) {
  const lastOk = b?.lastOkAt ?? null;
  const failedLast = b?.lastAt && b.lastResult && b.lastResult !== "ok";
  return (
    <Fields
      rows={[
        ["最近一次成功", lastOk ? <Time at={lastOk} relative /> : <span className="font-medium text-danger-text">还没有成功的备份</span>],
        ...(failedLast
          ? ([
              [
                "最近一次",
                <span className="text-warning-text">
                  <Time at={b?.lastAt} />
                  <BackupResult result={b?.lastResult} />
                </span>,
              ],
            ] as [ReactNode, ReactNode][])
          : []),
        [
          "上传",
          b?.remote?.configured ? (
            <span>
              {b.remote.lastAt ? <Time at={b.remote.lastAt} /> : "还没传过"}
              {b.remote.lastResult && <BackupResult result={b.remote.lastResult} />}
              {b.remote.lastObject && <code className="ml-2 font-mono text-xs break-all">{b.remote.lastObject}</code>}
            </span>
          ) : (
            <span className="text-muted-foreground">没配置（09 第 8 节）</span>
          ),
        ],
      ]}
    />
  );
}

/** A backup's result is "ok" or the first line of the error (05 backups). */
export function BackupResult({ result }: { result: string | null | undefined }) {
  if (!result) return null;
  if (result === "ok") return <span className="ml-2 text-success-text">成功</span>;
  return <span className="ml-2 break-all text-warning-text">失败：{result}</span>;
}

/**
 * The critical events not marked seen, however old (11 §5 rule 9); they
 * are marked on the events page, which the link opens filtered to them.
 */
export function UnseenCritical() {
  const q = useUnseenCritical();
  const all = q.data?.items ?? [];
  const more = all.length > UNSEEN_CRITICAL;
  const items = all.slice(0, UNSEEN_CRITICAL);
  const count = q.data === undefined ? "" : more ? `${items.length}+` : String(items.length);
  return (
    <Section
      title={`没标已看的严重事件 (${count})`}
      description="不管多久以前的，没标已看就一直列在这里"
      aside={more && <span className="text-xs">这里列出最新的 {UNSEEN_CRITICAL} 条</span>}
      actions={
        <Link
          to="/events?level=Critical&acknowledged=false"
          className="inline-flex items-center gap-1 text-sm text-muted-foreground underline-offset-2 hover:text-foreground hover:underline"
        >
          去事件页看全部、标为已看
          <ChevronRightIcon className="size-4" />
        </Link>
      }
    >
      <Loaded q={q}>
        {() =>
          items.length === 0 ? (
            <None text="没有没看过的严重事件" />
          ) : (
            <Table data-testid="unseen-critical">
              <TableHeader>
                <TableRow>
                  <TableHead>时间</TableHead>
                  <TableHead>事件</TableHead>
                  <TableHead>在哪</TableHead>
                  <TableHead>内容</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((e, i) => (
                  <TableRow key={e.id ?? i}>
                    <TableCell>
                      <Time at={e.time} />
                    </TableCell>
                    <TableCell>
                      <Code code={e.code} kind="event" />
                    </TableCell>
                    <TableCell>
                      {e.host && <span className="text-muted-foreground">{e.host}</span>}
                      {e.resource?.name && <span className="ml-2 font-mono text-muted-foreground">{e.resource.name}</span>}
                      {!e.host && !e.resource?.name && <span className="text-muted-foreground">—</span>}
                    </TableCell>
                    <TableCell className="break-all whitespace-normal">{e.message}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )
        }
      </Loaded>
    </Section>
  );
}
