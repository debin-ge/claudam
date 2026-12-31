// What a refusal is called in the pages (12 §8.3), by its reason, its field
// or its code (03 §1.3). The API's own messages are English and for
// developers; they are never shown. A test in internal/control/portal
// checks that every reason and field the API can answer has a line here.
import { ApiError } from "../api/client";
import type { Result } from "../components/dialogs";

const reasons: Record<string, string> = {
  TermSuspended: "环境已暂停，请到我的环境查看服务期限。",
  PaymentsDisabled: "付款暂不可用，稍后再试。",
  AccountDisabled: "这个账号停用了。有疑问请联系我们。",
  ProductChanged: "产品已更新，请返回产品页重新确认价格和时长。",
  KeyReused: "这次下单的内容已改变，请重新确认。",
  CannotRenew: "暂时无法续费，请查看环境期限和未完成订单。",
  CheckoutClosed: "这笔订单已经不能支付，请重新查看订单。",
  IdentityInUse: "这个 Google 账号已经绑给别的账号，或者你的账号已经绑了另一个。",
  KeyLimitReached: "密钥已经有 10 把，删掉不用的才能再建。",
  LastLoginMethod: "先设一个密码再解绑，不然就没法登录了。",
  MeridianUnavailable: "读不到这个环境里的AI服务。",
  NoStoredKey: "我们这边没有存着的私钥。",
  NotAvailable: "现在做不了，过一会儿再试。",
  OriginMismatch: "页面打开的地址不对。关掉这一页，重新打开网站再试。",
  OwnsTenants: "名下还有环境或者未完成的订单，处理完才能注销。",
  ReauthRequired: "没有确认是你本人，什么都没改。",
  RegistrationClosed: "现在不接受新注册。",
  SoldOut: "环境暂时售罄，请稍后再试。",
  TenantLimitReached: "名下的环境已经到上限，不能再购买。",
  TermsNotAccepted: "条款更新了，要先同意新的一版。",
  ViewOnly: "这个现在还不能自己操作，请联系我们。",
  WrongCredential: "密码或验证码不对。",
};

const fields: Record<string, string> = {
  kind: "请选择新购或续费。",
  code: "验证码不对，或者已经过期。",
  email: "邮箱写得不对，检查一下。",
  name: "名称要 1 到 48 个字符。",
  password: "密码至少 12 个字符，也不能太长。",
  pending: "这次 Google 登录已经结束，请重新开始。",
  publicKey: "这把公钥用不了。要一行，ed25519 或 ECDSA 的。",
  purpose: "用途要写，最多 500 个字符。",
  termsVersion: "条款刚更新过。刷新页面，看过新的一版再继续。",
  token: "这个链接用过了、过期了，或者没有复制全。重新要一个。",
};

const codes: Record<string, string> = {
  ConfirmationRequired: "输入的邮箱对不上。",
  Network: "连不上服务器。检查一下网络，再试一次。",
  NotFound: "这个已经没有了，刷新页面看看。",
  RateLimited: "太频繁了，{wait}再试。",
  ReadOnly: "现在暂时不能改东西，过一会儿再来。",
  Unauthorized: "登录已经失效，请重新登录。",
  Unavailable: "现在登录的人太多，过几秒再试。",
};

/** "60 秒", "15 分钟" */
export function waitText(seconds: number): string {
  return seconds <= 90 ? `${Math.max(1, seconds)} 秒` : `${Math.ceil(seconds / 60)} 分钟`;
}

/**
 * Words for one operation in place of the usual ones, by reason, field or
 * code. {wait} becomes how long to wait.
 */
export type Words = Record<string, string>;

export function explain(err: unknown, words: Words = {}): string {
  if (!(err instanceof ApiError)) return "页面出错了。刷新一下再试。";
  const { reason, field, code } = err;
  const said =
    words[reason ?? ""] ??
    words[field ?? ""] ??
    words[code] ??
    reasons[reason ?? ""] ??
    fields[field ?? ""] ??
    codes[code] ??
    (err.status >= 500 ? "我们这边出错了，过一会儿再试。一直这样请联系我们。" : "没做成。刷新页面再试一次。");
  return said.replace("{wait}", err.retryAfter === null ? "过一会儿" : `${waitText(err.retryAfter)}后`);
}

/** Runs a change: null when done, else what to show. */
export async function attempt(work: () => Promise<unknown>, words?: Words): Promise<Result> {
  try {
    await work();
    return null;
  } catch (err) {
    return explain(err, words);
  }
}
