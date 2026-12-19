// Events newest first (by event time), with details folded; used by the
// events page and the tenant, host and access point pages. On the events
// page they can be marked seen (03 §4.9, first tier), a row or the shown
// rows at once.
import { useQueryClient, type InfiniteData, type QueryClient } from "@tanstack/react-query";
import { Link } from "react-router";
import { useEvents, type EventFilter } from "../api/queries";
import { ackEvents } from "../api/secondbatch";
import type { Event, EventList } from "../api/types";
import { ArrowUpToLineIcon, CheckCheckIcon, CheckIcon, ChevronDownIcon } from "lucide-react";
import { OpBar, OpButton, OpError, OpOutcome, useOps, useWriteGate, type Gate, type Ops } from "./ops";
import { Code, Loaded, None, RawJSON, Time } from "./status";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./ui/table";

const levels: Record<string, { zh: string; variant: "danger" | "warning" | "neutral" }> = {
  Critical: { zh: "严重", variant: "danger" },
  Warning: { zh: "警告", variant: "warning" },
  Info: { zh: "信息", variant: "neutral" },
};

/** An event's level: a badge with its Chinese; the code on hover, or after it. */
export function Level({ code, withCode = false }: { code: string | undefined; withCode?: boolean }) {
  const l = levels[code ?? ""];
  if (!l) return <code className="font-mono text-xs">{code ?? "—"}</code>;
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <Badge variant={l.variant} title={code}>
        {l.zh}
      </Badge>
      {withCode && <code className="font-mono text-xs text-muted-foreground">{code}</code>}
    </span>
  );
}

function resourceLink(e: Event): string | null {
  const name = e.resource?.name;
  if (!name) return null;
  switch (e.resource?.kind) {
    case "Tenant":
      return `/tenants/${encodeURIComponent(name)}`;
    case "HostConfig":
      return `/hosts/${encodeURIComponent(name)}`;
    case "AccessPoint":
      return e.host ? `/hosts/${encodeURIComponent(e.host)}/access-point` : null;
    default:
      return null;
  }
}

/**
 * Writes the marking into every loaded event list, older pages included:
 * those are not fetched again after a change (refreshAfterChange), so
 * without this they would keep offering rows already marked.
 */
function markSeen(qc: QueryClient, ids: number[], at: string) {
  const marked = new Set(ids);
  const mark = (items: Event[] | undefined) => items?.map((e) => (e.id !== undefined && marked.has(e.id) && !e.acknowledgedAt ? { ...e, acknowledgedAt: at } : e));
  qc.setQueriesData<InfiniteData<EventList, string> | EventList>({ queryKey: ["events"] }, (d) => {
    if (d === undefined) return d;
    if ("pages" in d) return { ...d, pages: d.pages.map((p) => ({ ...p, items: mark(p.items) })) };
    return { ...d, items: mark(d.items) };
  });
}

/** Marks events seen and says how many were newly marked, or how far it got. */
function ackRun(qc: QueryClient, ids: number[]) {
  return async () => {
    const r = await ackEvents(ids);
    if (r.at !== null) markSeen(qc, r.done, r.at);
    const told = r.acknowledged > 0 ? `标了 ${r.acknowledged} 条` : "都已经标过了";
    if (r.error === undefined) return { kind: "done" as const, body: <p className="text-success-text">{told}</p> };
    return {
      kind: "done" as const,
      body: (
        <div className="space-y-1">
          <p className="text-warning-text">
            前 {r.done.length} 条发出去了（{told}），后面 {ids.length - r.done.length} 条没标上：
          </p>
          <OpError error={r.error} />
        </div>
      ),
    };
  };
}

/** When it was marked seen, or a button to mark it. */
function Seen({ e, ops, gate, qc }: { e: Event; ops: Ops; gate: Gate; qc: QueryClient }) {
  if (e.acknowledgedAt) return <Time at={e.acknowledgedAt} />;
  return <OpButton ops={ops} gate={gate} label="标为已看" title="这一条看过了：不再列在总览的严重事件里" icon={<CheckIcon />} run={ackRun(qc, e.id === undefined ? [] : [e.id])} />;
}

export function EventTable({ filter, ack = false }: { filter: EventFilter; ack?: boolean }) {
  const q = useEvents(filter);
  const client = useQueryClient();
  const gate = useWriteGate();
  const ops = useOps();
  const data = q.data === undefined ? undefined : q.data.pages.flatMap((p) => p.items ?? []);
  const unseen = (data ?? []).filter((e) => !e.acknowledgedAt && e.id !== undefined).map((e) => e.id!);
  const paged = (q.data?.pages.length ?? 0) > 1;
  // Back to the newest page alone, which is polled again (useEvents).
  const newest = () => {
    client.setQueryData<InfiniteData<EventList, string>>(["events", filter], (d) => d && { pages: d.pages.slice(0, 1), pageParams: d.pageParams.slice(0, 1) });
    void q.refetch();
  };
  return (
    <Loaded q={{ data, error: q.error, isError: q.isError }}>
      {(items) =>
        items.length === 0 ? (
          <None text="没有事件" />
        ) : (
          <div className="space-y-3">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>时间</TableHead>
                  <TableHead>级别</TableHead>
                  <TableHead>事件</TableHead>
                  <TableHead>宿主机</TableHead>
                  <TableHead>资源</TableHead>
                  <TableHead>内容</TableHead>
                  {ack && <TableHead>已看</TableHead>}
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((e) => {
                  const link = resourceLink(e);
                  return (
                    <TableRow key={e.id} className="align-top">
                      <TableCell>
                        <Time at={e.time} />
                      </TableCell>
                      <TableCell>
                        <Level code={e.level} />
                      </TableCell>
                      <TableCell className="min-w-36 whitespace-normal">
                        <Code code={e.code} kind="event" />
                      </TableCell>
                      <TableCell>{e.host ?? <span className="text-muted-foreground">—</span>}</TableCell>
                      <TableCell className="whitespace-normal">
                        {e.resource?.kind && <code className="text-xs text-muted-foreground">{e.resource.kind} </code>}
                        {link ? (
                          <Link to={link} className="font-mono underline-offset-2 hover:underline">
                            {e.resource?.name}
                          </Link>
                        ) : (
                          <span className="font-mono">{e.resource?.name ?? "—"}</span>
                        )}
                      </TableCell>
                      <TableCell className="min-w-56 whitespace-normal">
                        <div className="break-all whitespace-pre-wrap">{e.message}</div>
                        {e.details && Object.keys(e.details).length > 0 && <RawJSON label="details" value={e.details} />}
                      </TableCell>
                      {ack && (
                        <TableCell>
                          <Seen e={e} ops={ops} gate={gate} qc={client} />
                        </TableCell>
                      )}
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
            {ack && (
              <OpBar gate={gate} inline>
                <OpButton
                  ops={ops}
                  gate={gate}
                  label={`把列出的标为已看（${unseen.length} 条）`}
                  icon={<CheckCheckIcon />}
                  disabled={unseen.length === 0}
                  title={unseen.length === 0 ? "列出的都标过了" : "上面列出的、还没标的，一次都标上"}
                  run={ackRun(client, unseen)}
                />
                {unseen.length === 0 && <span className="text-xs text-muted-foreground">列出的都标过了</span>}
              </OpBar>
            )}
            {ack && <OpOutcome ops={ops} />}
            <Paging hasNext={q.hasNextPage} fetching={q.isFetchingNextPage} more={() => void q.fetchNextPage()} paged={paged} newest={newest} />
          </div>
        )
      }
    </Loaded>
  );
}

/** "更早的" and "回到最新的" under a paged list. */
export function Paging({ hasNext, fetching, more, paged, newest }: { hasNext: boolean; fetching: boolean; more: () => void; paged: boolean; newest: () => void }) {
  if (!hasNext && !paged) return null;
  return (
    <div className="flex flex-wrap items-center gap-2">
      {hasNext && (
        <Button variant="outline" size="sm" disabled={fetching} onClick={more}>
          <ChevronDownIcon />
          更早的
        </Button>
      )}
      {paged && (
        <>
          <Button variant="outline" size="sm" onClick={newest}>
            <ArrowUpToLineIcon />
            回到最新的
          </Button>
          <span className="text-xs text-muted-foreground">翻到更早的之后不自动刷新</span>
        </>
      )}
    </div>
  );
}
