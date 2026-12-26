// Everything behind the login: who it is, the terms, and asking who it is
// again (12 §8.3).
import { useCallback, useEffect, useMemo, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Outlet, useLocation, useNavigate } from "react-router";
import { ApiError, change, onAnswer, serverNow } from "../api/client";
import { keys, useMe, useOptions } from "../api/queries";
import type { Me, Options } from "../api/types";
import { Failed, Loading } from "../components/loaded";
import { ReauthProvider } from "../components/reauth";
import { attempt, explain } from "../lib/errors";
import { forgetPage, leave, rememberPage } from "../lib/next";
import { useReauth } from "../lib/reauth";
import { TERMS_VERSION } from "../lib/terms";
import { NewTermsPage } from "../pages/SignIn";
import { UserContext } from "./user";

/** To the login, and back here afterwards. */
function ToLogin() {
  const { pathname, search } = useLocation();
  const navigate = useNavigate();
  useEffect(() => {
    rememberPage(pathname + search);
    void navigate("/login", { replace: true });
  }, [pathname, search, navigate]);
  return null;
}

/** The server wants a proof the pages did not know of: the same box. */
function ReauthOnDemand() {
  const ask = useReauth();
  useEffect(() => onAnswer({ reauth: () => ask(true) }), [ask]);
  return null;
}

// Less than this left of the 10 minutes: ask now, not halfway through.
const MARGIN = 15_000;

function Session({ me, options }: { me: Me; options: Options }) {
  const queries = useQueryClient();
  const [logoutError, setLogoutError] = useState<string | null>(null);
  useEffect(forgetPage, []);

  const logout = useCallback(async () => {
    setLogoutError(null);
    try {
      await change("DELETE", "/session", {}, { login: true });
    } catch (err) {
      // 401: it was over already.
      if (!(err instanceof ApiError && err.status === 401)) {
        setLogoutError(`没退出成。${explain(err)}`);
        return;
      }
    }
    leave();
  }, []);

  const until = Date.parse(me.verifiedUntil);
  const isVerified = useCallback(() => until - serverNow() > MARGIN, [until]);
  const method = me.hasPassword ? "password" : options.emailEnabled ? "code" : "login";
  const verify = useCallback(
    (secret: string) =>
      attempt(async () => queries.setQueryData(keys.me, await change<Me>("POST", "/reauth", method === "password" ? { password: secret } : { code: secret })), {
        WrongCredential: method === "password" ? "密码不对。" : "验证码不对，或者已经过期。",
        RateLimited: "错的次数太多，{wait}再试。",
      }),
    [method, queries],
  );
  const sendCode = useCallback(() => attempt(() => change("POST", "/reauth/code"), { NotAvailable: "现在发不出邮件。退出再登录一次，10 分钟内不用再确认。" }), []);
  const user = useMemo(() => ({ me, options, logout: () => void logout(), logoutError }), [me, options, logout, logoutError]);

  if (me.termsVersion !== options.termsVersion)
    return (
      <NewTermsPage
        origin={window.location.origin}
        outdated={options.termsVersion !== TERMS_VERSION}
        onAgree={() => attempt(async () => queries.setQueryData(keys.me, await change<Me>("PUT", "/me/terms", { termsVersion: TERMS_VERSION })))}
        onLogout={() => void logout()}
      />
    );
  return (
    <UserContext value={user}>
      <ReauthProvider method={method} email={me.email} isVerified={isVerified} verify={verify} sendCode={sendCode}>
        <ReauthOnDemand />
        <Outlet />
      </ReauthProvider>
    </UserContext>
  );
}

export function SignedIn() {
  const queries = useQueryClient();
  const me = useMe();
  const options = useOptions();
  const id = me.data?.id;
  useEffect(
    () =>
      onAnswer({
        signedOut: () => {
          if (id !== undefined) queries.removeQueries({ queryKey: keys.of(id) });
          queries.setQueryData(keys.me, null);
        },
        termsChanged: () => {
          void queries.invalidateQueries({ queryKey: keys.options });
          void queries.invalidateQueries({ queryKey: keys.me });
        },
      }),
    [queries, id],
  );
  if (me.data === null) return <ToLogin />;
  if (me.data !== undefined && options.data !== undefined) return <Session key={me.data.id} me={me.data} options={options.data} />;
  const failed = me.isError ? me : options.isError ? options : null;
  return failed === null ? <Loading /> : <Failed error={failed.error} retry={() => void failed.refetch()} />;
}
