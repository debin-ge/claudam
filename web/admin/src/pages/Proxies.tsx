// The proxy pool (11 §5 "代理池"): filtered by state, each proxy's history
// opened from its row (ProxyHistory), and each host's proxy swap breaker.
// Never a password (the API has none to give); the import sends passwords
// and keeps none (ProxyOps).
import { Fragment, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { HistoryIcon } from "lucide-react";
import { useHosts, useMeta, useProxies } from "../api/queries";
import { Choose } from "../components/form";
import { useWriteGate } from "../components/ops";
import { Code, Dot, Loaded, None, PageHeader, Phase, Section, Time } from "../components/status";
import { Button } from "../components/ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { stateLabel } from "../lib/labels";
import { ProxyHistory } from "./ProxyHistory";
import { ImportProxies, ProxyRowOps, ResumeProxySwap } from "./ProxyOps";

export function ProxiesPage() {
  const [params, setParams] = useSearchParams();
  const state = params.get("state") ?? "";
  const meta = useMeta();
  const proxies = useProxies(state);
  const hosts = useHosts();
  const states = meta.data?.proxyStates ?? [];
  const gate = useWriteGate();
  const [open, setOpen] = useState<ReadonlySet<number>>(new Set());
  const toggle = (id: number) =>
    setOpen((s) => {
      const n = new Set(s);
      if (!n.delete(id)) n.add(id);
      return n;
    });
  const choices = [
    { value: "", label: "全部" },
    ...[...states, ...(state && !states.includes(state) ? [state] : [])].map((s) => ({
      value: s,
      label: stateLabel(s) ? (
        <>
          {stateLabel(s)} <code className="font-mono text-xs text-muted-foreground">{s}</code>
        </>
      ) : (
        <code className="font-mono">{s}</code>
      ),
    })),
  ];

  return (
    <>
      <PageHeader title="代理池" description="分给各组的出口代理：每组一个，出口 IP 就是租户看到的 IP。这里看状态、导入新的、停用或放回坏的。" />
      <Section title="导入代理" description="粘贴或从文件读进来；同一个地址和端口已经有的会跳过，结果逐行列出">
        <ImportProxies />
      </Section>
      <Section title="换代理的熔断" description="一台宿主机上换代理连续失败太多次就熔断：那台上的组不再自动换代理，查清原因之后再恢复">
        <Loaded q={hosts}>
          {(l) =>
            (l.hosts ?? []).length === 0 ? (
              <None text="还没有登记的宿主机" />
            ) : (
              <ul className="divide-y text-sm">
                {(l.hosts ?? []).map((h) => (
                  <li key={h.name} className="flex flex-wrap items-center gap-x-4 gap-y-2 py-2.5 first:pt-0 last:pb-0">
                    <Link to={`/hosts/${encodeURIComponent(h.name ?? "")}`} className="min-w-32 font-medium underline-offset-2 hover:underline">
                      {h.name}
                    </Link>
                    {h.proxySwap?.suspended ? (
                      <>
                        <span className="flex items-center gap-2 text-danger-text">
                          <Dot tone="bad" />
                          已熔断（连续失败 {h.proxySwap.failStreak ?? 0} 次），这台宿主机上的组不再自动换代理
                        </span>
                        <ResumeProxySwap host={h.name ?? ""} />
                      </>
                    ) : (
                      <span className="flex items-center gap-2 text-muted-foreground">
                        <Dot tone="good" />
                        没有熔断（连续失败 {h.proxySwap?.failStreak ?? 0} 次）
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            )
          }
        </Loaded>
      </Section>

      <Section
        title="代理"
        aside={proxies.data !== undefined && `${state ? `${stateLabel(state) ?? state}：` : "共 "}${proxies.data.length} 个`}
        actions={
          <div className="flex items-center gap-2 text-sm">
            <span className="text-muted-foreground">按状态筛</span>
            <Choose label="状态" value={state} onValueChange={(v) => setParams(v === "" ? {} : { state: v }, { replace: true })} items={choices} className="min-w-36" />
          </div>
        }
      >
        <Loaded q={proxies}>
          {(rows) =>
            rows.length === 0 ? (
              <None text={state ? "这个状态下没有代理" : "还没有代理：在上面导入"} />
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>#</TableHead>
                    <TableHead>地址</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead>原因</TableHead>
                    <TableHead>上次自检</TableHead>
                    <TableHead>出口 IP</TableHead>
                    <TableHead>分给</TableHead>
                    <TableHead>备注</TableHead>
                    <TableHead>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {rows.map((p) => {
                    const shown = open.has(p.id ?? 0);
                    return (
                      <Fragment key={p.id}>
                        <TableRow className="align-top">
                          <TableCell className="text-muted-foreground tabular-nums">{p.id}</TableCell>
                          <TableCell className="font-mono">
                            {p.address}:{p.port}
                            {p.originalHost && <div className="text-xs text-muted-foreground">{p.originalHost}</div>}
                          </TableCell>
                          <TableCell>
                            <Phase code={p.state} kind="state" />
                          </TableCell>
                          <TableCell className="max-w-64 min-w-36 break-all whitespace-normal">
                            <Code code={p.stateReason} kind="reason" />
                          </TableCell>
                          <TableCell>
                            <Time at={p.lastCheckedAt} />
                          </TableCell>
                          <TableCell className="font-mono">{p.egressIP ?? "—"}</TableCell>
                          <TableCell>
                            {p.tenantId ? (
                              <Link to={`/tenants/${encodeURIComponent(p.tenantId)}`} className="font-mono underline-offset-2 hover:underline">
                                {p.tenantId}
                              </Link>
                            ) : (
                              <span className="text-muted-foreground">—</span>
                            )}
                          </TableCell>
                          <TableCell className="max-w-72 min-w-44 break-all whitespace-pre-wrap">{p.note}</TableCell>
                          <TableCell>
                            <div className="flex flex-wrap items-start gap-1.5">
                              <ProxyRowOps p={p} gate={gate} />
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                aria-expanded={shown}
                                title="这个代理的状态变化：什么时候、为什么、分给过谁"
                                onClick={() => toggle(p.id ?? 0)}
                              >
                                <HistoryIcon />
                                {shown ? "收起历史" : "看历史"}
                              </Button>
                            </div>
                          </TableCell>
                        </TableRow>
                        {shown && (
                          <TableRow className="bg-muted/40 hover:bg-muted/40">
                            <TableCell />
                            <TableCell colSpan={8} className="py-3 whitespace-normal">
                              <ProxyHistory id={p.id ?? 0} />
                            </TableCell>
                          </TableRow>
                        )}
                      </Fragment>
                    );
                  })}
                </TableBody>
              </Table>
            )
          }
        </Loaded>
      </Section>
    </>
  );
}
