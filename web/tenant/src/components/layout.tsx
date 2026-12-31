// The frames of the pages: with a session, the web admin's sidebar and top
// bar (on a phone the sidebar becomes a row on top, 08 §2.19); without one, a
// plain header and foot; and the card of the sign-in pages.
import type { ReactNode } from "react";
import {
  PackageIcon,
  ReceiptIcon,
  ChevronRightIcon,
  CircleUserRoundIcon,
  CreditCardIcon,
  KeyRoundIcon,
  LogOutIcon,
  MailIcon,
  MegaphoneIcon,
  ScrollTextIcon,
  SquareTerminalIcon,
  type LucideIcon,
} from "lucide-react";
import { Link, NavLink } from "react-router";
import { cn } from "../lib/utils";
import { Button, buttonVariants } from "./ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";

const groups: { label: string | null; items: { to: string; label: string; icon: LucideIcon }[] }[] = [
  {
    label: null,
    items: [
      { to: "/environments", label: "我的环境", icon: SquareTerminalIcon },
      { to: "/subscriptions", label: "当前订阅", icon: CreditCardIcon },
      { to: "/api-keys", label: "API 密钥", icon: KeyRoundIcon },
    ],
  },
  {
    label: "购买",
    items: [
      { to: "/products", label: "产品", icon: PackageIcon },
      { to: "/orders", label: "我的订单", icon: ReceiptIcon },
    ],
  },
  {
    label: "记录",
    items: [
      { to: "/announcements", label: "公告", icon: MegaphoneIcon },
      { to: "/activity", label: "操作记录", icon: ScrollTextIcon },
    ],
  },
  { label: "设置", items: [{ to: "/account", label: "账号", icon: CircleUserRoundIcon }] },
];
const items = groups.flatMap((g) => g.items);

function Logo({ to, large }: { to: string; large?: boolean }) {
  return (
    <Link to={to} className="flex items-center gap-2.5 rounded-lg outline-none focus-visible:ring-3 focus-visible:ring-ring/50">
      <span
        aria-hidden
        className={cn(
          "grid place-items-center rounded-lg bg-primary font-bold tracking-tight text-primary-foreground",
          large ? "size-9 text-sm" : "size-8 text-[0.8rem]",
        )}
      >
        cl
      </span>
      <span className="text-left leading-tight">
        <span className="block text-sm font-semibold">claudam</span>
        <span className="block text-xs text-muted-foreground">工作环境</span>
      </span>
    </Link>
  );
}

export function AppLayout({
  email,
  contact,
  crumbs,
  onLogout,
  children,
}: {
  email: string;
  contact: string | null;
  crumbs: string[];
  onLogout: () => void;
  children: ReactNode;
}) {
  return (
    <div className="flex min-h-screen bg-canvas text-foreground">
      <title>{`${crumbs.at(-1)} · claudam`}</title>
      <aside className="sticky top-0 hidden h-screen w-60 shrink-0 flex-col border-r border-sidebar-border bg-sidebar text-sidebar-foreground md:flex">
        <div className="px-4 pt-4 pb-3">
          <Logo to="/environments" />
        </div>
        <nav aria-label="导航" className="flex-1 overflow-y-auto px-2 pb-2">
          {groups.map((g, i) => (
            <div key={i} className={cn(i > 0 && "mt-4")}>
              {g.label && <div className="px-2 pb-1 text-xs font-medium text-muted-foreground">{g.label}</div>}
              <ul className="flex flex-col gap-0.5">
                {g.items.map((item) => (
                  <li key={item.to}>
                    <NavLink
                      to={item.to}
                      className={({ isActive }) =>
                        cn(
                          "flex h-8 items-center gap-2.5 rounded-md px-2 text-sm outline-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring [&>svg]:size-4 [&>svg]:shrink-0",
                          isActive ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground" : "text-sidebar-foreground/80",
                        )
                      }
                    >
                      <item.icon />
                      {item.label}
                    </NavLink>
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </nav>
        <div className="flex items-center gap-2 border-t border-sidebar-border p-3 text-xs">
          <span className="min-w-0 truncate text-muted-foreground" title={email}>
            {email}
          </span>
          <Button variant="ghost" size="sm" className="ml-auto" onClick={onLogout}>
            <LogOutIcon />
            退出
          </Button>
        </div>
      </aside>

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-30 border-b bg-background/95 backdrop-blur">
          <div className="flex h-13 items-center gap-3 px-4 text-sm md:px-8">
            <div className="md:hidden">
              <Logo to="/environments" />
            </div>
            <div className="flex min-w-0 flex-1 items-center gap-1.5 max-md:hidden">
              {crumbs.map((c, i) => (
                <span key={i} className={cn("flex min-w-0 items-center gap-1.5", i < crumbs.length - 1 && "text-muted-foreground")}>
                  {i > 0 && <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground" />}
                  <span className={cn("truncate", i === crumbs.length - 1 && "font-medium", i > 0 && "font-mono")}>{c}</span>
                </span>
              ))}
            </div>
            {contact !== null && (
              <a href={`mailto:${contact}`} className={cn(buttonVariants({ variant: "ghost", size: "sm" }), "ml-auto text-muted-foreground")}>
                <MailIcon />
                联系我们
              </a>
            )}
            <Button variant="ghost" size="icon-sm" className={cn("md:hidden", contact === null && "ml-auto")} aria-label="退出" onClick={onLogout}>
              <LogOutIcon />
            </Button>
          </div>
          <nav aria-label="导航" className="grid grid-cols-3 gap-y-0.5 px-2 pb-1.5 min-[390px]:flex md:hidden">
            {items.map((item) => (
              <NavLink
                key={item.to}
                to={item.to}
                className={({ isActive }) =>
                  cn(
                    "flex h-8 flex-auto items-center justify-center rounded-md text-sm whitespace-nowrap outline-none focus-visible:ring-2 focus-visible:ring-ring",
                    isActive ? "bg-sidebar-accent font-medium" : "text-muted-foreground",
                  )
                }
              >
                {item.label}
              </NavLink>
            ))}
          </nav>
        </header>
        <main className="mx-auto w-full max-w-5xl flex-1 space-y-5 px-4 pt-5 pb-12 sm:space-y-6 md:px-8 md:pt-6">{children}</main>
      </div>
    </div>
  );
}

function FootLinks() {
  return (
    <nav aria-label="条款" className="flex gap-4">
      <Link to="/terms" className="hover:text-foreground">
        使用条款
      </Link>
      <Link to="/privacy" className="hover:text-foreground">
        隐私政策
      </Link>
    </nav>
  );
}

export function PublicLayout({ registrationOpen, children }: { registrationOpen: boolean; children: ReactNode }) {
  return (
    <div className="flex min-h-screen flex-col bg-canvas text-foreground">
      <title>claudam 工作环境</title>
      <header className="border-b bg-background">
        <div className="mx-auto flex h-15 w-full max-w-5xl items-center gap-2 px-4 md:px-8">
          <Logo to="/" />
          <div className="ml-auto flex items-center gap-2">
            <Link to="/login" className={buttonVariants({ variant: "ghost" })}>
              登录
            </Link>
            {registrationOpen && (
              <Link to="/register" className={buttonVariants()}>
                注册
              </Link>
            )}
          </div>
        </div>
      </header>
      <main className="mx-auto w-full max-w-5xl flex-1 px-4 md:px-8">{children}</main>
      <footer className="border-t text-xs text-muted-foreground">
        <div className="mx-auto flex w-full max-w-5xl flex-wrap items-center justify-between gap-x-6 gap-y-2 px-4 py-5 md:px-8">
          <span>claudam</span>
          <FootLinks />
        </div>
      </footer>
    </div>
  );
}

/** The card in the middle of the page, as the web admin's sign-in page. */
export function AuthPage({
  title,
  description,
  children,
  below,
  origin,
}: {
  title: string;
  description?: ReactNode;
  children: ReactNode;
  below?: ReactNode;
  origin: string;
}) {
  const host = origin.replace(/^https?:\/\//, "");
  return (
    <div className="flex min-h-screen flex-col items-center justify-center gap-6 bg-canvas px-4 py-10 text-foreground">
      <title>{`${title} · claudam`}</title>
      <Logo to="/" large />
      <Card render={<main />} className="w-full max-w-md max-sm:[--card-spacing:--spacing(5)]">
        <CardHeader>
          <CardTitle render={<h1 />} className="text-lg font-semibold">
            {title}
          </CardTitle>
          {description && <CardDescription className="wrap-anywhere">{description}</CardDescription>}
        </CardHeader>
        <CardContent className="gap-5">{children}</CardContent>
      </Card>
      {below && <div className="text-sm text-muted-foreground">{below}</div>}
      <div className="flex max-w-md flex-col items-center gap-3 text-center text-xs text-muted-foreground">
        <p>
          登录页只有一个地址：<span className="font-medium text-foreground">{host}</span>。前面多出一段的，比如 xxxx.{host}
          ，是别的用户开的服务，不要在那里输密码。
        </p>
        <FootLinks />
      </div>
    </div>
  );
}
