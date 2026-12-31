import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { get } from "../api/client";
import type { Catalog, Environment, Order, Product } from "../api/types";
import { Loaded } from "../components/loaded";
import { Fields, Row, Rows, Section, Time, ToneBadge } from "../components/page";
import { buttonVariants } from "../components/ui/button";
import { Card, CardHeader, CardTitle, CardContent, CardDescription } from "../components/ui/card";

export function price(p: Product) {
  return new Intl.NumberFormat("zh-CN", { style: "currency", currency: p.currency, currencyDisplay: "code" }).format(
    p.amount / (p.currency === "JPY" ? 1 : 100),
  );
}
export const useCatalog = () => useQuery({ queryKey: ["catalog"], queryFn: () => get<Catalog>("/products"), staleTime: 0 });
export function PublicCatalog() {
  const catalog = useCatalog();
  return (
    <section className="space-y-4 pb-12">
      <h2 className="text-lg font-semibold">选择使用时长</h2>
      <Loaded query={catalog}>{(data) => <ProductCards catalog={data} />}</Loaded>
    </section>
  );
}

export const TestPayments = () => <ToneBadge tone="warning">测试付款 · 不会真实扣款</ToneBadge>;

export function ProductCards({ catalog, env }: { catalog: Catalog; env?: string }) {
  const products = catalog.items.filter((p) => (env ? p.allowRenew : p.allowNew));
  const on = env ? catalog.payments : catalog.sales;
  return (
    <>
      <div className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
        {catalog.simulation && <ToneBadge tone="warning">模拟支付 · 不会扣款</ToneBadge>}
        {catalog.test && <TestPayments />}
        按自然月计费，手动续费。所有产品使用同一套机器规格和预装软件。
      </div>
      {products.length ? (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {products.map((p) => (
            <Card key={p.id}>
              <CardHeader>
                <CardTitle className="wrap-anywhere">{p.name}</CardTitle>
                <CardDescription className="whitespace-pre-wrap wrap-anywhere">{p.description}</CardDescription>
              </CardHeader>
              <CardContent className="mt-auto gap-4">
                <p className="flex flex-wrap items-baseline gap-2">
                  <strong className="text-xl tabular-nums">{price(p)}</strong>
                  <span className="text-sm text-muted-foreground">/ {p.months} 个月</span>
                </p>
                {on ? (
                  <Link className={buttonVariants()} to={"/purchase/" + p.id + (env ? "?env=" + encodeURIComponent(env) : "")}>
                    {env ? "续费" : "购买"} {p.months} 个月
                  </Link>
                ) : (
                  <p className="text-sm text-muted-foreground">{env ? "续费暂不可用" : "暂未开放购买"}</p>
                )}
              </CardContent>
            </Card>
          ))}
        </div>
      ) : (
        <Section title={env ? "暂无可续费产品" : "暂时没有在售产品"} />
      )}
    </>
  );
}

export const orderLabel = (o: Order) =>
  o.progress === "Attention"
    ? "需要核对"
    : o.state === "Paid"
      ? { Waiting: "等待开通", Queued: "排队中", Preparing: "准备中", Restoring: "恢复中", Delivered: "已生效", Closed: "已关闭" }[o.progress]
      : { PendingPayment: "待付款", Processing: "付款确认中", Closed: "已关闭" }[o.state];
export function OrderRows({ items }: { items: Order[] }) {
  return items.length ? (
    <Rows>
      {items.map((o) => (
        <Row
          key={o.id}
          title={
            <>
              {o.kind === "New" ? "新购" : "续费"} · {o.product.name}{" "}
              <ToneBadge tone={o.progress === "Delivered" ? "success" : o.progress === "Attention" ? "warning" : "neutral"}>{orderLabel(o)}</ToneBadge>
            </>
          }
          description={
            <>
              {price(o.product)} · {o.product.months} 个月 · <Time at={o.createdAt} />
            </>
          }
          actions={
            <Link to={"/orders/" + o.id} className={buttonVariants({ variant: "outline", size: "sm" })}>
              查看详情
            </Link>
          }
        />
      ))}
    </Rows>
  ) : (
    <p className="text-sm text-muted-foreground">还没有订单。</p>
  );
}
export function OrderInfo({ order: o }: { order: Order }) {
  return (
    <Section title={o.product.name} description={o.product.description}>
      <Fields
        rows={[
          ["订单号", o.id],
          ["类型", o.kind === "New" ? "新购" : "续费"],
          ["金额", price(o.product)],
          ["使用时长", o.product.months + " 个月"],
          ["下单时间", <Time at={o.createdAt} />],
          ["付款状态", { PendingPayment: "待付款", Processing: "确认中", Paid: "已付款", Closed: "已关闭" }[o.state]],
          ...(o.state === "PendingPayment" ? [["订单有效至", <Time at={o.expiresAt} />] as const] : []),
          ...(o.paidAt ? [["确认付款", <Time at={o.paidAt} />] as const] : []),
          ...(o.startsAt && o.endsAt
            ? [
                [
                  "本次服务期",
                  <>
                    <Time at={o.startsAt} /> 至 <Time at={o.endsAt} />
                  </>,
                ] as const,
              ]
            : []),
          ...(o.adjustment ? [["付款变动", ({ Refunded: "已退款", RefundFailed: "退款未成功", DisputeWon: "争议已解决，付款有效" } as Record<string, string>)[o.adjustment] ?? "退款或争议处理中"] as const] : []),
        ]}
      />
      {o.progress === "Attention" && <p className="text-sm">订单需要核对，请勿重复付款。联系客服时请提供订单号。</p>}
      {o.environmentId && (
        <Link className={buttonVariants({ variant: "outline" })} to={"/environments/" + o.environmentId}>
          查看环境 {o.environmentId}
        </Link>
      )}
    </Section>
  );
}
export function TermPanel({ env, contact }: { env: Environment; contact?: string | null }) {
  const t = env.term;
  if (!t) return null;
  const state = {
    PendingDelivery: "准备中，首次可用后起算",
    Active: "使用中",
    Suspended: "已暂停",
    Restoring: "正在恢复",
    Ending: "已进入销毁流程",
    Ended: "已结束",
  }[t.state];
  return (
    <Section
      title="服务期限"
      description={
        <>
          {state}
          {t.expiresAt && (
            <>
              {" "}
              · <Time at={t.expiresAt} /> 到期
            </>
          )}
        </>
      }
      actions={
        t.renewalId ? (
          <Link className={buttonVariants({ variant: "outline" })} to={"/orders/" + t.renewalId}>
            续费订单
          </Link>
        ) : t.canRenew ? (
          <Link className={buttonVariants()} to={"/products?env=" + env.id}>
            续费
          </Link>
        ) : null
      }
    >
      {t.state === "Ending" && env.deleteAfter && (
        <p className="text-sm">
          最早在 <Time at={env.deleteAfter} /> 开始销毁，之后数据无法找回。现在不能自助续费，想保留请在这之前联系{contact ? " " + contact : "客服"}。
        </p>
      )}
      {t.countdownPaused && (
        <p className="text-sm text-muted-foreground">环境已被管理员停机，处理完之前不能续费。这段时间数据会保留，处理完后会发邮件告诉你续费截止时间。</p>
      )}
      {t.retainUntil && !t.countdownPaused && ["Active", "Suspended"].includes(t.state) && (
        <p className="text-sm text-muted-foreground">
          不自动续费。到期后暂停使用，数据保留至 <Time at={t.retainUntil} />
          ，之后进入销毁流程。
        </p>
      )}
    </Section>
  );
}
