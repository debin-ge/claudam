// The services of a tenant's work VM that can be reached from outside (11
// §5, M13; 02 §4.4, 03 §4.6 `services`): the open ports with their
// addresses, why none can be opened now and what to do about it, and one
// box that changes the whole list (second tier, 11 §6). Opening a port or
// taking http:// needs a tick that the service asks for a key itself: a
// reminder only, it is neither sent nor kept.
import { useId, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { BanIcon, ClipboardCopyIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { putServices } from "../api/ops";
import type { TenantDetail, TenantServicePort, TenantServices as Services } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { Choose } from "../components/form";
import { OpBar, OpOutcome, useOps, useWriteGate, type Gate, type Ops } from "../components/ops";
import { Code, None } from "../components/status";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { Input } from "../components/ui/input";
import {
  changeOf,
  MAX_PORTS,
  MIN_PORT,
  noteProblem,
  portProblem,
  protocols,
  RESERVED_PORTS,
  rowsProblem,
  toRows,
  toSettings,
  type Change,
  type PortRow,
  type Protocol,
} from "../lib/services";
import { cn } from "../lib/utils";
import { RebuildGateway, unchangeable } from "./TenantOps";

const LABEL = "改服务端口";

export function TenantServices({ t }: { t: TenantDetail }) {
  const gate = useWriteGate({ host: t.host });
  const ops = useOps();
  const ports = t.services?.ports ?? [];
  const blocked = t.services?.blocked ?? null;
  const leaving = t.phase === "PendingDeletion" || t.phase === "Deleting";
  const why = unchangeable(t) ?? (blocked && ports.length === 0 ? "见上面的原因" : undefined);
  return (
    <div className="space-y-3 text-sm">
      {ports.length === 0 ? (
        <p>
          <None text="从外面连不到这台工作 VM 里的服务：一个端口都没开" />
        </p>
      ) : (
        <ul className="divide-y rounded-lg border" aria-label="开着的服务端口">
          {ports.map((p) => (
            <Port key={p.port} id={t.id ?? ""} p={p} />
          ))}
        </ul>
      )}
      {leaving && ports.length > 0 && <p className="text-xs text-warning-text">这一组在删除：这些网址现在都回 404；撤销删除之后照旧</p>}
      {blocked && <Blocked t={t} blocked={blocked} open={ports.length > 0} ops={ops} gate={gate} />}
      <OpBar gate={gate} inline>
        <EditPorts t={t} ops={ops} gate={gate} why={why} />
        <span className="text-xs text-muted-foreground">
          {why ? `现在不能改：${why}` : "开、改、关从外面用工作 VM 里服务的端口；网址对整个互联网开放，平台不做认证"}
        </span>
      </OpBar>
      <OpOutcome ops={ops} observed={t.status?.observedGeneration} />
    </div>
  );
}

function Port({ id, p }: { id: string; p: TenantServicePort }) {
  return (
    <li className="space-y-1 px-3 py-2.5" data-testid={`service-${p.port}`}>
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        {/* Apart here, together in the address: easy to misread there. */}
        <span className="font-mono font-medium">
          {id} · {p.port}
        </span>
        <span>
          到 VM 用 <code className="font-mono text-xs">{p.protocol}</code>
        </span>
        <span className={p.plainHttp ? "text-warning-text" : "text-muted-foreground"}>{p.plainHttp ? "也收明文 http://" : "只收 HTTPS"}</span>
        <span className={cn("font-medium", p.live ? "text-success-text" : "text-progress-text")}>{p.live ? "已生效" : "正在生效"}</span>
        {p.note && <span className="min-w-0 break-words text-muted-foreground">{p.note}</span>}
      </div>
      {p.url ? <Address url={p.url} /> : <p className="text-xs text-muted-foreground">功能没打开，现在没有网址</p>}
    </li>
  );
}

/** The address as the control plane put it together, never built here (11 §4.1). */
function Address({ url }: { url: string }) {
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);
  return (
    <div className="flex flex-wrap items-center gap-2">
      {url.startsWith("https://") ? (
        <a href={url} target="_blank" rel="noopener noreferrer" className="font-mono text-xs break-all underline-offset-2 hover:underline">
          {url}
        </a>
      ) : (
        <code className="font-mono text-xs break-all">{url}</code>
      )}
      <Button
        type="button"
        size="xs"
        variant="ghost"
        aria-label={`复制 ${url}`}
        onClick={() => {
          // Absent outside a secure context (plain http to an address).
          const clipboard = (navigator as { clipboard?: Clipboard }).clipboard;
          if (!clipboard) return setCopied("failed");
          clipboard.writeText(url).then(
            () => setCopied("ok"),
            () => setCopied("failed"),
          );
        }}
      >
        <ClipboardCopyIcon />
        复制
      </Button>
      {copied === "ok" && <span className="text-xs text-success-text">已复制</span>}
      {copied === "failed" && <span className="text-xs text-warning-text">没复制上，选中网址复制</span>}
    </div>
  );
}

/** Why no port can be opened now, and the next step (02 §7.4). */
function Blocked({ t, blocked, open, ops, gate }: { t: TenantDetail; blocked: NonNullable<Services["blocked"]>; open: boolean; ops: Ops; gate: Gate }) {
  const host = t.host ? (
    <Link to={`/hosts/${encodeURIComponent(t.host)}`} className="underline underline-offset-2">
      宿主机 {t.host}
    </Link>
  ) : (
    "宿主机"
  );
  const next: Record<NonNullable<typeof blocked.reason>, ReactNode> = {
    ServicesDisabled: <>先打开这个功能：在你电脑上用部署器准备证书、装上去（services-cert、services-on，09 第 15.3 节）</>,
    NotDelivered: <>等这一组第一次 Ready</>,
    AgentTooOld: <>先在{host}的详情里升级 agent，等升级确认；要结构修订号不低于 7 的版本</>,
    GatewayTemplateTooOld: (
      <>
        网关克隆自 <code className="font-mono">{blocked.template || "—"}</code>。先用新的网关模板重建网关，断网约 2 分钟，出口 IP 不变；还没有新模板的，先在
        <Link to="/templates" className="underline underline-offset-2">
          模板页
        </Link>
        建一个
      </>
    ),
  };
  return (
    <Alert variant="warning" data-testid="services-blocked">
      <BanIcon />
      <AlertTitle className="flex flex-wrap items-baseline gap-x-1">
        现在不能开新端口
        <Code code={blocked.reason} kind="reason" />
      </AlertTitle>
      <AlertDescription className="space-y-2">
        {blocked.reason && <p>{next[blocked.reason] ?? null}</p>}
        {open && <p>已经开着的不受影响，照样能关</p>}
        {blocked.reason === "GatewayTemplateTooOld" && <RebuildGateway t={t} ops={ops} gate={gate} />}
      </AlertDescription>
    </Alert>
  );
}

/** The box with the whole list: what is sent replaces what is open. */
function EditPorts({ t, ops, gate, why }: { t: TenantDetail; ops: Ops; gate: Gate; why: string | undefined }) {
  const id = t.id ?? "";
  const before = t.services?.ports ?? [];
  const blocked = t.services?.blocked ?? null;
  const plainOK = t.services?.plainHttpAvailable === true;
  const [rows, setRows] = useState<PortRow[]>([]);
  // What was ticked for: opening one more port asks again.
  const [agreedTo, setAgreedTo] = useState("");
  const problem = rowsProblem(rows);
  const settings = problem ? null : toSettings(rows);
  const change = settings && changeOf(before, settings);
  const exposes = change && (change.opened.length > 0 || change.plain.length > 0) ? `${change.opened.join()}/${change.plain.join()}` : "";
  const invalid =
    problem ??
    (!change?.any
      ? "和现在的一样，没有要改的"
      : blocked && change.opened.length > 0
        ? "现在不能开新端口，只能关、改已经开着的"
        : !plainOK && change.plain.length > 0
          ? "宿主机没放行 80，还不能收明文"
          : exposes !== "" && agreedTo !== exposes
            ? "先勾上面那一项"
            : null);
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label={LABEL}
      api="PUT /api/v1/tenants/{id}/services"
      name={id}
      what="组编号"
      wide
      disabled={!!why}
      title={why}
      onOpen={() => {
        setRows(toRows(before));
        setAgreedTo("");
      }}
      invalid={invalid}
      consequences={null}
      run={async () => {
        const sent = settings ?? [];
        const r = await putServices(id, sent);
        if (r.generation == null || (change && change.opened.length + change.closed.length === 0))
          return { kind: "done", body: <p className="text-success-text">已改，马上生效；网关不用动</p> };
        return { kind: "generation", generation: r.generation };
      }}
    >
      <PortEditor rows={rows} onChange={setRows} before={before} plainOK={plainOK} canOpen={!blocked} />
      {change?.any && <Effects change={change} />}
      {exposes !== "" && (
        <label className="flex items-start gap-2 font-medium">
          <Checkbox className="mt-0.5" checked={agreedTo === exposes} onCheckedChange={(on) => setAgreedTo(on ? exposes : "")} />
          这个服务自己有认证，或者就是要公开
        </label>
      )}
    </ConfirmOp>
  );
}

function PortEditor({
  rows,
  onChange,
  before,
  plainOK,
  canOpen,
}: {
  rows: PortRow[];
  onChange: (rows: PortRow[]) => void;
  before: TenantServicePort[];
  plainOK: boolean;
  canOpen: boolean;
}) {
  const field = useId();
  const set = (i: number, part: Partial<PortRow>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...part } : r)));
  const plainNow = new Set(before.filter((p) => p.plainHttp).map((p) => String(p.port)));
  return (
    <fieldset className="space-y-2" aria-label="服务端口">
      {rows.length === 0 ? (
        <p className="rounded-lg border px-3 py-2 text-muted-foreground">一个都不开：从外面连不到这台工作 VM 里的服务</p>
      ) : (
        <ol className="divide-y rounded-lg border">
          {rows.map((r, i) => {
            const n = i + 1;
            const problem = portProblem(rows, i);
            const note = noteProblem(r.note);
            const canPlain = plainOK || r.plainHttp || plainNow.has(r.port.trim());
            return (
              <li key={r.key} className="space-y-1.5 px-3 py-2.5">
                <div className="flex flex-wrap items-center gap-2">
                  <Input
                    aria-label={`第 ${n} 行的端口号`}
                    aria-invalid={r.port !== "" && problem ? true : undefined}
                    aria-describedby={problem ? `${field}-${r.key}` : undefined}
                    inputMode="numeric"
                    placeholder="端口号"
                    autoComplete="off"
                    value={r.port}
                    onChange={(e) => set(i, { port: e.target.value })}
                    className="w-24 font-mono"
                  />
                  <Choose
                    label={`第 ${n} 行到 VM 的协议`}
                    value={r.protocol}
                    onValueChange={(v) => set(i, { protocol: v as Protocol })}
                    items={protocols.map((p) => ({ value: p.value, label: p.label }))}
                    className="w-24"
                    size="default"
                  />
                  <Input
                    aria-label={`第 ${n} 行的备注`}
                    aria-invalid={note ? true : undefined}
                    placeholder="备注，比如 meridian"
                    autoComplete="off"
                    value={r.note}
                    onChange={(e) => set(i, { note: e.target.value })}
                    className="min-w-32 flex-1"
                  />
                  <label className={cn("flex items-center gap-1.5", !canPlain && "text-muted-foreground")}>
                    <Checkbox
                      aria-label={`第 ${n} 行也收 http://`}
                      checked={r.plainHttp}
                      disabled={!canPlain}
                      onCheckedChange={(on) => set(i, { plainHttp: on })}
                    />
                    也收 http://
                  </label>
                  <Button type="button" size="icon-sm" variant="ghost" aria-label={`去掉第 ${n} 行`} title="关掉这个端口" onClick={() => onChange(rows.filter((_, j) => j !== i))}>
                    <Trash2Icon />
                  </Button>
                </div>
                {r.port !== "" && problem && (
                  <p id={`${field}-${r.key}`} className="text-xs text-danger-text">
                    {problem}
                  </p>
                )}
                {note && <p className="text-xs text-danger-text">{note}</p>}
              </li>
            );
          })}
        </ol>
      )}
      <Button
        type="button"
        size="sm"
        variant="outline"
        disabled={!canOpen || rows.length >= MAX_PORTS}
        onClick={() => onChange([...rows, { key: Math.max(-1, ...rows.map((r) => r.key)) + 1, port: "", protocol: "http", plainHttp: false, note: "" }])}
      >
        <PlusIcon />
        加一个端口
      </Button>
      <ul className="list-disc space-y-0.5 pl-5 text-xs text-muted-foreground">
        <li>
          端口号 {MIN_PORT} 到 65535，不能用 {RESERVED_PORTS.join("、")}；一组最多 {MAX_PORTS} 个
        </li>
        <li>到 VM 的协议：{protocols.map((p) => `${p.label}（${p.hint}）`).join("；")}</li>
        {plainOK ? (
          <li>「也收 http://」不勾时，http:// 的请求会跳到 https://</li>
        ) : (
          <li className="text-warning-text">「也收 http://」现在不能选：要先放行宿主机的 80（09 第 15.5 节）</li>
        )}
      </ul>
    </fieldset>
  );
}

/** What sending the list does, written out (11 §5). */
function Effects({ change }: { change: Change }) {
  const { opened, closed, plain, cuts } = change;
  const moves = opened.length + closed.length > 0;
  return (
    <Alert variant="danger" className="text-foreground">
      <AlertDescription className="text-sm text-foreground" data-testid="service-effects">
        <ul className="list-disc space-y-0.5 pl-5">
          {opened.length > 0 && (
            <>
              <li className="font-medium text-danger-text">新开 {opened.join("、")}：网址对整个互联网开放，平台不做认证，服务自己要有密码或密钥</li>
              <li>Meridian 不设 MERIDIAN_API_KEY，就等于把租户登录的账号给所有人用</li>
            </>
          )}
          {plain.length > 0 && <li className="font-medium text-danger-text">{plain.join("、")} 也收 http://：密钥和内容路上谁都看得到</li>}
          {closed.length > 0 && <li>关掉 {closed.join("、")}：新的请求当即 404，已经连着的一两分钟内断</li>}
          {moves ? (
            <li>组会显示一两分钟 Updating：改网关的防火墙和配置，再核对一次出口</li>
          ) : (
            <li>协议、明文、备注马上生效，网关不用动</li>
          )}
          {cuts && <li className="text-warning-text">这一组已有的连接会断一次，工作 VM 往外的也在内</li>}
        </ul>
      </AlertDescription>
    </Alert>
  );
}
