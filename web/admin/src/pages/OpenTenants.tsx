// Opening tenants (POST /api/v1/tenants, 11 §5 rule 8): the page makes an
// idempotency key for what is in the form and sends the same key when the
// same submission is retried, so a retry after a lost answer opens no more.
// A changed form, or a submission that got its answer, takes a new key.
import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { ApiError } from "../api/client";
import { openTenants } from "../api/ops";
import { useHosts, useSoftwareList } from "../api/queries";
import { OpBar, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { listProblem, SoftwarePicker } from "../components/SoftwarePicker";
import { Phase } from "../components/status";
import { ChooseField, TextField } from "../components/form";
import { Button } from "../components/ui/button";
import { PlusIcon, RotateCcwIcon } from "lucide-react";

const MAX = 240;

export function OpenTenants() {
  const hosts = useHosts();
  const [count, setCount] = useState("1");
  const [host, setHost] = useState("");
  const [note, setNote] = useState("");
  const [software, setSoftware] = useState<string[]>([]);
  const list = useSoftwareList().data;
  const items = list?.items ?? [];
  const [key, setKey] = useState(() => crypto.randomUUID());
  // The key of the last submission that got no answer (or a 5xx): only
  // while the form still has that key is the next click a retry.
  const [unanswered, setUnanswered] = useState<string | null>(null);
  const gate = useWriteGate({ host: host || null });
  const ops = useOps();
  const n = Number(count);
  const countOK = /^\d+$/.test(count.trim()) && n >= 1 && n <= MAX;
  const softwareBad = software.length > 0 ? listProblem(list ? items : undefined, software) : null;
  const valid = countOK && softwareBad === null;

  const edit = <T,>(f: (v: T) => void) => (v: T) => {
    f(v);
    setKey(crypto.randomUUID());
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!valid) return;
    const body = { count: n, ...(host && { host }), ...(note.trim() && { note: note.trim() }), ...(software.length > 0 && { software }) };
    const used = key;
    void ops.run(`开通 ${n} 组`, async () => {
      try {
        const r = await openTenants(body, used);
        setUnanswered(null);
        setKey(crypto.randomUUID());
        return {
          kind: "done",
          body: (
            <div className="space-y-1.5">
              <p className="text-success-text">已开通，每组在列表里跟到「正常」：</p>
              <ul className="flex flex-wrap gap-x-4 gap-y-1">
                {(r.tenants ?? []).map((t) => (
                  <li key={t.id}>
                    <Link to={`/tenants/${encodeURIComponent(t.id ?? "")}`} className="font-mono underline-offset-2 hover:underline">
                      {t.id}
                    </Link>{" "}
                    <Phase code={t.phase} />
                  </li>
                ))}
              </ul>
              {(r.unschedulable ?? 0) > 0 && <p className="text-warning-text">其中 {r.unschedulable} 组排不下（Unschedulable），看组详情里的原因</p>}
              <p className="text-xs text-muted-foreground">调度上的组都生成了登录密钥（08 第 5.18 条）：到组详情的「危险操作」里看私钥，这里不显示</p>
            </div>
          ),
        };
      } catch (err) {
        // 422: the key went with other content; nothing more was opened.
        if (err instanceof ApiError && err.code === "IdempotencyKeyReused") setKey(crypto.randomUUID());
        setUnanswered(err instanceof ApiError && (err.code === "Network" || err.status >= 500) ? used : null);
        throw err;
      }
    });
  };

  const retrying = unanswered !== null && unanswered === key;
  // Changed after a submission that got no answer: that one may have opened tenants.
  const changedAfterLoss = unanswered !== null && unanswered !== key;
  return (
    <form onSubmit={submit} className="space-y-4 text-sm" aria-label="开通">
      <div className="flex flex-wrap items-start gap-4">
        <TextField
          label={`几组（1 到 ${MAX}）`}
          value={count}
          onValueChange={edit(setCount)}
          inputMode="numeric"
          fieldClassName="w-32"
          aria-invalid={!countOK || undefined}
        />
        <ChooseField
          label="宿主机"
          value={host}
          onValueChange={edit(setHost)}
          items={[{ value: "", label: "控制面挑" }, ...(hosts.data?.hosts ?? []).map((h) => ({ value: h.name ?? "", label: <span className="font-mono">{h.name}</span> }))]}
          hint="不选就由控制面挑放得下的"
        />
        <TextField label="备注" value={note} onValueChange={edit(setNote)} hint="只在控制面，不下发；租户看不到" fieldClassName="min-w-64 flex-1" />
      </div>
      {/* Not shown at all while there are no items (11 §5). */}
      {(items.length > 0 || software.length > 0) && <SoftwarePicker items={items} value={software} onChange={edit(setSoftware)} />}
      <OpBar gate={gate} inline>
        <Button type="submit" size="sm" disabled={gate.disabled || ops.pending || !valid} title={gate.reason}>
          {retrying ? <RotateCcwIcon /> : <PlusIcon />}
          {retrying ? "用同一个幂等键重试" : "开通"}
        </Button>
        {!countOK && <span className="text-xs text-danger-text">几组要填 1 到 {MAX}</span>}
        {retrying && <span className="text-xs text-muted-foreground">没收到回答时重试不会多开：带的还是同一个幂等键</span>}
        {changedAfterLoss && (
          <span className="text-xs text-warning-text">改过表单，这次是新的开通：上一次没收到回答，可能已经开了，先看组列表</span>
        )}
      </OpBar>
      <OpOutcome ops={ops} />
    </form>
  );
}
