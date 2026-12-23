// A host's access point (11 §5 "接入点"): phase and conditions, the public
// address and port range, each tenant's account, and the external check
// from this computer port by port; retry, and the texts for every tenant
// in one file. The second tier is in AccessPointOps, under "危险操作".
import { useState } from "react";
import { Link, useParams } from "react-router";
import { CircleXIcon, DownloadIcon, RadioTowerIcon } from "lucide-react";
import { ApiError, request } from "../api/client";
import { accessPointRetry } from "../api/ops";
import { useAccessPoint, useHost, useMeta } from "../api/queries";
import type { AccessPoint, Meta, TenantDetail } from "../api/types";
import { EventTable } from "../components/EventTable";
import { OpBar, OpButton, OpLine, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { Code, Conditions, Fields, Loaded, None, PageHeader, Phase, RawJSON, Section, Time, Waiting } from "../components/status";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import { Card } from "../components/ui/card";
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../components/ui/empty";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { AccessPointTier2, CreateAccessPoint } from "./AccessPointOps";
import { downloadText, tenantMessage, tenantMessages } from "../lib/tenantMessage";

export function AccessPointPage() {
  const { name = "" } = useParams();
  const ap = useAccessPoint(name);
  const meta = useMeta();
  // The access point answers 404 for a host without one and for no such
  // host alike: only then ask for the host, to tell the two apart.
  const host = useHost(name, ap.data === null);
  return (
    <>
      <PageHeader
        title="接入点"
        description={
          <span>
            宿主机{" "}
            <Link to={`/hosts/${encodeURIComponent(name)}`} className="font-mono text-foreground underline-offset-2 hover:underline">
              {name}
            </Link>{" "}
            上的平台接入点：租户经它的端口用 SSH 连进各自的工作 VM，每组一个端口和账号。
          </span>
        }
      />
      <Loaded q={ap}>
        {(a) =>
          a !== null ? (
            <Access key={name} a={a} host={name} meta={meta.data} />
          ) : host.error instanceof ApiError && host.error.status === 404 ? (
            <Alert variant="danger">
              <CircleXIcon />
              <AlertTitle>没有这台宿主机</AlertTitle>
            </Alert>
          ) : host.data ? (
            <Card>
              <Empty>
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <RadioTowerIcon />
                  </EmptyMedia>
                  <EmptyTitle>这台宿主机没有接入点</EmptyTitle>
                  <EmptyDescription>设置之后控制面在这台宿主机上建一台接入点 VM；已登记公钥的组自动开通账号。</EmptyDescription>
                </EmptyHeader>
                {/* Offered only once the host is known to exist. */}
                <EmptyContent>
                  <CreateAccessPoint host={name} />
                </EmptyContent>
              </Empty>
            </Card>
          ) : host.isError ? (
            <Alert variant="danger">
              <CircleXIcon />
              <AlertTitle>没有接入点；宿主机取不到，先不能设置</AlertTitle>
            </Alert>
          ) : (
            <None text="没有接入点，正在取宿主机…" />
          )
        }
      </Loaded>
    </>
  );
}

function Access({ a, host, meta }: { a: AccessPoint; host: string; meta: Meta | undefined }) {
  const s = a.status;
  const external = new Map((a.externalCheck?.accounts ?? []).map((x) => [x.tenant ?? "", x]));
  const accounts = s?.accounts ?? [];
  // Tenants the external check found that the agent does not list.
  const onlyExternal = (a.externalCheck?.accounts ?? []).filter((x) => !accounts.some((acc) => acc.tenant === x.tenant));
  return (
    <>
      <Section
        title="状态"
        aside={
          <span className="inline-flex flex-wrap items-center gap-2">
            <span className="font-mono text-foreground">{a.name}</span>
            <Phase code={s?.phase || null} />
          </span>
        }
        description={
          <>
            对外 <span className="font-mono text-foreground">{a.endpoint?.address}</span>，端口段 <span className="font-mono text-foreground">{a.endpoint?.ports}</span>（每组一个端口，按组的号位排）
          </>
        }
      >
        {s ? (
          <div className="space-y-4">
            <Conditions meta={meta} kind="AccessPoint" conditions={s.conditions} generation={a.generation} observed={s.observedGeneration} />
            {s.waiting && <Waiting waiting={s.waiting} />}
            {s.blocked && (
              <Alert variant="danger">
                <CircleXIcon />
                <AlertTitle>
                  被挡住：<Code code={s.blocked.reason} kind="reason" />
                </AlertTitle>
                <AlertDescription>
                  <span>
                    从 <Time at={s.blocked.since} relative /> 起
                  </span>
                </AlertDescription>
              </Alert>
            )}
            {s.failed?.reason && (
              <Alert variant="danger">
                <CircleXIcon />
                <AlertTitle className="flex flex-wrap items-baseline gap-x-1.5">
                  失败：<Code code={s.failed.step} kind="condition" /> · <Code code={s.failed.reason} kind="reason" />
                </AlertTitle>
                {s.failed.message && (
                  <AlertDescription>
                    <span className="break-all whitespace-pre-wrap">{s.failed.message}</span>
                  </AlertDescription>
                )}
              </Alert>
            )}
            <Fields
              rows={[
                ["VM", s.vm ? `${s.vm.vmid} · ${s.vm.power ?? ""} · 模板 ${s.vm.template ?? ""}` : "—"],
                ["端口转发", s.forward ? `${s.forward.ports ?? ""} · ${s.forward.inSync ? "和声明一致" : "和声明不一致"}` : "—"],
              ]}
            />
          </div>
        ) : (
          <None text={`agent 还没报状态（已下发第 ${a.generation} 版）`} />
        )}
      </Section>

      <Section title="操作" description="一键就发，不用确认">
        <AccessPointActions host={host} tenants={accounts.map((acc) => acc.tenant ?? "").filter((t) => t !== "")} />
      </Section>

      <Section
        title={`各组的账号 (${accounts.length})`}
        description="agent 报的每组账号，和这台电脑从外面逐个端口测的结果"
        aside={<span className="text-xs">从外面测：{a.externalCheck ? <Time at={a.externalCheck.at} relative /> : "还没测"}</span>}
      >
        {accounts.length + onlyExternal.length === 0 ? (
          <None />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>组</TableHead>
                <TableHead>端口</TableHead>
                <TableHead>账号</TableHead>
                <TableHead>原因</TableHead>
                <TableHead>中转核对</TableHead>
                <TableHead>从外面测</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {accounts.map((acc) => {
                const ext = external.get(acc.tenant ?? "");
                return (
                  <TableRow key={acc.tenant}>
                    <TableCell>
                      <Link to={`/tenants/${encodeURIComponent(acc.tenant ?? "")}`} className="font-mono underline-offset-2 hover:underline">
                        {acc.tenant}
                      </Link>
                    </TableCell>
                    <TableCell className="tabular-nums">{acc.port ?? "—"}</TableCell>
                    <TableCell>
                      <Phase code={acc.state} kind="state" />
                    </TableCell>
                    <TableCell className="whitespace-normal break-all">
                      <Code code={acc.reason} kind="reason" />
                    </TableCell>
                    <TableCell>
                      {acc.relay?.result ? (
                        <span className="inline-flex items-center gap-2">
                          <Phase code={acc.relay.result} kind="state" />
                          <span className="text-xs text-muted-foreground">
                            <Time at={acc.relay.at} />
                          </span>
                        </span>
                      ) : (
                        "—"
                      )}
                    </TableCell>
                    <TableCell>{ext ? <Phase code={ext.result} kind="state" /> : "—"}</TableCell>
                  </TableRow>
                );
              })}
              {onlyExternal.map((x) => (
                <TableRow key={`x-${x.tenant}`}>
                  <TableCell className="font-mono">{x.tenant}</TableCell>
                  <TableCell className="tabular-nums">{x.port ?? "—"}</TableCell>
                  <TableCell className="text-muted-foreground" colSpan={3}>
                    agent 没报这个账号
                  </TableCell>
                  <TableCell>
                    <Phase code={x.result} kind="state" />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>

      <Section
        title="危险操作"
        description="每一项都要输入宿主机名确认（区分大小写），不是接入点的名字。重建和删除会断开所有租户的会话。"
        className="ring-danger-line"
      >
        <AccessPointTier2 host={host} a={a} />
      </Section>

      <Section title="事件">
        <EventTable filter={{ host, resource: a.name }} />
      </Section>

      <Section title="原文" description="控制面存的声明和 agent 报的状态，原样">
        <div className="space-y-2">
          <RawJSON label="spec" value={a.spec} />
          <RawJSON label="status" value={a.status} />
        </div>
      </Section>
    </>
  );
}

function AccessPointActions({ host, tenants }: { host: string; tenants: string[] }) {
  const gate = useWriteGate({ host });
  const ops = useOps();
  return (
    <div className="space-y-2">
      <OpBar gate={gate}>
        <OpButton
          ops={ops}
          gate={gate}
          label="重试失败的步骤"
          verb="重试"
          hint="让 agent 重新做接入点失败或卡住的那一步（建 VM、端口转发、账号），不等下一次自动重试"
          run={async () => ({ kind: "action", actionId: (await accessPointRetry(host)).actionId })}
        />
      </OpBar>
      <ExportTexts host={host} tenants={tenants} />
      <OpOutcome ops={ops} />
    </div>
  );
}

/**
 * 09 §9.3 for every tenant with an account here, one after another in a
 * text file. Each tenant's detail is fetched for its login and host key;
 * a tenant without both is listed with why.
 */
function ExportTexts({ host, tenants }: { host: string; tenants: string[] }) {
  const [state, setState] = useState<{ busy: boolean; error?: string; note?: string }>({ busy: false });
  const run = async () => {
    setState({ busy: true });
    try {
      const items = [];
      let failed = 0;
      for (const id of tenants) {
        let t: TenantDetail;
        try {
          t = await request<TenantDetail>("GET", `/api/v1/tenants/${encodeURIComponent(id)}`);
        } catch (err) {
          // One tenant gone or not answered: listed with why, the rest still go out.
          failed++;
          items.push({ tenant: id, text: null, why: `could not read the tenant: ${err instanceof ApiError ? err.code : String(err)}` });
          continue;
        }
        const text = tenantMessage(t.access, t.id, t.services?.ports);
        const why = t.access?.state !== "Active" ? `access is ${t.access?.state ?? "unknown"}` : undefined;
        items.push({ tenant: id, text: why ? null : text, why: why ?? "no login yet" });
      }
      if (failed === tenants.length) throw new Error("一组都没取到");
      downloadText(`access-${host}.txt`, tenantMessages(items));
      setState({ busy: false, note: failed > 0 ? `已导出；${failed} 组没取到，文件里写明了` : undefined });
    } catch (err) {
      setState({ busy: false, error: err instanceof Error ? err.message : String(err) });
    }
  };
  return (
    <OpLine
      title="导出发给各组的内容"
      hint="把每组的登录方式、known_hosts 一行和开着的服务网址按组写进一个文本文件，下载到这台电脑，发给各组用；只读，不改任何东西"
      warn={state.note}
      why={tenants.length === 0 ? "这个接入点上还没有组的账号" : undefined}
    >
      <div className="flex flex-col items-end gap-1">
        <Button type="button" size="sm" variant="outline" disabled={state.busy || tenants.length === 0} onClick={() => void run()} aria-label="导出发给各组的内容">
          <DownloadIcon />
          导出
        </Button>
        {state.busy && <span className="text-xs text-progress-text">正在取各组的登录方式…</span>}
        {state.error && <span className="text-xs text-danger-text">没导出：{state.error}</span>}
      </div>
    </OpLine>
  );
}
