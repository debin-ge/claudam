// Users' requests for a tenant (11 §5 M14, 03 §4.13): the ones waiting on
// top, each to approve (with other install items if need be) or refuse;
// then all of them. Approving opens a tenant and takes a proxy.
import { useState } from "react";
import { Link } from "react-router";
import { approveRequest, rejectRequest, useEnvironmentRequests, type EnvironmentRequest, type RequestFilter } from "../api/portal";
import { useSoftwareList, useStatus } from "../api/queries";
import { Actor, Paging } from "../components/lists";
import { Choose } from "../components/form";
import { FormDialog } from "../components/FormDialog";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate, type Ops } from "../components/ops";
import { RequestState, UserLink, Written } from "../components/portal";
import { listProblem, sameList, SoftwarePicker } from "../components/SoftwarePicker";
import { Fields, Fold, Loaded, None, PageHeader, Phase, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Field, FieldLabel } from "../components/ui/field";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { Textarea } from "../components/ui/textarea";
import { REASON_MAX, requestStates, textProblem } from "../lib/portal";

const pending: RequestFilter = { state: "Pending" };

export function RequestsPage() {
  const q = useEnvironmentRequests(pending);
  const items = q.data?.pages.flatMap((p) => p.items ?? []);
  const ops = useOps();
  const [state, setState] = useState("");
  return (
    <>
      <PageHeader title="申请" description="用户在用户端申请工作环境，你批准之后才开通。批准就是开通一组，会用掉一个代理；批准和拒绝都会发邮件告诉用户。" />
      <Section title={items ? `待批的申请 (${items.length}${q.hasNextPage ? "+" : ""})` : "待批的申请"} description={<Room />}>
        <OpOutcome ops={ops} />
        <Loaded q={{ data: items, error: q.error, isError: q.isError }}>
          {(rows) =>
            rows.length === 0 ? (
              <None text="没有待批的申请" />
            ) : (
              <>
                <ul className="divide-y" aria-label="待批的申请">
                  {rows.map((r) => (
                    <Pending key={r.id} r={r} ops={ops} />
                  ))}
                </ul>
                <Paging q={q} queryKey={["environment-requests", pending]} />
              </>
            )
          }
        </Loaded>
      </Section>
      <Section title="全部申请">
        <div className="mb-4">
          <Choose
            label="申请的状态"
            value={state}
            onValueChange={setState}
            items={[{ value: "", label: "全部状态" }, ...Object.entries(requestStates).map(([value, s]) => ({ value, label: s.label }))]}
            className="min-w-36"
          />
        </div>
        <RequestTable filter={{ ...(state && { state }) }} />
      </Section>
    </>
  );
}

/** What there is room for: tenants on the hosts taking new ones, proxies. */
function Room() {
  const s = useStatus().data;
  if (!s) return <>正在取还能放几组…</>;
  const fit = (s.hosts ?? []).filter((h) => h.schedulable).reduce((n, h) => n + (h.capacity?.tenantsFit ?? 0), 0);
  const free = s.proxies?.byState?.Free ?? 0;
  return (
    <span className={fit === 0 || free === 0 ? "text-warning-text" : undefined} data-testid="room">
      现在还能放 {fit} 组，空闲的代理还有 {free} 个
      {fit === 0 || free === 0 ? "：现在批准，会先排着，等有了位置和代理才开通；用户看到的是「排队中」" : ""}
    </span>
  );
}

function Pending({ r, ops }: { r: EnvironmentRequest; ops: Ops }) {
  const gate = useWriteGate();
  const id = r.id ?? "";
  const asked = r.software ?? [];
  const list = useSoftwareList().data;
  const items = list && (list.items ?? []);
  const [software, setSoftware] = useState<string[]>(asked);
  const [refusing, setRefusing] = useState(false);
  const changed = !sameList(software, asked);
  // Without the list claudam-control alone says whether an item is gone.
  const problem = items && software.length > 0 ? listProblem(items, software) : null;
  const who = r.user?.email ?? "已注销的用户";
  return (
    <li className="space-y-3 py-4 text-sm first:pt-0 last:pb-0" aria-label={who}>
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <UserLink user={r.user} className="font-medium" />
        <span className="text-xs text-muted-foreground">
          申请于 <Time at={r.createdAt} relative />
        </span>
      </div>
      <Fields
        rows={[
          ["用途", <Written text={r.purpose} />],
          ["要的安装项", asked.length > 0 ? <Names names={asked} /> : <None text="没选" />],
        ]}
      />
      {/* Opened by itself only when an item asked for is gone, so once the list is there. */}
      {items && (
        <Fold label={changed ? "改安装项（改过了，按下面这份装）" : "改安装项"} open={problem !== null}>
          <SoftwarePicker items={items} value={software} onChange={setSoftware} />
          {changed && (
            <Button type="button" size="xs" variant="ghost" onClick={() => setSoftware(asked)}>
              改回用户选的
            </Button>
          )}
        </Fold>
      )}
      <OpBar gate={gate} inline>
        <OpButton
          ops={ops}
          gate={gate}
          label={changed ? "按改过的安装项批准" : "批准"}
          variant="default"
          disabled={problem !== null}
          title={problem ?? undefined}
          run={async () => {
            const a = await approveRequest(id, changed ? software : undefined);
            return {
              kind: "done",
              body: (
                <p>
                  <span className="text-success-text">已批准 {who} 的申请，</span>开通的是{" "}
                  <Link to={`/tenants/${encodeURIComponent(a.tenant?.id ?? "")}`} className="font-mono underline-offset-2 hover:underline">
                    {a.tenant?.id}
                  </Link>{" "}
                  <Phase code={a.tenant?.phase} />
                </p>
              ),
            };
          }}
        />
        <Button type="button" size="sm" variant="outline" disabled={gate.disabled || ops.pending} title={gate.reason} onClick={() => setRefusing(true)}>
          拒绝…
        </Button>
      </OpBar>
      {refusing && !gate.disabled && (
        <Refuse
          who={who}
          onClose={() => setRefusing(false)}
          send={async (reason) => {
            await rejectRequest(id, reason);
            setRefusing(false);
            void ops.run("拒绝申请", async () => ({ kind: "done", body: <p className="text-success-text">已拒绝 {who} 的申请</p> }));
          }}
        />
      )}
    </li>
  );
}

function Refuse({ who, send, onClose }: { who: string; send: (reason: string) => Promise<void>; onClose: () => void }) {
  const [reason, setReason] = useState("");
  return (
    <FormDialog
      title="拒绝申请"
      api="POST /api/v1/environment-requests/{id}/reject"
      submit="拒绝"
      description={
        <>
          申请人是 <span className="break-all text-foreground">{who}</span>。理由会显示在用户端，也写进邮件。拒绝之后不能改，用户可以重新申请。
        </>
      }
      invalid={textProblem("理由", reason, REASON_MAX, true)}
      onSubmit={() => send(reason.trim())}
      onClose={onClose}
    >
      <Field className="gap-1.5">
        <FieldLabel htmlFor="refuse-reason">理由（可不填，给用户看）</FieldLabel>
        <Textarea id="refuse-reason" rows={4} value={reason} onChange={(e) => setReason(e.target.value)} />
      </Field>
    </FormDialog>
  );
}

function Names({ names }: { names: string[] }) {
  return (
    <span className="inline-flex flex-wrap gap-1.5">
      {names.map((n) => (
        <Badge key={n} variant="outline" className="font-mono">
          {n}
        </Badge>
      ))}
    </span>
  );
}

/** Requests in every state, newest first; on a user's page without the user. */
export function RequestTable({ filter, withUser = true }: { filter: RequestFilter; withUser?: boolean }) {
  const q = useEnvironmentRequests(filter);
  const items = q.data?.pages.flatMap((p) => p.items ?? []);
  return (
    <Loaded q={{ data: items, error: q.error, isError: q.isError }}>
      {(rows) =>
        rows.length === 0 ? (
          <None text="没有申请" />
        ) : (
          <>
            <Table data-testid="requests">
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>申请于</TableHead>
                  {withUser && <TableHead>用户</TableHead>}
                  <TableHead>用途</TableHead>
                  <TableHead>安装项</TableHead>
                  <TableHead>结果</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((r) => (
                  <TableRow key={r.id} className="align-top">
                    <TableCell>
                      <Time at={r.createdAt} />
                    </TableCell>
                    {withUser && (
                      <TableCell className="max-w-64 min-w-40 whitespace-normal">
                        {r.user ? <UserLink user={r.user} /> : <span className="text-muted-foreground">已注销</span>}
                      </TableCell>
                    )}
                    <TableCell className="max-w-md min-w-56 whitespace-normal">
                      <Written text={r.purpose} className="line-clamp-4" />
                    </TableCell>
                    <TableCell className="whitespace-normal">{(r.software ?? []).length > 0 ? <Names names={r.software ?? []} /> : "—"}</TableCell>
                    <TableCell className="min-w-48 space-y-1 whitespace-normal">
                      <div className="flex flex-wrap items-center gap-2">
                        <RequestState state={r.state} />
                        {r.tenant && (
                          <Link to={`/tenants/${encodeURIComponent(r.tenant)}`} className="font-mono underline-offset-2 hover:underline">
                            {r.tenant}
                          </Link>
                        )}
                      </div>
                      {r.reason && <Written text={r.reason} className="text-muted-foreground" />}
                      {r.decidedAt && (
                        <div className="text-xs text-muted-foreground">
                          <Time at={r.decidedAt} /> · <Actor actor={r.decidedBy} />
                        </div>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <Paging q={q} queryKey={["environment-requests", filter]} />
          </>
        )
      }
    </Loaded>
  );
}
