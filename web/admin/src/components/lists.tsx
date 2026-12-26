// What lists newest first share: who did it, and the buttons to page back.
import { useQueryClient, type InfiniteData, type UseInfiniteQueryResult } from "@tanstack/react-query";
import { Link } from "react-router";
import type { Page } from "../api/secondbatch";
import { Button } from "./ui/button";

/** "更早的" and "回到最新的" under a paged list (as EventTable). */
export function Paging<T>({ q, queryKey }: { q: UseInfiniteQueryResult<InfiniteData<Page<T>, string | undefined>>; queryKey: unknown[] }) {
  const client = useQueryClient();
  const paged = (q.data?.pages.length ?? 0) > 1;
  const newest = () => {
    client.setQueryData<InfiniteData<Page<T>, string | undefined>>(queryKey, (d) => d && { pages: d.pages.slice(0, 1), pageParams: d.pageParams.slice(0, 1) });
    void q.refetch();
  };
  if (!q.hasNextPage && !paged) return null;
  return (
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
  );
}

/** token, session:<id>, user:<id> of the portal, system, or empty on records older than sessions. */
export function Actor({ actor }: { actor: string | undefined }) {
  if (!actor) return <span className="text-muted-foreground">—</span>;
  if (actor === "token") return <span>管理令牌</span>;
  if (actor.startsWith("session:"))
    return (
      <span>
        会话 <code className="text-xs">{actor.slice("session:".length)}</code>
      </span>
    );
  if (actor.startsWith("user:")) {
    const id = actor.slice("user:".length);
    return (
      <span>
        用户{" "}
        <Link to={`/users/${encodeURIComponent(id)}`} className="font-mono text-xs underline-offset-2 hover:underline">
          {id}
        </Link>
      </span>
    );
  }
  if (actor === "system") return <span>控制面自己</span>;
  return <code>{actor}</code>;
}
