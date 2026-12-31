// The pages without a session, with their requests (12 §3).
import { useEffect, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Navigate, useLocation, useNavigate } from "react-router";
import { change } from "../api/client";
import { keys, useMe, useOptions, usePendingGoogle } from "../api/queries";
import type { Me, Options } from "../api/types";
import { Failed, Loading } from "../components/loaded";
import type { Result } from "../components/dialogs";
import { attempt } from "../lib/errors";
import { googleSteps, googleWords } from "../lib/googleResult";
import { nextPage } from "../lib/next";
import { canRegister } from "../lib/options";
import { TERMS_VERSION } from "../lib/terms";
import { useTakenHash } from "../lib/takenHash";
import { PublicCatalog } from "../pages/Commerce";
import { HomePage } from "../pages/Home";
import { LegalPage } from "../pages/Legal";
import { CheckMailPage, ForgotPage, GoogleLinkPage, GoogleTermsPage, LoginPage, RegisterPage, SetPasswordPage } from "../pages/SignIn";

const origin = window.location.origin;

/** Pages for somebody who is not logged in; with the options they go by. */
function Guest({ children }: { children: (options: Options) => ReactNode }) {
  const me = useMe();
  const options = useOptions();
  if (me.data) return <Navigate to={nextPage()} replace />;
  // Without an answer about the session the page is shown all the same.
  if (options.data !== undefined && (me.data === null || me.isError)) return children(options.data);
  return options.isError ? <Failed error={options.error} retry={() => void options.refetch()} /> : <Loading />;
}

/** Puts the new session in place; Guest then goes to the page that wanted it. */
function useEnter(): (user: Me) => void {
  const queries = useQueryClient();
  return (user) => queries.setQueryData(keys.me, user);
}

/** Off to Google; the page stays busy until the browser leaves. */
export function goToGoogle(purpose: "login" | "link"): Promise<Result> {
  return attempt(async () => {
    const { url } = await change<{ url: string }>("POST", "/google/start", { purpose }, { login: purpose === "login" });
    window.location.assign(url);
    await new Promise(() => {});
  }, { NotAvailable: "现在不能用 Google 登录。" });
}

export function Home() {
  return <Guest>{(options) => <HomePage options={options} catalog={<PublicCatalog/>} />}</Guest>;
}

/** Shown without an answer from the API too, then without the address. */
export function Legal({ page }: { page: "terms" | "privacy" }) {
  const options = useOptions();
  return <LegalPage page={page} contact={options.data?.contact ?? null} registrationOpen={options.data !== undefined && canRegister(options.data)} />;
}

interface LoginState {
  passwordSet?: boolean;
}

export function Login() {
  const google = new URLSearchParams(useTakenHash()).get("google");
  const { state } = useLocation() as { state: LoginState | null };
  const [cancelled, setCancelled] = useState(false);
  const enter = useEnter();
  const signIn = (options: Options, error: string | null) => (
    <LoginPage
      key={error}
      origin={origin}
      options={options}
      error={error}
      notice={state?.passwordSet ? "新密码设好了，用它登录" : undefined}
      onLogin={(email, password) =>
        attempt(async () => enter((await change<{ user: Me }>("POST", "/session", { email, password }, { login: true })).user), {
          Unauthorized: "邮箱或密码不对。",
          RateLimited: "错的次数太多，{wait}再试。",
        })
      }
      onGoogle={() => goToGoogle("login")}
    />
  );
  return (
    <Guest>
      {(options) =>
        google !== null && googleSteps.has(google) && !cancelled ? (
          <GoogleStep onCancel={() => setCancelled(true)} over={signIn(options, googleWords.expired!)} />
        ) : (
          signIn(options, cancelled || google === null ? null : (googleWords[google] ?? null))
        )
      }
    </Guest>
  );
}

/** What is left to do after Google said who it is; `over` once nothing is. */
function GoogleStep({ onCancel, over }: { onCancel: () => void; over: ReactNode }) {
  const pending = usePendingGoogle(true);
  const enter = useEnter();
  const complete = (body: object) =>
    attempt(async () => enter((await change<{ user: Me }>("POST", "/google/complete", body, { login: true })).user), {
      Unauthorized: "密码不对。",
      RateLimited: "错的次数太多，{wait}再试。",
    });
  const sendCode = () => attempt(() => change("POST", "/google/complete", { sendCode: true }, { login: true }), { NotAvailable: "现在发不出邮件，过一会儿再试。" });
  const cancel = () => {
    void attempt(() => change("POST", "/google/complete", { cancel: true }, { login: true }));
    onCancel();
  };
  if (pending.data === undefined) return pending.isError ? <Failed error={pending.error} retry={() => void pending.refetch()} /> : <Loading />;
  if (pending.data === null) return over;
  const { step, email } = pending.data;
  if (step === "prove") return <GoogleLinkPage origin={origin} pending={pending.data} onSubmit={complete} onSendCode={sendCode} onCancel={cancel} />;
  return (
    <GoogleTermsPage
      origin={origin}
      email={email}
      sendCode={step === "code" ? sendCode : undefined}
      onSubmit={(code) => complete({ termsVersion: TERMS_VERSION, code })}
      onCancel={cancel}
    />
  );
}

export function Forgot() {
  const { key } = useLocation();
  return <Guest>{() => <AskForLink key={key} purpose="reset" />}</Guest>;
}

export function Register() {
  const { key } = useLocation();
  return <Guest>{(options) => <AskForLink key={key} purpose="register" options={options} />}</Guest>;
}

function AskForLink({ purpose, options }: { purpose: "register" | "reset"; options?: Options }) {
  const [sent, setSent] = useState<string | null>(null);
  if (sent !== null) return <CheckMailPage origin={origin} email={sent} purpose={purpose} />;
  const send = (path: string, email: string, body: object) =>
    attempt(async () => {
      await change("POST", path, { email, ...body }, { login: true });
      setSent(email);
    }, { NotAvailable: "现在发不出邮件，过一会儿再试。", RateLimited: "要发的邮件太多了，{wait}再试。" });
  if (options === undefined) return <ForgotPage origin={origin} onSubmit={(email) => send("/password-resets", email, {})} />;
  return <RegisterPage origin={origin} options={options} onSubmit={(email) => send("/registrations", email, { termsVersion: TERMS_VERSION })} onGoogle={() => goToGoogle("login")} />;
}

/** Behind the link in the registration mail. */
export function CompleteRegistration() {
  const token = useTakenHash();
  const enter = useEnter();
  return (
    <Guest>
      {() => (
        <SetPasswordPage
          key={token}
          origin={origin}
          purpose="register"
          onSubmit={
            token === ""
              ? undefined
              : (password) => attempt(async () => enter((await change<{ user: Me }>("POST", "/registrations/complete", { token, password }, { login: true })).user))
          }
        />
      )}
    </Guest>
  );
}

/** Behind the link in the password mail; it ends every session, this one too. */
export function Reset() {
  const token = useTakenHash();
  const navigate = useNavigate();
  const queries = useQueryClient();
  return (
    <SetPasswordPage
      key={token}
      origin={origin}
      purpose="reset"
      onSubmit={
        token === ""
          ? undefined
          : (password) =>
              attempt(async () => {
                await change("POST", "/password-resets/complete", { token, password }, { login: true });
                queries.setQueryData(keys.me, null);
                void navigate("/login", { replace: true, state: { passwordSet: true } satisfies LoginState });
              })
      }
    />
  );
}

/** Up on every new page, as a page load would. */
export function ScrollToTop() {
  const { pathname } = useLocation();
  useEffect(() => {
    // Without a return value: newer browsers give a promise back.
    window.scrollTo(0, 0);
  }, [pathname]);
  return null;
}
