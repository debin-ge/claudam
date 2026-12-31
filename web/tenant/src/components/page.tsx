// The pieces of a page, the same as the web admin's (its status.tsx): the
// header, a card per section, label and value pairs, and a list of rows with
// a button each.
import type { ReactNode } from "react";
import type { Environment } from "../api/types";
import { stateLabel, type Tone } from "../lib/labels";
import { localTime, utcTitle } from "../lib/time";
import { cn } from "../lib/utils";
import { Badge } from "./ui/badge";
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";

export function PageHeader({ title, badge, description, actions }: { title: ReactNode; badge?: ReactNode; description?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-start gap-x-6 gap-y-3">
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
          {badge}
        </div>
        {description && <div className="text-sm text-muted-foreground">{description}</div>}
      </div>
      {actions && <div className="ml-auto flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  );
}

export function Section({
  title,
  description,
  actions,
  danger,
  children,
}: {
  title: string;
  description?: ReactNode;
  actions?: ReactNode;
  /** The red-edged card for what cannot be undone. */
  danger?: boolean;
  children?: ReactNode;
}) {
  return (
    <Card render={<section aria-label={title} />} className={cn("max-sm:[--card-spacing:--spacing(4)]", danger && "ring-danger-line")}>
      <CardHeader>
        <CardTitle render={<h2 />} className="text-[0.95rem] font-semibold">
          {title}
        </CardTitle>
        {description && <CardDescription>{description}</CardDescription>}
        {actions && <CardAction>{actions}</CardAction>}
      </CardHeader>
      {children && <CardContent className="gap-4">{children}</CardContent>}
    </Card>
  );
}

export function Fields({ rows }: { rows: (readonly [ReactNode, ReactNode])[] }) {
  return (
    <dl className="grid grid-cols-[max-content_1fr] items-baseline gap-x-6 gap-y-2.5 text-sm">
      {rows.map(([k, v], i) => (
        <div key={i} className="contents">
          <dt className="text-muted-foreground">{k}</dt>
          <dd className="min-w-0 wrap-anywhere">{v}</dd>
        </div>
      ))}
    </dl>
  );
}

/** A bordered list; each row says what it is and has its buttons at the end. */
export function Rows({ children, label }: { children: ReactNode; label?: string }) {
  return (
    <ul aria-label={label} className="divide-y rounded-lg border">
      {children}
    </ul>
  );
}

export function Row({ title, description, actions }: { title: ReactNode; description?: ReactNode; actions?: ReactNode }) {
  return (
    <li className="flex flex-col gap-3 px-4 py-3 sm:flex-row sm:items-center sm:gap-6">
      <div className="min-w-0 flex-1 space-y-0.5">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm font-medium wrap-anywhere">{title}</div>
        {description && <div className="text-sm text-muted-foreground wrap-anywhere">{description}</div>}
      </div>
      {actions && <div className="flex shrink-0 flex-wrap items-center gap-2">{actions}</div>}
    </li>
  );
}

const dots: Record<Tone, string> = {
  success: "bg-success",
  progress: "bg-progress",
  warning: "bg-warning",
  danger: "bg-destructive",
  neutral: "bg-neutral",
};

export function ToneBadge({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <Badge variant={tone}>
      <span aria-hidden className={cn("inline-block size-1.5 shrink-0 rounded-full", dots[tone])} />
      {children}
    </Badge>
  );
}

export function StateBadge({ env }: { env: Pick<Environment, "state" | "power"> }) {
  const { text, tone } = stateLabel(env);
  return <ToneBadge tone={tone}>{text}</ToneBadge>;
}

export function Time({ at }: { at: string }) {
  return (
    <time dateTime={at} title={utcTitle(at)} className="whitespace-nowrap tabular-nums">
      {localTime(at)}
    </time>
  );
}

export function Mono({ children, className }: { children: ReactNode; className?: string }) {
  return <code className={cn("rounded bg-muted px-1 py-0.5 font-mono text-[0.92em]", className)}>{children}</code>;
}

/** One step of instructions to follow in order; goes in an ol. */
export function NumberedStep({ n, title, children }: { n: number; title: string; children: ReactNode }) {
  return (
    <li className="flex gap-3">
      <span aria-hidden className="grid size-6 shrink-0 place-items-center rounded-full bg-primary text-xs font-medium text-primary-foreground tabular-nums">
        {n}
      </span>
      <div className="min-w-0 flex-1 space-y-2">
        <div className="pt-0.5 font-medium">{title}</div>
        {children}
      </div>
    </li>
  );
}
