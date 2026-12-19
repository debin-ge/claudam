// A host's third tier (11 §6): HostConfig edited with If-Match, the
// firewall transaction followed to its end, upgrade-packages and reboot,
// the agent upgrade and reinstall. Each asks for the host name typed and,
// before it, lists what 09 §5 says to check (PreChecks). Shown under
// "危险操作" with the second tier of the host (HostTier2).
import { useState, type ReactNode } from "react";
import { AlertTriangleIcon, CheckIcon, Loader2Icon } from "lucide-react";
import { bootAction, firewallApply, patchHostConfig, putAgentRelease, reinstallAgent, type ReinstallOptions } from "../api/ops";
import { useAction, useArtifacts, useHost, useStatusBrief, useTemplates, useTenants } from "../api/queries";
import type { Artifacts, Host } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { Choose } from "../components/form";
import { FollowAction, FollowGeneration, OpBar, OpOutcome, useFollowing, useOps, useWriteGate, type Ops } from "../components/ops";
import { Phase, Time } from "../components/status";
import { Checkbox } from "../components/ui/checkbox";
import { FieldLabel } from "../components/ui/field";
import { Textarea } from "../components/ui/textarea";
import { isObject, mergePatch, type JSONObject } from "../lib/mergepatch";
import { cn } from "../lib/utils";
import { HostTier2 } from "./HostOps";
import { MigrateLayout } from "./HostMigrateLayout";
import { legacyFamily, MigrateObjects } from "./MigrateObjects";

/** Phases of a tenant or template that is being built, changed or deleted (09 §5 step 1). */
const BUSY = new Set(["Requested", "Scheduled", "Declared", "Converging", "ProxySwapping", "Pending", "Provisioning", "Updating", "Deleting", "Downloading", "Building", "Installing", "Sealing"]);
/** A backup older than this is not "just made" (09 §5 step 2). */
export const BACKUP_FRESH_MS = 60 * 60_000;
/** Phases that stay as they are whatever the generation: a gap there is not "moving". */
const SETTLED = new Set(["Failed", "Deleted", "Purged", "Retired"]);
const NOT_ENROLLED = new Set(["Registered", "Enrolling", "EnrollFailed", "Removed"]);

/** Being built, changed or deleted: a moving phase, or a generation the agent has not adopted yet. */
function moving(x: { phase?: string; generation?: number | null; observedGeneration?: number | null }): boolean {
  const phase = x.phase ?? "";
  if (SETTLED.has(phase)) return false;
  return BUSY.has(phase) || (x.observedGeneration ?? 0) !== (x.generation ?? 0);
}

export function HostTier3({ h }: { h: Host }) {
  const name = h.name ?? "";
  const gate = useWriteGate({ host: name });
  // reinstall-agent does not refuse a write-blocked host (hosts.go
  // enrolledIdle): it is how a broken agent is mended.
  const reinstallGate = useWriteGate();
  const ops = useOps();
  const enrolled = !NOT_ENROLLED.has(h.phase ?? "");
  const sshBusy = h.enrollment?.running === true;
  const upgrading = h.agentUpgrade?.running === true;
  const agentWhy = !enrolled
    ? "还没接入"
    : upgrading
      ? `agent 正在升级到 ${h.agentUpgrade?.version ?? ""}`
      : sshBusy
        ? "接入或重装正在跑"
        : undefined;
  // One note on why the buttons are grey: reinstall's gate (session,
  // read-only) only ever greys it for a reason the host's gate gives too.
  return (
    <div>
      <OpBar gate={gate}>
        <Group title="配置和防火墙">
          <HostConfigEdit h={h} ops={ops} gate={gate} disabled={!enrolled} title={enrolled ? undefined : "还没接入"} />
          <FirewallApply h={h} ops={ops} gate={gate} />
        </Group>
        <Group title="软件包和重启">
          <BootOp h={h} ops={ops} gate={gate} action="upgrade-packages" />
          <BootOp h={h} ops={ops} gate={gate} action="reboot" />
        </Group>
        <Group title="agent 程序">
          <AgentUpgrade h={h} ops={ops} gate={gate} disabled={agentWhy !== undefined} title={agentWhy} />
          <Reinstall h={h} ops={ops} gate={reinstallGate} disabled={agentWhy !== undefined} title={agentWhy} />
        </Group>
        <Group title="自动纠正和删除额度">
          <HostTier2 name={name} ops={ops} gate={gate} />
        </Group>
        {legacyFamily(h) && (
          <Group title="名字的家族">
            {/* The layout first, then the PVE objects (rename proposal §5.3, §5.4). */}
            <MigrateLayout h={h} ops={ops} gate={reinstallGate} disabled={agentWhy !== undefined} title={agentWhy} checks={<PreChecks h={h} />} />
            <MigrateObjects h={h} ops={ops} gate={gate} />
          </Group>
        )}
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

/** A few operations under a small title. */
function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="space-y-2 not-first:mt-3">
      <div className="text-xs font-medium text-muted-foreground">{title}</div>
      <div className="flex flex-col gap-2">{children}</div>
    </div>
  );
}

// ---------- what to check first (09 §5) ----------

type Mark = "ok" | "warn" | "wait";

const markIcon: Record<Mark, ReactNode> = {
  ok: <CheckIcon className="size-3.5 text-success-text" />,
  warn: <AlertTriangleIcon className="size-3.5" />,
  wait: <Loader2Icon className="size-3.5 animate-spin text-progress-text" />,
};

function Check({ mark, children }: { mark: Mark; children: ReactNode }) {
  return (
    <li className={cn("flex gap-2", mark === "warn" && "text-warning-text")} data-mark={mark}>
      <span aria-hidden className="mt-0.5 shrink-0">
        {markIcon[mark]}
      </span>
      <span>{children}</span>
    </li>
  );
}

/**
 * The checks of 09 §5 as they stand now. Listed, not enforced: the agent
 * refuses reboot and upgrade-packages itself while something is being
 * built, and the other operations have their own rules.
 */
export function PreChecks({ h, reboot }: { h: Host; reboot?: boolean }) {
  const name = h.name ?? "";
  const tenants = useTenants({ host: name });
  const templates = useTemplates();
  const brief = useStatusBrief();
  const fw = h.config?.status?.firewall;
  const busyTenants = (tenants.data ?? []).filter((t) => t.host === name && moving(t));
  const busyTemplates = (templates.data?.templates ?? []).filter((t) => t.host === name && t.state !== "Absent" && moving(t));
  const lastOk = brief.data?.backup?.lastOkAt;
  // Measured at the brief's fetch (every 15 s), which keeps render pure.
  const backupAge = lastOk ? brief.dataUpdatedAt - Date.parse(lastOk) : null;
  const ids = (xs: { id?: string; name?: string }[]) =>
    xs
      .slice(0, 8)
      .map((x) => x.id ?? x.name)
      .join("、") + (xs.length > 8 ? ` 等 ${xs.length} 个` : "");
  return (
    <div className="mt-3 space-y-2 rounded-lg border bg-canvas p-3" data-testid="pre-checks">
      <div className="font-medium text-foreground">动手前的检查（09 第 5 节）</div>
      <ul className="space-y-1">
        {tenants.data === undefined ? (
          <Check mark="wait">正在取这台宿主机上的组…</Check>
        ) : busyTenants.length === 0 ? (
          <Check mark="ok">没有组在开通、更新或删除</Check>
        ) : (
          <Check mark="warn">
            {busyTenants.length} 组还没收敛（{ids(busyTenants)}）：agent 会拒收重启和升级软件包
          </Check>
        )}
        {templates.data === undefined ? (
          <Check mark="wait">正在取模板…</Check>
        ) : busyTemplates.length === 0 ? (
          <Check mark="ok">没有模板在建</Check>
        ) : (
          <Check mark="warn">模板 {ids(busyTemplates)} 还在建或没采纳新版本</Check>
        )}
        {fw?.transaction ? (
          <Check mark="warn">
            防火墙有未决的事务 <code className="font-mono">{fw.transaction.id}</code>（<Phase code={fw.transaction.state} kind="state" />）
          </Check>
        ) : h.firewallConfirm?.running ? (
          <Check mark="warn">防火墙的确认流程在跑（第 {h.firewallConfirm.attempt} 次）</Check>
        ) : (
          <Check mark="ok">
            防火墙没有未决的事务{fw?.pendingChange ? "；有改动还没应用" : ""}
          </Check>
        )}
        {h.agentUpgrade?.running || h.enrollment?.running ? (
          <Check mark="warn">{h.agentUpgrade?.running ? `agent 正在升级到 ${h.agentUpgrade.version ?? ""}` : `接入或重装正在跑（${h.enrollment?.step ?? ""}）`}</Check>
        ) : null}
        {brief.data === undefined ? (
          <Check mark="wait">正在取最近一次备份…</Check>
        ) : backupAge === null ? (
          <Check mark="warn">还没有成功的备份：先在「系统」页立即备份</Check>
        ) : backupAge > BACKUP_FRESH_MS ? (
          <Check mark="warn">
            最近一次成功的备份在 <Time at={lastOk} relative />，超过 1 小时：先在「系统」页立即备份
          </Check>
        ) : (
          <Check mark="ok">
            最近一次成功的备份在 <Time at={lastOk} relative />
          </Check>
        )}
        {reboot && <Check mark="warn">先通知这台宿主机上的租户：所有组的网络会断几分钟，目前没有通知租户的机制，要你自己告知</Check>}
      </ul>
    </div>
  );
}

// ---------- HostConfig ----------

interface Base {
  generation: number;
  spec: JSONObject;
  first: boolean;
}

/**
 * The fields the host's firewall rules are built from (resources
 * DesiredHostFirewall): a change needs firewall-apply to take effect.
 */
const isFirewallPath = (p: string) =>
  p === "firewall" || p.startsWith("firewall.") || p === "ssh" || p === "ssh.exposure" || p === "identity" || p === "identity.wanBridge";

/**
 * The whole spec as JSON, edited in place; what is sent is the merge patch
 * against the spec the box opened with, bound to its generation.
 */
function HostConfigEdit({ h, ops, gate, disabled, title }: { h: Host; ops: Ops; gate: ReturnType<typeof useWriteGate>; disabled: boolean; title?: string }) {
  const name = h.name ?? "";
  const [base, setBase] = useState<Base | null>(null);
  const [text, setText] = useState("");
  let invalid: string | null = null;
  let paths: string[] = [];
  let patch: JSONObject = {};
  if (base) {
    let edited: unknown;
    try {
      edited = JSON.parse(text);
    } catch (e) {
      invalid = `不是合法的 JSON：${e instanceof Error ? e.message : String(e)}`;
    }
    if (invalid === null) {
      if (!isObject(edited)) invalid = "整份配置要是一个 JSON 对象";
      else {
        ({ patch, paths } = mergePatch(base.spec, edited));
        // The first PATCH declares the configuration: {} is the initial values.
        if (paths.length === 0 && !base.first) invalid = "没改任何一项";
      }
    }
  }
  const firewall = paths.some(isFirewallPath);
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="编辑宿主机配置"
      verb="编辑"
      hint="改 HostConfig（防火墙、内核、存储、SSH 等）的 JSON；只发改了的项，按打开时的版本改。改了防火墙用到的项还要再应用防火墙规则"
      api="PATCH /api/v1/hosts/{h}/config"
      wide
      name={name}
      what="宿主机名"
      disabled={disabled}
      title={title}
      invalid={invalid}
      onOpen={() => {
        const cur = h.config?.spec;
        const spec = isObject(cur) ? cur : {};
        setBase({ generation: h.config?.generation ?? 0, spec, first: !h.config });
        setText(JSON.stringify(spec, null, 2));
      }}
      consequences={
        <>
          <ul className="list-disc pl-5">
            {base?.first ? (
              <li>
                这台宿主机还没有配置：发出去控制面先按初始值建一份（02 第 2.3 节），再套上这里填的；什么都不填就是下发初始值。下发之后要再点「应用防火墙规则」
              </li>
            ) : (
              <li>
                按打开时的第 {base?.generation} 版改（If-Match）：别处先改过就不改，回「已被改过」，要关掉重新打开
              </li>
            )}
            <li>只发改了的项（JSON Merge Patch）；控制面按 agent 的规则校验字段、取值和能不能改，有一项不合规整份不收</li>
            {paths.length > 0 && (
              <li>
                要改的 {paths.length} 项：
                <span className="font-mono text-xs" data-testid="changed-paths">
                  {paths.join("、")}
                </span>
              </li>
            )}
            {firewall && (
              <li className="text-warning-text">
                改了防火墙规则用到的项（firewall、ssh.exposure、identity.wanBridge）：存下之后要再点「应用防火墙规则」才生效，在那之前宿主机上还是旧的规则（03 第 3.3 节）
              </li>
            )}
          </ul>
          <PreChecks h={h} />
        </>
      }
      run={async () => {
        const sent = base;
        const a = await patchHostConfig(name, patch, sent?.generation ?? 0);
        return { kind: "done", body: <ConfigSaved host={name} generation={a.generation ?? 0} firewallApplyNeeded={a.firewallApplyNeeded === true} /> };
      }}
    >
      <Textarea
        value={text}
        onChange={(e) => setText(e.target.value)}
        spellCheck={false}
        aria-label="宿主机配置（JSON）"
        aria-invalid={invalid !== null && invalid !== "没改任何一项" ? true : undefined}
        rows={Math.min(30, Math.max(8, text.split("\n").length + 1))}
        className="field-sizing-fixed font-mono text-xs md:text-xs"
      />
    </ConfirmOp>
  );
}

/** The answer of PATCH config: the new generation, followed until adopted. */
function ConfigSaved({ host, generation, firewallApplyNeeded }: { host: string; generation: number; firewallApplyNeeded: boolean }) {
  const h = useHost(host);
  return (
    <div className="space-y-1">
      <p className="text-success-text">已存为第 {generation} 版</p>
      <FollowGeneration sent={generation} observed={h.data?.config?.status?.observedGeneration} />
      {firewallApplyNeeded && <p className="text-warning-text">防火墙规则变了：要生效，点「应用防火墙规则（带自动回退）」</p>}
    </div>
  );
}

// ---------- the firewall transaction ----------

function FirewallApply({ h, ops, gate }: { h: Host; ops: Ops; gate: ReturnType<typeof useWriteGate> }) {
  const name = h.name ?? "";
  const fw = h.config?.status?.firewall;
  const why = !h.config ? "还没有宿主机配置" : h.firewallConfirm?.running ? `确认流程在跑（第 ${h.firewallConfirm.attempt} 次）` : undefined;
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="应用防火墙规则（带自动回退）"
      verb="应用"
      hint="agent 换上按声明算的规则，控制面从外面验证 8006 和 22 都通才确认；不通或没确认，agent 到点自己回退到原来的规则"
      api="POST /api/v1/hosts/{h}/actions/firewall-apply"
      name={name}
      what="宿主机名"
      disabled={why !== undefined}
      title={why}
      consequences={
        <>
          <ul className="list-disc pl-5">
            <li>{fw?.pendingChange ? "有改动还没应用：" : "现在没有待应用的改动，照样走一遍："}agent 换上按声明算的规则，等确认</li>
            <li>控制面从外面新建连接验证：8006 的证书、22 的 SSH 登录都要通，通了才确认；不通或没确认，agent 到点自己回退到原来的规则</li>
            <li>回退之后控制面自动再试一次，再不过就停下、记严重事件，等你处理（03 第 3.3 节）</li>
            <li>中途 claudam-control 重启，这次就不会被确认，由 agent 回退；之后重新点这里</li>
          </ul>
          <PreChecks h={h} />
        </>
      }
      run={async () => {
        const { actionId } = await firewallApply(name);
        return { kind: "done", body: <FirewallFollow host={name} actionId={actionId} /> };
      }}
    />
  );
}

/** The FirewallApply action, then the confirm flow, until the transaction ends. */
function FirewallFollow({ host, actionId }: { host: string; actionId: string }) {
  const h = useHost(host);
  const fw = h.data?.config?.status?.firewall;
  const running = h.data?.firewallConfirm?.running === true || Boolean(fw?.transaction);
  useFollowing(running);
  return (
    <div className="space-y-1" data-testid="firewall-follow">
      <FollowAction id={actionId} />
      <div>
        {h.data?.firewallConfirm?.running ? (
          <span className="text-progress-text">确认流程在跑（第 {h.data.firewallConfirm.attempt} 次）</span>
        ) : (
          <span className="text-muted-foreground">确认流程没在跑</span>
        )}
        {fw?.transaction && (
          <span className="ml-2">
            事务 <code className="font-mono">{fw.transaction.id}</code> <Phase code={fw.transaction.state} kind="state" />
          </span>
        )}
      </div>
      {!running && fw?.lastTransaction && (
        <div>
          上一次事务 <code className="font-mono">{fw.lastTransaction.id}</code> <Phase code={fw.lastTransaction.result} kind="state" />
          {fw.lastTransaction.reason && <code className="ml-1 font-mono text-xs">{fw.lastTransaction.reason}</code>}
          ，防火墙 <Phase code={fw.state} kind="state" />
        </div>
      )}
    </div>
  );
}

// ---------- upgrade-packages and reboot ----------

function BootOp({ h, ops, gate, action }: { h: Host; ops: Ops; gate: ReturnType<typeof useWriteGate>; action: "reboot" | "upgrade-packages" }) {
  const name = h.name ?? "";
  const reboot = action === "reboot";
  const label = reboot ? "重启宿主机" : "升级宿主机软件包";
  const why = !h.agent?.bootId ? "agent 还没报启动标识" : undefined;
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label={label}
      verb={reboot ? "重启" : "升级"}
      hint={
        reboot
          ? "宿主机重启，上面所有组的网络断几分钟；先通知租户。有组在变动时 agent 拒收"
          : "agent 升级宿主机上的软件包（含 PVE），结果里说要不要重启；有组在变动时 agent 拒收"
      }
      api={`POST /api/v1/hosts/{h}/actions/${action}`}
      name={name}
      what="宿主机名"
      disabled={why !== undefined}
      title={why}
      consequences={
        <>
          <ul className="list-disc pl-5">
            {reboot ? (
              <>
                <li className="text-warning-text">宿主机重启：上面所有组的网络中断几分钟</li>
                <li>
                  绑定 agent 最后报的启动标识（开机于 <Time at={h.config?.status?.boot?.time} relative />）：已经重启过的不会再重启一次
                </li>
                <li>重启后确认：宿主机回到 Ready、防火墙仍是 Confirmed、各组回到 Ready、超线程仍是关的（09 第 5 节第 6 步）</li>
              </>
            ) : (
              <>
                <li>agent 升级宿主机上的软件包（含 PVE）；结果里有前后的版本、要不要重启、PVE 版本</li>
                <li className="text-warning-text">PVE 版本超出测试过的范围时：先不开新组，对着真机跑一遍一致性用例再继续（09 第 5 节第 4 步）</li>
              </>
            )}
            <li>有组在开通、更新或删除、有模板在建、有防火墙事务没结束、另一项在跑时 agent 拒收；两次{reboot ? "重启至少隔 30 分钟" : "升级至少隔 60 分钟"}</li>
            <li>一次只动一台宿主机</li>
          </ul>
          <PreChecks h={h} reboot={reboot} />
        </>
      }
      run={async (typed) => {
        const { actionId } = await bootAction(name, action, typed);
        return { kind: "done", body: reboot ? <AfterReboot host={name} actionId={actionId} /> : <PackagesResult actionId={actionId} /> };
      }}
    />
  );
}

/** What an UpgradePackages result says (02 §6.2), above its raw JSON. */
function PackagesResult({ actionId }: { actionId: string }) {
  const a = useAction(actionId);
  const r = a.data?.state === "Succeeded" && isObject(a.data.result) ? a.data.result : null;
  return (
    <div className="space-y-1">
      <FollowAction id={actionId} />
      {r && (
        <p data-testid="packages-result" className={r.rebootRequired === true ? "text-warning-text" : "text-success-text"}>
          {r.rebootRequired === true ? "要重启才生效" : "不用重启"}
          {typeof r.pveVersion === "string" && <>；PVE {r.pveVersion}</>}
        </p>
      )}
    </div>
  );
}

/** The reboot action, then the checks of 09 §5 step 6 as they stand. */
function AfterReboot({ host, actionId }: { host: string; actionId: string }) {
  const h = useHost(host);
  const tenants = useTenants({ host });
  const st = h.data?.config?.status;
  const mine = (tenants.data ?? []).filter((t) => t.host === host && t.phase !== "Purged" && t.phase !== "Deleted");
  const ready = mine.filter((t) => t.phase === "Ready").length;
  return (
    <div className="space-y-1">
      <FollowAction id={actionId} />
      <ul className="space-y-0.5" data-testid="after-reboot">
        <li>
          宿主机 <Phase code={h.data?.phase ?? ""} />，开机于 <Time at={st?.boot?.time} relative />
        </li>
        <li>
          防火墙 <Phase code={st?.firewall?.state ?? ""} kind="state" />
        </li>
        <li>
          组：{ready}/{mine.length} 个 Ready
        </li>
        <li className="text-muted-foreground">超线程看「宿主机配置」里的 KernelConfigured 条件</li>
      </ul>
    </div>
  );
}

// ---------- the agent ----------

type Artifact = NonNullable<Artifacts["items"]>[number];
type Failed = NonNullable<Artifacts["failed"]>[number];

function AgentUpgrade({ h, ops, gate, disabled, title }: { h: Host; ops: Ops; gate: ReturnType<typeof useWriteGate>; disabled: boolean; title?: string }) {
  const name = h.name ?? "";
  const current = h.agent?.version ?? "";
  // Fetched by ReleasePick while the box is open; read here from the cache.
  const art = useArtifacts(name, false);
  const [picked, setPicked] = useState<string | null>(null);
  const [force, setForce] = useState(false);
  const items = art.data?.items ?? [];
  const failedHere = (v: string) => (art.data?.failed ?? []).find((f) => f.host === name && f.version === v);
  // Newest first: a smaller index was registered later.
  const at = (v: string) => items.findIndex((a) => a.version === v);
  const install = art.data?.installVersion ?? "";
  // Preselected only when the bundled version was registered after the
  // running one: never a downgrade, nor a guess when the running one is
  // not in the library.
  const fallback = install !== "" && at(current) >= 0 && at(install) >= 0 && at(install) < at(current) ? install : "";
  const version = picked ?? fallback;
  const failed = version ? failedHere(version) : undefined;
  const older = version !== "" && at(current) >= 0 && at(version) > at(current);
  const invalid =
    art.data === undefined
      ? "正在取程序库里的版本…"
      : items.length === 0
        ? "程序库里没有 agent 版本"
        : version === ""
          ? items.every((a) => a.version === current)
            ? "程序库里只有 agent 现在的版本"
            : "挑一个要升到的版本"
          : version === current
            ? `agent 已经是 ${current}`
            : failed && !force
              ? `${version} 在这台宿主机上失败过（${failed.reason}）：确定再试，勾上「再试一次」`
              : null;
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="升级 agent 程序"
      verb="升级"
      hint="从程序库挑一个版本换上；新版本进试用期，控制面连上才确认，没确认 agent 自己回滚"
      api="PUT /api/v1/hosts/{h}/agent-release"
      name={name}
      what="宿主机名"
      disabled={disabled}
      title={title}
      invalid={invalid}
      onOpen={() => {
        setPicked(null);
        setForce(false);
      }}
      consequences={
        <>
          <ul className="list-disc pl-5">
            <li>
              把程序传到宿主机，agent 换上新版本重启，进入试用期（600 秒）；控制面连上新版本才确认，没确认 agent 自己回滚到 {current || "原来的版本"}（03 第 3.4 节）
            </li>
            <li>升级在控制面后台跑，看这一页「agent」里的「升级」；结果是事件 CP_AGENT_UPGRADED 或 CP_AGENT_UPGRADE_FAILED</li>
            <li>失败了记进失败名单，同一个版本以后要勾「再试一次」才发</li>
            {older && (
              <li className="text-warning-text" data-testid="downgrade">
                {version} 比现在用的 {current} 登记得早：多半是降级
              </li>
            )}
          </ul>
          <PreChecks h={h} />
        </>
      }
      run={async () => {
        const a = await putAgentRelease(name, version, failed !== undefined && force);
        return { kind: "done", body: <UpgradeFollow host={name} version={a.version} from={current} /> };
      }}
    >
      <ReleasePick host={name} current={current} version={version} onPick={setPicked} failed={failed} force={force} onForce={setForce} />
    </ConfirmOp>
  );
}

function ReleasePick({
  host,
  current,
  version,
  onPick,
  failed,
  force,
  onForce,
}: {
  host: string;
  current: string;
  version: string;
  onPick: (v: string) => void;
  failed?: Failed;
  force: boolean;
  onForce: (v: boolean) => void;
}) {
  const art = useArtifacts(host, true);
  if (art.isError) return <p className="text-danger-text">取不到程序库：{art.error instanceof Error ? art.error.message : String(art.error)}</p>;
  if (!art.data) return <p className="text-muted-foreground">正在取程序库里的版本…</p>;
  const note = (a: Artifact) => {
    const f = (art.data.failed ?? []).find((x) => x.host === host && x.version === a.version);
    const tags = [
      a.version === current && "现在用的",
      a.version === art.data.installVersion && "控制面带的",
      f && `在这台失败过：${f.reason}`,
    ].filter(Boolean);
    return tags.length > 0 ? `（${tags.join("，")}）` : "";
  };
  return (
    <div className="space-y-3">
      <div className="space-y-1.5">
        <div className="text-sm font-medium">升到哪个版本</div>
        <Choose
          label="agent 版本"
          value={version}
          onValueChange={onPick}
          placeholder="挑一个版本"
          className="min-w-64 font-mono"
          items={(art.data.items ?? []).map((a) => ({ value: a.version ?? "", label: `${a.version}${note(a)}` }))}
        />
      </div>
      {failed && (
        <FieldLabel className="items-start font-normal text-warning-text">
          <Checkbox checked={force} onCheckedChange={(v) => onForce(v === true)} className="mt-0.5" />
          <span>
            再试一次（force）：{failed.version} 在 <Time at={failed.at} /> 失败过，原因 <code className="font-mono">{failed.reason}</code>
          </span>
        </FieldLabel>
      )}
    </div>
  );
}

/** The upgrade runs in the control plane's background: followed on the host. */
function UpgradeFollow({ host, version, from }: { host: string; version: string; from: string }) {
  const h = useHost(host);
  const running = h.data?.agentUpgrade?.running === true;
  useFollowing(running);
  const now = h.data?.agent?.version;
  return (
    <p data-testid="upgrade-follow" className={running ? "text-progress-text" : now === version ? "text-success-text" : "text-warning-text"}>
      {running
        ? `正在升级：${from} → ${version}`
        : now === version
          ? `已升到 ${version}`
          : `升级没在跑，agent 还是 ${now ?? "—"}：看事件 CP_AGENT_UPGRADE_FAILED`}
    </p>
  );
}

function Reinstall({ h, ops, gate, disabled, title }: { h: Host; ops: Ops; gate: ReturnType<typeof useWriteGate>; disabled: boolean; title?: string }) {
  const name = h.name ?? "";
  const none: ReinstallOptions = { renewCertificate: false, resetStore: false, bundledVersion: false };
  const [o, setO] = useState<ReinstallOptions>(none);
  const box = (k: keyof ReinstallOptions, label: string) => (
    <FieldLabel className="items-start font-normal">
      <Checkbox checked={o[k]} onCheckedChange={(v) => setO({ ...o, [k]: v === true })} className="mt-0.5" />
      <span>{label}</span>
    </FieldLabel>
  );
  return (
    <ConfirmOp
      ops={ops}
      gate={gate}
      label="重装 agent 程序"
      verb="重装"
      hint="控制面经 SSH 重装 agent，不走试用期；agent 坏了、起不来时用。宿主机停止写入时也能做"
      api="POST /api/v1/hosts/{h}/actions/reinstall-agent"
      name={name}
      what="宿主机名"
      disabled={disabled}
      title={title}
      onOpen={() => setO(none)}
      consequences={
        <>
          <ul className="list-disc pl-5">
            <li>控制面用自己的 SSH 密钥登上宿主机重装 agent，不走试用期（04 第 10.4 节）；本地库和密钥保留</li>
            <li>
              默认装 agent 现在的版本（{h.agent?.version || "还没读到"}）；平时升级用「升级 agent 程序」，这个在 agent 坏了、起不来时用
            </li>
            {o.resetStore && (
              <li className="text-warning-text">
                换新的本地库（旧的改名留在宿主机上）：没有结果的动作作废，全部声明重发；组的 SSH 主机密钥、验收结果、模板名到下次重装工作 VM 才有，删除额度从零计（03 第 3.5 节、09 第 3.4 节）
              </li>
            )}
          </ul>
          <PreChecks h={h} />
        </>
      }
      run={async (typed) => {
        const a = await reinstallAgent(name, typed, o);
        return { kind: "done", body: <ReinstallFollow host={name} version={a.version} /> };
      }}
    >
      <div className="space-y-2.5">
        <div className="text-sm font-medium">要的话再勾（默认都不勾）</div>
        {box("bundledVersion", "装控制面带的版本（agent 现在的版本本身坏了时用）")}
        {box("renewCertificate", "顺带重新签发 agent 的证书（证书过期、9443 连不上时用）")}
        {box("resetStore", "换新的本地库（本地库坏了时用）")}
      </div>
    </ConfirmOp>
  );
}

/** The reinstall runs over SSH in the background: its steps show on the host. */
function ReinstallFollow({ host, version }: { host: string; version: string }) {
  const h = useHost(host);
  const e = h.data?.enrollment;
  // What the host showed before this run (the cached page, a step of the
  // last run) says nothing about this one: only once it has been seen
  // running does "not running" mean it ended.
  const [seen, setSeen] = useState(false);
  if (e?.running && !seen) setSeen(true);
  useFollowing(!seen || e?.running === true);
  return (
    <div className="space-y-1" data-testid="reinstall-follow">
      <p>已发出重装，装 {version}；结果是事件 CP_AGENT_REINSTALLED</p>
      <p className={!seen || e?.running ? "text-progress-text" : e?.error ? "break-all text-danger-text" : "text-success-text"}>
        {!seen ? "等重装开始…" : e?.running ? `在跑：${e.step ?? ""}` : e?.error ? `停在 ${e.step ?? ""}：${e.error}` : `重装完：${e?.step ?? ""}`}
      </p>
    </div>
  );
}
