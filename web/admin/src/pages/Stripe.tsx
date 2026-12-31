// Stripe on the products page (14 §5.1): the keys of its two environments
// and what to register there. The keys are write-only: password boxes never
// prefilled, only in the dialog's own state, emptied when a save goes out.
import { useState } from "react";
import { ApiError } from "../api/client";
import { deleteStripe, putStripe, useStripe, type StripeKeys, type StripeMode } from "../api/portal";
import { ConfirmOp } from "../components/confirm";
import { TextField } from "../components/form";
import { FormDialog } from "../components/FormDialog";
import { OpBar, OpOutcome, useOps, useWriteGate, type Ops } from "../components/ops";
import { CopyAddress, EditButton, Hint, refusedField } from "../components/settings";
import { Fields, Loaded, None, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { reasonLabels } from "../lib/labels";

export const modeNames: Record<StripeMode, string> = { test: "测试环境", live: "正式环境" };

export function StripeSection({ collecting }: { collecting: StripeMode | null }) {
  const stripe = useStripe();
  return (
    <Section title="Stripe" description="测试和正式各一套密钥，互不混用。新订单用哪一套，在上面的「修改开关」里选。步骤见 09 第 16.7 节。">
      <Loaded q={stripe}>
        {(s) => (
          <div className="space-y-6">
            <Fields
              rows={[
                [
                  "回调地址",
                  s.webhookUrl ? (
                    <CopyAddress uri={s.webhookUrl} hint="在 Stripe 后台的事件目标里登记这一条，格式选 Snapshot。测试和正式要各登记一次" />
                  ) : (
                    <None text="用户端打开之后才有" />
                  ),
                ],
                [
                  "事件",
                  <ul key="events" className="font-mono text-xs break-all">
                    {s.events.map((name) => (
                      <li key={name}>{name}</li>
                    ))}
                  </ul>,
                ],
              ]}
            />
            {(["test", "live"] as const).map((mode) => (
              <Environment key={mode} mode={mode} keys={s[mode]} collecting={collecting === mode} />
            ))}
          </div>
        )}
      </Loaded>
    </Section>
  );
}

const set = <Badge variant="neutral">已设（不显示）</Badge>;

function Environment({ mode, keys, collecting }: { mode: StripeMode; keys: StripeKeys; collecting: boolean }) {
  const gate = useWriteGate();
  const ops = useOps();
  const name = modeNames[mode];
  return (
    <section aria-label={name} className="space-y-3 border-t pt-5">
      <h3 className="flex items-center gap-2 text-sm font-semibold">
        {name}
        {collecting && <Badge variant="success">正在收款</Badge>}
      </h3>
      <Fields
        rows={[
          [
            "接口密钥",
            keys.keySet ? (
              <span key="api">
                {set} {!keys.restricted && <span className="text-xs text-muted-foreground">是完整权限的密钥，建议换成受限密钥</span>}
              </span>
            ) : (
              <None text="没设，不能用这个环境收款" />
            ),
          ],
          [
            "通知签名密钥",
            keys.webhookSet ? (
              <span key="hook">
                {set}{" "}
                {keys.oldWebhookUntil && (
                  <span className="text-xs text-muted-foreground">
                    旧的认到 <Time at={keys.oldWebhookUntil} />
                  </span>
                )}
              </span>
            ) : (
              <None text={mode === "live" ? "没设，不能打开正式收款" : "没设，付款靠每分钟回查，收不到争议通知"} />
            ),
          ],
          ["更新", <Time key="at" at={keys.updatedAt} />],
        ]}
      />
      <OpBar gate={gate} inline>
        <EditButton label={keys.keySet ? `更换${name}的密钥` : `填写${name}的密钥`} ops={ops} gate={gate}>
          {(close) => <KeysDialog mode={mode} stored={keys} close={close} ops={ops} />}
        </EditButton>
        {keys.keySet && (
          <ConfirmOp
            ops={ops}
            gate={gate}
            label={`删掉${name}的密钥`}
            api="DELETE /api/v1/payments/stripe/{mode}"
            name={`stripe-${mode}`}
            what="名字"
            consequences={
              <ul className="list-disc pl-5">
                <li>不能再用{name}收款，也不能再核对它的旧订单</li>
                <li>正在用它收款，或还有没结的订单时，会被拒绝</li>
              </ul>
            }
            run={async (typed) => {
              await deleteStripe(mode, typed);
              return { kind: "done", body: <p className="text-success-text">已删掉{name}的密钥</p> };
            }}
          />
        )}
      </OpBar>
      <OpOutcome ops={ops} />
    </section>
  );
}

const permissions: Record<string, string> = {
  "Checkout Sessions: Write": "Checkout Sessions 写",
  "PaymentIntents: Read": "PaymentIntents 读",
  "Disputes: Read": "Disputes 读",
};

/** What Stripe has against a key, in the operator's words. */
function against(err: unknown): string | null {
  if (!(err instanceof ApiError)) return null;
  const { reason, permission } = err.details;
  if (typeof reason !== "string") return "被拒：" + err.message;
  const text = reasonLabels[reason] ?? reason;
  return typeof permission === "string" ? `${text}：${permissions[permission] ?? permission}` : text;
}

function KeysDialog({ mode, stored, close, ops }: { mode: StripeMode; stored: StripeKeys; close: () => void; ops: Ops }) {
  const [apiKey, setApiKey] = useState("");
  const [hook, setHook] = useState("");
  const [refused, setRefused] = useState<unknown>(undefined);
  const name = modeNames[mode];
  const key = apiKey.trim();
  const secret = hook.trim();
  const problem =
    key === "" && !stored.keySet
      ? "接口密钥要填"
      : key === "" && secret === ""
        ? "填要换的那一项"
        : key !== "" && !new RegExp(`^(sk|rk)_${mode}_[A-Za-z0-9]+$`).test(key)
          ? `${name}的接口密钥以 rk_${mode}_ 或 sk_${mode}_ 开头`
          : secret !== "" && !/^whsec_[A-Za-z0-9+/=_-]+$/.test(secret)
            ? "通知签名密钥以 whsec_ 开头"
            : null;
  const field = refusedField(refused);
  return (
    <FormDialog
      title={stored.keySet ? `更换${name}的密钥` : `填写${name}的密钥`}
      api="PUT /api/v1/payments/stripe/{mode}"
      submit="保存"
      description="保存接口密钥时先向 Stripe 核对，不认或缺权限就不保存。两种密钥都只写不读，保存后不再显示。"
      invalid={problem}
      onClose={close}
      shownElsewhere={(err) => refusedField(err) !== null}
      onSubmit={async () => {
        setRefused(undefined);
        const body = { ...(key !== "" && { apiKey: key }), ...(secret !== "" && { webhookSecret: secret }) };
        // Emptied as the request goes out, whatever it answers.
        setApiKey("");
        setHook("");
        try {
          await putStripe(mode, body);
          close();
          void ops.run(`保存${name}的密钥`, async () => ({ kind: "done", body: <p className="text-success-text">已保存</p> }));
        } catch (err) {
          setRefused(err);
          throw err;
        }
      }}
    >
      <TextField
        label="接口密钥"
        type="password"
        autoComplete="new-password"
        data-1p-ignore
        value={apiKey}
        onValueChange={setApiKey}
        mono
        placeholder={stored.keySet ? "留空：沿用原来的" : `rk_${mode}_…`}
        hint={<Hint bad={field === "apiKey" ? against(refused) : null}>用受限密钥，给三项权限：Checkout Sessions 写，PaymentIntents 读，Disputes 读</Hint>}
      />
      <TextField
        label="通知签名密钥"
        type="password"
        autoComplete="new-password"
        data-1p-ignore
        value={hook}
        onValueChange={setHook}
        mono
        placeholder={stored.webhookSet ? "留空：沿用原来的" : "whsec_…"}
        hint={
          <Hint bad={field === "webhookSecret" ? against(refused) : null}>
            {stored.webhookSet ? "换了之后旧的再认 24 小时" : "在 Stripe 登记回调地址之后才有，可以后填"}
          </Hint>
        }
      />
    </FormDialog>
  );
}
