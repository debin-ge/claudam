// The pages behind the login, with their requests (12 §6 to §8).
import { useCallback, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Navigate, useNavigate, useParams } from "react-router";
import { change } from "../api/client";
import { keys, useActivity, useAnnouncements, useOverview, useSessions, useSoftware, type Overview } from "../api/queries";
import type { Access, Environment, EnvironmentRequest, Me } from "../api/types";
import { BoxError, ConfirmButton, type Result } from "../components/dialogs";
import { AppLayout } from "../components/layout";
import { Loaded } from "../components/loaded";
import { Row, Rows, Section, Time } from "../components/page";
import { Button } from "../components/ui/button";
import { attempt, explain } from "../lib/errors";
import { googleWords } from "../lib/googleResult";
import { leave } from "../lib/next";
import { useTakenHash } from "../lib/takenHash";
import { AccountPage, ConfirmGoogle } from "../pages/Account";
import { NotFoundPage } from "../pages/Notices";
import { ActivityPage, AnnouncementsPage } from "../pages/Records";
import { ApplyPage, ProgressPage, RejectedPage } from "../pages/Request";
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

/** Reads the requests and environments again. */
function useRefresh(): () => Promise<void> {
  const { me } = useUser();
  const queries = useQueryClient();
  return useCallback(() => queries.invalidateQueries({ queryKey: keys.overview(me.id) }), [queries, me.id]);
}

function useWithdraw(): (request: EnvironmentRequest) => Promise<Result> {
  const refresh = useRefresh();
  return (request) =>
    attempt(async () => {
      try {
        await change("DELETE", `/requests/${request.id}`);
      } finally {
        await refresh();
      }
    });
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
  return <EnvironmentPage env={env} software={[]} contact={options.contact} actions={actions} />;
}

/** One environment, or how far it is while it is being made for a request. */
function EnvironmentOrProgress({ env, requests }: { env: Environment; requests: EnvironmentRequest[] }) {
  const { me } = useUser();
  const withdraw = useWithdraw();
  const request = requests.find((r) => r.environmentId === env.id);
  if (request && (env.state === "Queued" || env.state === "Preparing")) return <ProgressPage request={request} stage={env.state} email={me.email} onWithdraw={() => withdraw(request)} />;
  return <OneEnvironment key={env.id} env={env} />;
}

/** For an account that may have more than it has (12 §6). */
function OneMore({ data: { environments, requests } }: { data: Overview }) {
  const { me } = useUser();
  const navigate = useNavigate();
  const withdraw = useWithdraw();
  const pending = requests.find((r) => r.state === "Pending");
  if (environments.length === 0 || (!pending && environments.length >= me.tenantLimit)) return null;
  return (
    <Section title="再要一个环境">
      <Rows>
        {pending ? (
          <Row
            title="申请在等批准"
            description={
              <>
                <Time at={pending.createdAt} /> 提交 · {pending.purpose}
              </>
            }
            actions={
              <ConfirmButton label="撤回申请" title="撤回这份申请？" confirmLabel="撤回" run={() => withdraw(pending)}>
                <p>撤回之后可以改一改再提交。</p>
              </ConfirmButton>
            }
          />
        ) : (
          <Row
            title={`最多可以有 ${me.tenantLimit} 个，现在 ${environments.length} 个`}
            actions={
              <Button type="button" size="sm" variant="outline" onClick={() => void navigate("/environments/apply")}>
                申请
              </Button>
            }
          />
        )}
      </Rows>
    </Section>
  );
}

export function Environments() {
  const { me } = useUser();
  const overview = useOverview(me.id);
  const withdraw = useWithdraw();
  const only = overview.data?.environments.length === 1 ? overview.data.environments[0] : undefined;
  return (
    <Page crumbs={only ? ["我的环境", only.id] : ["我的环境"]}>
      <Latest />
      <Loaded query={overview}>
        {(data) => {
          const { environments, requests } = data;
          const [first] = environments;
          const [latest] = requests;
          if (first === undefined) {
            if (latest?.state === "Pending") return <ProgressPage request={latest} stage="Pending" email={me.email} onWithdraw={() => withdraw(latest)} />;
            if (latest?.state === "Rejected") return <RejectedPage request={latest} />;
            return <ApplyForm />;
          }
          return (
            <>
              {environments.length > 1 ? <EnvironmentsPage envs={environments} /> : <EnvironmentOrProgress env={first} requests={requests} />}
              <OneMore data={data} />
            </>
          );
        }}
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
        {({ environments, requests }) => {
          const env = environments.find((e) => e.id === id);
          return env ? <EnvironmentOrProgress env={env} requests={requests} /> : <NotFoundPage what="没有这个环境" to="/environments" action="看我的环境" />;
        }}
      </Loaded>
    </Page>
  );
}

function ApplyForm() {
  const { me } = useUser();
  const software = useSoftware(me.id);
  const refresh = useRefresh();
  const navigate = useNavigate();
  return (
    <Loaded query={software}>
      {(items) => (
        <ApplyPage
          email={me.email}
          software={items}
          onSubmit={(purpose, chosen) =>
            attempt(async () => {
              // In the order of the list: the order they are installed in.
              await change("POST", "/requests", { purpose, software: items.map((s) => s.name).filter((name) => chosen.includes(name)) });
              await refresh();
              void navigate("/environments", { replace: true });
            })
          }
        />
      )}
    </Loaded>
  );
}

export function Apply() {
  const { me } = useUser();
  const overview = useOverview(me.id);
  return (
    <Page crumbs={["我的环境", "申请"]}>
      <Loaded query={overview}>
        {({ environments, requests }) => (environments.length >= me.tenantLimit || requests.some((r) => r.state === "Pending") ? <Navigate to="/environments" replace /> : <ApplyForm />)}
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
          confirm={() => attempt(async () => show((await change<{ user: Me }>("POST", "/google/complete")).user), { pending: "这次绑定过期了，请重新点「绑定」。" })}
        />
      )}
      <Loaded query={overview}>
        {({ environments, requests }) => (
          <Loaded query={sessions}>
            {(items) => (
              <AccountPage
                me={me}
                sessions={items}
                owns={environments.length > 0 ? "environment" : requests.some((r) => r.state === "Pending") ? "request" : null}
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
