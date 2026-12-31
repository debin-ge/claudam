// The frame of every page (11 §5, M9-10): a sidebar with the thirteen items
// in five groups (2026-12-20: the audit log and the backup records left the
// system page for 记录, and the system page is a group of its own; M14: 用户端,
// with how many requests wait) and the session at its foot; a bar on top with
// where you are and the status (StatusBar); then the page.
import { useQueryClient } from "@tanstack/react-query";
import {
  ArchiveIcon,
  BellIcon,
  ChevronRightIcon,
  GlobeIcon,
  ShoppingBagIcon,
  InboxIcon,
  LayersIcon,
  LayoutDashboardIcon,
  LogOutIcon,
  MegaphoneIcon,
  PackageIcon,
  ScrollTextIcon,
  ServerIcon,
  SettingsIcon,
  UserRoundIcon,
  UsersIcon,
  type LucideIcon,
} from "lucide-react";
import { Link, NavLink, Outlet, useLocation, useNavigate } from "react-router";
import { useStatusBrief, useWhoAmI } from "../api/queries";
import { logout } from "../api/session";
import type { StatusBrief } from "../api/types";
import { useDevSessionExpired, type DevSetup } from "../lib/dev";
import { cn } from "../lib/utils";
import { StatusBar } from "./StatusBar";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";

interface NavItem {
  to: string;
  label: string;
  icon: LucideIcon;
  /** What the page is for, under the label on hover. */
  hint: string;
  /** How many things wait there, from the brief status; nothing for none. */
  waiting?: (brief: StatusBrief | undefined) => number;
}

const groups: { label: string | null; items: NavItem[] }[] = [
  { label: null, items: [{ to: "/", label: "总览", icon: LayoutDashboardIcon, hint: "一屏看全局：要关注的组、宿主机、备份" }] },
  {
    label: "资源",
    items: [
      { to: "/tenants", label: "组", icon: UsersIcon, hint: "每个租户一组：网关 VM 加工作 VM" },
      { to: "/hosts", label: "宿主机", icon: ServerIcon, hint: "PVE 宿主机和它上面的 agent、防火墙、接入点" },
      { to: "/proxies", label: "代理池", icon: GlobeIcon, hint: "分给各组的出口代理" },
      { to: "/templates", label: "模板", icon: LayersIcon, hint: "建 VM 用的模板" },
      { to: "/software", label: "安装项", icon: PackageIcon, hint: "开通时在工作 VM 里装的软件" },
    ],
  },
  {
    label: "用户端",
    items: [
      { to: "/users", label: "用户", icon: UserRoundIcon, hint: "用户端的账号和他们名下的组" },
      { to: "/products", label: "产品", icon: ShoppingBagIcon, hint: "配置产品、价格、收款和到期处理" },
      {
        to: "/orders",
        label: "订单",
        icon: InboxIcon,
        hint: "查询订单、核对收款和交付",
        waiting: (brief) => brief?.portal?.issues ?? 0,
      },
      { to: "/announcements", label: "公告", icon: MegaphoneIcon, hint: "用户端首页的公告，可以同时发邮件" },
    ],
  },
  {
    label: "记录",
    items: [
      { to: "/events", label: "事件", icon: BellIcon, hint: "发生过什么，按级别和对象筛" },
      { to: "/audit", label: "审计日志", icon: ScrollTextIcon, hint: "谁在什么时候改了什么" },
      { to: "/backups", label: "备份记录", icon: ArchiveIcon, hint: "每一份备份和它的上传结果" },
    ],
  },
  {
    label: "设置",
    items: [{ to: "/system", label: "系统", icon: SettingsIcon, hint: "控制面自己：备份和上传、登录、会话、SSH 公钥、用户端的邮件和登录" }],
  },
];

/** The thirteen items of 11 §5, in order. */
export const navItems = groups.flatMap((g) => g.items.map(({ to, label }) => ({ to, label })));

/** Where the page is: the nav item, and the object of a detail page. */
function Crumbs() {
  const { pathname } = useLocation();
  const parts = pathname.split("/").filter(Boolean);
  const item = parts.length === 0 ? navItems[0] : navItems.find((i) => i.to === `/${parts[0]}`);
  if (!item) return <span className="text-muted-foreground">找不到这一页</span>;
  const rest = parts.slice(1).map((p) => {
    try {
      return decodeURIComponent(p);
    } catch {
      return p;
    }
  });
  if (rest.length === 0) return <span className="font-medium">{item.label}</span>;
  return (
    <nav aria-label="位置" className="flex min-w-0 items-center gap-1.5 text-muted-foreground">
      <Link to={item.to} className="hover:text-foreground">
        {item.label}
      </Link>
      {rest.map((p, i) => (
        <span key={i} className="flex min-w-0 items-center gap-1.5">
          <ChevronRightIcon className="size-3.5 shrink-0" />
          {i === rest.length - 1 ? (
            <span className="truncate font-mono font-medium text-foreground">{p === "access-point" ? "接入点" : p}</span>
          ) : (
            <Link to={`/${parts.slice(0, i + 2).join("/")}`} className="truncate font-mono hover:text-foreground">
              {p}
            </Link>
          )}
        </span>
      ))}
    </nav>
  );
}

export function Layout({ dev }: { dev: DevSetup | null }) {
  const brief = useStatusBrief();
  const who = useWhoAmI();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const devExpired = useDevSessionExpired();
  const scope = who.data?.session?.scope;

  async function onLogout() {
    try {
      await logout();
    } catch {
      // The cookie is gone anyway (src/api/session.ts).
    }
    queryClient.clear();
    navigate("/login", { replace: true });
  }

  return (
    <div className="flex min-h-screen flex-col bg-canvas text-foreground">
      {dev !== null && <dev.Banner mode={dev.mode} expired={devExpired} />}
      <div className="flex min-h-0 flex-1">
        <aside className="sticky top-0 flex h-screen w-60 shrink-0 flex-col border-r border-sidebar-border bg-sidebar text-sidebar-foreground">
          <div className="flex items-center gap-2.5 px-4 pt-4 pb-3">
            <span
              aria-hidden
              className="grid size-8 place-items-center rounded-lg bg-sidebar-primary text-[0.8rem] font-bold tracking-tight text-sidebar-primary-foreground"
            >
              cl
            </span>
            <div className="leading-tight">
              <div className="text-sm font-semibold">claudam</div>
              <div className="text-xs text-muted-foreground">管理界面</div>
            </div>
          </div>
          <nav aria-label="导航" className="flex-1 overflow-y-auto px-2 pb-2">
            {groups.map((g, gi) => (
              <div key={gi} className={cn(gi > 0 && "mt-4")}>
                {g.label && <div className="px-2 pb-1 text-xs font-medium text-muted-foreground">{g.label}</div>}
                <ul className="flex flex-col gap-0.5">
                  {g.items.map((item) => {
                    const waiting = item.waiting?.(brief.data) ?? 0;
                    return (
                      <li key={item.to}>
                        <NavLink
                          to={item.to}
                          end={item.to === "/"}
                          title={item.hint}
                          className={({ isActive }) =>
                            cn(
                              "flex h-8 items-center gap-2.5 rounded-md px-2 text-sm outline-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring [&>svg]:size-4 [&>svg]:shrink-0",
                              isActive ? "bg-sidebar-accent font-medium text-sidebar-accent-foreground" : "text-sidebar-foreground/80",
                            )
                          }
                        >
                          <item.icon />
                          {item.label}
                          {waiting > 0 && (
                            <Badge variant="warning" className="ml-auto tabular-nums" data-testid="nav-waiting">
                              {waiting}
                              <span className="sr-only"> 个待办</span>
                            </Badge>
                          )}
                        </NavLink>
                      </li>
                    );
                  })}
                </ul>
              </div>
            ))}
          </nav>
          <div className="border-t border-sidebar-border p-3 text-xs">
            {/* The dev server's session is ended by make web-dev, not the page. */}
            {dev === null ? (
              <div className="flex items-center gap-2">
                <span className="text-muted-foreground">会话{scope === "read" ? "：只能看" : scope === "operate" ? "：能操作" : ""}</span>
                <Button variant="ghost" size="sm" className="ml-auto" onClick={onLogout}>
                  <LogOutIcon />
                  退出
                </Button>
              </div>
            ) : (
              <span className="text-muted-foreground">开发环境</span>
            )}
          </div>
        </aside>
        <div className="flex min-w-0 flex-1 flex-col">
          <StatusBar brief={brief.data} failed={brief.isError} uiVersion={dev === null ? __CC_VERSION__ : null}>
            <Crumbs />
          </StatusBar>
          <main className="mx-auto w-full max-w-[1400px] flex-1 space-y-6 px-8 pt-6 pb-12">
            <Outlet />
          </main>
        </div>
      </div>
    </div>
  );
}
