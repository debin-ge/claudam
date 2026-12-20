// The system page's 备份上传 (11 §5 "系统", proposals/backup-remote-ui.md
// §4, §5): the configuration as stored, and configuring, changing, testing
// and turning it off. Second tier with reauthentication (11 §6): saving and
// turning off want backup-remote typed; the test does not, as it changes
// nothing. The secret access key is write-only: a password box never
// prefilled, kept only in the dialog's own state (no query or mutation
// cache, no URL), emptied when a save goes out and gone when the dialog
// closes; a test keeps it, to be saved next.
import { useEffect, useState, type ReactNode } from "react";
import { ApiError } from "../api/client";
import { deleteBackupRemote, putBackupRemote, testBackupRemote, type BackupRemoteAnswer, type BackupRemoteTestAnswer } from "../api/ops";
import { useBackupRemote } from "../api/queries";
import type { BackupRemote } from "../api/types";
import { ConfirmDialog, ConfirmOp } from "../components/confirm";
import { TextField } from "../components/form";
import { OpBar, OpError, OpOutcome, useFollowing, useOps, useWriteGate, type Gate, type Ops } from "../components/ops";
import { Fields, Loaded, None, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { FieldLabel } from "../components/ui/field";
import { Spinner } from "../components/ui/spinner";
import {
  checkRemote,
  CONFIRM_NAME,
  DEFAULT_PREFIX,
  DEFAULT_REGION,
  emptyRemote,
  firstRemoteProblem,
  fromRemote,
  isPlainHTTP,
  PLAIN_HTTP_RISK,
  REMOTE_FIELDS,
  remoteBody,
  type RemoteField,
  type RemoteFields,
} from "../lib/backupRemote";
import { BackupResult } from "./Overview";

const fieldNames: Record<RemoteField, string> = {
  endpoint: "地址",
  region: "区域",
  bucket: "存储桶",
  prefix: "前缀",
  pathStyle: "路径风格",
  accessKeyId: "访问密钥 ID",
  secretAccessKey: "秘密访问密钥",
};

export function BackupRemoteSection() {
  const remote = useBackupRemote();
  const gate = useWriteGate();
  const ops = useOps();
  return (
    <Section
      title="备份上传"
      description={`每份备份另传一份到兼容 S3 的存储（MinIO 也行）。配置、修改、关掉都要输入 ${CONFIRM_NAME} 确认，还要 5 分钟内输过一次性码（09 第 8 节）`}
    >
      <Loaded q={remote}>
        {(r) => (
          <div className="space-y-4">
            {r === null ? <None text="没配置：备份只在宿主机上" /> : <RemoteFieldsView r={r} />}
            <OpBar gate={gate} inline>
              <RemoteEdit ops={ops} gate={gate} current={r} />
              {r !== null && (
                <ConfirmOp
                  ops={ops}
                  gate={gate}
                  label="关掉上传"
                  api="DELETE /api/v1/system/backup-remote"
                  name={CONFIRM_NAME}
                  what="配置的名字"
                  consequences={
                    <ul className="list-disc pl-5">
                      <li>之后备份只在宿主机上，桶里已有的不动</li>
                      <li>配置和存着的秘密访问密钥一起删掉；以后要再传，重新配置</li>
                    </ul>
                  }
                  run={async (typed) => {
                    await deleteBackupRemote(typed);
                    return { kind: "done", body: <p className="text-success-text">已关掉上传：之后备份只在宿主机上，桶里已有的不动</p> };
                  }}
                />
              )}
            </OpBar>
          </div>
        )}
      </Loaded>
      <OpOutcome ops={ops} />
    </Section>
  );
}

function RemoteFieldsView({ r }: { r: BackupRemote }) {
  return (
    <Fields
      rows={[
        [
          "地址",
          <span>
            <code className="font-mono break-all">{r.endpoint}</code>
            {isPlainHTTP(r.endpoint ?? "") && <PlainHTTPRisk />}
          </span>,
        ],
        ["区域", <code className="font-mono">{r.region}</code>],
        ["存储桶", <code className="font-mono">{r.bucket}</code>],
        ["前缀", <code className="font-mono">{r.prefix}</code>],
        ["路径风格", r.pathStyle ? "是" : "否"],
        ["访问密钥 ID", <code className="font-mono break-all">{r.accessKeyId}</code>],
        ["秘密访问密钥", r.secretSet ? <Badge variant="neutral">已设（不显示）</Badge> : <span className="font-medium text-danger-text">没设</span>],
        [
          "配置",
          <span>
            第 {r.version} 版，改于 <Time at={r.updatedAt} />
          </span>,
        ],
        [
          "最近一次上传",
          r.lastAt ? (
            <span>
              <Time at={r.lastAt} />
              <BackupResult result={r.lastResult} />
              {r.lastObject && <code className="ml-2 font-mono text-xs break-all">{r.lastObject}</code>}
            </span>
          ) : (
            <None text="还没传过" />
          ),
        ],
      ]}
    />
  );
}

/** 配置… or 修改…: the button, and the dialog while it is open. */
function RemoteEdit({ ops, gate, current }: { ops: Ops; gate: Gate; current: BackupRemote | null }) {
  const [open, setOpen] = useState(false);
  const greyed = gate.disabled;
  // Greyed while open (read-only came): the dialog goes for good, so it
  // never comes back by itself with the fields filled before (as ConfirmOp).
  const [wasGreyed, setWasGreyed] = useState(greyed);
  if (greyed !== wasGreyed) {
    setWasGreyed(greyed);
    if (greyed) setOpen(false);
  }
  const verb = current === null ? "配置" : "修改";
  const heading = `${verb}备份上传`;
  return (
    <>
      <Button
        type="button"
        size="sm"
        variant="outline-danger"
        aria-expanded={open}
        disabled={greyed || ops.pending}
        title={gate.reason}
        onClick={() => setOpen(true)}
      >
        {verb}…
      </Button>
      {/* Mounted only while open: closing drops the whole form, the secret with it. */}
      {open && !greyed && (
        <RemoteDialog
          heading={heading}
          current={current}
          onClose={() => setOpen(false)}
          onSaved={(a) => {
            setOpen(false);
            void ops.run(heading, async () => ({ kind: "done", body: <Saved a={a} /> }));
          }}
        />
      )}
    </>
  );
}

interface Refusal {
  /** The field claudam-control named (details.field), shown under it. */
  field: RemoteField | null;
  error: unknown;
}

function refusal(err: unknown): Refusal {
  const f = err instanceof ApiError ? err.details.field : undefined;
  return { field: typeof f === "string" && (REMOTE_FIELDS as readonly string[]).includes(f) ? (f as RemoteField) : null, error: err };
}

function RemoteDialog({
  heading,
  current,
  onClose,
  onSaved,
}: {
  heading: string;
  current: BackupRemote | null;
  onClose: () => void;
  onSaved: (a: BackupRemoteAnswer) => void;
}) {
  const firstTime = current === null;
  const [f, setF] = useState<RemoteFields>(() => (current === null ? emptyRemote : fromRemote(current)));
  // The secret: here only, never prefilled.
  const [secret, setSecret] = useState("");
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [refused, setRefused] = useState<Refusal | null>(null);
  const [tested, setTested] = useState<BackupRemoteTestAnswer | null>(null);

  const p = checkRemote(f, secret, firstTime);
  const problem = firstRemoteProblem(p);

  /** A change drops the last test's answer and the refusal of that field. */
  const changed = (k: RemoteField) => {
    setTested(null);
    if (refused?.field === k) setRefused(null);
  };
  const set =
    <K extends keyof RemoteFields>(k: K) =>
    (v: RemoteFields[K]) => {
      setF({ ...f, [k]: v });
      changed(k);
    };

  const save = async () => {
    if (busy !== null || problem) return;
    const body = remoteBody(f, secret);
    // Emptied as the request goes out, whatever it answers.
    setSecret("");
    setBusy("save");
    setRefused(null);
    setTested(null);
    try {
      onSaved(await putBackupRemote(body));
    } catch (err) {
      setRefused(refusal(err));
      setBusy(null);
    }
  };

  const test = async () => {
    if (busy !== null || problem) return;
    setBusy("test");
    setRefused(null);
    setTested(null);
    try {
      setTested(await testBackupRemote(remoteBody(f, secret)));
    } catch (err) {
      setRefused(refusal(err));
    } finally {
      setBusy(null);
    }
  };

  /** What the page finds wrong (once something is typed), else what claudam-control refused. */
  const bad = (k: RemoteField, typed: boolean) => (typed && p[k] ? p[k] : refused?.field === k ? refusedText(refused.error) : undefined);

  return (
    <ConfirmDialog
      open
      heading={heading}
      label="保存"
      name={CONFIRM_NAME}
      what="配置的名字"
      api="PUT /api/v1/system/backup-remote"
      invalid={busy === "save" ? null : problem}
      blocked={busy !== null}
      onCancel={onClose}
      onConfirm={() => void save()}
      consequences={
        <ul className="list-disc pl-5">
          <li>保存后以后的每一份备份都传到这里，并马上在后台传最新一份</li>
          {isPlainHTTP(f.endpoint) ? (
            <li className="text-warning-text">{PLAIN_HTTP_RISK}</li>
          ) : (
            <li>https:// 的地址，证书要是公开信任的（控制面不加自定义的根证书）；也可以用 http://，但那是明文</li>
          )}
          <li>秘密访问密钥只写不读：保存后不再显示{firstTime ? "" : "；留空就沿用原来的"}</li>
          <li>
            「测试连接」按现在填的值写一个小的测试对象（<code className="font-mono">前缀 + claudam-connection-test</code>）再读回大小；不保存，不用输入 {CONFIRM_NAME}
          </li>
        </ul>
      }
      actions={
        <Button type="button" variant="outline" disabled={busy !== null || !!problem} onClick={() => void test()}>
          {busy === "test" && <Spinner aria-hidden />}
          测试连接
        </Button>
      }
      below={<Answer busy={busy} tested={tested} refused={refused} />}
    >
      <div className="space-y-4">
        <TextField
          label="地址"
          aria-label="地址"
          value={f.endpoint}
          onValueChange={set("endpoint")}
          mono
          placeholder="https://s3.example.com"
          aria-invalid={bad("endpoint", f.endpoint !== "") ? true : undefined}
          hint={<Hint bad={bad("endpoint", f.endpoint !== "")}>https://主机[:端口] 或 http://主机[:端口]，不带路径</Hint>}
        />
        {isPlainHTTP(f.endpoint) && <PlainHTTPRisk />}
        <div className="grid gap-4 sm:grid-cols-2">
          <TextField
            label="区域"
            aria-label="区域"
            value={f.region}
            onValueChange={set("region")}
            mono
            aria-invalid={bad("region", true) ? true : undefined}
            hint={<Hint bad={bad("region", true)}>缺省 {DEFAULT_REGION}；MinIO 一般就用它</Hint>}
          />
          <TextField
            label="存储桶"
            aria-label="存储桶"
            value={f.bucket}
            onValueChange={set("bucket")}
            mono
            aria-invalid={bad("bucket", f.bucket !== "") ? true : undefined}
            hint={<Hint bad={bad("bucket", f.bucket !== "")}>只放备份的桶</Hint>}
          />
        </div>
        <TextField
          label="前缀"
          aria-label="前缀"
          value={f.prefix}
          onValueChange={set("prefix")}
          mono
          aria-invalid={bad("prefix", true) ? true : undefined}
          hint={<Hint bad={bad("prefix", true)}>对象名前面加上它：空着，或以 / 结尾（缺省 {DEFAULT_PREFIX}）</Hint>}
        />
        <div className="space-y-1">
          <FieldLabel className="items-start font-normal">
            <Checkbox checked={f.pathStyle} onCheckedChange={(v) => set("pathStyle")(v === true)} className="mt-0.5" />
            <span>
              路径风格（地址/存储桶，不是存储桶.地址）<span className="ml-2 text-xs text-muted-foreground">MinIO 一般要勾</span>
            </span>
          </FieldLabel>
          {refused?.field === "pathStyle" && <p className="text-xs text-danger-text">{refusedText(refused.error)}</p>}
        </div>
        <TextField
          label="访问密钥 ID"
          aria-label="访问密钥 ID"
          value={f.accessKeyId}
          onValueChange={set("accessKeyId")}
          mono
          aria-invalid={bad("accessKeyId", f.accessKeyId !== "") ? true : undefined}
          hint={<Hint bad={bad("accessKeyId", f.accessKeyId !== "")}>只能写入和读取这个桶的那一把</Hint>}
        />
        <TextField
          label="秘密访问密钥"
          aria-label="秘密访问密钥"
          type="password"
          autoComplete="new-password"
          data-1p-ignore
          value={secret}
          onValueChange={(v) => {
            setSecret(v);
            changed("secretAccessKey");
          }}
          mono
          placeholder={firstTime ? "第一次配置要填" : "留空：沿用原来的"}
          aria-invalid={bad("secretAccessKey", secret !== "") ? true : undefined}
          hint={
            <Hint bad={bad("secretAccessKey", secret !== "")}>
              {firstTime ? "只写不读：保存后不再显示" : "留空：沿用原来的。只写不读：不显示原来的"}
            </Hint>
          }
        />
      </div>
    </ConfirmDialog>
  );
}

/** The risk of an http:// address, as text (11 §5 "系统"). */
function PlainHTTPRisk() {
  return (
    <p className="mt-1 text-xs text-warning-text" data-testid="plain-http-risk">
      {PLAIN_HTTP_RISK}
    </p>
  );
}

function refusedText(err: unknown): string {
  if (err instanceof ApiError) return `被拒：${err.message}（${err.code}）`;
  return err instanceof Error ? err.message : String(err);
}

function Hint({ children, bad }: { children: ReactNode; bad?: string }) {
  return (
    <div className="flex flex-wrap gap-x-3 text-xs font-normal">
      <span className="text-muted-foreground">{children}</span>
      {bad && <span className="text-danger-text">{bad}</span>}
    </div>
  );
}

/** Under the buttons: on its way, the test's answer, or the refusal. */
function Answer({ busy, tested, refused }: { busy: "save" | "test" | null; tested: BackupRemoteTestAnswer | null; refused: Refusal | null }) {
  if (busy !== null)
    return (
      <p className="flex items-center gap-2 text-progress-text" data-testid="remote-answer">
        <Spinner aria-hidden />
        {busy === "save" ? "正在保存…" : "正在测试连接…（最多等 30 秒）"}
      </p>
    );
  if (tested)
    return tested.result === "ok" ? (
      <p className="text-success-text" data-testid="remote-answer">
        连接正常：写入并读回了 <code className="font-mono break-all">{tested.object}</code>
      </p>
    ) : (
      <div className="space-y-1" data-testid="remote-answer">
        <p className="break-all text-danger-text">测试没通过：{tested.result}</p>
        <p className="text-muted-foreground">
          没保存，可以改了再试（测试的对象 <code className="font-mono break-all">{tested.object}</code>）
        </p>
      </div>
    );
  if (refused)
    return (
      <div data-testid="remote-answer">
        {refused.field !== null ? (
          <p className="text-danger-text">被拒：「{fieldNames[refused.field]}」不对，见上面那一格；没保存</p>
        ) : (
          <OpError error={refused.error} />
        )}
      </div>
    );
  return null;
}

/** How long the upload after a save is followed at 3 s. */
export const FOLLOW_UPLOAD_MS = 2 * 60_000;

/** PUT's answer, then the background upload it started, once it shows. */
function Saved({ a }: { a: BackupRemoteAnswer }) {
  const remote = useBackupRemote();
  const r = remote.data;
  const before = a.lastAt ?? null;
  const uploaded = r != null && r.version === a.version && (r.lastAt ?? null) !== before;
  const [late, setLate] = useState(false);
  useEffect(() => {
    if (uploaded) return;
    const t = setTimeout(() => setLate(true), FOLLOW_UPLOAD_MS);
    return () => clearTimeout(t);
  }, [uploaded]);
  useFollowing(!uploaded && !late);
  return (
    <div className="space-y-1" data-testid="remote-saved">
      <p className="text-success-text">已保存，正在后台上传最新一份</p>
      <p className="text-muted-foreground">
        第 {a.version} 版 · {a.endpoint}/{a.bucket}/{a.prefix}
      </p>
      {uploaded ? (
        <p>
          上传了：<Time at={r.lastAt} />
          <BackupResult result={r.lastResult} />
        </p>
      ) : late ? (
        <p className="text-warning-text">2 分钟还没有上传的结果：看上面的「最近一次上传」和事件 CP_BACKUP_UPLOAD_FAILED</p>
      ) : null}
    </div>
  );
}
