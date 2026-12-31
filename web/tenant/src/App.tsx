import { CSPProvider } from "@base-ui/react/csp-provider";
import { QueryClientProvider } from "@tanstack/react-query";
import { Link, Navigate, Outlet, RouterProvider, createBrowserRouter, useRouteError, type RouteObject } from "react-router";
import { newQueryClient } from "./api/queries";
import { AuthPage } from "./components/layout";
import { Button, buttonVariants } from "./components/ui/button";
import { Account, ActivityLog, Announcements, EnvironmentByID, Environments } from "./routes/Private";
import { Products, Purchase, Orders, OrderDetail } from "./routes/Commerce";
import { ApiKeys, Subscriptions } from "./routes/Meridian";
import { CompleteRegistration, Forgot, Home, Legal, Login, Register, Reset, ScrollToTop } from "./routes/Public";
import { SignedIn } from "./routes/SignedIn";

function NoSuchPage() {
  return (
    <AuthPage origin={window.location.origin} title="没有这个页面" description="可能是网址不对。">
      <Link to="/" className={buttonVariants()}>
        回到首页
      </Link>
    </AuthPage>
  );
}

function Broken() {
  console.error(useRouteError());
  return (
    <AuthPage origin={window.location.origin} title="页面出错了" description="刷新一下再试。你的环境不受影响。">
      <Button onClick={() => window.location.reload()}>刷新页面</Button>
    </AuthPage>
  );
}

function Root() {
  return (
    <>
      <ScrollToTop />
      <Outlet />
    </>
  );
}

const routes: RouteObject[] = [
  {
    element: <Root />,
    errorElement: <Broken />,
    children: [
      { path: "/", element: <Home /> },
      { path: "/terms", element: <Legal page="terms" /> },
      { path: "/privacy", element: <Legal page="privacy" /> },
      { path: "/login", element: <Login /> },
      { path: "/forgot", element: <Forgot /> },
      { path: "/reset", element: <Reset /> },
      { path: "/register", element: <Register /> },
      { path: "/register/complete", element: <CompleteRegistration /> },
      {
        element: <SignedIn />,
        children: [
          { path: "/environments", element: <Environments /> },
          { path: "/environments/apply", element: <Navigate to="/products" replace /> },
          { path: "/products", element: <Products /> },
          { path: "/purchase/:id", element: <Purchase /> },
          { path: "/orders", element: <Orders /> },
          { path: "/orders/:id", element: <OrderDetail /> },
          { path: "/environments/:id", element: <EnvironmentByID /> },
          { path: "/subscriptions", element: <Subscriptions /> },
          { path: "/api-keys", element: <ApiKeys /> },
          { path: "/announcements", element: <Announcements /> },
          { path: "/activity", element: <ActivityLog /> },
          { path: "/account", element: <Account /> },
        ],
      },
      { path: "*", element: <NoSuchPage /> },
    ],
  },
];

export function App() {
  return (
    <CSPProvider disableStyleElements>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </CSPProvider>
  );
}

const queryClient = newQueryClient();
const router = createBrowserRouter(routes);
