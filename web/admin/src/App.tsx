import type { ReactNode } from "react";
import { CSPProvider } from "@base-ui/react/csp-provider";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Navigate, RouterProvider, createBrowserRouter, useLocation } from "react-router";
import { setReauthHandler, setUnauthorizedHandler } from "./api/client";
import { Layout } from "./components/Layout";
import { ReauthDialog, createReauthPrompt } from "./components/ReauthDialog";
import { TooltipProvider } from "./components/ui/tooltip";
import { DevModeContext, markDevSessionExpired, type DevSetup } from "./lib/dev";
import { readSessionToken } from "./lib/session";
import { LoginPage } from "./pages/Login";
import { AccessPointPage } from "./pages/AccessPoint";
import { AnnouncementsPage } from "./pages/Announcements";
import { EventsPage } from "./pages/Events";
import { HostDetailPage, HostsPage } from "./pages/Hosts";
import { NotFound } from "./pages/NotFound";
import { OverviewPage } from "./pages/Overview";
import { ProxiesPage } from "./pages/Proxies";
import { AuditPage, BackupsPage } from "./pages/Records";
import { ProductsPage, OrdersPage } from "./pages/Commerce";
import { SystemPage } from "./pages/System";
import { SoftwarePage } from "./pages/Software";
import { TemplatesPage } from "./pages/Templates";
import { TenantDetailPage } from "./pages/TenantDetail";
import { TenantsPage } from "./pages/Tenants";
import { UserDetailPage, UsersPage } from "./pages/Users";

function RequireSession({ dev, children }: { dev: DevSetup | null; children: ReactNode }) {
  const location = useLocation();
  // The dev server adds the session itself (11 §8.1).
  if (dev === null && readSessionToken() === null) {
    return <Navigate to="/login" replace state={{ from: location.pathname + location.search }} />;
  }
  return children;
}

/** `dev` is the dev server's setup (src/lib/dev.ts), null outside it. */
export function createApp(dev: DevSetup | null = null) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: 1, refetchOnWindowFocus: true },
    },
  });
  // The pages of 11 §5; navItems (Layout) lists the thirteen on top.
  const pages = [
    { index: true, element: <OverviewPage /> },
    { path: "tenants", element: <TenantsPage /> },
    { path: "tenants/:id", element: <TenantDetailPage /> },
    { path: "hosts", element: <HostsPage /> },
    { path: "hosts/:name", element: <HostDetailPage /> },
    { path: "hosts/:name/access-point", element: <AccessPointPage /> },
    { path: "proxies", element: <ProxiesPage /> },
    { path: "templates", element: <TemplatesPage /> },
    { path: "software", element: <SoftwarePage /> },
    { path: "users", element: <UsersPage /> },
    { path: "users/:id", element: <UserDetailPage /> },
    { path: "requests", element: <Navigate to="/orders" replace /> },
    { path: "products", element: <ProductsPage /> },
    { path: "orders", element: <OrdersPage /> },
    { path: "announcements", element: <AnnouncementsPage /> },
    { path: "events", element: <EventsPage /> },
    { path: "audit", element: <AuditPage /> },
    { path: "backups", element: <BackupsPage /> },
    { path: "system", element: <SystemPage /> },
  ];
  const router = createBrowserRouter([
    { path: "/login", element: dev === null ? <LoginPage /> : <Navigate to="/" replace /> },
    {
      path: "/",
      element: (
        <RequireSession dev={dev}>
          <Layout dev={dev} />
        </RequireSession>
      ),
      children: [...pages, { path: "*", element: <NotFound /> }],
    },
  ]);
  // 401: the cookie is already cleared (src/api/client.ts); drop what was
  // fetched with that session and go to the login page. In the dev server
  // there is no login page: the banner says to restart make web-dev.
  // 403 ReauthRequired: ask for the one-time code, then the client sends
  // the request again (11 §3.7). Not in the dev server: its session comes
  // from the admin token and cannot reauthenticate, and the dev server
  // forwards no /api/v1/session/reauth (11 §8.1).
  const reauth = dev === null ? createReauthPrompt() : null;
  setReauthHandler(reauth && (() => reauth.ask()));
  setUnauthorizedHandler(() => {
    queryClient.clear();
    reauth?.cancel();
    if (dev !== null) return markDevSessionExpired();
    if (router.state.location.pathname !== "/login") void router.navigate("/login", { replace: true });
  });

  // Base UI adds no style elements of its own: their rules are in
  // index.css, so style-src 'self' holds (11 §9 item 4).
  return function App() {
    return (
      <CSPProvider disableStyleElements>
        <TooltipProvider delay={300}>
          <QueryClientProvider client={queryClient}>
            <DevModeContext value={dev?.mode ?? null}>
              <RouterProvider router={router} />
              {reauth && <ReauthDialog prompt={reauth} />}
            </DevModeContext>
          </QueryClientProvider>
        </TooltipProvider>
      </CSPProvider>
    );
  };
}
