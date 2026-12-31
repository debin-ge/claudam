// The two pages about the Meridian in an environment, with their requests
// (12 §8.1).
import { useEffect, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Navigate, useSearchParams } from "react-router";
import { change } from "../api/client";
import { keys, useApiKeys, useOrders, outstanding, useOverview, useSubscriptions, type KeysOfMeridian } from "../api/queries";
import type { ApiKeyValue } from "../api/types";
import { Failed, Loaded, Loading } from "../components/loaded";
import { explain, type Words } from "../lib/errors";
import { ApiKeysPage, type KeyAnswer, type KeyOperation } from "../pages/ApiKeys";
import { ForEnvironment } from "../pages/ForEnvironment";
import { SubscriptionsPage } from "../pages/Subscriptions";
import { Page } from "./Private";
import { useUser } from "./user";

/** The environment last looked at: the links in the navigation name none. */
const visit: { env: string | null } = { env: null };

function About({ page, crumb, children }: { page: "subscriptions" | "apiKeys"; crumb: string; children: (env: string) => ReactNode }) {
  const { me } = useUser();
  const overview = useOverview(me.id);
  const pending = useOrders(me.id).data?.items.some(outstanding) ?? false;
  const [params, setParams] = useSearchParams();
  const requested = params.get("env");
  useEffect(() => {
    if (requested !== null) visit.env = requested;
  }, [requested]);
  return (
    <Page crumbs={[crumb]}>
      <Loaded query={overview}>
        {({ environments }) => {
          const last = environments.find((e) => e.id === visit.env) ?? environments[0];
          if (requested === null && last !== undefined) return <Navigate to={{ search: `?env=${last.id}` }} replace />;
          return (
            <ForEnvironment page={page} environments={environments} pending={pending} requested={requested} onSelect={(env) => setParams({ env })}>
              {children}
            </ForEnvironment>
          );
        }}
      </Loaded>
    </Page>
  );
}

function OneSubscriptions({ env }: { env: string }) {
  const { me, options } = useUser();
  const query = useSubscriptions(me.id, env);
  const again = () => void query.refetch();
  if (query.isError) return <Failed error={query.error} retry={again} />;
  if (query.data === undefined) return <Loading />;
  return <SubscriptionsPage current={query.data} contact={options.contact} refreshing={query.isFetching} onRefresh={again} />;
}

export function Subscriptions() {
  return (
    <About page="subscriptions" crumb="当前订阅">
      {(env) => <OneSubscriptions key={env} env={env} />}
    </About>
  );
}

/** No answer, or one from in between: it may have been done all the same. */
const unsure = (look: string): Words => {
  const said = `没收到回答，可能已经做成了。关上这个框，${look}`;
  return { Network: said, Internal: said, "HTTP 502": said, "HTTP 503": said, "HTTP 504": said };
};
const gone = { NotFound: "这把密钥已经没有了。", NotAvailable: "入口现在停着，做不了。" };
const words: Record<KeyOperation["kind"], Words> = {
  create: { ...gone, ...unsure("看列表里有没有它。有的话点「查看」。") },
  rotate: { ...gone, ...unsure("看列表里「轮换」的时间。换了的话点「查看」，用新的。") },
  reveal: gone,
  delete: { ...gone, ...unsure("看列表里它还在不在。") },
};

function OneApiKeys({ env }: { env: string }) {
  const { me, options } = useUser();
  const queries = useQueryClient();
  const query = useApiKeys(me.id, env);
  const at = keys.apiKeys(me.id, env);

  async function run(op: KeyOperation): Promise<KeyAnswer> {
    const path = `/environments/${env}/api-keys`;
    // The list says at once what the answer says; the next reading confirms it.
    const show = (next: (old: KeysOfMeridian["apiKeys"]) => KeysOfMeridian["apiKeys"]) =>
      queries.setQueryData<KeysOfMeridian>(at, (old) => old && { ...old, apiKeys: next(old.apiKeys) });
    try {
      if (op.kind === "delete") {
        await change("DELETE", `${path}/${op.key.id}`);
        show((old) => old.filter((k) => k.id !== op.key.id));
        return { kind: "deleted" };
      }
      const { key, value } =
        op.kind === "create"
          ? await change<ApiKeyValue>("POST", path, { name: op.name })
          : await change<ApiKeyValue>("POST", `${path}/${op.key.id}/${op.kind}`);
      show((old) => (op.kind === "create" ? [key, ...old] : old.map((k) => (k.id === key.id ? key : k))));
      return { kind: "value", name: key.name, value };
    } catch (err) {
      return { kind: "failed", error: explain(err, words[op.kind]) };
    } finally {
      void queries.invalidateQueries({ queryKey: at });
    }
  }

  return <Loaded query={query}>{({ meridian, apiKeys }) => <ApiKeysPage meridian={meridian} apiKeys={apiKeys} contact={options.contact} run={run} />}</Loaded>;
}

export function ApiKeys() {
  return (
    <About page="apiKeys" crumb="API 密钥">
      {(env) => <OneApiKeys key={env} env={env} />}
    </About>
  );
}
