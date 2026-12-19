// Events newest first by event time (11 §5 "事件"), filtered by level,
// host, resource, code, time and whether marked seen; the filter is in the
// URL. Rows are marked seen one by one or all shown at once (first tier).
import { useState } from "react";
import { useSearchParams } from "react-router";
import { FilterIcon } from "lucide-react";
import { useHosts, useMeta } from "../api/queries";
import { EventTable, Level } from "../components/EventTable";
import { ChooseField, TextField } from "../components/form";
import { PageHeader, Section } from "../components/status";
import { Button } from "../components/ui/button";
import { eventLabel } from "../lib/labels";

const keys = ["level", "host", "resource", "code", "since", "acknowledged"] as const;

/** datetime-local (the browser's zone) to RFC 3339 UTC; "" when empty or invalid. */
export function sinceParam(local: string): string {
  if (local === "") return "";
  const t = new Date(local);
  return Number.isNaN(t.getTime()) ? "" : t.toISOString().replace(".000Z", "Z");
}

/** RFC 3339 to the datetime-local value in the browser's zone; "" when invalid. */
export function localInput(at: string): string {
  const t = new Date(at);
  if (at === "" || Number.isNaN(t.getTime())) return "";
  const p = (n: number) => String(n).padStart(2, "0");
  return `${t.getFullYear()}-${p(t.getMonth() + 1)}-${p(t.getDate())}T${p(t.getHours())}:${p(t.getMinutes())}`;
}

/**
 * The two text fields, applied on submit rather than on every key. They
 * start from the URL and start over whenever the URL's resource or time
 * changes (the parent keys them by it), so they never show a filter that
 * is no longer applied.
 */
function TextFilters({ resource: from, since: fromSince, apply }: { resource: string; since: string; apply: (resource: string, since: string) => void }) {
  const [resource, setResource] = useState(from);
  const [since, setSince] = useState(localInput(fromSince));
  return (
    <>
      <TextField
        label="资源（名字，完全一致）"
        value={resource}
        onValueChange={setResource}
        placeholder="组编号、宿主机名"
        mono
        fieldClassName="w-48"
        className="h-8"
      />
      <TextField label="从这个时间起" type="datetime-local" value={since} onValueChange={setSince} fieldClassName="w-56" className="h-8" />
      <Button type="submit" variant="outline" size="sm" onClick={() => apply(resource.trim(), sinceParam(since))}>
        <FilterIcon />
        筛选
      </Button>
    </>
  );
}

const levels = [
  { value: "", label: "全部" },
  { value: "Critical", label: <Level code="Critical" withCode /> },
  { value: "Warning", label: <Level code="Warning" withCode /> },
  { value: "Info", label: <Level code="Info" withCode /> },
];

const seenChoices = [
  { value: "", label: "全部" },
  { value: "false", label: "没标已看的" },
  { value: "true", label: "标过已看的" },
];

export function EventsPage() {
  const [params, setParams] = useSearchParams();
  const meta = useMeta();
  const hosts = useHosts();
  const filter = Object.fromEntries(keys.map((k) => [k, params.get(k) ?? ""]).filter(([, v]) => v !== ""));
  const resource = params.get("resource") ?? "";
  const since = params.get("since") ?? "";
  const code = params.get("code") ?? "";
  const host = params.get("host") ?? "";

  const set = (changes: Record<string, string>) => {
    const next = new URLSearchParams(params);
    for (const [k, v] of Object.entries(changes)) {
      if (v === "") next.delete(k);
      else next.set(k, v);
    }
    setParams(next, { replace: true });
  };
  const codes = Object.keys(meta.data?.events ?? {}).sort();
  const codeChoices = [
    { value: "", label: "全部" },
    ...[...codes, ...(code && !codes.includes(code) ? [code] : [])].map((c) => ({
      value: c,
      label: eventLabel(c) ? (
        <>
          {eventLabel(c)} <code className="font-mono text-xs text-muted-foreground">{c}</code>
        </>
      ) : (
        <code className="font-mono">{c}</code>
      ),
    })),
  ];
  const hostNames = (hosts.data?.hosts ?? []).map((h) => h.name ?? "");
  const hostChoices = [
    { value: "", label: "全部" },
    ...[...hostNames, ...(host && !hostNames.includes(host) ? [host] : [])].map((h) => ({ value: h, label: h })),
  ];

  return (
    <>
      <PageHeader title="事件" description="控制面和各台宿主机上发生过的事，按发生时间从新到旧；筛选条件跟着地址走，可以收藏或发给别人。严重事件看过之后标为已看。" />
      <Section title="事件列表" description="没标已看的严重事件也列在总览上，标了才不再列">
        <form
          className="flex flex-wrap items-end gap-4 border-b pb-4 text-sm"
          aria-label="筛选事件"
          // The submit button applies the text fields (TextFilters); Enter in
          // a field presses it.
          onSubmit={(e) => e.preventDefault()}
        >
          <ChooseField label="级别" value={params.get("level") ?? ""} onValueChange={(v) => set({ level: v })} items={levels} triggerClassName="min-w-32" />
          <ChooseField label="宿主机" value={host} onValueChange={(v) => set({ host: v })} items={hostChoices} triggerClassName="min-w-36 font-mono" />
          <ChooseField label="代码" value={code} onValueChange={(v) => set({ code: v })} items={codeChoices} triggerClassName="min-w-56 max-w-80" />
          <ChooseField label="已看" value={params.get("acknowledged") ?? ""} onValueChange={(v) => set({ acknowledged: v })} items={seenChoices} triggerClassName="min-w-32" />
          <TextFilters key={`${resource}|${since}`} resource={resource} since={since} apply={(r, t) => set({ resource: r, since: t })} />
        </form>
        <EventTable filter={filter} ack />
      </Section>
    </>
  );
}
