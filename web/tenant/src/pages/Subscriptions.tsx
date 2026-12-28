import { CircleAlertIcon, CirclePauseIcon, CreditCardIcon, HourglassIcon, RefreshCwIcon } from "lucide-react";
import type { CurrentSubscriptions } from "../api/queries";
import type { QuotaWindow, Subscription } from "../api/types";
import { WriteToUs } from "../components/contact";
import { Time, ToneBadge } from "../components/page";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";
import { Separator } from "../components/ui/separator";
import { cn } from "../lib/utils";
import { LogInOnMachine } from "./ForEnvironment";
import { Say } from "./Notices";

const percentage = new Intl.NumberFormat("zh-CN", { style: "percent", maximumFractionDigits: 1 });

function Quota({ label, quota }: { label: string; quota: QuotaWindow | null }) {
  const used = quota?.utilization ?? null;
  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-baseline justify-between gap-2">
        <span className="font-medium">{label}</span>
        <span className="tabular-nums">{used === null ? "暂无数据" : `已用 ${percentage.format(used)}`}</span>
      </div>
      {used !== null && (
        <progress
          aria-label={`${label}已用比例`}
          value={used}
          max={1}
          className={cn(
            "h-2 w-full appearance-none overflow-hidden rounded-full border-0 bg-muted [&::-webkit-progress-bar]:bg-muted [&::-webkit-progress-value]:rounded-full",
            used >= 1 ? "[&::-moz-progress-bar]:bg-warning [&::-webkit-progress-value]:bg-warning" : "[&::-moz-progress-bar]:bg-primary [&::-webkit-progress-value]:bg-primary",
          )}
        />
      )}
      {quota?.resetsAt && (
        <div className="text-xs text-muted-foreground">
          <Time at={quota.resetsAt} /> 重置
        </div>
      )}
    </div>
  );
}

function SubscriptionCard({ item, several }: { item: Subscription; several: boolean }) {
  return (
    <Card render={<article aria-label={item.name} />} className="max-sm:[--card-spacing:--spacing(4)]">
      <CardHeader>
        <CardTitle render={<h2 />} className="flex flex-wrap items-center gap-2 wrap-anywhere">
          {item.name}
          {several && item.current && <Badge variant="secondary">当前在用</Badge>}
        </CardTitle>
        <CardDescription className="wrap-anywhere">
          {item.plan ?? "套餐未知"} · {item.account ?? "邮箱未知"}
        </CardDescription>
        <CardAction>
          <ToneBadge tone={item.connected ? "success" : "warning"}>{item.connected ? "登录着" : "没登录"}</ToneBadge>
        </CardAction>
      </CardHeader>
      <CardContent className="gap-5">
        <Separator />
        {item.connected ? (
          <>
            <Quota label="5 小时额度" quota={item.fiveHour} />
            <Quota label="7 天额度" quota={item.sevenDay} />
          </>
        ) : (
          <p className="text-muted-foreground">AI服务里没有它的有效登录。在机器的终端里重新登录以后，这里才有额度。</p>
        )}
      </CardContent>
    </Card>
  );
}

/** Nothing of before is kept when it cannot be read: old numbers mislead (12 §8.1). */
export function SubscriptionsPage({ current: { entrance, subscriptions }, contact, refreshing, onRefresh }: { current: CurrentSubscriptions; contact: string | null; refreshing: boolean; onRefresh: () => void }) {
  if (entrance === "NotSet")
    return (
      <Say
        icon={CreditCardIcon}
        title="还没开AI服务的入口"
        text={
          <>
            入口开了以后，这里显示AI服务登录了哪些订阅。要开，<WriteToUs contact={contact} />。
          </>
        }
      />
    );
  if (entrance === "Closed")
    return (
      <Say
        icon={CirclePauseIcon}
        title="入口暂时停着"
        text={
          <>
            现在读不到订阅。有疑问<WriteToUs contact={contact} />。
          </>
        }
      />
    );
  const items = subscriptions?.items ?? [];
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 text-sm text-muted-foreground">
        <span>
          {subscriptions !== null && (
            <>
              <Time at={subscriptions.observedAt} /> 的数字，每分钟自己更新
            </>
          )}
        </span>
        <Button type="button" size="sm" variant="outline" disabled={refreshing} onClick={onRefresh}>
          <RefreshCwIcon data-icon="inline-start" className={cn(refreshing && "animate-spin motion-reduce:animate-none")} />
          {subscriptions === null ? "重试" : "刷新"}
        </Button>
      </div>
      {subscriptions === null ? (
        entrance === "Preparing" ? (
          <Alert variant="progress">
            <HourglassIcon />
            <AlertTitle>入口正在打开</AlertTitle>
            <AlertDescription>要一两分钟，好了会自己显示。</AlertDescription>
          </Alert>
        ) : (
          <Alert variant="warning">
            <CircleAlertIcon />
            <AlertTitle>读不到这个环境里的AI服务</AlertTitle>
            <AlertDescription>
              <p>
                你的订阅不受影响。机器要开着；刚开机的，等一分钟再点「重试」。还是读不到，<WriteToUs contact={contact} />。
              </p>
            </AlertDescription>
          </Alert>
        )
      ) : items.length === 0 ? (
        <Say icon={CreditCardIcon} title="没有 Claude 订阅" text="AI服务里还没有登录 Claude 订阅。用接口密钥的不显示在这里。">
          <div className="w-full text-left text-sm">
            <LogInOnMachine />
          </div>
        </Say>
      ) : (
        items.map((item) => <SubscriptionCard key={item.id} item={item} several={items.length > 1} />)
      )}
      {items.length > 0 && <p className="text-xs text-muted-foreground">数字来自你机器里的AI服务。额度重置的时间不是订阅到期的日子。</p>}
    </>
  );
}
