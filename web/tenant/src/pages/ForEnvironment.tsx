// What the two pages about a Meridian share (12 §8.1): which environment they
// are about, and how to log in on the machine. The pages say AI服务 and never
// Meridian (08 rule 1.29).
import { HourglassIcon, SearchXIcon, SquareTerminalIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";
import type { Environment } from "../api/types";
import { Command } from "../components/copy";
import { PageHeader } from "../components/page";
import { Button, buttonVariants } from "../components/ui/button";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "../components/ui/select";
import { Say } from "./Notices";

const texts = {
  subscriptions: { title: "当前订阅", description: "这个环境的AI服务登录了哪些 Claude 订阅，各用了多少。" },
  apiKeys: { title: "API 密钥", description: "用来调你自己环境里的AI服务。和登录机器的密钥、Claude 的登录凭据都不是一回事。" },
};

/**
 * The page about one environment, the one in the address. An ID that is not
 * the user's is said to be so; another one is never shown in its place.
 */
export function ForEnvironment({
  page,
  environments,
  pending,
  requested,
  onSelect,
  children,
}: {
  page: keyof typeof texts;
  environments: Pick<Environment, "id" | "deliveredAt" | "term">[];
  /** A request waits for approval. */
  pending: boolean;
  requested: string | null;
  onSelect: (id: string) => void;
  children: (env: string) => ReactNode;
}) {
  const ids = environments.map((e) => e.id);
  const env = environments.find((e) => e.id === requested);
  return (
    <>
      <PageHeader
        {...texts[page]}
        actions={
          env &&
          ids.length > 1 && (
            <Select items={ids.map((id) => ({ value: id, label: id }))} value={env.id} onValueChange={(id) => id && onSelect(id)}>
              <SelectTrigger aria-label="选择环境" className="font-mono">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {ids.map((id) => (
                    <SelectItem key={id} value={id} className="font-mono">
                      {id}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          )
        }
      />
      {env?.term && !["Active", "PendingDelivery"].includes(env.term.state) ? (
        <Say icon={HourglassIcon} title="环境已暂停" text="请在环境详情中查看期限和续费状态。">
          <Link to={"/environments/" + env.id} className={buttonVariants()}>
            查看环境
          </Link>
        </Say>
      ) : env !== undefined && env.deliveredAt !== null ? (
        <>
          <Link to={`/environments/${env.id}`} className="flex w-fit items-center gap-2 text-sm text-muted-foreground underline-offset-4 hover:underline">
            <SquareTerminalIcon className="size-4" />
            <span>
              环境 <span className="font-mono text-foreground">{env.id}</span>
            </span>
          </Link>
          {children(env.id)}
        </>
      ) : env !== undefined ? (
        <Say icon={HourglassIcon} title="还没准备好" text={`环境 ${env.id} 开通以后才能用这一页。`}>
          <Link to={`/environments/${env.id}`} className={buttonVariants({ variant: "outline" })}>
            看进度
          </Link>
        </Say>
      ) : ids.length > 0 ? (
        <Say icon={SearchXIcon} title="打不开这个环境" text="它不在你名下，或者已经删掉了。换一个看：">
          <div className="flex flex-wrap justify-center gap-2">
            {ids.map((id) => (
              <Button key={id} type="button" variant="outline" className="font-mono" onClick={() => onSelect(id)}>
                {id}
              </Button>
            ))}
          </div>
        </Say>
      ) : pending ? (
        <Say icon={HourglassIcon} title="还没有环境" text="你的订单正在处理。环境开通以后才能用这一页。">
          <Link to="/environments" className={buttonVariants({ variant: "outline" })}>
            看进度
          </Link>
        </Say>
      ) : (
        <Say icon={SquareTerminalIcon} title="还没有环境" text="环境开通以后才能用这一页。">
          <Link to="/products" className={buttonVariants({ variant: "outline" })}>
            选购环境
          </Link>
        </Say>
      )}
    </>
  );
}

/** The one thing the user has to do: it runs since the machine was delivered, without an account (08 rule 5.25). */
export function LogInOnMachine() {
  return (
    <div className="space-y-2">
      <p>在机器的终端里运行下面这条，登录你自己的 Claude 账号。约一分钟后生效，不用重启什么：</p>
      <Command text="claude auth login" what="登录 Claude 账号的命令" />
    </div>
  );
}
