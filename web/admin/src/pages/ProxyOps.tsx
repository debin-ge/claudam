// Proxy operations. Deletion requires a typed confirmation.
//
// The import text carries proxy passwords. It lives only in the textarea
// until sent: the box is emptied when the request goes out, the text is
// not kept in any query or mutation cache, the browser is asked not to
// remember or check it, and the answer holds no password.
import { useId, useRef, useState, type FormEvent } from "react";
import { FileUpIcon, UploadIcon } from "lucide-react";
import { checkProxy, deleteProxy, editProxy, hostAction, importProxies, type ProxyCheck, type ProxyPatch } from "../api/ops";
import type { ProxyRow } from "../api/types";
import { FormDialog } from "../components/FormDialog";
import { ConfirmOp } from "../components/confirm";
import { TextField } from "../components/form";
import { OpBar, OpButton, OpError, OpOutcome, useOps, useWriteGate, type Gate } from "../components/ops";
import { Code } from "../components/status";
import { Button } from "../components/ui/button";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "../components/ui/field";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui/table";
import { Input } from "../components/ui/input";
import { Spinner } from "../components/ui/spinner";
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

function CheckResult({ result }: { result: ProxyCheck }) {
  const targets = result.targets;
  if (!targets) {
    return (
      <div className={result.ok ? "text-success-text" : "text-danger-text"}>
        {result.ok ? "SOCKS5 认证通过" : <Code code={result.reason} kind="reason" />} · {result.handshakeMs} ms
      </div>
    );
  }
  const passed = targets.filter((t) => t.egressIP).length;
  return (
    <div className="flex flex-col gap-1 tabular-nums">
      <div className={result.ok ? "text-success-text" : "text-warning-text"}>
        {result.ok ? "出口一致" : passed === targets.length ? "出口 IP 不一致" : "出口检测未通过"} · 成功 {passed}/{targets.length} · 握手 {result.handshakeMs} ms
      </div>
      {targets.map((t) => (
        <div key={t.target} className="flex flex-wrap gap-x-2 text-muted-foreground">
          <span>{new URL(t.target).hostname}</span>
          <span>{t.ms} ms</span>
          <span className="font-mono">{t.egressIP ?? "未取得公网 IPv4"}</span>
        </div>
      ))}
    </div>
  );
}

function EditProxy({ p, inUse, close, saved }: { p: ProxyRow; inUse: boolean; close: () => void; saved: () => void }) {
  const [address, setAddress] = useState(p.address ?? "");
  const [port, setPort] = useState(String(p.port));
  const [username, setUsername] = useState(p.username ?? "");
  const [note, setNote] = useState(p.note ?? "");
  const password = useRef<HTMLInputElement>(null);
  const passwordId = useId();
  const [hasPassword, setHasPassword] = useState(false);
  const endpointChanged = address.trim() !== p.address || Number(port) !== p.port;
  const changes: ProxyPatch = {};
  if (note !== (p.note ?? "")) changes.note = note;
  if (!inUse) {
    if (address.trim() !== p.address) changes.address = address.trim();
    if (Number(port) !== p.port) changes.port = Number(port);
    if (username !== p.username) changes.username = username;
  }
  const needsPassword = !inUse && endpointChanged && !hasPassword;
  return (
    <FormDialog
      title={`编辑代理 #${p.id}`}
      submit="保存修改"
      api="PATCH /api/v1/proxies/{id}"
      description={inUse ? "这个代理仍在使用，只能改备注。要改连接信息，请先给对应的组换代理。" : "保存后保留当前状态和轮换顺序。"}
      onClose={close}
      invalid={needsPassword ? "更改地址或端口后，请重新输入密码" : undefined}
      blocked={!hasPassword && Object.keys(changes).length === 0}
      onSubmit={async () => {
        const body = { ...changes };
        if (!inUse && password.current?.value) {
          body.password = password.current.value;
          password.current.value = "";
          setHasPassword(false);
        }
        await editProxy(p.id ?? 0, body);
        saved();
      }}
    >
      <FieldGroup className="gap-4">
        {!inUse && (
          <>
            <TextField label="地址" mono required value={address} onValueChange={setAddress} hint="公网 IPv4 或域名。保存新域名时解析一次，固定使用解析出的 IP。" />
            <TextField label="端口" type="number" min={1} max={65535} required value={port} onValueChange={setPort} />
            <TextField label="用户名" mono required value={username} onValueChange={setUsername} />
            <Field>
              <FieldLabel htmlFor={passwordId}>代理密码</FieldLabel>
              <Input
                id={passwordId}
                ref={password}
                type="password"
                autoComplete="new-password"
                data-1p-ignore
                data-lpignore="true"
                required={endpointChanged}
                placeholder={endpointChanged ? "请输入这个地址的密码" : "留空保留原密码"}
                onChange={(e) => setHasPassword(e.target.value !== "")}
              />
            </Field>
          </>
        )}
        <TextField label="备注" value={note} onValueChange={setNote} maxLength={200} />
      </FieldGroup>
    </FormDialog>
  );
}

export function ProxyRowOps({ p, gate }: { p: ProxyRow; gate: Gate }) {
  const ops = useOps();
  const [editing, setEditing] = useState(false);
  const id = p.id ?? 0;
  const inUse = p.inUse || p.state === "Assigned";
  const set = (state: "Disabled" | "Free") => async () => {
    const updated = await editProxy(id, { state });
    const message = updated.state === "Disabled" ? "已停用（Disabled）"
      : updated.state === "Used" ? "已重新启用，本轮已用，下一轮可复用"
      : "已放回空闲，会重新测（Free）";
    return {
      kind: "done" as const,
      body: <span className="text-success-text">{message}</span>,
    };
  };
  const test = (mode: "test" | "quality") => async () => {
    const result = await checkProxy(id, mode);
    return { kind: "done" as const, body: <CheckResult result={result} /> };
  };
  return (
    <div className="flex flex-col gap-1.5 whitespace-normal">
      <div className="flex flex-wrap gap-1.5">
        <OpButton ops={ops} gate={gate} label="连接测试" title="测试 SOCKS5 连接和账号密码" run={test("test")} />
        <OpButton ops={ops} gate={gate} label="质量检测" title="通过代理请求两个 HTTPS 站点，比较延迟和出口 IP" run={test("quality")} />
        <Button type="button" variant="outline" size="sm" disabled={gate.disabled || ops.pending} title={gate.reason} onClick={() => setEditing(true)}>
          {inUse ? "编辑备注…" : "编辑…"}
        </Button>
        {!inUse && (
          <>
            {p.state !== "Disabled" && <OpButton ops={ops} gate={gate} label="停用这个代理" title="停用后不参与轮换" run={set("Disabled")} />}
            {FREEABLE.has(p.state ?? "") && (
              <OpButton
                ops={ops}
                gate={gate}
                label={p.state === "Disabled" ? "重新启用" : "放回空闲（重新测）"}
                title={p.state === "Disabled" ? "保留停用前的本轮已用标记" : "重新分配时由网关自检"}
                run={set("Free")}
              />
            )}
            <ConfirmOp
              ops={ops}
              gate={gate}
              label="删除代理"
              api="DELETE /api/v1/proxies/{id}"
              name={String(id)}
              what="代理编号"
              consequences={<>将永久删除 {p.address}:{p.port} 的账号密码、备注和状态历史。操作审计会保留。</>}
              run={async (typed) => {
                await deleteProxy(id, typed);
                return { kind: "done", body: "代理已删除" };
              }}
            />
          </>
        )}
      </div>
      {editing && !gate.disabled && (
        <EditProxy
          p={p}
          inUse={inUse}
          close={() => setEditing(false)}
          saved={() => {
            setEditing(false);
            void ops.run("编辑代理", async () => ({ kind: "done", body: <span className="text-success-text">代理已更新</span> }));
          }}
        />
      )}
      {ops.error !== undefined && <OpError error={ops.error} />}
      <div role="status" className="text-xs empty:hidden">
        {ops.pending && <span className="flex items-center gap-1"><Spinner aria-hidden />正在{ops.label}…</span>}
        {ops.outcome?.kind === "done" && ops.outcome.body}
      </div>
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
