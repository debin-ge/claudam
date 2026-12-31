// One environment on one page (12 §8): the header with its state and power,
// then the overview, connecting, Claude Code, the key and the ports. Power,
// changing ports and the reset are for later (08 §1.20): only with
// actions.manage.
import { useCallback, useState, type ReactNode } from "react";
import { CircleAlertIcon, ClockAlertIcon, CreditCardIcon, Loader2Icon, MegaphoneIcon, PowerIcon, PowerOffIcon } from "lucide-react";
import { Link } from "react-router";
import type { Announcement, Environment, SoftwareItem } from "../../api/types";
import { CopyButton } from "../../components/copy";
import { WriteToUs } from "../../components/contact";
import { ConfirmButton } from "../../components/dialogs";
import { PageHeader, Row, Rows, Section, StateBadge, Time } from "../../components/page";
import { Alert, AlertDescription, AlertTitle } from "../../components/ui/alert";
import { Button, buttonVariants } from "../../components/ui/button";
import { Card, CardContent } from "../../components/ui/card";
import { keyFileName } from "../../lib/connect";
import { sizeText } from "../../lib/labels";
import { useReauth } from "../../lib/reauth";
import type { EnvironmentActions } from "./actions";
import { ClaudeCard } from "./ClaudeCard";
import { ConnectCard } from "./ConnectCard";
import { DangerCard } from "./DangerCard";
import { KeyCard } from "./KeyCard";
import { KeyDialog, KeyFailed } from "./KeyDialog";
import { ServicesCard } from "./ServicesCard";

function Notice({ env, contact }: { env: Environment; contact: string | null }) {
  if (env.state === "Queued" || env.state === "Preparing")
    return (
      <Alert variant="progress">
        <Loader2Icon className="animate-spin motion-reduce:animate-none" />
        <AlertTitle>{env.state === "Queued" ? "在等空位" : "正在准备这台机器"}</AlertTitle>
        <AlertDescription>好了发邮件告诉你，这一页可以关掉。</AlertDescription>
      </Alert>
    );
  if (env.state === "Updating")
    return (
      <Alert variant="progress">
        <Loader2Icon className="animate-spin motion-reduce:animate-none" />
        <AlertTitle>正在改你的环境</AlertTitle>
        <AlertDescription>一般一两分钟，这段时间里可能会断一次。</AlertDescription>
      </Alert>
    );
  if (env.state === "Problem")
    return (
      <Alert variant="danger">
        <CircleAlertIcon />
        <AlertTitle>环境有问题，我们在处理</AlertTitle>
        <AlertDescription>修好之前可能用不了。你不用做什么。</AlertDescription>
      </Alert>
    );
  if (env.state === "Closing" && env.deleteAfter)
    return (
      <Alert variant="warning">
        <ClockAlertIcon />
        <AlertTitle>
          <Time at={env.deleteAfter} /> 会删除这个环境
        </AlertTitle>
        <AlertDescription>
          <p>
            磁盘上的东西一起删，找不回来。如果不该删，请在那之前
            <WriteToUs contact={contact} />。
          </p>
        </AlertDescription>
      </Alert>
    );
  if (env.state === "Ready" && env.power === "Stopped")
    return (
      <Alert>
        <PowerOffIcon />
        <AlertTitle>机器关着</AlertTitle>
        <AlertDescription>
          {env.canManage
            ? "开机之后才能连，服务也才有回应。"
            : `现在连不上，服务也没有回应。要开机，${contact === null ? "请联系管理员" : "点右上角「联系我们」"}。`}
          磁盘上的东西都在。
        </AlertDescription>
      </Alert>
    );
  return null;
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="min-w-0 space-y-1">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="flex min-h-8 items-center gap-1 text-sm font-medium wrap-anywhere">{children}</dd>
    </div>
  );
}

export function LatestAnnouncement({ item }: { item: Announcement }) {
  return (
    <Alert>
      <MegaphoneIcon />
      <AlertTitle>{item.title}</AlertTitle>
      <AlertDescription>
        <Link to="/announcements">看公告</Link>
      </AlertDescription>
    </Alert>
  );
}

export function EnvironmentPage({
  env,
  software,
  contact,
  actions,
}: {
  env: Environment;
  software: SoftwareItem[];
  contact: string | null;
  actions: EnvironmentActions;
}) {
  const reauth = useReauth();
  const [shown, setShown] = useState<Awaited<ReturnType<EnvironmentActions["readKey"]>> | null>(null);
  const [starting, setStarting] = useState(false);
  const closeKey = useCallback(() => setShown(null), []);
  const leaving = env.state === "Closing" || env.state === "Deleting";
  const manage = env.canManage && !leaving ? actions.manage : undefined;
  const delivered = env.access.login !== null;
  const settled = env.state === "Ready" || env.state === "Problem";

  async function showKey() {
    if (await reauth()) setShown(await actions.readKey());
  }

  return (
    <>
      <PageHeader
        title={<span className="font-mono">{env.id}</span>}
        badge={<StateBadge env={env} />}
        description={
          env.deliveredAt && (
            <>
              <Time at={env.deliveredAt} /> 开通
            </>
          )
        }
        actions={
          <>
            {!leaving && (
              <Link className={buttonVariants({ variant: "outline" })} to={`/subscriptions?env=${env.id}`}>
                <CreditCardIcon data-icon="inline-start" />
                查看当前订阅
              </Link>
            )}
            {manage &&
              (env.power === "Stopped" ? (
                <Button
                  type="button"
                  disabled={!settled || starting}
                  onClick={() => {
                    setStarting(true);
                    void manage.start().finally(() => setStarting(false));
                  }}
                >
                  <PowerIcon />
                  开机
                </Button>
              ) : (
                <ConfirmButton
                  label="关机"
                  icon={<PowerIcon />}
                  size="default"
                  disabled={!settled}
                  title={`关掉 ${env.id}？`}
                  confirmLabel="关机"
                  run={manage.stop}
                >
                  <p>连着的会话会断开，开着的服务没有回应。磁盘上的东西都在。关了以后不会自己开，要在这一页点「开机」。</p>
                </ConfirmButton>
              ))}
          </>
        }
      />
      <Notice env={env} contact={contact} />
      <Card render={<section aria-label="概览" />} size="sm">
        <CardContent className="sm:px-6">
          <dl className="grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-[auto_1fr_1fr] sm:gap-x-12">
            <Fact label="规格">{sizeText(env.resources)}</Fact>
            <Fact label="出口 IP">
              {env.egressIP === null ? (
                "还没有"
              ) : (
                <>
                  <span className="font-mono">{env.egressIP}</span>
                  <CopyButton iconOnly variant="ghost" text={env.egressIP} what="出口 IP" />
                </>
              )}
            </Fact>
            <Fact label="开通时装好的">{env.software.length > 0 ? env.software.join("、") : "没有"}</Fact>
          </dl>
        </CardContent>
      </Card>
      {!leaving && (
        <>
          <ConnectCard env={env} access={env.access} onShowKey={() => void showKey()} />
          {delivered && env.access.keySource !== null && <ClaudeCard />}
          {delivered && <KeyCard access={env.access} actions={actions} onShowKey={() => void showKey()} />}
        </>
      )}
      {!leaving && delivered && <ServicesCard env={env} save={manage?.putServices} />}
      {manage && <DangerCard env={env} software={software} reset={manage.reset} />}
      {shown !== null &&
        ("key" in shown ? (
          <KeyDialog fileName={keyFileName(env.id)} privateKey={shown.key} onClose={closeKey} />
        ) : (
          <KeyFailed error={shown.error} onClose={closeKey} />
        ))}
    </>
  );
}

/** Only with more than one environment (12 §8). */
export function EnvironmentsPage({ envs }: { envs: Environment[] }) {
  return (
    <>
      <PageHeader title="我的环境" description={`一共 ${envs.length} 个`} />
      <Section title="列表">
        <Rows label="环境">
          {envs.map((env) => (
            <Row
              key={env.id}
              title={
                <>
                  <Link to={`/environments/${env.id}`} className="font-mono underline-offset-4 hover:underline">
                    {env.id}
                  </Link>
                  {env.term?.state === "Suspended" ? "已暂停" : env.term?.state === "Restoring" ? "恢复中" : <StateBadge env={env} />}
                  {env.term?.expiresAt && (
                    <span className="text-muted-foreground">
                      <Time at={env.term.expiresAt} /> 到期
                    </span>
                  )}
                </>
              }
              description={
                <>
                  {sizeText(env.resources)} · 出口 IP {env.egressIP === null ? "还没有" : <span className="font-mono text-xs">{env.egressIP}</span>}
                </>
              }
              actions={
                <>
                  {env.term?.canRenew && (
                    <Link to={"/products?env=" + env.id} className={buttonVariants({ size: "sm" })}>
                      续费
                    </Link>
                  )}
                  <Link to={`/environments/${env.id}`} className={buttonVariants({ variant: "outline", size: "sm" })}>
                    打开
                  </Link>
                </>
              }
            />
          ))}
        </Rows>
      </Section>
    </>
  );
}
