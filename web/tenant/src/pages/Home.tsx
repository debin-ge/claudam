import type { ReactNode } from "react";
import { GlobeIcon, InfoIcon, ServerIcon, TerminalIcon, WaypointsIcon, type LucideIcon } from "lucide-react";
import { Link } from "react-router";
import type { Options } from "../api/types";
import { PublicLayout } from "../components/layout";
import { Fields, ToneBadge } from "../components/page";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { buttonVariants } from "../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";
import { Item, ItemContent, ItemDescription, ItemMedia, ItemTitle } from "../components/ui/item";
import { canRegister } from "../lib/options";
import { PilotNote } from "./SignIn";

const steps = ({ emailEnabled, googleEnabled }: Options): { title: string; text: string }[] => [
  { title: "注册账号", text: emailEnabled && googleEnabled ? "用邮箱，或者用 Google 账号。" : googleEnabled ? "用 Google 账号。" : "用你能收信的邮箱。" },
  { title: "购买环境", text: "选择使用时长。支付成功后自动开通，首次可用时开始计费。" },
  { title: "连上使用", text: "准备好了发邮件告诉你。照页面上的步骤用 SSH 连上，再登录你的 Claude 账号。" },
];

const gets: { icon: LucideIcon; title: string; text: string }[] = [
  { icon: ServerIcon, title: "单独一台 Linux 虚拟机", text: "2 核、4 GB 内存、40 GB 磁盘，你有 root 权限。" },
  { icon: GlobeIcon, title: "单独的出口 IP", text: "从这台机器往外访问，用的是只分给你的地址。" },
  { icon: TerminalIcon, title: "用官方的 Claude Code", text: "在机器里登录你自己的账号，登录信息只存在你的机器里。" },
  { icon: WaypointsIcon, title: "能从外面访问的服务", text: "要开端口就联系我们，每个有一个 https 网址，其余的都关着。" },
];

function Heading({ children }: { children: ReactNode }) {
  return <h2 className="text-lg font-semibold tracking-tight">{children}</h2>;
}

export function HomePage({ options, catalog }: { options: Options; catalog?: ReactNode }) {
  const open = canRegister(options);
  return (
    <PublicLayout registrationOpen={open}>
      <section className="grid items-center gap-10 py-12 md:grid-cols-[minmax(0,1fr)_22rem] md:py-20">
        <div className="space-y-5">
          <h1 className="text-2xl leading-tight font-semibold tracking-tight sm:text-4xl sm:leading-tight">
            <span className="inline-block">适合运行 Claude Code，</span>
            <span className="inline-block">使用独立的账号</span>
          </h1>
          <p className="max-w-xl leading-relaxed text-muted-foreground">
            claudam 给每个人单独开一套工作环境：一台 Linux 虚拟机，加一个只分给你的出口 IP。Claude 账号用你自己的，我们不提供。付款开通后用 SSH 连上，登录你的账号就能用。
          </p>
          {open ? (
            <div className="max-w-xl space-y-4">
              {options.pilotEnabled && <PilotNote />}
              <div className="flex flex-wrap gap-3">
                <Link to="/register" className={buttonVariants({ size: "lg" })}>
                  注册账号
                </Link>
                <Link to="/login" className={buttonVariants({ variant: "outline", size: "lg" })}>
                  登录
                </Link>
              </div>
            </div>
          ) : (
            <div className="max-w-xl space-y-4">
              <Alert>
                <InfoIcon />
                <AlertTitle>现在不接受新注册</AlertTitle>
                <AlertDescription>已经有账号的照常登录。</AlertDescription>
              </Alert>
              <Link to="/login" className={buttonVariants({ size: "lg" })}>
                登录
              </Link>
            </div>
          )}
        </div>
        <Card aria-label="环境的样子">
          <CardHeader>
            <CardTitle className="flex items-center justify-between gap-3">
              <span className="font-mono">aB3xQ9</span>
              <ToneBadge tone="success">可以用</ToneBadge>
            </CardTitle>
          </CardHeader>
          <CardContent className="gap-4">
            <Fields
              rows={[
                ["规格", "2 核 · 4 GB · 40 GB"],
                ["出口 IP", <span className="font-mono text-xs">1.2.3.161</span>],
                ["权限", "root"],
              ]}
            />
            <code className="rounded-lg border bg-muted/50 px-3 py-2.5 font-mono text-xs wrap-anywhere">ssh -o HostKeyAlias=claudam-ab3xq9 -p 20007 aB3xQ9@192.0.2.10</code>
          </CardContent>
        </Card>
      </section>

      {catalog}
      <section className="space-y-4 pb-12">
        <Heading>怎么开通</Heading>
        <ol className="grid gap-4 md:grid-cols-3">
          {steps(options).map((s, i) => (
            <li key={s.title}>
              <Card size="sm" className="h-full">
                <CardHeader>
                  <CardTitle className="flex items-center gap-2.5 font-semibold">
                    <span aria-hidden className="grid size-6 place-items-center rounded-full bg-primary text-xs font-medium text-primary-foreground tabular-nums">
                      {i + 1}
                    </span>
                    {s.title}
                  </CardTitle>
                  <CardDescription className="pt-1">{s.text}</CardDescription>
                </CardHeader>
              </Card>
            </li>
          ))}
        </ol>
      </section>

      <section className="space-y-4 pb-16">
        <Heading>你会得到什么</Heading>
        <div className="grid gap-4 sm:grid-cols-2">
          {gets.map((g) => (
            <Item key={g.title} variant="outline" className="items-start rounded-xl bg-card">
              <ItemMedia variant="icon" className="size-9 rounded-lg bg-muted">
                <g.icon />
              </ItemMedia>
              <ItemContent>
                <ItemTitle>{g.title}</ItemTitle>
                <ItemDescription>{g.text}</ItemDescription>
              </ItemContent>
            </Item>
          ))}
        </div>
        <p className="text-xs text-muted-foreground">Claude Code 是 Anthropic 的产品，不是我们做的。</p>
      </section>
    </PublicLayout>
  );
}
