// A proxy's state changes (03 §4.9 second batch), newest first, fetched
// when its row is opened on the proxy pool page. Never a password: the
// API has none to give.
import { Link } from "react-router";
import { useProxyHistory } from "../api/secondbatch";
import { Code, Loaded, Phase, RawJSON, Time } from "../components/status";
import { Button } from "../components/ui/button";

export function ProxyHistory({ id }: { id: number }) {
  const q = useProxyHistory(id, true);
  const items = q.data?.pages.flatMap((p) => p.items ?? []);
  return (
    <Loaded q={{ data: items, error: q.error, isError: q.isError }}>
      {(rows) =>
        rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">没有记录</p>
        ) : (
          <div className="space-y-2" data-testid={`proxy-history-${id}`}>
            <ol className="space-y-1 text-sm">
              {rows.map((h) => (
                <li key={h.id} className="flex flex-wrap items-baseline gap-x-3">
                  <Time at={h.at} />
                  <span>
                    {h.from ? <Phase code={h.from} kind="state" /> : <span className="text-muted-foreground">导入</span>} →{" "}
                    <Phase code={h.to} kind="state" />
                  </span>
                  {h.reason && <Code code={h.reason} kind="reason" className="break-all" />}
                  {h.tenant && (
                    <Link to={`/tenants/${encodeURIComponent(h.tenant)}`} className="font-mono underline-offset-2 hover:underline">
                      {h.tenant}
                    </Link>
                  )}
                  {h.details != null && <RawJSON label="依据" value={h.details} />}
                </li>
              ))}
            </ol>
            {q.hasNextPage && (
              <Button variant="outline" size="sm" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
                更早的
              </Button>
            )}
          </div>
        )
      }
    </Loaded>
  );
}
