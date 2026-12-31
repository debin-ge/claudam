// Every page and state to look at (12 §8). A scene is a path, what is shown
// there, and the clicks that bring it to its state.
import { useState, type ComponentProps, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";
import type { Access, Environment, Me, ServiceSetting } from "../src/api/types";
import type { Result } from "../src/components/dialogs";
import { AppLayout } from "../src/components/layout";
import { ReauthProvider } from "../src/components/reauth";
import { AccountPage, ConfirmGoogle, type AccountActions } from "../src/pages/Account";
import { HomePage } from "../src/pages/Home";
import { LegalPage } from "../src/pages/Legal";
import { NotFoundPage } from "../src/pages/Notices";
import { ActivityPage, AnnouncementsPage } from "../src/pages/Records";
import { ProductCards, OrderInfo, OrderRows, TermPanel } from "../src/pages/Commerce";
import { CheckMailPage, ForgotPage, GoogleLinkPage, GoogleTermsPage, LoginPage, NewTermsPage, RegisterPage, SetPasswordPage } from "../src/pages/SignIn";
import { EnvironmentPage, EnvironmentsPage, LatestAnnouncement } from "../src/pages/environment/Environment";
import type { EnvironmentActions } from "../src/pages/environment/actions";
import { activity, announcements, apiKeys, contact, environment, maxPlan, me, meridianPort, options, origin, privateKey, proPlan, order, catalog, secondEnvironment, sessions, software } from "./data";
import { ApiKeysPreview, SubscriptionsPreview } from "./MeridianPreview";
import { click, shown, type } from "./play";

export interface Scene {
  key: string;
  page: string;
  name: string;
  path: string;
  element: ReactNode;
  play?: () => Promise<void>;
}

const pause = (ms = 400) => new Promise((done) => setTimeout(done, ms));
const done = async (): Promise<Result> => {
  await pause();
  return null;
};

function App({ crumbs, user = me, children }: { crumbs: string[]; user?: Me; children: ReactNode }) {
  const navigate = useNavigate();
  return (
    <ReauthProvider method={user.hasPassword ? "password" : "code"} email={user.email} isVerified={() => false} verify={done} sendCode={done}>
      <AppLayout email={user.email} contact={contact} crumbs={crumbs} onLogout={() => navigate("/login")}>
        {children}
      </AppLayout>
    </ReauthProvider>
  );
}

/** An environment that answers to the buttons, in this page only. */
function Env({ change, user, news = true, later = false }: { change?: Partial<Environment>; user?: Me; news?: boolean; later?: boolean }) {
  const { pathname } = useLocation();
  const base = pathname === `/environments/${secondEnvironment.id}` ? secondEnvironment : environment;
  // `later` is the page once power, ports and the reset open to users (08 §1.20).
  const [env, setEnv] = useState<Environment>({ ...base, ...change, canManage: later });
  const update = (next: (e: Environment) => Partial<Environment>) => async (): Promise<Result> => {
    await pause();
    setEnv((e) => ({ ...e, ...next(e) }));
    return null;
  };
  const key = (next: Partial<Access>) => update((e) => ({ access: { ...e.access, ...next } }));
  const actions: EnvironmentActions = {
    readKey: () => Promise.resolve({ key: privateKey }),
    deleteKeyCopy: key({ privateKeyStored: false }),
    generateKey: key({ keySource: "generated", privateKeyStored: true, keyFingerprint: "SHA256:anotherSampleFingerprintAnotherSample01234" }),
    setPublicKey: () => key({ keySource: "own", privateKeyStored: false, keyFingerprint: "SHA256:yourOwnSampleFingerprintYourOwnSample0123" })(),
    revokeKey: key({ keySource: null, privateKeyStored: false, keyFingerprint: null }),
    manage: later
      ? {
          start: update(() => ({ power: "Running" })),
          stop: update(() => ({ power: "Stopped" })),
          reset: update((e) => ({ state: "Updating", resetsLeft: (e.resetsLeft ?? 1) - 1 })),
          putServices: (list: ServiceSetting[]) =>
            update((e) => ({
              state: list.some((s) => !e.services.some((o) => o.port === s.port)) ? "Updating" : e.state,
              services: list.map((s) => ({ ...s, url: `https://${e.id.toLowerCase()}${s.port}.claudam.example`, live: e.services.some((o) => o.port === s.port && o.live) })),
            }))(),
        }
      : undefined,
  };
  return (
    <App crumbs={["我的环境", env.id]} user={user}>
      {news && <LatestAnnouncement item={announcements[0]!} />}
      <EnvironmentPage env={env} software={software} contact={contact} actions={actions} />
    </App>
  );
}

/** Done, and on to the next page. */
function useGo(to: string): () => Promise<Result> {
  const navigate = useNavigate();
  return async () => {
    await pause();
    void navigate(to);
    return null;
  };
}

function SignIn({ error, notice, only }: { error?: string; notice?: string; only?: "email" | "google" }) {
  const go = useGo("/environments");
  return (
    <LoginPage
      origin={origin}
      options={{ ...options, googleEnabled: only !== "email", emailEnabled: only !== "google" }}
      error={error}
      notice={notice}
      email={error ? me.email : ""}
      onLogin={go}
      onGoogle={go}
    />
  );
}

function Nav({ to, children }: { to: string; children: (go: () => Promise<Result>) => ReactNode }) {
  return children(useGo(to));
}

const withoutPassword: Me = { ...me, hasPassword: false };
const withoutGoogle: Me = { ...me, googleLinked: false };

const account: AccountActions = { setPassword: done, linkGoogle: done, unlinkGoogle: done, revokeSession: done, deleteAccount: done };
const nothing = () => {};

const env = "/environments";

const subscriptions = (key: string, name: string, props: ComponentProps<typeof SubscriptionsPreview> = {}): Scene => ({
  key,
  page: "当前订阅",
  name,
  path: "/subscriptions",
  element: <App crumbs={["当前订阅"]}><SubscriptionsPreview {...props} /></App>,
});

const keysOf = (key: string, name: string, props: ComponentProps<typeof ApiKeysPreview> = {}, play?: () => Promise<void>): Scene => ({
  key,
  page: "API 密钥",
  name,
  path: "/api-keys",
  element: <App crumbs={["API 密钥"]}><ApiKeysPreview {...props} /></App>,
  play,
});
const tenKeys = Array.from({ length: 10 }, (_, i) => ({ ...apiKeys[1]!, id: `mk_${i}`, name: `应用 ${10 - i}`, suffix: `A7D${i}` }));

const prove = async () => {
  await type("密码", "sample");
  await click("继续");
};

export const scenes: Scene[] = [
  { key: "home", page: "首页", name: "开放注册", path: "/", element: <HomePage options={options} /> },
  { key: "home-closed", page: "首页", name: "暂停注册", path: "/", element: <HomePage options={{ ...options, registrationOpen: false }} /> },
  { key: "home-pilot", page: "首页", name: "试用中", path: "/", element: <HomePage options={{ ...options, registrationOpen: false, pilotEnabled: true }} /> },
  { key: "login", page: "登录", name: "平时", path: "/login", element: <SignIn /> },
  { key: "login-wrong", page: "登录", name: "密码不对", path: "/login", element: <SignIn error="邮箱或密码不对" /> },
  { key: "login-locked", page: "登录", name: "错太多次", path: "/login", element: <SignIn error="错的次数太多，60 秒后再试" /> },
  { key: "login-email", page: "登录", name: "没接 Google", path: "/login", element: <SignIn only="email" /> },
  { key: "login-google", page: "登录", name: "没接邮件", path: "/login", element: <SignIn only="google" /> },
  { key: "login-reset", page: "登录", name: "刚换过密码", path: "/login", element: <SignIn notice="新密码设好了，用它登录" /> },
  { key: "forgot", page: "登录", name: "找回密码", path: "/forgot", element: <Nav to="/forgot?s=forgot-sent">{(go) => <ForgotPage origin={origin} onSubmit={go} />}</Nav> },
  { key: "forgot-sent", page: "登录", name: "找回密码：邮件已发", path: "/forgot", element: <CheckMailPage origin={origin} email={me.email} purpose="reset" /> },
  { key: "reset-password", page: "登录", name: "找回密码：设新密码", path: "/reset", element: <Nav to="/login?s=login-reset">{(go) => <SetPasswordPage origin={origin} purpose="reset" onSubmit={go} />}</Nav> },
  { key: "new-terms", page: "登录", name: "条款改过了", path: "/environments", element: <Nav to={env}>{(go) => <NewTermsPage origin={origin} outdated={false} onAgree={go} onLogout={nothing} />}</Nav> },
  { key: "register", page: "注册", name: "填邮箱", path: "/register", element: <Nav to="/register?s=register-sent">{(go) => <RegisterPage origin={origin} options={options} onSubmit={go} onGoogle={go} />}</Nav> },
  { key: "register-sent", page: "注册", name: "邮件已发", path: "/register", element: <CheckMailPage origin={origin} email={me.email} purpose="register" /> },
  { key: "register-password", page: "注册", name: "点开链接：设密码", path: "/register", element: <Nav to="/products">{(go) => <SetPasswordPage origin={origin} purpose="register" onSubmit={go} />}</Nav> },
  { key: "register-broken", page: "注册", name: "链接不完整", path: "/register", element: <SetPasswordPage origin={origin} purpose="register" /> },
  {
    key: "register-pilot",
    page: "注册",
    name: "试用中",
    path: "/register",
    element: <Nav to="/register?s=register-sent">{(go) => <RegisterPage origin={origin} options={{ ...options, registrationOpen: false, pilotEnabled: true }} onSubmit={go} onGoogle={go} />}</Nav>,
  },
  { key: "register-closed", page: "注册", name: "暂停注册", path: "/register", element: <RegisterPage origin={origin} options={{ ...options, registrationOpen: false }} onSubmit={done} onGoogle={done} /> },
  { key: "google-terms", page: "注册", name: "用 Google：同意条款", path: "/register", element: <Nav to="/products">{(go) => <GoogleTermsPage origin={origin} email={me.email} onSubmit={go} onCancel={nothing} />}</Nav> },
  { key: "google-code", page: "注册", name: "用 Google：先确认邮箱", path: "/register", element: <Nav to="/products">{(go) => <GoogleTermsPage origin={origin} email="alex@example.org" sendCode={done} onSubmit={go} onCancel={nothing} />}</Nav> },
  { key: "google-link", page: "注册", name: "用 Google：邮箱已有账号", path: "/register", element: <Nav to={env}>{(go) => <GoogleLinkPage origin={origin} pending={{ email: me.email, passwordAvailable: true, codeAvailable: true }} onSubmit={go} onSendCode={done} onCancel={nothing} />}</Nav> },
  {key:"products",page:"产品",name:"选择时长",path:"/products",element:<App crumbs={["产品"]}><ProductCards catalog={catalog}/></App>},
  ...catalog.items.map(p=>({key:"confirm-"+p.months,page:"产品",name:"确认 "+p.months+" 个月",path:"/purchase/"+p.id,element:<App crumbs={["产品","确认订单"]}><OrderInfo order={{...order,product:p}}/></App>})),
  {key:"orders",page:"订单",name:"订单列表",path:"/orders",element:<App crumbs={["我的订单"]}><OrderRows items={[order]}/></App>},
  {key:"pending",page:"订单",name:"等待付款",path:"/orders/ord_1",element:<App crumbs={["我的订单"]}><OrderInfo order={order}/></App>},
  {key:"queued",page:"订单",name:"付款后排队",path:"/orders/ord_2",element:<App crumbs={["我的订单"]}><OrderInfo order={{...order,id:"ord_2",state:"Paid",progress:"Queued",environmentId:environment.id}}/></App>},
  {key:"expired",page:"我的环境",name:"已暂停",path:env,element:<App crumbs={["我的环境"]}><TermPanel env={{...environment,term:{state:"Suspended",expiresAt:"2027-01-24T10:12:00Z",retainUntil:"2027-01-31T10:12:00Z",canRenew:true}}}/></App>},
  {key:"expired-stopped",page:"我的环境",name:"已暂停，管理员停机",path:env,element:<App crumbs={["我的环境"]}><TermPanel env={{...environment,term:{state:"Suspended",expiresAt:"2027-01-24T10:12:00Z",retainUntil:"2027-01-31T10:12:00Z",canRenew:false,countdownPaused:true}}}/></App>},
  {key:"expired-ending",page:"我的环境",name:"即将销毁",path:env,element:<App crumbs={["我的环境"]}><TermPanel contact={contact} env={{...environment,state:"Closing",deleteAfter:"2027-02-01T10:12:00Z",term:{state:"Ending",expiresAt:"2027-01-24T10:12:00Z",retainUntil:"2027-01-31T10:12:00Z",canRenew:false}}}/></App>},
  { key: "env", page: "我的环境", name: "正常", path: env, element: <Env /> },
  { key: "env-updating", page: "我的环境", name: "更新中", path: env, element: <Env change={{ state: "Updating" }} /> },
  { key: "env-problem", page: "我的环境", name: "有问题", path: env, element: <Env change={{ state: "Problem" }} /> },
  { key: "env-off", page: "我的环境", name: "已关机", path: env, element: <Env change={{ power: "Stopped" }} /> },
  { key: "env-closing", page: "我的环境", name: "将删除", path: env, element: <Env change={{ state: "Closing", power: "Stopped", deleteAfter: "2026-12-27T14:00:00Z" }} news={false} /> },
  { key: "env-many", page: "我的环境", name: "名下不止一组", path: env, element: <App crumbs={["我的环境"]}><EnvironmentsPage envs={[environment, secondEnvironment]} /></App> },
  { key: "ports-applying", page: "我的环境", name: "端口正在生效", path: env, element: <Env change={{ state: "Updating", services: environment.services.map((s) => ({ ...s, live: s.port !== 8080 })) }} /> },
  { key: "ports-meridian", page: "我的环境", name: "有 Meridian 端口，一个端口停着", path: env, element: <Env change={{ services: [meridianPort, ...environment.services.map((s) => ({ ...s, live: s.port !== 8080 }))] }} /> },
  { key: "ports-none", page: "我的环境", name: "没有开着的端口", path: env, element: <Env change={{ services: [] }} /> },
  subscriptions("subscriptions", "正常"),
  subscriptions("subscriptions-many", "多个订阅和环境", { items: [maxPlan, proPlan], environments: [environment, secondEnvironment] }),
  subscriptions("subscriptions-partial", "额度不全", { items: [{ ...maxPlan, sevenDay: null }] }),
  subscriptions("subscriptions-offline", "没登录", { items: [{ ...maxPlan, connected: false }] }),
  subscriptions("subscriptions-empty", "没有订阅", { items: [] }),
  subscriptions("subscriptions-failed", "读不到", { failsOnce: true }),
  subscriptions("subscriptions-opening", "入口正在打开", { entrance: "Preparing" }),
  subscriptions("subscriptions-closed", "入口停着", { entrance: "Closed" }),
  subscriptions("subscriptions-later", "没开入口", { entrance: "NotSet" }),
  subscriptions("subscriptions-unassigned", "没有环境", { environments: [] }),
  subscriptions("subscriptions-waiting", "等待付款", { environments: [], pending: true }),
  subscriptions("subscriptions-preparing", "环境还没准备好", { environments: [{ ...environment, deliveredAt: null }] }),
  keysOf("api-keys", "平时"),
  keysOf("api-create", "创建", {}, () => click("创建")),
  keysOf("api-reveal", "查看之前", {}, () => click("查看")),
  keysOf("api-value", "显示密钥", {}, async () => {
    await click("查看");
    await click("显示密钥");
    await prove();
    await shown("cm_SAMPLE-ONLY");
  }),
  keysOf("api-rotate", "轮换", {}, () => click("轮换")),
  keysOf("api-delete", "删除", {}, () => click("删除")),
  keysOf("api-empty", "一把都没有", { keys: [] }),
  keysOf("api-full", "满 10 把", { keys: tenKeys }),
  keysOf("api-opening", "入口正在打开", { state: "Preparing", keys: [] }),
  keysOf("api-closed", "入口停着", { state: "Closed" }),
  keysOf("api-later", "没开入口", { state: "NotSet", keys: [] }),
  { key: "key-password", page: "登录密钥", name: "先验证：密码", path: env, element: <Env />, play: () => click("看私钥") },
  { key: "key-code", page: "登录密钥", name: "先验证：邮件码", path: env, element: <Env user={withoutPassword} />, play: () => click("看私钥") },
  {
    key: "key-show",
    page: "登录密钥",
    name: "看私钥",
    path: env,
    element: <Env />,
    play: async () => {
      await click("看私钥");
      await type("密码", "sample");
      await click("继续");
      await shown("登录密钥（私钥）");
    },
  },
  { key: "key-own", page: "登录密钥", name: "换成自己的公钥", path: env, element: <Env />, play: () => click("填公钥") },
  { key: "key-revoked", page: "登录密钥", name: "登录已停用", path: env, element: <Env change={{ access: { ...environment.access, keySource: null, keyFingerprint: null, privateKeyStored: false } }} /> },
  {
    key: "account",
    page: "账号",
    name: "平时",
    path: "/account",
    element: <App crumbs={["账号"]}><AccountPage me={me} sessions={sessions} owns="environment" contact={contact} googleEnabled actions={account} /></App>,
  },
  {
    key: "account-google",
    page: "账号",
    name: "只有 Google，名下没有环境",
    path: "/account",
    element: <App crumbs={["账号"]} user={withoutPassword}><AccountPage me={withoutPassword} sessions={sessions.slice(0, 1)} owns={null} contact={contact} googleEnabled actions={account} /></App>,
  },
  {
    key: "account-link",
    page: "账号",
    name: "从 Google 回来：确认绑定",
    path: "/account",
    element: (
      <App crumbs={["账号"]} user={withoutGoogle}>
        <ConfirmGoogle email={me.email} confirm={done} onClose={nothing} />
        <AccountPage me={withoutGoogle} sessions={sessions} owns="order" contact={contact} googleEnabled actions={account} />
      </App>
    ),
  },
  { key: "env-missing", page: "记录", name: "没有这一页", path: "/environments", element: <App crumbs={["我的环境"]}><NotFoundPage what="没有这个环境" to="/environments" action="看我的环境" /></App> },
  { key: "activity", page: "记录", name: "操作记录", path: "/activity", element: <App crumbs={["操作记录"]}><ActivityPage items={activity} /></App> },
  { key: "announcements", page: "记录", name: "公告", path: "/announcements", element: <App crumbs={["公告"]}><AnnouncementsPage items={announcements} /></App> },
  { key: "announcements-none", page: "记录", name: "没有公告", path: "/announcements", element: <App crumbs={["公告"]}><AnnouncementsPage items={[]} /></App> },
  { key: "terms", page: "条款", name: "使用条款", path: "/terms", element: <LegalPage page="terms" contact={contact} registrationOpen /> },
  { key: "privacy", page: "条款", name: "隐私政策", path: "/privacy", element: <LegalPage page="privacy" contact={contact} registrationOpen /> },

  // Drawn, but not open to users yet (08 §1.20).
  { key: "later-env", page: "以后开放：环境", name: "整页", path: env, element: <Env later /> },
  { key: "env-stop", page: "以后开放：环境", name: "关机确认", path: env, element: <Env later />, play: () => click("关机") },
  { key: "ports-open", page: "以后开放：端口", name: "开一个端口", path: env, element: <Env later />, play: () => click("开一个端口") },
  { key: "ports-blocked", page: "以后开放：端口", name: "暂时不能开", path: env, element: <Env later change={{ canOpenPorts: false }} /> },
  { key: "reset", page: "以后开放：重装", name: "确认框", path: env, element: <Env later />, play: () => click("重装") },
  { key: "reset-used", page: "以后开放：重装", name: "次数用完", path: env, element: <Env later change={{ resetsLeft: 0, resetAvailableAt: "2026-12-25T09:40:00Z" }} /> },
  { key: "reset-busy", page: "以后开放：重装", name: "现在排不上", path: env, element: <Env later change={{ resetAvailableAt: "2026-12-24T15:20:00Z" }} /> },
];
