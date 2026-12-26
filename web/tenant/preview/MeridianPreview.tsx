// The two pages about a Meridian, answering to the buttons in this page only.
import { useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";
import type { CurrentSubscriptions } from "../src/api/queries";
import type { ApiKey, Environment, Meridian, Subscription } from "../src/api/types";
import { ApiKeysPage, type KeyAnswer, type KeyOperation } from "../src/pages/ApiKeys";
import { ForEnvironment } from "../src/pages/ForEnvironment";
import { SubscriptionsPage } from "../src/pages/Subscriptions";
import { apiKeys, contact, environment, maxPlan, meridian } from "./data";

const pause = (ms = 400) => new Promise((done) => setTimeout(done, ms));

export interface Which {
  environments?: Environment[];
  /** A request waits. */
  pending?: boolean;
}

function About({ page, environments = [environment], pending = false, children }: Which & { page: "subscriptions" | "apiKeys"; children: (env: string) => ReactNode }) {
  const [params, setParams] = useSearchParams();
  return (
    <ForEnvironment page={page} environments={environments} pending={pending} requested={params.get("env") ?? environments[0]?.id ?? null} onSelect={(env) => setParams({ ...Object.fromEntries(params), env })}>
      {children}
    </ForEnvironment>
  );
}

const at = (observedAt: string, items: Subscription[]): CurrentSubscriptions => ({ entrance: "Ready", subscriptions: { observedAt, items } });

function OneSubscriptions({ entrance, items, failsOnce }: { entrance: Meridian["state"]; items: Subscription[]; failsOnce: boolean }) {
  const [current, setCurrent] = useState<CurrentSubscriptions>(entrance === "Ready" && !failsOnce ? at("2026-12-25T02:18:00Z", items) : { entrance, subscriptions: null });
  const [refreshing, setRefreshing] = useState(false);
  async function refresh() {
    setRefreshing(true);
    await pause();
    setCurrent(at("2026-12-25T02:22:00Z", items));
    setRefreshing(false);
  }
  return <SubscriptionsPage current={current} contact={contact} refreshing={refreshing} onRefresh={() => void refresh()} />;
}

/** Only the first environment has a Meridian. */
export function SubscriptionsPreview({ entrance = "Ready", items = [maxPlan], failsOnce = false, ...which }: Which & { entrance?: Meridian["state"]; items?: Subscription[]; failsOnce?: boolean }) {
  return (
    <About page="subscriptions" {...which}>
      {(env) => <OneSubscriptions key={env} entrance={env === environment.id ? entrance : "NotSet"} items={items} failsOnce={failsOnce} />}
    </About>
  );
}

const value = (key: ApiKey) => `cm_SAMPLE-ONLY-${key.id}-${key.suffix}`;

function OneApiKeys({ state, start }: { state: Meridian["state"]; start: ApiKey[] }) {
  const [keys, setKeys] = useState(start);
  const [made, setMade] = useState(1000);
  async function run(op: KeyOperation): Promise<KeyAnswer> {
    await pause(150);
    if (op.kind === "delete") {
      setKeys(keys.filter((k) => k.id !== op.key.id));
      return { kind: "deleted" };
    }
    if (op.kind === "reveal") return { kind: "value", name: op.key.name, value: value(op.key) };
    const now = new Date().toISOString();
    const suffix = String(made);
    setMade(made + 1);
    const key: ApiKey = op.kind === "create" ? { id: `mk_${suffix}`, name: op.name, suffix, createdAt: now, rotatedAt: null, lastUsedAt: null } : { ...op.key, suffix, rotatedAt: now, lastUsedAt: null };
    setKeys(op.kind === "create" ? [key, ...keys] : keys.map((k) => (k.id === key.id ? key : k)));
    return { kind: "value", name: key.name, value: value(key) };
  }
  const reached = state === "Ready" || state === "Preparing";
  return <ApiKeysPage meridian={{ ...meridian, state, baseUrl: reached ? meridian.baseUrl : null }} apiKeys={keys} contact={contact} run={run} />;
}

export function ApiKeysPreview({ state = "Ready", keys = apiKeys, ...which }: Which & { state?: Meridian["state"]; keys?: ApiKey[] }) {
  return (
    <About page="apiKeys" {...which}>
      {(env) => <OneApiKeys key={env} state={env === environment.id ? state : "NotSet"} start={env === environment.id ? keys : []} />}
    </About>
  );
}
