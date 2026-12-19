// The action records of a host or an object (03 §4.9 second batch), newest
// first; used by the host and tenant detail pages. Following one action to
// its end stays with the operation that sent it (FollowAction).
import { useQueryClient, type InfiniteData } from "@tanstack/react-query";
import { Link } from "react-router";
import { ACTION_END } from "../api/queries";
import { useActionList, type ActionFilter, type ActionListItem, type Page } from "../api/secondbatch";
import { cn } from "../lib/utils";
import { Loaded, RawJSON, Time } from "./status";
import { Button } from "./ui/button";

const stateClass: Record<string, string> = {
  Succeeded: "text-success",
  Failed: "text-destructive",
  Rejected: "text-destructive",
  Expired: "text-warning",
  Lost: "text-warning",
};

function targetLink(a: ActionListItem): string | null {
  const name = a.target?.name;
  if (!name) return null;
  switch (a.target?.kind) {
    case "Tenant":
      return `/tenants/${encodeURIComponent(name)}`;
    case "HostConfig":
      return `/hosts/${encodeURIComponent(name)}`;
    case "AccessPoint":
      return a.host ? `/hosts/${encodeURIComponent(a.host)}/access-point` : null;
    default:
      return null;
  }
}

export function ActionList({ filter }: { filter: ActionFilter }) {
  const q = useActionList(filter);
  const client = useQueryClient();
  const items = q.data === undefined ? undefined : q.data.pages.flatMap((p) => p.items ?? []);
  const paged = (q.data?.pages.length ?? 0) > 1;
  const newest = () => {
    client.setQueryData<InfiniteData<Page<ActionListItem>, string | undefined>>(
      ["actions", filter],
      (d) => d && { pages: d.pages.slice(0, 1), pageParams: d.pageParams.slice(0, 1) },
    );
    void q.refetch();
  };
  return (
    <Loaded q={{ data: items, error: q.error, isError: q.isError }}>
      {(rows) =>
        rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">没有</p>
        ) : (
          <div className="overflow-x-auto" data-testid="action-list">
            <table className="w-full text-sm">
              <thead className="text-left text-muted-foreground">
                <tr className="border-b">
                  <th className="py-1.5 pr-3 font-normal">发出于</th>
                  <th className="py-1.5 pr-3 font-normal">动作</th>
                  <th className="py-1.5 pr-3 font-normal">对象</th>
                  <th className="py-1.5 pr-3 font-normal">状态</th>
                  <th className="py-1.5 pr-3 font-normal">结束于</th>
                  <th className="py-1.5 font-normal">结果</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((a) => {
                  const link = targetLink(a);
                  const ended = ACTION_END.has(a.state ?? "");
                  return (
                    <tr key={a.id} className="border-b align-top">
                      <td className="py-1.5 pr-3 whitespace-nowrap">
                        <Time at={a.issuedAt} />
                      </td>
                      <td className="py-1.5 pr-3">
                        <code>{a.kind}</code>
                        <div className="font-mono text-xs text-muted-foreground">{a.id}</div>
                      </td>
                      <td className="py-1.5 pr-3 whitespace-nowrap">
                        <code className="text-xs text-muted-foreground">{a.target?.kind} </code>
                        {link ? (
                          <Link to={link} className="font-mono underline-offset-2 hover:underline">
                            {a.target?.name}
                          </Link>
                        ) : (
                          <span className="font-mono">{a.target?.name ?? "—"}</span>
                        )}
                        {filter.host === undefined && a.host && <div className="text-xs text-muted-foreground">{a.host}</div>}
                      </td>
                      <td className={cn("py-1.5 pr-3", ended ? stateClass[a.state ?? ""] : "text-progress")}>
                        <code>{a.state}</code>
                        {a.reason && <div className="text-xs break-all">{a.reason}</div>}
                      </td>
                      <td className="py-1.5 pr-3 whitespace-nowrap">
                        {a.finishedAt ? <Time at={a.finishedAt} /> : ended ? "—" : <span>没结束（<Time at={a.expiresAt} /> 过期）</span>}
                      </td>
                      <td className="py-1.5">{a.result != null ? <RawJSON label="result" value={a.result} /> : "—"}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            <div className="mt-2 flex items-center gap-2">
              {q.hasNextPage && (
                <Button variant="outline" size="sm" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
                  更早的
                </Button>
              )}
              {paged && (
                <>
                  <Button variant="outline" size="sm" onClick={newest}>
                    回到最新的
                  </Button>
                  <span className="text-xs text-muted-foreground">翻到更早的之后不自动刷新</span>
                </>
              )}
            </div>
          </div>
        )
      }
    </Loaded>
  );
}
