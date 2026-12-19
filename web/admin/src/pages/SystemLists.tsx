// The system page's lists from the second batch of the API (03 §4.9, 11 §5
// "系统"): every backup with its upload, the agent versions the control
// plane carries, the audit log, and the live sessions, another of which can
// be revoked (first tier).
import { useQueryClient, type InfiniteData, type UseInfiniteQueryResult } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link } from "react-router";
import { useArtifacts } from "../api/queries";
import { revokeSession, useAudit, useBackups, useSessions, type AuditEntry, type AuditFilter, type Page } from "../api/secondbatch";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { Code, Loaded, RawJSON, Time } from "../components/status";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";
import { BackupResult } from "./Overview";

const th = "py-1.5 pr-3 font-normal";
const td = "py-1.5 pr-3";

function bytes(n: number | undefined): string {
  if (n === undefined) return "—";
  if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GiB`;
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MiB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KiB`;
  return `${n} B`;
}

/** The first 12 hex digits; the whole on hover. */
function Short({ hex }: { hex: string | undefined }) {
  if (!hex) return <span className="text-muted-foreground">—</span>;
  return (
    <code title={hex} className="text-xs">
      {hex.slice(0, 12)}
    </code>
  );
}

/** "更早的" and "回到最新的" under a paged list (as EventTable). */
function Paging<T>({ q, queryKey }: { q: UseInfiniteQueryResult<InfiniteData<Page<T>, string | undefined>>; queryKey: unknown[] }) {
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

function Table({ head, children, testId }: { head: string[]; children: ReactNode; testId?: string }) {
  return (
    <div className="overflow-x-auto" data-testid={testId}>
      <table className="w-full text-sm">
        <thead className="text-left text-muted-foreground">
          <tr className="border-b">
            {head.map((h) => (
              <th key={h} className={th}>
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

// ---------- backups ----------

export function BackupRecords() {
  const q = useBackups();
  const items = q.data?.pages.flatMap((p) => p.items ?? []);
  return (
    <Loaded q={{ data: items, error: q.error, isError: q.isError }}>
      {(rows) =>
        rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">还没有备份的记录</p>
        ) : (
          <>
            <Table head={["时间", "文件", "大小", "SHA-256", "结果", "代际", "上传"]} testId="backup-records">
              {rows.map((b) => (
                <tr key={b.id} className="border-b align-top">
                  <td className={td}>
                    <Time at={b.at} />
                  </td>
                  <td className={`${td} font-mono text-xs break-all`}>{b.file || "—"}</td>
                  <td className={`${td} whitespace-nowrap`}>{b.file ? bytes(b.sizeBytes) : "—"}</td>
                  <td className={td}>
                    <Short hex={b.sha256} />
                  </td>
                  <td className={td}>
                    <BackupResult result={b.result} />
                  </td>
                  <td className={td}>{b.epoch}</td>
                  <td className={td}>
                    {b.remote ? (
                      <span>
                        <Time at={b.remote.at} />
                        <BackupResult result={b.remote.result} />
                      </span>
                    ) : (
                      <span className="text-muted-foreground">没传</span>
                    )}
                  </td>
                </tr>
              ))}
            </Table>
            <Paging q={q} queryKey={["system", "backups"]} />
            <p className="mt-2 text-xs text-muted-foreground">
              只传最新一份成功的备份；失败的、或能传时已经不是最新的，一直不传（08 第 2.16 条）
            </p>
          </>
        )
      }
    </Loaded>
  );
}

// ---------- agent versions ----------

/** The agent versions registered in the control plane, and the failed releases of every host. */
export function AgentVersions() {
  const q = useArtifacts("", true);
  return (
    <Loaded q={q}>
      {(a) => (
        <div className="space-y-3">
          <p className="text-sm">
            接入和重装时装：{a.installVersion ? <code>{a.installVersion}</code> : <span className="text-destructive">一个版本都没登记</span>}
          </p>
          {(a.items ?? []).length > 0 && (
            <Table head={["版本", "登记于", "修订号", "大小", "SHA-256"]} testId="agent-versions">
              {(a.items ?? []).map((v) => (
                <tr key={v.version} className="border-b align-top">
                  <td className={td}>
                    <code>{v.version}</code>
                    {v.version === a.installVersion && <span className="ml-1 text-xs text-muted-foreground">接入时装的</span>}
                  </td>
                  <td className={td}>
                    <Time at={v.addedAt} />
                  </td>
                  <td className={td}>{v.schemaRevision ?? "—"}</td>
                  <td className={`${td} whitespace-nowrap`}>{bytes(v.sizeBytes)}</td>
                  <td className={td}>
                    <Short hex={v.sha256} />
                  </td>
                </tr>
              ))}
            </Table>
          )}
          {(a.failed ?? []).length > 0 && (
            <div className="text-sm">
              <div className="mb-1 text-muted-foreground">在宿主机上失败过的版本（再升级要勾「强制」）</div>
              <ul className="space-y-0.5">
                {(a.failed ?? []).map((f, i) => (
                  <li key={i}>
                    <Link to={`/hosts/${encodeURIComponent(f.host ?? "")}`} className="underline-offset-2 hover:underline">
                      {f.host}
                    </Link>{" "}
                    <code>{f.version}</code> <Code code={f.reason} kind="reason" /> <Time at={f.at} />
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}
    </Loaded>
  );
}

// ---------- audit log ----------

/** token, session:<id>, or empty on records older than sessions. */
function Actor({ actor }: { actor: string | undefined }) {
  if (!actor) return <span className="text-muted-foreground">—</span>;
  if (actor === "token") return <span>管理令牌</span>;
  if (actor.startsWith("session:"))
    return (
      <span>
        会话 <code className="text-xs">{actor.slice("session:".length)}</code>
      </span>
    );
  return <code>{actor}</code>;
}

/** Where the request came from (03 §4.9): local on a local name; none before M12. */
function Source({ source }: { source: string | undefined }) {
  if (!source) return null;
  return (
    <div className="text-xs text-muted-foreground" data-testid="audit-source">
      来自 {source === "local" ? "本机" : <code className="font-mono">{source}</code>}
    </div>
  );
}

function AuditRow({ a }: { a: AuditEntry }) {
  const status = a.status ?? 0;
  return (
    <tr className="border-b align-top">
      <td className={td}>
        <Time at={a.at} />
      </td>
      <td className={`${td} whitespace-nowrap`}>
        <Actor actor={a.actor} />
        <Source source={a.source} />
      </td>
      <td className={`${td} break-all`}>
        <code className="text-xs">
          {a.method} {a.path}
        </code>
      </td>
      <td className={`${td} whitespace-nowrap`}>
        {a.target ? (
          <>
            <code className="text-xs text-muted-foreground">{a.target.kind} </code>
            <span className="font-mono">{a.target.name}</span>
          </>
        ) : (
          "—"
        )}
      </td>
      <td className={td}>
        <span className={status >= 400 ? "text-destructive" : ""}>{status}</span>
        {a.errorCode && <code className="ml-1 text-xs">{a.errorCode}</code>}
      </td>
      <td className="py-1.5">{a.summary != null ? <RawJSON label="正文摘要" value={a.summary} /> : "—"}</td>
    </tr>
  );
}

function AuditFilters({ from, apply }: { from: AuditFilter; apply: (f: AuditFilter) => void }) {
  const [target, setTarget] = useState(from.target ?? "");
  const [actor, setActor] = useState(from.actor ?? "");
  return (
    <form
      className="mb-3 flex flex-wrap items-end gap-3 text-sm"
      onSubmit={(e) => {
        e.preventDefault();
        apply({ ...(target.trim() && { target: target.trim() }), ...(actor.trim() && { actor: actor.trim() }) });
      }}
    >
      <label className="flex flex-col gap-1">
        对象（名字，完全一致）
        <Input className="h-8 w-40" value={target} onChange={(e) => setTarget(e.target.value)} placeholder="组编号、宿主机名" />
      </label>
      <label className="flex flex-col gap-1">
        谁（完全一致）
        <Input className="h-8 w-52" value={actor} onChange={(e) => setActor(e.target.value)} placeholder="token 或 session:<会话标识>" />
      </label>
      <Button type="submit" variant="outline" size="sm">
        筛选
      </Button>
    </form>
  );
}

export function AuditLog() {
  const [filter, setFilter] = useState<AuditFilter>({});
  const q = useAudit(filter);
  const items = q.data?.pages.flatMap((p) => p.items ?? []);
  return (
    <div>
      <AuditFilters from={filter} apply={setFilter} />
      <Loaded q={{ data: items, error: q.error, isError: q.isError }}>
        {(rows) =>
          rows.length === 0 ? (
            <p className="text-sm text-muted-foreground">没有</p>
          ) : (
            <>
              <Table head={["时间", "谁", "请求", "对象", "结果", "正文"]} testId="audit-log">
                {rows.map((a) => (
                  <AuditRow key={a.id} a={a} />
                ))}
              </Table>
              <Paging q={q} queryKey={["audit", filter]} />
            </>
          )
        }
      </Loaded>
      <p className="mt-2 text-xs text-muted-foreground">只记改动；正文里的密码、私钥、令牌、脚本在记下之前就去掉了（03 第 4.1 节）</p>
    </div>
  );
}

// ---------- sessions ----------

export function SessionList() {
  const q = useSessions();
  // Revoking is allowed while read-only, like logging out (03 §4.9).
  const gate = useWriteGate({ readOnlyOK: true });
  const ops = useOps();
  return (
    <Loaded q={q}>
      {(l) => {
        const rows = l.items ?? [];
        if (rows.length === 0) return <p className="text-sm text-muted-foreground">没有有效的会话</p>;
        return (
          <div>
            <OpBar gate={gate}>
              <span className="text-xs text-muted-foreground">撤销之后，那个浏览器的下一个请求就回到登录页；要一次撤销全部，换管理令牌（09 第 11 节）</span>
            </OpBar>
            <Table head={["范围", "标签", "浏览器", "登录于", "最后使用", "不用会在", "最长到", ""]} testId="session-list">
              {rows.map((s) => (
                <tr key={s.id} className="border-b align-top">
                  <td className={td}>
                    <code>{s.scope}</code>
                    <div className="font-mono text-xs text-muted-foreground">{s.id}</div>
                  </td>
                  <td className={`${td} max-w-48 break-all`}>{s.label || "—"}</td>
                  <td className={`${td} max-w-64 text-xs break-all text-muted-foreground`}>{s.userAgent || "—"}</td>
                  <td className={td}>
                    <Time at={s.createdAt} />
                  </td>
                  <td className={td}>
                    <Time at={s.lastUsedAt} />
                  </td>
                  <td className={td}>
                    <Time at={s.idleExpiresAt} />
                  </td>
                  <td className={td}>
                    <Time at={s.expiresAt} />
                  </td>
                  <td className="py-1.5 whitespace-nowrap">
                    {s.current ? (
                      <span className="text-xs text-muted-foreground">就是这个（退出在右上角）</span>
                    ) : (
                      <OpButton
                        ops={ops}
                        gate={gate}
                        label="撤销"
                        run={async () => {
                          await revokeSession(s.id ?? "");
                          return { kind: "done", body: <p className="text-success">已撤销会话 {s.id}</p> };
                        }}
                      />
                    )}
                  </td>
                </tr>
              ))}
            </Table>
            <OpOutcome ops={ops} />
          </div>
        );
      }}
    </Loaded>
  );
}
