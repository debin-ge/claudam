// The tenant list (11 §5): filtered by phase (meta's control phases) and
// host, in the URL so a filtered list can be linked to; a user's page links
// here with owner (M14); opening tenants (OpenTenants) on top.
import { Link, useSearchParams } from "react-router";
import { XIcon } from "lucide-react";
import { useUser } from "../api/portal";
import { useHosts, useMeta, useTenants } from "../api/queries";
import type { TenantRow } from "../api/types";
import { Choose } from "../components/form";
import { UserLink } from "../components/portal";
import { Code, Loaded, None, PageHeader, Phase, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { phaseLabel } from "../lib/labels";
import { cn } from "../lib/utils";
import { OpenTenants } from "./OpenTenants";

export function TenantsPage() {
  const [params, setParams] = useSearchParams();
  const phase = params.get("phase") ?? "";
  const host = params.get("host") ?? "";
  const owner = params.get("owner") ?? "";
  const onlyAttention = params.get("attention") === "1";
  const meta = useMeta();
  const hosts = useHosts();
  const tenants = useTenants({ phase, host, owner });

  const set = (key: string, value: string) => {
    const next = new URLSearchParams(params);
    if (value === "") next.delete(key);
    else next.set(key, value);
    setParams(next, { replace: true });
  };
  const phases = meta.data?.resources?.Tenant?.controlPhases ?? [];
  const hostNames = (hosts.data?.hosts ?? []).map((h) => h.name ?? "");
  const phaseItems = [
    { value: "", label: "全部阶段" },
    ...[...phases, ...(phase !== "" && !phases.includes(phase) ? [phase] : [])].map((p) => ({
      value: p,
      label: (
        <>
          {phaseLabel(p) ?? p}
          {phaseLabel(p) && <code className="font-mono text-xs text-muted-foreground">{p}</code>}
        </>
      ),
    })),
  ];
  const hostItems = [
    { value: "", label: "全部宿主机" },
    ...[...hostNames, ...(host !== "" && !hostNames.includes(host) ? [host] : [])].map((h) => ({ value: h, label: <span className="font-mono">{h}</span> })),
  ];

  return (
    <>
      <PageHeader title="组" description="每个租户一组：一台网关 VM 加一台工作 VM。点编号看这一组的进度、接入和操作。" />
      <Section title="开通" description="一次开通几组：控制面挑宿主机和号位，agent 建网关和工作 VM、装好、自检后交付。">
        <OpenTenants />
      </Section>
      <Section title="组列表" aside={tenants.data && `共 ${(onlyAttention ? tenants.data.filter((r) => r.attention) : tenants.data).length} 组`}>
        <div className="mb-4 flex flex-wrap items-center gap-3 text-sm">
          <Choose label="阶段" value={phase} onValueChange={(v) => set("phase", v)} items={phaseItems} className="min-w-40" />
          <Choose label="宿主机" value={host} onValueChange={(v) => set("host", v)} items={hostItems} className="min-w-40" />
          <label className="flex items-center gap-2">
            <Checkbox checked={onlyAttention} onCheckedChange={(c) => set("attention", c ? "1" : "")} />
            只看需要关注的
          </label>
          {owner !== "" && <OwnerFilter id={owner} onClear={() => set("owner", "")} />}
        </div>
        <Loaded q={tenants}>{(rows) => <TenantTable rows={onlyAttention ? rows.filter((r) => r.attention) : rows} />}</Loaded>
      </Section>
    </>
  );
}

/** Only one user's tenants: whose, and how to see all again. */
function OwnerFilter({ id, onClear }: { id: string; onClear: () => void }) {
  const user = useUser(id);
  return (
    <span className="inline-flex min-h-8 max-w-full items-center gap-1.5 rounded-md border bg-background py-1 pr-1 pl-2.5" data-testid="owner-filter">
      只看归 <UserLink user={{ id, email: user.data?.email }} className="font-medium" /> 的
      <Button type="button" size="icon-xs" variant="ghost" aria-label="不按归属筛" onClick={onClear}>
        <XIcon />
      </Button>
    </span>
  );
}

function TenantTable({ rows }: { rows: TenantRow[] }) {
  if (rows.length === 0) return <None text="没有符合条件的组" />;
  return (
    <div className="-mx-6 border-t">
      <Table>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead className="pl-6">编号</TableHead>
            <TableHead>宿主机</TableHead>
            <TableHead>号位</TableHead>
            <TableHead>阶段</TableHead>
            <TableHead>原因</TableHead>
            <TableHead>出口 IP</TableHead>
            <TableHead>接入</TableHead>
            <TableHead>归属</TableHead>
            <TableHead className="pr-6">交付于</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((t) => {
            const behind = t.generation != null && (t.observedGeneration == null || t.observedGeneration < t.generation);
            return (
              <TableRow
                key={t.id}
                className={cn("align-top", t.attention && "bg-warning-soft/40 shadow-[inset_3px_0_0_var(--color-warning)]")}
                data-attention={t.attention ? "1" : undefined}
              >
                <TableCell className="pl-6">
                  <div className="flex items-center gap-2">
                    <Link className="font-mono font-medium underline-offset-2 hover:underline" to={`/tenants/${encodeURIComponent(t.id ?? "")}`}>
                      {t.id}
                    </Link>
                    {t.attention && <Badge variant="warning">需要关注</Badge>}
                  </div>
                  {/* The note under the id, cut to one line; the whole of it is on the detail page. */}
                  {t.note && (
                    <div className="mt-0.5 max-w-36 truncate text-xs text-muted-foreground" title={t.note}>
                      {t.note}
                    </div>
                  )}
                </TableCell>
                <TableCell className="font-mono text-xs">{t.host ?? <span className="text-muted-foreground">—</span>}</TableCell>
                <TableCell className="tabular-nums">{t.slot ?? "—"}</TableCell>
                <TableCell>
                  <Phase code={t.phase} />
                  {behind && <div className="mt-1 text-xs text-progress-text">等 agent 采纳第 {t.generation} 版</div>}
                </TableCell>
                <TableCell className="max-w-64 min-w-48 whitespace-normal [overflow-wrap:anywhere]">
                  <Code code={t.reason} kind="reason" />
                </TableCell>
                <TableCell className="font-mono text-xs">{t.egressIP ?? "—"}</TableCell>
                <TableCell>
                  <Code code={t.accessState} kind="state" />
                </TableCell>
                <TableCell className="max-w-48 text-xs whitespace-normal">
                  <UserLink user={t.owner} />
                </TableCell>
                <TableCell className="pr-6">
                  <Time at={t.deliveredAt} />
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}
