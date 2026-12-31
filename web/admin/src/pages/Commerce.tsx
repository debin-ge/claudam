import { useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";
import { request } from "../api/client";
import { useOrders, usePayments, useProducts, useStripe, type Order, type Product, type PaymentStatus, type StripeSettings } from "../api/portal";
import { Choose, ChooseField, TextField } from "../components/form";
import { FormDialog } from "../components/FormDialog";
import { Paging } from "../components/lists";
import { OpButton, OpOutcome, refreshAfterChange, useOps, useWriteGate } from "../components/ops";
import { Fields, Loaded, None, PageHeader, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { Field, FieldLabel } from "../components/ui/field";
import { Textarea } from "../components/ui/textarea";
import { cleanupOffLabels, paymentFaultLabels, reasonLabels } from "../lib/labels";
import { modeNames, StripeSection } from "./Stripe";

const units = (currency: string) => (currency === "JPY" ? 1 : 100);
function price(p: Product) {
  return new Intl.NumberFormat("zh-CN", { style: "currency", currency: p.currency, currencyDisplay: "code" }).format(p.amount / units(p.currency));
}
function Check({ value, set, children }: { value: boolean; set: (v: boolean) => void; children: ReactNode }) {
  return (
    <FieldLabel className="items-start font-normal">
      <Checkbox checked={value} onCheckedChange={set} className="mt-0.5" />
      <span>{children}</span>
    </FieldLabel>
  );
}
/** The chosen Stripe environment has no keys: the control plane refuses to turn payments on. */
const unpaid = "还没有接入支付渠道";
const anyone = "测试环境的假卡人人都能用：能登录用户端的人都能用它开出真环境，占用真的资源";
const modeOf = (provider: string) => (provider === "stripe_live" ? "live" : "test");

/** What the operator should know before anything else on this page. */
function notice(s: PaymentStatus): string | undefined {
  if (s.recovery) return "接管保护中：收款、交付和销毁都停着。核对订单和环境后结束保护，再逐个打开开关。";
  if (s.mode === "mock") return "模拟支付，不产生真实扣款。";
  if (s.mode === "off") return unpaid + "，收款、新购和自动销毁都不能打开。先在下面的「Stripe」一节填密钥。产品可以先建好，上架后用户看得到，但不能买。";
  if (s.mode === "stripe_test" && s.payments) return "正在用测试环境收款，不产生真实扣款。" + anyone + "。";
  return undefined;
}

function Fault({ status: s }: { status: PaymentStatus }) {
  if (!s.failure) return <None text="没有" />;
  const over = s.lastCheck && s.failedAt && s.lastCheck > s.failedAt;
  return (
    <span className={over ? undefined : "text-danger-text"}>
      {paymentFaultLabels[s.failure] ?? s.failure} <code className="font-mono text-xs">{s.failureCode ? `${s.failure}/${s.failureCode}` : s.failure}</code> <Time at={s.failedAt} />
      {over && <span className="text-xs text-muted-foreground">（之后核对正常）</span>}
    </span>
  );
}

export function ProductsPage() {
  const products = useProducts();
  const status = usePayments();
  const stripe = useStripe();
  const gate = useWriteGate();
  const keysSet = !!stripe.data && (stripe.data.test.keySet || stripe.data.live.keySet);
  const [editing, setEditing] = useState<Product | null | undefined>();
  const [settings, setSettings] = useState<PaymentStatus>();
  const [ending, setEnding] = useState(false);
  return (
    <>
      <PageHeader title="产品" description="使用统一的机器规格和安装项。改价、下架不改变已创建的订单。" />
      <Loaded q={status}>
        {(s) => (
          <Section
            title="收款和到期处理"
            description={notice(s)}
          >
            <Fields
              rows={[
                ["新购", s.sales ? "开放" : "暂停"],
                ["收款", s.payments ? "开启" : "暂停"],
                ["收款环境", s.mode === "mock" ? "模拟支付" : "Stripe " + modeNames[modeOf(s.provider)]],
                ["自动销毁", s.cleanup ? "开启" : s.cleanupOff ? "已自动关闭：" + (cleanupOffLabels[s.cleanupOff] ?? s.cleanupOff) : "关闭"],
                ["最近通知", <Time at={s.lastEvent} />],
                ["最近核对", <Time at={s.lastCheck} />],
                ["渠道故障", <Fault key="fault" status={s} />],
              ]}
            />
            {s.recovery ? (
              <Button size="sm" variant="outline" className="mt-4 self-start" disabled={gate.disabled} title={gate.reason} onClick={() => setEnding(true)}>
                结束接管保护…
              </Button>
            ) : (
              <Button
                size="sm"
                variant="outline"
                className="mt-4 self-start"
                // What is still on, as after restoring a backup, can be turned off.
                disabled={gate.disabled || (s.mode === "off" && !keysSet && !s.payments && !s.sales && !s.cleanup)}
                title={gate.reason ?? (s.mode === "off" && !keysSet ? unpaid : undefined)}
                onClick={() => setSettings(s)}
              >
                修改开关
              </Button>
            )}
          </Section>
        )}
      </Loaded>
      <StripeSection collecting={status.data?.payments && status.data.mode.startsWith("stripe_") ? modeOf(status.data.mode) : null} />
      <Section title="产品列表" description="按排序值从小到大显示。">
        <Button size="sm" className="self-start" disabled={gate.disabled} title={gate.reason} onClick={() => setEditing(null)}>
          新增产品
        </Button>
        <Loaded q={products}>
          {({ items }) =>
            items.length ? (
              <ul className="mt-4 divide-y">
                {items.map((p) => (
                  <li key={p.id} className="flex flex-wrap items-center gap-4 py-4 text-sm">
                    <div className="min-w-48 flex-1 space-y-1 wrap-anywhere">
                      <div className="flex flex-wrap items-center gap-2">
                        <strong>{p.name}</strong>
                        <Badge variant={p.published ? "success" : "neutral"}>{p.published ? "已上架" : "未上架"}</Badge>
                      </div>
                      <p className="whitespace-pre-wrap text-muted-foreground">{p.description}</p>
                      <p className="text-xs text-muted-foreground">
                        排序 {p.position} · 版本 {p.version} {p.allowNew && "· 新购"} {p.allowRenew && "· 续费"}
                      </p>
                    </div>
                    <span className="tabular-nums">
                      {price(p)} / {p.months} 个月
                    </span>
                    <Button size="sm" variant="outline" disabled={gate.disabled} title={gate.reason} onClick={() => setEditing(p)}>
                      编辑
                    </Button>
                  </li>
                ))}
              </ul>
            ) : (
              <None text="还没有产品" />
            )
          }
        </Loaded>
      </Section>
      {editing !== undefined && <ProductForm product={editing} close={() => setEditing(undefined)} />}
      {settings && <Settings initial={settings} stripe={stripe.data} close={() => setSettings(undefined)} />}
      {ending && <EndRecovery close={() => setEnding(false)} />}
    </>
  );
}

function ProductForm({ product: p, close }: { product: Product | null; close: () => void }) {
  const qc = useQueryClient();
  const gate = useWriteGate();
  const products = useProducts();
  const [name, setName] = useState(p?.name ?? "");
  const [description, setDescription] = useState(p?.description ?? "");
  const [months, setMonths] = useState(String(p?.months ?? 1));
  const [currency, setCurrency] = useState(p?.currency ?? "USD");
  const [amount, setAmount] = useState(p ? String(p.amount / units(p.currency)) : "");
  const [position, setPosition] = useState(String(p?.position ?? 0));
  const [published, setPublished] = useState(p?.published ?? false);
  const [allowNew, setNew] = useState(p?.allowNew ?? true);
  const [allowRenew, setRenew] = useState(p?.allowRenew ?? true);
  const stopsRenewal =
    p?.published && p.allowRenew && (!published || !allowRenew) && !products.data?.items.some((v) => v.id !== p.id && v.published && v.allowRenew);
  const minor = Math.round(Number(amount) * units(currency));
  const validPrice = (units(currency) === 1 ? /^\d+$/ : /^\d+(\.\d{1,2})?$/).test(amount) && minor > 0 && minor <= 99999999;
  const invalid = !name.trim()
    ? "请输入产品名称"
    : !validPrice
      ? "请输入有效金额，日元只支持整数"
      : !/^\d+$/.test(months) || +months < 1 || +months > 120
        ? "时长须为 1 到 120 个月"
        : !/^\d{1,8}$/.test(position)
          ? "请输入最多 8 位的排序值"
          : published && !allowNew && !allowRenew
            ? "上架前请选择用途"
            : null;
  async function save() {
    const product = { name, description, months: +months, amount: minor, currency, position: +position, published, allowNew, allowRenew };
    if (p) await request("PATCH", "/api/v1/products/" + p.id, { body: { version: p.version, product } });
    else await request("POST", "/api/v1/products", { body: product });
    await refreshAfterChange(qc);
    close();
  }
  return (
    <FormDialog
      title={p ? "编辑产品" : "新增产品"}
      submit="保存"
      invalid={invalid}
      api={p ? "PATCH /api/v1/products/{id}" : "POST /api/v1/products"}
      blocked={gate.disabled}
      onSubmit={save}
      onClose={close}
    >
      <TextField label="产品名称" value={name} onValueChange={setName} maxLength={80} />
      <Field>
        <FieldLabel htmlFor="description">说明</FieldLabel>
        <Textarea id="description" maxLength={800} value={description} onChange={(e) => setDescription(e.target.value)} />
      </Field>
      <div className="grid grid-cols-2 gap-3">
        <TextField label="价格" value={amount} inputMode="decimal" onValueChange={setAmount} />
        <Field>
          <FieldLabel>币种</FieldLabel>
          <Choose
            label="币种"
            items={["USD", "CNY", "EUR", "HKD", "JPY"].map((value) => ({ value, label: value }))}
            value={currency}
            onValueChange={setCurrency}
          />
        </Field>
        <TextField label="时长（自然月）" value={months} inputMode="numeric" onValueChange={setMonths} />
        <TextField label="排序" value={position} inputMode="numeric" onValueChange={setPosition} />
      </div>
      <Check value={allowNew} set={setNew}>
        允许新购
      </Check>
      <Check value={allowRenew} set={setRenew}>
        允许续费
      </Check>
      <Check value={published} set={setPublished}>
        上架
      </Check>
      {stopsRenewal && (
        <p role="alert" className="text-sm text-destructive">
          这是最后一个可续费产品。保存后所有付费环境都无法续费，自动销毁会暂停。恢复续费后，受影响环境的保留期将顺延。
        </p>
      )}
    </FormDialog>
  );
}
function EndRecovery({ close }: { close: () => void }) {
  const qc = useQueryClient();
  const gate = useWriteGate();
  const [reason, setReason] = useState("");
  const [confirm, setConfirm] = useState("");
  return (
    <FormDialog
      title="结束接管保护"
      submit="结束保护"
      api="POST /api/v1/payments/end-recovery"
      invalid={!reason.trim() ? "请填写核对结果" : confirm !== "recovery" ? "请输入 recovery 确认" : null}
      blocked={gate.disabled}
      onClose={close}
      onSubmit={async () => {
        await request("POST", "/api/v1/payments/end-recovery", { body: { reason, confirm } });
        await refreshAfterChange(qc);
        close();
      }}
    >
      <p className="text-muted-foreground">先在支付渠道和这里逐项核对：</p>
      <ul className="list-disc space-y-1 pl-5 text-muted-foreground">
        <li>备份时间前后的收款，订单里都有</li>
        <li>已付款的订单没有重复，也没有缺环境</li>
        <li>付费环境的归属和到期时间正确</li>
      </ul>
      <p className="text-muted-foreground">结束后，已付款的订单会马上继续交付。新购、收款和自动销毁仍关着，要另外打开。</p>
      <TextField label="核对结果" maxLength={200} value={reason} onValueChange={setReason} />
      <TextField label="输入 recovery 确认" value={confirm} onValueChange={setConfirm} />
    </FormDialog>
  );
}
function Settings({ initial: s, stripe, close }: { initial: PaymentStatus; stripe?: StripeSettings; close: () => void }) {
  const qc = useQueryClient();
  const gate = useWriteGate();
  const [sales, setSales] = useState(s.sales);
  const [payments, setPayments] = useState(s.payments);
  const [cleanup, setCleanup] = useState(s.cleanup);
  const [provider, setProvider] = useState(s.provider);
  const [confirm, setConfirm] = useState("");
  const mock = s.mode === "mock";
  const live = !mock && payments && provider === "stripe_live";
  // Real money from now on: its own word.
  const word = live && !(s.payments && s.provider === provider) ? "live" : "payments";
  const keys = stripe?.[modeOf(provider)];
  const invalid = !payments
    ? sales || cleanup
      ? "请先关闭新购和自动销毁"
      : null
    : mock
      ? null
      : !keys?.keySet
        ? modeNames[modeOf(provider)] + "还没填接口密钥，不能收款"
        : live && !keys.webhookSet
          ? reasonLabels.WebhookMissing
          : null;
  return (
    <FormDialog
      title="修改开关"
      submit="确认修改"
      api="PUT /api/v1/payments/settings"
      description="关闭新购仍可续费。关闭收款也会暂停自动销毁。"
      invalid={invalid ?? (confirm !== word ? `请输入 ${word} 确认` : null)}
      blocked={gate.disabled}
      onClose={close}
      onSubmit={async () => {
        await request("PUT", "/api/v1/payments/settings", { body: { payments, sales, cleanup, confirm, ...(!mock && { provider }) } });
        await refreshAfterChange(qc);
        close();
      }}
    >
      {!mock && (
        <ChooseField
          label="新订单的收款环境"
          items={[
            { value: "stripe_test", label: "测试环境：假卡，不扣钱" },
            { value: "stripe_live", label: "正式环境：真实扣款" },
          ]}
          value={provider}
          onValueChange={(v) => setProvider(v as PaymentStatus["provider"])}
          hint="只影响新订单，原来的订单仍在原来的环境核对"
        />
      )}
      {!mock && payments && provider === "stripe_test" && (
        <p role="alert" className="text-sm text-danger-text">
          {anyone}。先在系统页暂停注册，或确认只有自己的账号能登录。
        </p>
      )}
      <Check value={payments} set={setPayments}>
        启用收款
      </Check>
      <Check value={sales} set={setSales}>
        开放新购
      </Check>
      <Check value={cleanup} set={setCleanup}>
        到期暂停并保留 7 天后自动进入销毁流程
      </Check>
      <TextField label={`输入 ${word} 确认`} value={confirm} onValueChange={setConfirm} />
    </FormDialog>
  );
}

const labels = { PendingPayment: "待付款", Processing: "确认中", Paid: "已付款", Closed: "已关闭" };
const progress = {
  Preparing: "准备中",
  Queued: "排队中",
  Attention: "待核对",
  Waiting: "等待付款",
  Restoring: "恢复中",
  Delivered: "已生效",
  Closed: "已关闭",
};
const issues: Record<string, string> = {
  PaymentMismatch: "付款信息不一致",
  DeliveryPending: "等待交付重试",
  CheckPending: "等待回查付款",
  Adjustment: "退款或争议",
  Refunded: "已退款",
  UnknownSession: "查不到收银台",
  DestroyPending: "订单已关闭，环境未交付，请销毁",
};
const adjustments: Record<string, string> = {
  RefundPending: "退款处理中",
  Refunded: "已退款",
  RefundFailed: "退款失败，付款有效",
  Disputed: "争议中",
  DisputeWon: "争议胜诉，付款有效",
  DisputeLost: "争议败诉",
};
/** Whether the operator may settle it by hand; the control plane decides again. */
const settleable = (o: Order) =>
  ["PaymentMismatch", "Adjustment", "UnknownSession"].includes(o.issue) && !["Disputed", "RefundPending"].includes(o.adjustment ?? "");
export function OrdersPage() {
  const [params, setParams] = useSearchParams();
  const filter = Object.fromEntries(["state", "id", "tenant", "user", "progress", "from", "to"].flatMap((k) => (params.get(k) ? [[k, params.get(k)!]] : [])));
  const q = useOrders(filter);
  const rows = q.data?.pages.flatMap((p) => p.items ?? []);
  const [search, setSearch] = useState(filter.id ?? "");
  function set(k: string, v: string) {
    const next = new URLSearchParams(params);
    if (v) next.set(k, v);
    else next.delete(k);
    setParams(next);
  }
  return (
    <>
      <PageHeader title="订单" description="核对付款和交付进度。重试沿用原订单，不能手动标记已付款。" />
      <Section title="订单查询">
        <form
          className="mb-4 flex flex-wrap items-end gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            set("id", search.trim());
          }}
        >
          <TextField label="订单号" value={search} onValueChange={setSearch} />
          <Choose
            label="订单状态"
            value={filter.state ?? ""}
            onValueChange={(v) => set("state", v)}
            items={[{ value: "", label: "全部状态" }, ...Object.entries({ ...labels, Attention: "需要核对" }).map(([value, label]) => ({ value, label }))]}
          />
          <Choose
            label="交付进度"
            value={filter.progress ?? ""}
            onValueChange={(v) => set("progress", v)}
            items={[{ value: "", label: "全部进度" }, ...Object.entries(progress).map(([value, label]) => ({ value, label }))]}
          />
          <TextField type="date" label="起始日（UTC）" value={filter.from?.slice(0, 10) ?? ""} onValueChange={(v) => set("from", v ? v + "T00:00:00Z" : "")} />
          <TextField
            type="date"
            label="截止日（UTC，不含）"
            value={filter.to?.slice(0, 10) ?? ""}
            onValueChange={(v) => set("to", v ? v + "T00:00:00Z" : "")}
          />
          <Button type="submit" variant="outline">
            查询
          </Button>
          {Object.keys(filter).length > 0 && (
            <Button
              type="button"
              variant="ghost"
              onClick={() => {
                setSearch("");
                setParams({});
              }}
            >
              清除筛选
            </Button>
          )}
        </form>
        {(filter.tenant || filter.user) && <p className="text-sm text-muted-foreground">筛选范围 · {filter.tenant || filter.user}</p>}
        <Loaded q={{ data: rows, error: q.error, isError: q.isError }}>
          {(items) =>
            items.length ? (
              <ul className="divide-y">
                {items.map((o) => (
                  <OrderItem key={o.id} o={o} />
                ))}
              </ul>
            ) : (
              <None text="没有符合条件的订单" />
            )
          }
        </Loaded>
        <Paging q={q} queryKey={["orders", filter]} />
      </Section>
    </>
  );
}

function OrderItem({ o }: { o: Order }) {
  const gate = useWriteGate();
  const ops = useOps();
  const [confirm, setConfirm] = useState("");
  const [open, setOpen] = useState<"hold" | "release" | "close">();
  const [reason, setReason] = useState("");
  const path = "/api/v1/orders/" + o.id + "/";
  const op = o.held ? "release" : "hold";
  const titles = { hold: "暂停交付", release: "核对并解除暂停", close: "人工结案" };
  const refused = o.held ? o.state === "Closed" && !!o.issue : o.state === "Closed" || !!o.startsAt;
  return (
    <li className="space-y-3 py-5 text-sm" aria-label={o.id}>
      <div className="flex flex-wrap items-center gap-2">
        <strong>
          {o.kind === "Renew" ? "续费" : "新购"} · {o.product.name}
        </strong>
        <Badge variant={o.state === "Paid" ? "success" : "neutral"}>{labels[o.state]}</Badge>
        <Badge variant={o.held || o.issue ? "warning" : "neutral"}>{o.held ? "已暂停" : progress[o.progress]}</Badge>
        <span>
          {price(o.product)} / {o.product.months} 个月
        </span>
      </div>
      <Fields
        rows={[
          ["订单号", o.id],
          [
            "用户",
            o.email ? (
              <Link className="underline" to={"/users/" + o.userId}>
                {o.email}
              </Link>
            ) : (
              "已注销"
            ),
          ],
          ["下单时间", <Time at={o.createdAt} />],
          [
            "环境",
            o.environmentId ? (
              <Link className="underline" to={"/tenants/" + o.environmentId}>
                {o.environmentId}
              </Link>
            ) : (
              "—"
            ),
          ],
          ["核对结果", (issues[o.issue] || o.issue || "—") + (o.reason ? "：" + (reasonLabels[o.reason] ?? o.reason) : "")],
        ]}
      />
      <details>
        <summary className="cursor-pointer text-muted-foreground">收款与服务明细</summary>
        <Fields
          rows={[
            ["渠道", o.provider],
            ["支付会话", o.sessionId || "—"],
            ["交易号", o.intentId || "—"],
            ["付款时间", <Time at={o.paidAt} />],
            ["最近核对", <Time at={o.checkedAt} />],
            ["连续检查次数", o.attempts ?? 0],
            ["服务开始", <Time at={o.startsAt} />],
            ["服务结束", <Time at={o.endsAt} />],
            ["退款或争议", adjustments[o.adjustment ?? ""] || o.adjustment || "—"],
          ]}
        />
      </details>
      <div className="flex flex-wrap gap-2">
        {(["reconcile", "retry"] as const).map((a) => (
          <OpButton
            key={a}
            ops={ops}
            gate={gate}
            label={a === "retry" ? "重试交付" : "核对付款"}
            disabled={a === "retry" && (o.state !== "Paid" || o.held || !!o.startsAt)}
            run={async () => {
              await request("POST", path + a, { body: {} });
              return { kind: "done", body: "已处理，请查看订单状态。" };
            }}
          />
        ))}
        <Button
          size="sm"
          variant="outline"
          disabled={gate.disabled || refused}
          title={gate.reason}
          onClick={() => setOpen(op)}
        >
          {titles[op]}
        </Button>
        {settleable(o) && (
          <Button size="sm" variant="outline" disabled={gate.disabled} title={gate.reason} onClick={() => setOpen("close")}>
            {titles.close}
          </Button>
        )}
      </div>
      <OpOutcome ops={ops} />
      {open && (
        <FormDialog
          title={titles[open]}
          submit="确认"
          api={"POST /api/v1/orders/{id}/" + open}
          description={
            open !== "close"
              ? "不会退款或撤销已经生效的服务。请核对订单号。" +
                (open === "hold" ? "暂停后不再交付给用户，正在准备的机器会继续装好等着。" : "")
              : "结案不会退款，请先在支付渠道核实这笔款项。" +
                (o.startsAt
                  ? "服务不变，只清除这次异常。"
                  : "订单会关闭，不再交付。" + (o.kind === "Renew" ? "环境重新有 7 天续费期。" : o.environmentId ? "已开的环境需要另外销毁。" : ""))
          }
          onClose={() => {
            setOpen(undefined);
            setReason("");
            setConfirm("");
          }}
          invalid={confirm !== o.id ? "请输入订单号确认" : !reason.trim() ? "请填写处理原因" : null}
          blocked={gate.disabled}
          onSubmit={async () => {
            await request("POST", path + open, { body: { reason } });
            setConfirm("");
            setOpen(undefined);
            setReason("");
            await ops.run(titles[open], async () => ({ kind: "done", body: "已更新订单" }));
          }}
        >
          <TextField label="处理原因" maxLength={200} value={reason} onValueChange={setReason} />
          <TextField label="订单号确认" value={confirm} onValueChange={setConfirm} />
        </FormDialog>
      )}
    </li>
  );
}
