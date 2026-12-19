// The proxy pool, first tier (11 §6): import, disable or free a proxy,
// lift a host's proxy-swap breaker.
//
// The import text carries proxy passwords. It lives only in the textarea
// until sent: the box is emptied when the request goes out, the text is
// not kept in any query or mutation cache, the browser is asked not to
// remember or check it, and the answer holds no password.
import { useId, useRef, useState, type FormEvent } from "react";
import { FileUpIcon, UploadIcon } from "lucide-react";
import { hostAction, importProxies, setProxyState } from "../api/ops";
import type { ProxyRow } from "../api/types";
import { OpBar, OpButton, OpError, OpOutcome, useOps, useWriteGate, type Gate } from "../components/ops";
import { Code } from "../components/status";
import { Button } from "../components/ui/button";
import { Field, FieldDescription, FieldLabel } from "../components/ui/field";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { Textarea } from "../components/ui/textarea";

export function ImportProxies() {
  const gate = useWriteGate();
  const ops = useOps();
  const box = useRef<HTMLTextAreaElement>(null);
  const file = useRef<HTMLInputElement>(null);
  const boxId = useId();
  const [filled, setFilled] = useState(false);

  const clear = () => {
    if (box.current) box.current.value = "";
    if (file.current) file.current.value = "";
    setFilled(false);
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const text = box.current?.value ?? "";
    if (text.trim() === "") return;
    clear();
    void ops.run("导入代理", async () => {
      const r = await importProxies(text);
      const skipped = r.skipped ?? [];
      return {
        kind: "done",
        body: (
          <div className="space-y-2">
            <p className="text-success-text">
              导入 {r.imported ?? 0} 个{skipped.length > 0 && `，跳过 ${skipped.length} 行`}
            </p>
            {skipped.length > 0 && (
              <Table aria-label="跳过的行">
                <TableHeader>
                  <TableRow>
                    <TableHead>行</TableHead>
                    <TableHead>为什么跳过</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {skipped.map((s, i) => (
                    <TableRow key={i}>
                      <TableCell className="text-muted-foreground">第 {s.line} 行</TableCell>
                      <TableCell className="break-all whitespace-normal">
                        <Code code={s.reason} kind="reason" />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </div>
        ),
      };
    });
  };

  // A file is read into the box, where it is sent from like pasted text.
  const load = async (f: File | undefined) => {
    if (!f || !box.current) return;
    box.current.value = await f.text();
    setFilled(box.current.value.trim() !== "");
  };

  return (
    <form onSubmit={submit} className="space-y-3" aria-label="导入代理" autoComplete="off">
      <Field className="gap-1.5">
        <FieldLabel htmlFor={boxId}>代理列表</FieldLabel>
        <Textarea
          id={boxId}
          ref={box}
          name="proxy-import"
          rows={5}
          autoComplete="off"
          autoCorrect="off"
          autoCapitalize="off"
          spellCheck={false}
          data-1p-ignore
          data-lpignore="true"
          onChange={(e) => setFilled(e.target.value.trim() !== "")}
          placeholder="203.0.113.10,1080,user,password"
          className="max-h-80 min-h-28 font-mono text-xs"
          aria-label="代理列表"
        />
        <FieldDescription className="text-xs">
          每行 <code className="font-mono">address,port,user,password</code>（CSV），或 JSON 数组。内容里有代理密码：发出去就清空，页面不留。
        </FieldDescription>
      </Field>
      <OpBar gate={gate} inline>
        <Button type="submit" size="sm" disabled={gate.disabled || ops.pending || !filled}>
          <UploadIcon />
          导入代理
        </Button>
        <input
          ref={file}
          type="file"
          accept=".csv,.json,.txt,text/csv,application/json,text/plain"
          onChange={(e) => void load(e.target.files?.[0])}
          className="hidden"
          aria-label="从文件读"
        />
        <Button type="button" size="sm" variant="outline" onClick={() => file.current?.click()} title="选一个文件：内容读进上面的框里，再点「导入代理」">
          <FileUpIcon />
          从文件读…
        </Button>
        {filled && (
          <Button type="button" size="sm" variant="ghost" onClick={clear}>
            清空
          </Button>
        )}
        {!filled && !gate.disabled && <span className="text-xs text-muted-foreground">先粘贴或选文件</span>}
      </OpBar>
      <OpOutcome ops={ops} />
    </form>
  );
}

const FREEABLE = new Set(["Suspect", "Bad", "Duplicate", "Disabled"]);

/**
 * Disable (not while Assigned) or free (from Suspect, Bad, Duplicate,
 * Disabled). The gate is the page's: one for all rows.
 */
export function ProxyRowOps({ p, gate }: { p: ProxyRow; gate: Gate }) {
  const ops = useOps();
  const id = p.id ?? 0;
  const state = p.state ?? "";
  const set = (to: "Disabled" | "Free") => async () => {
    await setProxyState(id, to);
    return {
      kind: "done" as const,
      body: <span className="text-success-text">{to === "Disabled" ? "已停用（Disabled）" : "已放回空闲，会重新测（Free）"}</span>,
    };
  };
  const canDisable = state !== "Assigned" && state !== "Disabled";
  const canFree = FREEABLE.has(state);
  if (!canDisable && !canFree) return null;
  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap gap-1.5">
        {canDisable && <OpButton ops={ops} gate={gate} label="停用这个代理" title="不再分给任何组；没分出去的才能停用" run={set("Disabled")} />}
        {canFree && <OpButton ops={ops} gate={gate} label="放回空闲（重新测）" title="放回空闲，自检通过之后再分给组" run={set("Free")} />}
      </div>
      {ops.error !== undefined && <OpError error={ops.error} />}
      {ops.outcome?.kind === "done" && <div className="text-xs">{ops.outcome.body}</div>}
    </div>
  );
}

/** resume-proxy-swap: the breaker lifted, the host's tenants swap again. */
export function ResumeProxySwap({ host }: { host: string }) {
  const gate = useWriteGate({ host });
  const ops = useOps();
  return (
    <div className="space-y-1">
      <OpBar gate={gate} inline>
        <OpButton
          ops={ops}
          gate={gate}
          label="恢复自动换代理"
          title="解除熔断：这台宿主机上代理坏了的组会再试着自动换一个"
          run={async () => {
            await hostAction(host, "resume-proxy-swap");
            return { kind: "done", body: <p className="text-success-text">已恢复：失败的组会再试着换代理</p> };
          }}
        />
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}
