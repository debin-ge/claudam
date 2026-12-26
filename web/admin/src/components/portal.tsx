// Small parts the pages about the user portal share (11 §5 M14). Addresses
// and what users wrote are untrusted text, shown as text only (11 §4.1).
import { Link } from "react-router";
import type { EnvironmentRequest, PortalUser, PortalUserRef } from "../api/portal";
import { requestStates } from "../lib/portal";
import { cn } from "../lib/utils";
import { Dot } from "./status";
import { Badge } from "./ui/badge";

/** A user as a link to their page; the address breaks anywhere. */
export function UserLink({ user, className }: { user: PortalUserRef | null | undefined; className?: string }) {
  if (!user?.id) return <span className="text-muted-foreground">—</span>;
  return (
    <Link to={`/users/${encodeURIComponent(user.id)}`} className={cn("break-all underline-offset-2 hover:underline", className)}>
      {user.email || user.id}
    </Link>
  );
}

export function UserState({ user }: { user: PortalUser }) {
  return user.disabledAt ? (
    <Badge variant="neutral">
      <Dot tone="muted" className="size-1.5" />
      停用
    </Badge>
  ) : (
    <Badge variant="success">
      <Dot tone="good" className="size-1.5" />
      正常
    </Badge>
  );
}

const badge = { good: "success", progress: "progress", warn: "warning", bad: "danger", muted: "neutral" } as const;

export function RequestState({ state }: { state: EnvironmentRequest["state"] }) {
  const s = state && requestStates[state];
  if (!s) return <code className="font-mono text-xs">{state ?? "—"}</code>;
  return (
    <Badge variant={badge[s.tone]}>
      <Dot tone={s.tone} className="size-1.5" />
      {s.label}
    </Badge>
  );
}

/** Text a person wrote, with its line breaks. */
export function Written({ text, className }: { text: string | undefined; className?: string }) {
  if (!text) return <span className="text-muted-foreground">—</span>;
  return <p className={cn("break-words whitespace-pre-wrap [overflow-wrap:anywhere]", className)}>{text}</p>;
}

export function LoginMethods({ user }: { user: PortalUser }) {
  const has = [user.hasPassword && "密码", user.googleLinked && "Google"].filter(Boolean);
  return has.length > 0 ? <span>{has.join("、")}</span> : <span className="text-warning-text">没有：登不进来</span>;
}
