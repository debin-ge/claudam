// What the two pages about a Meridian share (12 §8.1): which environment they
// are about, and how the Meridian in it has to run.
import { HourglassIcon, SearchXIcon, SquareTerminalIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";
import type { Environment } from "../api/types";
import { Mono, PageHeader } from "../components/page";
import { Button, buttonVariants } from "../components/ui/button";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "../components/ui/select";
import { Say } from "./Notices";

const texts = {
  subscriptions: { title: "当前订阅", description: "这个环境的 Meridian 登录了哪些 Claude 订阅，各用了多少。" },
  apiKeys: { title: "API 密钥", description: "用来调你自己环境里的 Meridian。和登录机器的密钥、Claude 的登录凭据都不是一回事。" },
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
  environments: Pick<Environment, "id" | "deliveredAt">[];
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
      {env !== undefined && env.deliveredAt !== null ? (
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
        <Say icon={HourglassIcon} title="还没有环境" text="你的申请在等批准。环境开通以后才能用这一页。">
          <Link to="/environments" className={buttonVariants({ variant: "outline" })}>
            看进度
          </Link>
        </Say>
      ) : (
        <Say icon={SquareTerminalIcon} title="还没有环境" text="环境开通以后才能用这一页。">
          <Link to="/environments/apply" className={buttonVariants({ variant: "outline" })}>
            申请环境
          </Link>
        </Say>
      )}
    </>
  );
}

/** What else the platform needs of the Meridian; it cannot look for itself (13 §7). */
export function HowToRun() {
  return (
    <ul className="list-disc space-y-1 pl-5">
      <li>Meridian 要一直跑着。</li>
      <li>
        要听 <Mono>0.0.0.0</Mono>：启动之前设 <Mono>MERIDIAN_HOST=0.0.0.0</Mono>。只听 <Mono>127.0.0.1</Mono> 时我们连不上。
      </li>
      <li>
        不要设 <Mono>MERIDIAN_API_KEY</Mono>。设了，它会把请求都拒掉。
      </li>
    </ul>
  );
}
