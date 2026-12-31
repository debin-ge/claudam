// Who a tenant belongs to (11 §5 M14, 05 §2.8): giving it to a user,
// handing it over to another, taking it back, and how far a handover is.
// Second tier: the tenant id is typed.
import { useState, type ReactNode } from "react";
import { XIcon } from "lucide-react";
import { putOwner, type OwnerAnswer, type OwnershipCleanup, type PortalUser } from "../api/portal";
import type { TenantDetail } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { OpBar, OpOutcome, useOps, useWriteGate, type Outcome } from "../components/ops";
import { UserLink } from "../components/portal";
import { Fields, None, Time } from "../components/status";
import { UserSearch } from "../components/UserPicker";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { cleanupLabels, cleanupPending } from "../lib/portal";

const gone = ["PendingDeletion", "Deleting", "Deleted", "Purged"];

export function TenantOwner({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const o = t.ownership;
  const moving = o?.state === "Transferring";
  const gate = useWriteGate();
  const ops = useOps();
  const [to, setTo] = useState<PortalUser | null>(null);
  const why = t.term?"付费组不能转交":gone.includes(t.phase ?? "") ? `这一组是 ${t.phase}，不能再换归属` : undefined;
  const open = () => setTo(null);
  const give = async (): Promise<Outcome> => ({ kind: "done", body: <Given a={await putOwner(id, to!.id ?? "")} /> });
  const take = async (): Promise<Outcome> => ({ kind: "done", body: <Given a={await putOwner(id, null)} /> });
  const chosen = (
    <div className="space-y-2">
      <div className="font-medium">给谁</div>
      {to ? (
        <div className="flex items-center gap-2 rounded-lg border px-3 py-2">
          <span className="min-w-0 flex-1 break-all" data-testid="chosen-user">
            {to.email}
          </span>
          <Button type="button" size="icon-xs" variant="ghost" aria-label="重新选" onClick={() => setTo(null)}>
            <XIcon />
          </Button>
        </div>
      ) : (
        <UserSearch
          onPick={setTo}
          refuse={(u) => (u.disabledAt ? "停用的不能选" : u.id === t.owner?.id ? "现在就是" : null)}
        />
      )}
    </div>
  );
  return (
    <div className="space-y-4">
      <Fields
        rows={[
          ["归谁", t.owner ? <UserLink user={t.owner} /> : <None text="没有归属：用户端上谁都看不到" />],
          ...(moving
            ? ([
                [
                  "交接",
                  <span>
                    <Badge variant="progress">交接中</Badge> 从 <Time at={o.startedAt} relative /> 起，
                    {o.nextOwner ? (
                      <>
                        转给 <UserLink user={o.nextOwner} />
                      </>
                    ) : (
                      "解除归属"
                    )}
                    。没做完之前，两边在用户端都看不到这一组
                  </span>,
                ],
                ["还剩", <Cleanup c={o.cleanup} />],
              ] as [string, ReactNode][])
            : []),
        ]}
      />
      <OpBar gate={gate}>
        {!moving && !t.owner && (
          <ConfirmOp
            ops={ops}
            gate={gate}
            label="分给用户"
            verb="分给"
            hint="这一组原样归这位用户，马上生效：能在用户端看到，能换登录密钥"
            api="PUT /api/v1/tenants/{id}/owner"
            name={id}
            what="组编号"
            disabled={!!why}
            title={why}
            onOpen={open}
            invalid={to === null ? "还没选用户" : null}
            consequences={
              <ul className="list-disc pl-5">
                <li>工作 VM 的磁盘、登记的公钥、存着的登录私钥、开着的服务端口都不动，随这一组归这位用户</li>
                <li className="font-medium text-danger-text">
                  程序判断不了盘上是谁的东西：确认一直是同一个人在用再分。不是的，先重装工作 VM、换登录密钥，再来分
                </li>
                <li>不受这位用户的组数上限限制</li>
              </ul>
            }
            run={give}
          >
            {chosen}
          </ConfirmOp>
        )}
        {!moving && t.owner && (
          <>
            <ConfirmOp
              ops={ops}
              gate={gate}
              label="转给别的用户"
              verb="转给"
              hint="先断开原来的用户，等你重装工作 VM 之后才归新用户"
              api="PUT /api/v1/tenants/{id}/owner"
              name={id}
              what="组编号"
              disabled={!!why}
              title={why}
              onOpen={open}
              invalid={to === null ? "还没选用户" : null}
              consequences={<Handover />}
              run={give}
            >
              {chosen}
            </ConfirmOp>
            <ConfirmOp
              ops={ops}
              gate={gate}
              label="解除归属"
              verb="解除"
              hint="先断开原来的用户，等你重装工作 VM 之后这一组不归任何人"
              api="PUT /api/v1/tenants/{id}/owner · user null"
              name={id}
              what="组编号"
              disabled={!!why}
              title={why}
              consequences={<Handover />}
              run={take}
            />
          </>
        )}
        {moving && o.nextOwner && (
          <ConfirmOp
            ops={ops}
            gate={gate}
            label="改成解除归属"
            verb="改成解除"
            hint="不给新用户了；清理还是要做完，做完之后这一组不归任何人"
            api="PUT /api/v1/tenants/{id}/owner · user null"
            name={id}
            what="组编号"
            disabled={!!why}
            title={why}
            consequences={
              <ul className="list-disc pl-5">
                <li>交接的目标去掉：清理做完之后这一组没有归属，要再给谁，到时候重新分</li>
                <li>已经撤销的公钥和关掉的端口不恢复；原来的用户也不会拿回这一组</li>
              </ul>
            }
            run={take}
          />
        )}
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

function Handover() {
  return (
    <ul className="list-disc pl-5">
      <li className="font-medium text-danger-text">马上撤销登记的公钥、删掉存着的登录私钥、关掉全部服务端口：原来的用户正在进行的连接断开，在用户端看不到这一组</li>
      <li>还要另外点「重装工作 VM」才完成：盘上原来的数据全部清掉。这里不会自动重装</li>
      <li>没做完之前，不能登记或生成登录密钥、不能开服务端口。开始之后不能换成另一位用户，只能改成解除</li>
    </ul>
  );
}

/** The four things a handover waits for; what is left says what to do. */
function Cleanup({ c }: { c: OwnershipCleanup | null | undefined }) {
  if (!c) return <None text="—" />;
  return (
    <ul className="space-y-1" aria-label="交接的清理">
      {(Object.keys(cleanupLabels) as (keyof OwnershipCleanup)[]).map((k) => {
        const state = c[k];
        return (
          <li key={k} className="flex flex-wrap items-center gap-2">
            <span className="w-20">{cleanupLabels[k]}</span>
            {state === "Pending" ? (
              <>
                <Badge variant="warning">没做完</Badge>
                <span className="text-xs text-muted-foreground">{cleanupPending[k]}</span>
              </>
            ) : state === "Done" ? (
              <Badge variant="success">做完了</Badge>
            ) : (
              <Badge variant="neutral">用不着</Badge>
            )}
          </li>
        );
      })}
    </ul>
  );
}

function Given({ a }: { a: OwnerAnswer }) {
  if (a.ownership?.state === "Transferring")
    return <p className="text-progress-text">交接开始了：公钥已撤销，端口在关。接下来到「危险操作」里点「重装工作 VM」，装好之后自动完成</p>;
  return a.owner ? (
    <p className="text-success-text">
      已归 <UserLink user={a.owner} />
    </p>
  ) : (
    <p className="text-success-text">现在没有归属</p>
  );
}
