import { useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useLocation, useNavigate, useParams, useSearchParams } from "react-router";
import { change, get } from "../api/client";
import { keys, outstanding, useOrders, useOverview, useSoftware } from "../api/queries";
import type { Checkout, Order, Product, Environment } from "../api/types";
import { BoxError } from "../components/dialogs";
import { Loaded } from "../components/loaded";
import { Fields, PageHeader, Section, ToneBadge, Time } from "../components/page";
import { Button, buttonVariants } from "../components/ui/button";
import { explain } from "../lib/errors";
import { OrderInfo, OrderRows, ProductCards, TestPayments, orderLabel, price, useCatalog } from "../pages/Commerce";
import { Page } from "./Private";
import { useUser } from "./user";

/** Where Stripe's payment pages are; the browser is sent nowhere else. */
const STRIPE = "https://checkout.stripe.com/";

function usePay() {
  const { me } = useUser();
  const navigate = useNavigate();
  const cache = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function run(make: () => Promise<Checkout>) {
    setBusy(true);
    setError("");
    try {
      const x = await make();
      const path = "/orders/" + x.order.id;
      cache.setQueryData(["of", me.id, "order", x.order.id], x.order);
      void cache.invalidateQueries({ queryKey: keys.overview(me.id) });
      void cache.invalidateQueries({ queryKey: ["of", me.id, "orders"] });
      await navigate(x.url === path + "#checkout" ? x.url : path, { replace: true });
      // The order stays behind it in the history. The address is kept nowhere.
      if (x.url?.startsWith(STRIPE)) window.location.assign(x.url);
    } catch (err) {
      setError(explain(err));
    } finally {
      setBusy(false);
    }
  }
  return { busy, run, error: error && <BoxError>{error}</BoxError> };
}

export function Products() {
  const catalog = useCatalog();
  const env = useSearchParams()[0].get("env") || undefined;
  const { me } = useUser();
  const software = useSoftware(me.id);
  const groups = useOverview(me.id);
  const full = !env && (groups.data?.environments.length ?? 0) >= me.tenantLimit;
  const title = env ? "续费环境 " + env : "选购环境";
  return (
    <Page crumbs={["产品"]}>
      <PageHeader title={title} description={env ? "续费保留原来的环境和数据。" : "付款后自动开通，首次可用时开始计费。"} />
      <Section title="统一配置" description="2 核 · 4 GiB 内存 · 40 GiB 磁盘 · 独占出口 IP">
        <p className="text-sm">当前预装 {software.data?.map((i) => i.name).join("、") || "—"}，以开通时的安装项为准。续费保留现有配置。</p>
        {full && (
          <Link to="/environments" className="underline">
            已达环境数上限，返回我的环境续费
          </Link>
        )}
      </Section>
      <Loaded query={catalog}>{(data) => <ProductCards catalog={full ? { ...data, sales: false } : data} env={env} />}</Loaded>
    </Page>
  );
}

export function Purchase() {
  const { id } = useParams();
  const env = useSearchParams()[0].get("env") || undefined;
  const { me } = useUser();
  const overview = useOverview(me.id);
  const catalog = useCatalog();
  return (
    <Page crumbs={["产品", "确认订单"]}>
      <PageHeader title="确认订单" />
      <Loaded query={catalog}>
        {(data) => (
          <Loaded query={overview}>
            {({ environments }) => {
              const p = data.items.find((p) => p.id === id);
              const can = env ? data.payments && p?.allowRenew && environments.find((e) => e.id === env)?.term?.canRenew : data.sales && p?.allowNew;
              if (!p || !can)
                return (
                  <Section title={env ? "当前无法续费" : "产品暂不可购买"}>
                    <Link to="/environments">返回我的环境</Link>
                  </Section>
                );
              return (
                <Confirmation
                  key={[id, p.version, env].join("-")}
                  product={p}
                  env={env}
                  term={environments.find((e) => e.id === env)?.term}
                  simulation={data.simulation}
                  test={data.test}
                />
              );
            }}
          </Loaded>
        )}
      </Loaded>
    </Page>
  );
}

function Confirmation({ product: p, env, simulation, test, term }: { product: Product; env?: string; simulation: boolean; test: boolean; term: Environment["term"] }) {
  const end = term?.state === "Active" && term.anchor && term.months ? new Date(term.anchor) : null;
  if (end) {
    const day = end.getUTCDate();
    end.setUTCMonth(end.getUTCMonth() + (term?.months ?? 0) + p.months + 1, 0);
    end.setUTCDate(Math.min(day, end.getUTCDate()));
  }
  const [key] = useState(() => crypto.randomUUID());
  const { busy, error, run } = usePay();
  return (
    <Section title={p.name} description={p.description}>
      <Fields
        rows={[
          ["购买内容", env ? "续费环境 " + env : "新开一个环境"],
          ["使用时长", p.months + " 个自然月"],
          ["一次支付", price(p)],
        ]}
      />
      <p className="text-sm leading-relaxed">
        {env ? "提前续费从原到期时间顺延，暂停后续费从恢复时起算。" : "付款成功后自动开通，从环境首次可用时起算。"}需手动续费，到期暂停。保留 7
        天后进入销毁流程，请提前备份数据。
      </p>
      {end && (
        <p className="text-sm">
          到期前付款预计续至 <Time at={end.toISOString()} />
        </p>
      )}
      <p className="text-sm">付款后不支持退款，请先核对产品和时长。</p>
      {simulation ? <ToneBadge tone="warning">模拟支付 · 不会扣款</ToneBadge> : <p className="text-sm">提交后转到 Stripe 的页面用银行卡付款，付完回到订单。</p>}
      {test && <TestPayments />}
      {error}
      <div className="flex flex-wrap gap-2">
        <Button
          disabled={busy}
          onClick={() =>
            run(() =>
              change<Checkout>(
                "POST",
                "/orders",
                { kind: env ? "Renew" : "New", environmentId: env, productId: p.id, productVersion: p.version },
                { idempotencyKey: key },
              ),
            )
          }
        >
          提交订单并支付
        </Button>
        <Link className={buttonVariants({ variant: "outline" })} to={env ? "/products?env=" + env : "/products"}>
          重新选择
        </Link>
      </div>
    </Section>
  );
}

export function Orders() {
  const { me } = useUser();
  const [params, setParams] = useSearchParams();
  const before = params.get("before") ?? "";
  const orders = useOrders(me.id, before);
  return (
    <Page crumbs={["我的订单"]}>
      <PageHeader
        title="我的订单"
        actions={
          <Link to="/products" className={buttonVariants()}>
            选购环境
          </Link>
        }
      />
      <Loaded query={orders}>
        {({ items, nextBefore }) => (
          <>
            <OrderRows items={items} />
            <div className="flex gap-2">
              {before && (
                <Button variant="outline" onClick={() => setParams({})}>
                  返回最新
                </Button>
              )}
              {nextBefore && (
                <Button variant="outline" onClick={() => setParams({ before: nextBefore })}>
                  更早的订单
                </Button>
              )}
            </div>
          </>
        )}
      </Loaded>
    </Page>
  );
}

export function OrderDetail() {
  const { me, options } = useUser();
  const { id = "" } = useParams();
  const order = useQuery({
    queryKey: ["of", me.id, "order", id],
    queryFn: () => get<Order>("/orders/" + encodeURIComponent(id)),
    staleTime: 0,
    refetchInterval: ({ state }) => (state.data && outstanding(state.data) ? 5000 : false),
  });
  const simulation = useCatalog().data?.simulation;
  const checkout = useLocation().hash === "#checkout" && simulation;
  const { run, busy, error } = usePay();
  // Back from Stripe: ask once. The answer's own navigation drops the mark.
  const [params] = useSearchParams();
  const back = params.get("checkout") === "done";
  const asked = useRef(false);
  useEffect(() => {
    if (!back || asked.current) return;
    asked.current = true;
    void run(() => change<Checkout>("POST", "/orders/" + id + "/reconcile"));
  }, [back, id, run]);
  const act = (action: string) => run(() => change<Checkout>("POST", "/orders/" + id + "/" + action));
  return (
    <Page crumbs={["我的订单", "订单详情"]}>
      <Loaded query={order}>
        {(o) => (
          <>
            <PageHeader
              title="订单详情"
              badge={<ToneBadge tone={o.progress === "Delivered" ? "success" : "neutral"}>{orderLabel(o)}</ToneBadge>}
              actions={
                <Link to="/orders" className={buttonVariants({ variant: "outline" })}>
                  全部订单
                </Link>
              }
            />
            <OrderInfo order={o} />
            {error}
            {checkout && o.state === "PendingPayment" && o.progress === "Waiting" ? (
              <Section title="模拟收银台" description="仅用于测试，不会产生真实扣款。">
                <div className="flex flex-wrap gap-2">
                  <Button
                    disabled={busy}
                    onClick={() => run(async () => ({ order: await change<Order>("POST", "/mock-checkout/" + id, { outcome: "Paid" }) }))}
                  >
                    模拟支付成功
                  </Button>
                  <Link className={buttonVariants({ variant: "outline" })} to={"/orders/" + id}>
                    暂不支付
                  </Link>
                </div>
              </Section>
            ) : (
              outstanding(o) && (
                <div className="flex flex-wrap gap-2">
                  {o.state === "PendingPayment" && o.progress !== "Attention" && (
                    <>
                      <Button disabled={busy} onClick={() => act("checkout")}>
                        继续支付
                      </Button>
                      <Button disabled={busy} variant="outline" onClick={() => act("cancel")}>
                        取消订单
                      </Button>
                    </>
                  )}
                  <Button disabled={busy} variant="outline" onClick={() => act("reconcile")}>
                    核对付款
                  </Button>
                </div>
              )
            )}
            {options.contact && <p className="text-sm text-muted-foreground">对订单有疑问，请附订单号联系 {options.contact}。</p>}
          </>
        )}
      </Loaded>
    </Page>
  );
}
