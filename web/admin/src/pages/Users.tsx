// The portal's users (11 §5 M14, 03 §4.13): the list, and one user with
// their tenants, requests and what they did. Disabling and the limit are
// first tier; deleting is second, with the address typed.
import { useState, type FormEvent, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { deleteUser, patchUser, useUser, useUsers, type PortalUser } from "../api/portal";
import { ConfirmOp } from "../components/confirm";
import { Choose, TextField } from "../components/form";
import { Paging } from "../components/lists";
import { LoginMethods, UserLink, UserState } from "../components/portal";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { Fields, Loaded, None, PageHeader, Phase, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { limitProblem, TENANT_LIMIT_MAX } from "../lib/portal";
import { RequestTable } from "./Requests";
import { AuditLog } from "./SystemLists";

export function UsersPage() {
  const [params, setParams] = useSearchParams();
  const state = params.get("state") ?? "";
  const q = params.get("q") ?? "";
  const [text, setText] = useState(q);
  const filter = { state, q };
  const users = useUsers(filter);
  const items = users.data?.pages.flatMap((p) => p.items ?? []);
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(params);
    if (value === "") next.delete(key);
    else next.set(key, value);
    setParams(next, { replace: true });
  };
  const search = (e: FormEvent) => {
    e.preventDefault();
    set("q", text.trim());
  };
  return (
    <>
      <PageHeader title="用户" description="用户端的账号，新的在前。点邮箱看这个账号的组、申请和操作记录。邮箱是用户自己填的，没有别的身份信息。" />
      <Section title="用户列表">
        <div className="mb-4 flex flex-wrap items-center gap-3 text-sm">
          <Choose
            label="状态"
            value={state}
            onValueChange={(v) => set("state", v)}
            items={[
              { value: "", label: "全部状态" },
              { value: "Active", label: "正常" },
              { value: "Disabled", label: "停用" },
            ]}
            className="min-w-32"
          />
          <form onSubmit={search} className="flex items-center gap-2" aria-label="找用户">
            <Input aria-label="邮箱或标识" className="h-8 w-72" value={text} onChange={(e) => setText(e.target.value)} placeholder="邮箱的一段，或完整的标识" autoComplete="off" spellCheck={false} />
            <Button type="submit" size="sm" variant="outline">
              找
            </Button>
          </form>
        </div>
        <Loaded q={{ data: items, error: users.error, isError: users.isError }}>
          {(rows) =>
            rows.length === 0 ? (
              <None text={state === "" && q === "" ? "还没有人注册" : "没有符合条件的用户"} />
            ) : (
              <>
                <UserTable rows={rows} />
                <Paging q={users} queryKey={["users", filter]} />
              </>
            )
          }
        </Loaded>
      </Section>
    </>
  );
}

function UserTable({ rows }: { rows: PortalUser[] }) {
  return (
    <div className="-mx-6 border-t">
      <Table>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead className="pl-6">邮箱</TableHead>
            <TableHead>状态</TableHead>
            <TableHead>怎么登录</TableHead>
            <TableHead>组</TableHead>
            <TableHead>注册于</TableHead>
            <TableHead className="pr-6">最近登录</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((u) => (
            <TableRow key={u.id} className="align-top">
              <TableCell className="max-w-96 min-w-56 pl-6 whitespace-normal">
                <UserLink user={{ id: u.id, email: u.email }} className="font-medium" />
              </TableCell>
              <TableCell>
                <UserState user={u} />
              </TableCell>
              <TableCell>
                <LoginMethods user={u} />
              </TableCell>
              <TableCell className="whitespace-normal">
                <Owned user={u} />
              </TableCell>
              <TableCell>
                <Time at={u.createdAt} />
              </TableCell>
              <TableCell className="pr-6">
                <Time at={u.lastLoginAt} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

/** The user's tenants as links, and how many of the limit they are. */
function Owned({ user, phases = false }: { user: PortalUser; phases?: boolean }) {
  const list = user.tenants ?? [];
  return (
    <div className="space-y-1">
      <div className="text-xs text-muted-foreground">
        {list.length} 组，自己申请最多到 {user.tenantLimit ?? 0} 组
      </div>
      {list.length > 0 && (
        <ul className="flex flex-wrap gap-x-3 gap-y-1" aria-label="名下的组">
          {list.map((t) => (
            <li key={t.id} className="inline-flex items-center gap-1.5">
              <Link to={`/tenants/${encodeURIComponent(t.id ?? "")}`} className="font-mono underline-offset-2 hover:underline">
                {t.id}
              </Link>
              {phases && <Phase code={t.phase} />}
              {t.ownershipState === "Transferring" && <Badge variant="progress">交接中</Badge>}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export function UserDetailPage() {
  const { id = "" } = useParams();
  const user = useUser(id);
  return <Loaded q={user}>{(u) => <User key={id} u={u} />}</Loaded>;
}

function User({ u }: { u: PortalUser }) {
  const id = u.id ?? "";
  const owned = u.tenants ?? [];
  return (
    <>
      <PageHeader
        title={<span className="break-all">{u.email}</span>}
        description={
          <>
            <UserState user={u} />
            <span aria-hidden>·</span>
            <code className="font-mono text-xs break-all">{id}</code>
          </>
        }
      />
      <Section title="账号">
        <Fields
          rows={[
            ["怎么登录", <LoginMethods user={u} />],
            ["注册于", <Time at={u.createdAt} relative />],
            ["最近登录", u.lastLoginAt ? <Time at={u.lastLoginAt} relative /> : <None text="还没登录过" />],
            ...(u.disabledAt ? [["停用于", <Time at={u.disabledAt} relative />] as [string, ReactNode]] : []),
            [
              "组",
              <div className="space-y-1">
                <Owned user={u} phases />
                {owned.length > 0 && (
                  <Link to={`/tenants?owner=${encodeURIComponent(id)}`} className="text-xs underline underline-offset-2 hover:text-foreground">
                    在组列表里看
                  </Link>
                )}
              </div>,
            ],
          ]}
        />
      </Section>
      <Section title="操作" description="一点就发，不用确认">
        <UserOps u={u} />
      </Section>
      <Section title="申请" description="这个账号提过的申请，新的在前；待批的到「申请」页去批">
        <RequestTable filter={{ user: id }} withUser={false} />
      </Section>
      <Section title="操作记录" description="审计日志里这个账号做过的事，被拒的也在；密码、验证码、密钥不记">
        <AuditLog actor={`user:${id}`} />
      </Section>
      <Section title="危险操作" description="要输入邮箱确认" className="ring-danger-line">
        <DeleteUser u={u} />
      </Section>
    </>
  );
}

function UserOps({ u }: { u: PortalUser }) {
  const id = u.id ?? "";
  const gate = useWriteGate();
  const ops = useOps();
  return (
    <div>
      <OpBar gate={gate}>
        {u.disabledAt ? (
          <OpButton
            ops={ops}
            gate={gate}
            label="恢复账号"
            verb="恢复"
            hint="又能登录、能申请。停用时退出的登录不恢复，要重新登录。名下各组的 Meridian 入口跟着恢复，作废的密钥不恢复，要他重新创建"
            run={async () => {
              await patchUser(id, { disabled: false });
              return { kind: "done", body: <p className="text-success-text">已恢复：现在能登录了</p> };
            }}
          />
        ) : (
          <OpButton
            ops={ops}
            gate={gate}
            label="停用账号"
            verb="停用"
            hint={
              <>
                马上退出所有登录，登不进来，也不能申请。名下各组的 Meridian 入口停着，密钥全部作废。组照常跑：SSH 照样连得上，别的服务网址照样能用。要断开，到那一组撤销公钥、关掉服务端口，或者销毁
              </>
            }
            run={async () => {
              await patchUser(id, { disabled: true });
              return { kind: "done", body: <p className="text-success-text">已停用：所有登录都退出了，Meridian 密钥都作废了，名下的组照常跑</p> };
            }}
          />
        )}
      </OpBar>
      <LimitForm key={u.tenantLimit} u={u} ops={ops} gate={gate} />
      <OpOutcome ops={ops} />
    </div>
  );
}

function LimitForm({ u, ops, gate }: { u: PortalUser; ops: ReturnType<typeof useOps>; gate: ReturnType<typeof useWriteGate> }) {
  const [limit, setLimit] = useState(String(u.tenantLimit ?? 0));
  const problem = limitProblem(limit);
  const same = problem === null && Number(limit) === u.tenantLimit;
  return (
    <form
      aria-label="改组数上限"
      className="mt-4 flex flex-wrap items-end gap-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (problem || same || gate.disabled) return;
        const sent = Number(limit);
        void ops.run("改组数上限", async () => {
          await patchUser(u.id ?? "", { tenantLimit: sent });
          return { kind: "done", body: <p className="text-success-text">组数上限现在是 {sent}</p> };
        });
      }}
    >
      <TextField
        label="组数上限"
        value={limit}
        onValueChange={setLimit}
        inputMode="numeric"
        className="max-w-24"
        fieldClassName="w-auto"
        aria-invalid={problem ? true : undefined}
        hint={problem ?? `自己申请最多到几组，0 到 ${TENANT_LIMIT_MAX}。你手动分给这个账号的不受它限制；降到比现在少，已有的组不动`}
      />
      <Button type="submit" size="sm" variant="outline" className="mb-6" disabled={gate.disabled || ops.pending || problem !== null || same} title={gate.reason ?? (same ? "没改" : undefined)}>
        保存上限
      </Button>
    </form>
  );
}

function DeleteUser({ u }: { u: PortalUser }) {
  const gate = useWriteGate();
  const ops = useOps();
  const [gone, setGone] = useState(false);
  const owned = (u.tenants ?? []).length;
  const why = gone ? "已经删了" : owned > 0 ? `名下还有 ${owned} 组：先销毁，或转给别人` : undefined;
  return (
    <div>
      <OpBar gate={gate}>
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="删除账号"
          verb="删除"
          hint="账号没了，邮箱以后可以重新注册，是一个全新的账号。名下还有组、没完成的交接或待批的申请时删不掉"
          api="DELETE /api/v1/users/{id}"
          name={u.email ?? ""}
          what="用户的邮箱"
          disabled={why !== undefined}
          title={why}
          consequences={
            <ul className="list-disc pl-5">
              <li className="font-medium text-danger-text">邮箱、密码、Google 绑定、所有登录都删掉，不能恢复</li>
              <li>以前的申请留着，但用途和拒绝理由清空、不再写是谁；审计日志里留着这个账号的标识，不留邮箱</li>
              <li>这个账号还没发出去的通知邮件不发了</li>
            </ul>
          }
          run={async () => {
            await deleteUser(u.id ?? "");
            setGone(true);
            return {
              kind: "done",
              body: (
                <p className="text-success-text">
                  已删除。
                  <Link to="/users" className="underline underline-offset-2">
                    回到用户列表
                  </Link>
                </p>
              ),
            };
          }}
        />
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}
