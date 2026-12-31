// The pages behind the login, with their requests (12 §6 to §8).
import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "react-router";
import { change, get } from "../api/client";
import { keys, useActivity, useAnnouncements, useOverview, useSessions, useOrders, outstanding, type Overview } from "../api/queries";
import type { Access, Environment, Me, ApiKey } from "../api/types";
import { BoxError, ConfirmButton } from "../components/dialogs";
import { AppLayout } from "../components/layout";
import { Loaded } from "../components/loaded";
import { PageHeader, Section, Rows, Row } from "../components/page";
import { buttonVariants } from "../components/ui/button";
import { attempt, explain } from "../lib/errors";
import { googleWords } from "../lib/googleResult";
import { leave } from "../lib/next";
import { useTakenHash } from "../lib/takenHash";
import { AccountPage, ConfirmGoogle } from "../pages/Account";
import { NotFoundPage } from "../pages/Notices";
import { ActivityPage, AnnouncementsPage } from "../pages/Records";
import { TermPanel, orderLabel } from "../pages/Commerce";
import { EnvironmentPage, EnvironmentsPage, LatestAnnouncement } from "../pages/environment/Environment";
import type { EnvironmentActions } from "../pages/environment/actions";
import { goToGoogle } from "./Public";
import { useUser } from "./user";

export function Page({ crumbs, children }: { crumbs: string[]; children: ReactNode }) {
  const { me, options, logout, logoutError } = useUser();
  return (
    <AppLayout email={me.email} contact={options.contact} crumbs={crumbs} onLogout={logout}>
      {logoutError && <BoxError>{logoutError}</BoxError>}
      {children}
    </AppLayout>
  );
}

function Latest() {
  const { me } = useUser();
  const item = useAnnouncements(me.id).data?.[0];
  return item && <LatestAnnouncement item={item} />;
}

function Revocations({ id }: { id: string }) {
  const { me } = useUser();
  const queries = useQueryClient();
  const path = "/environments/" + id;
  const query = useQuery({ queryKey: ["of", me.id, "revocations", id], queryFn: () => get<{ items: ApiKey[] }>(path + "/api-keys") });
  const revoke = (suffix: string) =>
    attempt(async () => {
      await change("DELETE", path + suffix);
      await queries.invalidateQueries({ queryKey: keys.of(me.id) });
    });
  return (
    <Section title="撤销密钥" description="暂停期间不能查看或新建密钥。已撤销的密钥在续费后也不会恢复。">
      <Rows>
        <Row
          title="SSH 登录密钥"
          actions={
            <ConfirmButton label="撤销登录密钥" title="撤销登录密钥？" confirmLabel="撤销" run={() => revoke("/access-key")}>
              恢复后需设置新的登录密钥。
            </ConfirmButton>
          }
        />
      </Rows>
      <Loaded query={query}>
        {({ items }) =>
          items.length > 0 && (
            <Rows>
              {items.map((k) => (
                <Row
                  key={k.id}
                  title={k.name}
                  actions={
                    <ConfirmButton label="删除 API 密钥" title="删除这把 API 密钥？" confirmLabel="删除" run={() => revoke("/api-keys/" + k.id)}>
                      删除后无法恢复。
                    </ConfirmButton>
                  }
                />
              ))}
            </Rows>
          )
        }
      </Loaded>
    </Section>
  );
}
function OneEnvironment({ env }: { env: Environment }) {
  const { me, options } = useUser();
  const queries = useQueryClient();
  const path = `/environments/${env.id}`;

  /** Shows the new state of the login at once; the next reading confirms it. */
  const access = (next: (old: Access) => Access) => {
    queries.setQueryData<Overview>(
      keys.overview(me.id),
      (old) => old && { ...old, environments: old.environments.map((e) => (e.id === env.id ? { ...e, access: next(e.access) } : e)) },
    );
    void queries.invalidateQueries({ queryKey: keys.overview(me.id) });
  };
  const actions: EnvironmentActions = {
    readKey: async () => {
      try {
        return { key: (await change<{ privateKey: string }>("POST", `${path}/credentials/access-key/reveal`)).privateKey };
      } catch (err) {
        return { error: explain(err) };
      }
    },
    deleteKeyCopy: () =>
      attempt(async () => {
        await change("DELETE", `${path}/credentials/access-key`);
        access((a) => ({ ...a, privateKeyStored: false }));
      }),
    generateKey: () =>
      attempt(async () => {
        const answer = await change<{ access: Access }>("POST", `${path}/actions/generate-access-key`);
        access(() => answer.access);
      }),
    setPublicKey: (publicKey) =>
      attempt(async () => {
        const answer = await change<{ access: Access }>("PUT", `${path}/access-key`, { publicKey });
        access(() => answer.access);
      }),
    revokeKey: () =>
      attempt(async () => {
        await change("DELETE", `${path}/access-key`);
        access((a) => ({ ...a, state: "Unavailable", keySource: null, keyFingerprint: null, privateKeyStored: false }));
      }),
  };
  const blocked = env.term && !["Active", "PendingDelivery"].includes(env.term.state);
  return (
    <>
      {blocked && <PageHeader title={"环境 " + env.id} />}
      <TermPanel env={env} contact={options.contact} />
      {env.term?.state === "Suspended" && <Revocations id={env.id} />}
      {!blocked && <EnvironmentPage env={env} software={[]} contact={options.contact} actions={actions} />}
    </>
  );
}

export function Environments() {
  const { me } = useUser();
  const overview = useOverview(me.id);
  const pending = useOrders(me.id).data?.items.find(outstanding);
  const only = overview.data?.environments.length === 1 ? overview.data.environments[0] : undefined;
  return (
    <Page crumbs={only ? ["我的环境", only.id] : ["我的环境"]}>
      <Latest />
      <Loaded query={overview}>
        {({ environments }) => (
          <>
            {pending && (
              <Section
                title="进行中的订单"
                actions={
                  <Link className={buttonVariants({ variant: "outline", size: "sm" })} to={"/orders/" + pending.id}>
                    查看订单
                  </Link>
                }
                description={pending.product.name + " · " + orderLabel(pending)}
              />
            )}
            {only ? (
              <OneEnvironment env={only} key={only.id} />
            ) : environments.length > 1 ? (
              <EnvironmentsPage envs={environments} />
            ) : (
              <PageHeader title="我的环境" description="还没有环境。选好使用时长，付款后自动开通。" />
            )}
            {environments.length > 0 && environments.length < me.tenantLimit && (
              <p className="text-sm text-muted-foreground">
                最多可以有 {me.tenantLimit} 个，现在 {environments.length} 个
              </p>
            )}
            {environments.length < me.tenantLimit && !pending && (
              <Link className={buttonVariants()} to="/products">
                选购环境
              </Link>
            )}
          </>
        )}
      </Loaded>
    </Page>
  );
}

export function EnvironmentByID() {
  const { me } = useUser();
  const { id = "" } = useParams();
  const overview = useOverview(me.id);
  return (
    <Page crumbs={["我的环境", id]}>
      <Latest />
      <Loaded query={overview}>
        {({ environments }) => {
          const env = environments.find((e) => e.id === id);
          return env ? <OneEnvironment key={id} env={env} /> : <NotFoundPage what="没有这个环境" to="/environments" action="看我的环境" />;
        }}
      </Loaded>
    </Page>
  );
}

export function Announcements() {
  const { me } = useUser();
  return (
    <Page crumbs={["公告"]}>
      <Loaded query={useAnnouncements(me.id)}>{(items) => <AnnouncementsPage items={items} />}</Loaded>
    </Page>
  );
}

export function ActivityLog() {
  const { me } = useUser();
  return (
    <Page crumbs={["操作记录"]}>
      <Loaded query={useActivity(me.id)}>{(items) => <ActivityPage items={items} />}</Loaded>
    </Page>
  );
}

export function Account() {
  const { me, options } = useUser();
  const queries = useQueryClient();
  const sessions = useSessions(me.id);
  const orders = useOrders(me.id);
  const overview = useOverview(me.id);
  const google = new URLSearchParams(useTakenHash()).get("google");
  const [closed, setClosed] = useState(false);
  const show = (user: Me) => queries.setQueryData(keys.me, user);
  const reread = () => queries.invalidateQueries({ queryKey: keys.sessions(me.id) });
  return (
    <Page crumbs={["账号"]}>
      {google !== null && googleWords[google] && <BoxError>{googleWords[google]}</BoxError>}
      {google === "confirm" && !closed && !me.googleLinked && (
        <ConfirmGoogle
          email={me.email}
          onClose={() => setClosed(true)}
          confirm={() =>
            attempt(async () => show((await change<{ user: Me }>("POST", "/google/complete")).user), { pending: "这次绑定过期了，请重新点「绑定」。" })
          }
        />
      )}
      <Loaded query={overview}>
        {({ environments }) => (
          <Loaded query={sessions}>
            {(items) => (
              <AccountPage
                me={me}
                sessions={items}
                owns={environments.length > 0 ? "environment" : orders.data?.items.some(outstanding) ? "order" : null}
                contact={options.contact}
                googleEnabled={options.googleEnabled}
                actions={{
                  setPassword: (password) =>
                    attempt(async () => {
                      show(await change<Me>("PUT", "/me/password", { password }));
                      await reread();
                    }),
                  linkGoogle: () => goToGoogle("link"),
                  unlinkGoogle: () => attempt(async () => show(await change<Me>("DELETE", "/me/google"))),
                  revokeSession: (id) =>
                    attempt(async () => {
                      try {
                        await change("DELETE", `/sessions/${id}`);
                      } finally {
                        await reread();
                      }
                    }),
                  deleteAccount: () =>
                    attempt(async () => {
                      await change("DELETE", "/me", { confirm: me.email });
                      leave();
                    }),
                }}
              />
            )}
          </Loaded>
        )}
      </Loaded>
    </Page>
  );
}
