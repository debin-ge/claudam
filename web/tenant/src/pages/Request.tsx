// Before there is an environment: the request, and how far it is (12 §6).
import { useId, useState, type ReactNode } from "react";
import { CheckIcon, CircleAlertIcon, HourglassIcon, Loader2Icon } from "lucide-react";
import { Link } from "react-router";
import type { EnvironmentRequest, SoftwareItem } from "../api/types";
import { BoxError, ConfirmButton, type Result } from "../components/dialogs";
import { SoftwareChecks } from "../components/form";
import { Fields, PageHeader, Section, Time, ToneBadge } from "../components/page";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Button, buttonVariants } from "../components/ui/button";
import { Field, FieldLabel } from "../components/ui/field";
import { Textarea } from "../components/ui/textarea";
import { Spinner } from "../components/ui/spinner";
import { installOrder } from "../lib/software";
import { useSubmit } from "../lib/submit";
import { cn } from "../lib/utils";

const MAX_PURPOSE = 500;

export function ApplyPage({ email, software, onSubmit }: { email: string; software: SoftwareItem[]; onSubmit: (purpose: string, software: string[]) => Promise<Result> }) {
  const id = useId();
  const [purpose, setPurpose] = useState("");
  const [chosen, setChosen] = useState<string[]>([]);
  const { busy, error, run } = useSubmit();
  const length = [...purpose].length;
  return (
    <>
      <PageHeader title="申请环境" description={`写一下打算用来做什么。每份申请都由人来看，有结果了发邮件到 ${email}。`} />
      <div className="grid items-start gap-5 sm:gap-6 lg:grid-cols-[minmax(0,1fr)_18rem]">
        <Section title="你的申请">
          <form
            className="space-y-5"
            onSubmit={(e) => {
              e.preventDefault();
              void run(() => onSubmit(purpose.trim(), installOrder(software, chosen)));
            }}
          >
            <Field className="gap-1.5">
              <FieldLabel htmlFor={id}>用来做什么</FieldLabel>
              <Textarea id={id} rows={5} value={purpose} onChange={(e) => setPurpose(e.target.value)} placeholder="比如：给一个小网站做构建和测试" />
              <div className={cn("text-right text-xs tabular-nums", length > MAX_PURPOSE ? "text-danger-text" : "text-muted-foreground")}>
                {length} / {MAX_PURPOSE}
              </div>
            </Field>
            {software.length > 0 && (
              <div className="space-y-1.5">
                <div className="text-sm font-medium">先装好这些</div>
                <SoftwareChecks items={software} chosen={chosen} onChange={setChosen} />
                <p className="text-xs text-muted-foreground">不选也行，以后可以自己装。</p>
              </div>
            )}
            {error && <BoxError>{error}</BoxError>}
            <Button type="submit" disabled={busy || purpose.trim() === "" || length > MAX_PURPOSE}>
              {busy && <Spinner aria-hidden />}
              提交申请
            </Button>
          </form>
        </Section>
        <Section title="批准后你会有">
          <Fields
            rows={[
              ["处理器", "2 核"],
              ["内存", "4 GB"],
              ["磁盘", "40 GB"],
              ["出口 IP", "单独一个"],
              ["权限", "root"],
            ]}
          />
        </Section>
      </div>
    </>
  );
}

type Stage = "Pending" | "Queued" | "Preparing";
type StepState = "done" | "now" | "todo";

function Step({ state, title, children, last }: { state: StepState; title: string; children?: ReactNode; last?: boolean }) {
  const Icon = state === "done" ? CheckIcon : state === "now" ? Loader2Icon : HourglassIcon;
  return (
    <li className="flex gap-3" aria-current={state === "now" ? "step" : undefined}>
      <div className="flex flex-col items-center">
        <span
          aria-hidden
          className={cn(
            "grid size-6 shrink-0 place-items-center rounded-full border",
            state === "done" && "border-success-line bg-success-soft text-success",
            state === "now" && "border-progress-line bg-progress-soft text-progress",
            state === "todo" && "border-dashed border-ring bg-background text-neutral",
          )}
        >
          <Icon className={cn("size-3.5", state === "now" && "animate-spin motion-reduce:animate-none")} strokeWidth={2.5} />
        </span>
        {!last && <span aria-hidden className="my-1 w-px flex-1 bg-border" />}
      </div>
      <div className={cn("min-w-0 pt-0.5 text-sm", !last && "pb-5")}>
        <div className={cn("font-medium", state === "todo" && "text-muted-foreground")}>{title}</div>
        {children && <div className="text-muted-foreground">{children}</div>}
      </div>
    </li>
  );
}

const headings: Record<Stage, { title: string; badge: string; text: string }> = {
  Pending: { title: "申请已经收到", badge: "等批准", text: "有结果了发邮件告诉你，这一页可以关掉。" },
  Queued: { title: "已经批准，在等空位", badge: "等空位", text: "现在机器都占满了。有空位会自动开始，不用你做什么。" },
  Preparing: { title: "正在准备你的环境", badge: "准备中", text: "好了发邮件告诉你，这一页可以关掉。" },
};

export function ProgressPage({ request, stage, email, onWithdraw }: { request: EnvironmentRequest; stage: Stage; email: string; onWithdraw: () => Promise<Result> }) {
  const h = headings[stage];
  const approved = stage !== "Pending";
  return (
    <>
      <PageHeader
        title={h.title}
        badge={<ToneBadge tone="progress">{h.badge}</ToneBadge>}
        description={h.text}
        actions={
          !approved && (
            <ConfirmButton label="撤回申请" title="撤回这份申请？" confirmLabel="撤回" run={onWithdraw}>
              <p>撤回之后可以改一改再提交。</p>
            </ConfirmButton>
          )
        }
      />
      <div className="grid items-start gap-5 sm:gap-6 lg:grid-cols-2">
        <Section title="进度">
          <ol>
            <Step state="done" title="提交申请">
              <Time at={request.createdAt} />
            </Step>
            <Step state={approved ? "done" : "now"} title={approved ? "批准" : "等批准"}>
              {request.decidedAt ? <Time at={request.decidedAt} /> : "每份申请都由人来看"}
            </Step>
            <Step state={approved ? "now" : "todo"} title={stage === "Queued" ? "等空位" : "准备机器"}>
              {stage === "Preparing" && (request.software.length > 0 ? `建虚拟机，再装 ${request.software.join("、")}` : "建虚拟机")}
            </Step>
            <Step state="todo" title="可以用了" last>
              发邮件到 {email}
            </Step>
          </ol>
        </Section>
        <Section title="你的申请">
          <Fields
            rows={[
              ["用途", <span className="whitespace-pre-wrap">{request.purpose}</span>],
              ["先装好", request.software.length > 0 ? request.software.join("、") : "没有选"],
            ]}
          />
        </Section>
      </div>
    </>
  );
}

export function RejectedPage({ request }: { request: EnvironmentRequest }) {
  return (
    <>
      <PageHeader
        title="这次没有批准"
        badge={<ToneBadge tone="neutral">没有批准</ToneBadge>}
        description={request.decidedAt && <Time at={request.decidedAt} />}
        actions={
          <Link to="/environments/apply" className={buttonVariants()}>
            再申请一次
          </Link>
        }
      />
      {request.reason && (
        <Alert>
          <CircleAlertIcon />
          <AlertTitle>给你的说明</AlertTitle>
          <AlertDescription className="whitespace-pre-wrap text-foreground">{request.reason}</AlertDescription>
        </Alert>
      )}
      <Section title="你的申请">
        <Fields
          rows={[
            ["提交于", <Time at={request.createdAt} />],
            ["用途", <span className="whitespace-pre-wrap">{request.purpose}</span>],
            ["先装好", request.software.length > 0 ? request.software.join("、") : "没有选"],
          ]}
        />
      </Section>
    </>
  );
}
