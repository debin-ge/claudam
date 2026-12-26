import { useCallback, useEffect, useState } from "react";
import { EyeIcon, KeyRoundIcon, PlusIcon, RefreshCwIcon, Trash2Icon } from "lucide-react";
import type { ApiKey, Meridian } from "../api/types";
import { WriteToUs } from "../components/contact";
import { Command, CopyButton } from "../components/copy";
import { Box, BoxError } from "../components/dialogs";
import { TextField } from "../components/form";
import { Fields, Mono, Row, Rows, Section, Time, ToneBadge } from "../components/page";
import { Alert, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../components/ui/empty";
import { Spinner } from "../components/ui/spinner";
import { useCountdown } from "../lib/countdown";
import type { Tone } from "../lib/labels";
import { useReauth } from "../lib/reauth";
import { HowToRun } from "./ForEnvironment";

const SHOWN_SECONDS = 60;
const MAX_NAME = 48;

export type KeyOperation = { kind: "create"; name: string } | { kind: "rotate" | "reveal" | "delete"; key: ApiKey };
export type KeyAnswer = { kind: "deleted" } | { kind: "value"; name: string; value: string } | { kind: "failed"; error: string };

const operations: Record<KeyOperation["kind"], { title: string; confirm: string; done: string | null }> = {
  create: { title: "创建 API 密钥", confirm: "创建", done: "建好了" },
  rotate: { title: "轮换 API 密钥", confirm: "轮换", done: "换好了，旧的已经失效" },
  reveal: { title: "查看 API 密钥", confirm: "显示密钥", done: null },
  delete: { title: "删除 API 密钥", confirm: "删除", done: "删掉了" },
};

const states: Record<Meridian["state"], { text: string; tone: Tone }> = {
  NotSet: { text: "还没开", tone: "neutral" },
  Preparing: { text: "正在打开，要一两分钟", tone: "progress" },
  Ready: { text: "能用", tone: "success" },
  Closed: { text: "暂时停着", tone: "warning" },
};

function Entrance({ meridian: { state, baseUrl }, contact }: { meridian: Meridian; contact: string | null }) {
  const { text, tone } = states[state];
  return (
    <Section title="接入信息" description="把接入地址和一把密钥填进你的应用，就能用这个环境里的 Meridian。">
      <Fields
        rows={[
          [
            "接入地址",
            baseUrl === null ? (
              "现在没有"
            ) : (
              <span className="inline-flex max-w-full items-center gap-1">
                <span className="min-w-0 font-mono wrap-anywhere">{baseUrl}</span>
                <CopyButton iconOnly variant="ghost" text={baseUrl} what="接入地址" />
              </span>
            ),
          ],
          ["入口", <ToneBadge tone={tone}>{text}</ToneBadge>],
        ]}
      />
      {state === "NotSet" && (
        <p>
          这个环境还没有开 Meridian 入口，开了才能创建密钥。要开，<WriteToUs contact={contact} />。
        </p>
      )}
      {state === "Closed" && (
        <p>
          入口停着的时候，密钥都用不了，已经建好的还在。有疑问<WriteToUs contact={contact} />。
        </p>
      )}
      {baseUrl !== null && (
        <div className="space-y-2">
          <p className="text-muted-foreground">比如在你自己电脑上用 Claude Code，先在终端里设这两行，把后一行换成你的密钥：</p>
          <Command text={`export ANTHROPIC_BASE_URL=${baseUrl}\nexport ANTHROPIC_AUTH_TOKEN=你的密钥`} what="示例" />
          <p className="text-muted-foreground">
            用 OpenAI 格式的应用，地址后面加上 <Mono>/v1</Mono>。
          </p>
        </div>
      )}
      <div className="border-t pt-4 text-muted-foreground">
        <div className="mb-1 font-medium text-foreground">机器里的 Meridian 要这样跑</div>
        <HowToRun />
        <p className="mt-2">
          登录和换订阅，在机器的终端里用 <Mono>meridian profile</Mono> 做。它的管理页面从外面打不开。
        </p>
      </div>
    </Section>
  );
}

/** A key's value, for 60 seconds, and only while the page is seen (13 §4). Mounted only while shown. */
function Value({ name, value, onClose }: { name: string; value: string; onClose: () => void }) {
  const left = useCountdown(SHOWN_SECONDS, onClose);
  useEffect(() => {
    const check = () => document.hidden && onClose();
    document.addEventListener("visibilitychange", check);
    window.addEventListener("pagehide", onClose);
    return () => {
      document.removeEventListener("visibilitychange", check);
      window.removeEventListener("pagehide", onClose);
    };
  }, [onClose]);
  return (
    <Box
      open
      onClose={onClose}
      icon={KeyRoundIcon}
      title={name}
      description={`谁拿到它，谁就能用你的 Meridian。${left} 秒后自动关上，以后可以再看。`}
      footer={
        <>
          <Button variant="outline" type="button" onClick={onClose}>
            关上
          </Button>
          <CopyButton size="default" text={value} what="API 密钥" />
        </>
      }
    >
      <code className="block rounded-lg border bg-muted/50 p-3 font-mono text-sm select-all wrap-anywhere">{value}</code>
    </Box>
  );
}

function used({ lastUsedAt, rotatedAt }: ApiKey) {
  if (lastUsedAt !== null)
    return (
      <>
        最后使用 <Time at={lastUsedAt} />
      </>
    );
  return rotatedAt === null ? "从未使用" : "轮换后没用过";
}

/** The keys of one environment. Give it the environment as its key: what is open goes with it. */
export function ApiKeysPage({ meridian, apiKeys, contact, run }: { meridian: Meridian; apiKeys: ApiKey[]; contact: string | null; run: (operation: KeyOperation) => Promise<KeyAnswer> }) {
  const reauth = useReauth();
  const [op, setOp] = useState<KeyOperation | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [shown, setShown] = useState<{ name: string; value: string } | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const hide = useCallback(() => setShown(null), []);

  const open = meridian.state === "Ready" || meridian.state === "Preparing";
  const full = apiKeys.length >= meridian.maxKeys;
  const count = `${apiKeys.length} / ${meridian.maxKeys} 把`;
  const nameLength = op?.kind === "create" ? [...op.name.trim()].length : 1;

  function start(next: KeyOperation | null) {
    setNotice(null);
    setError(null);
    setOp(next);
  }

  async function submit() {
    if (op === null || busy || nameLength === 0 || nameLength > MAX_NAME) return;
    if (!(await reauth())) return;
    setBusy(true);
    setError(null);
    const answer = await run(op.kind === "create" ? { ...op, name: op.name.trim() } : op);
    setBusy(false);
    if (answer.kind === "failed") {
      setError(answer.error);
      return;
    }
    setOp(null);
    setNotice(operations[op.kind].done);
    if (answer.kind === "value") setShown(answer);
  }

  return (
    <>
      {notice && (
        <Alert role="status" variant="success">
          <AlertTitle>{notice}</AlertTitle>
        </Alert>
      )}
      <Entrance meridian={meridian} contact={contact} />
      <Section
        title="密钥"
        description={!open ? `${count}。入口${meridian.state === "NotSet" ? "开了才能创建" : "停着的时候不能创建和轮换"}。` : full ? `${count}，满了。删掉不用的才能再建。` : `${count}。给每个应用单独建一把，换和删都不影响别的。`}
        actions={
          <Button type="button" size="sm" disabled={!open || full} onClick={() => start({ kind: "create", name: "" })}>
            <PlusIcon />
            创建
          </Button>
        }
      >
        {apiKeys.length === 0 ? (
          <Empty className="border py-8">
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <KeyRoundIcon />
              </EmptyMedia>
              <EmptyTitle className="text-base">一把都没有</EmptyTitle>
              <EmptyDescription>没有密钥，谁都用不了这个 Meridian。</EmptyDescription>
            </EmptyHeader>
          </Empty>
        ) : (
          <Rows label="密钥">
            {apiKeys.map((key) => (
              <Row
                key={key.id}
                title={
                  <>
                    {key.name}
                    <code className="font-mono text-xs font-normal text-muted-foreground">…{key.suffix}</code>
                  </>
                }
                description={
                  <>
                    <Time at={key.createdAt} /> 创建
                    {key.rotatedAt !== null && (
                      <>
                        {" · "}
                        <Time at={key.rotatedAt} /> 轮换
                      </>
                    )}
                    {" · "}
                    {used(key)}
                  </>
                }
                actions={
                  <>
                    <Button type="button" size="sm" variant="outline" onClick={() => start({ kind: "reveal", key })}>
                      <EyeIcon />
                      查看
                    </Button>
                    <Button type="button" size="sm" variant="outline" disabled={!open} onClick={() => start({ kind: "rotate", key })}>
                      <RefreshCwIcon />
                      轮换
                    </Button>
                    <Button type="button" size="sm" variant="outline-danger" onClick={() => start({ kind: "delete", key })}>
                      <Trash2Icon />
                      删除
                    </Button>
                  </>
                }
              />
            ))}
          </Rows>
        )}
      </Section>
      {op !== null && (
        <Box
          open
          onClose={() => !busy && start(null)}
          icon={op.kind === "delete" ? Trash2Icon : KeyRoundIcon}
          danger={op.kind === "delete"}
          title={operations[op.kind].title}
          description={op.kind === "create" ? "取一个认得出的名字，比如用它的应用。" : `${op.key.name} · 尾号 ${op.key.suffix}`}
          onSubmit={() => void submit()}
          footer={
            <>
              <Button type="button" variant="outline" disabled={busy} onClick={() => start(null)}>
                取消
              </Button>
              <Button type="submit" disabled={busy || nameLength === 0 || nameLength > MAX_NAME} variant={op.kind === "delete" ? "danger" : "default"}>
                {busy && <Spinner aria-hidden />}
                {operations[op.kind].confirm}
              </Button>
            </>
          }
        >
          {op.kind === "create" && <TextField label="名称" autoComplete="off" placeholder="开发电脑" value={op.name} onValueChange={(name) => setOp({ kind: "create", name })} error={nameLength > MAX_NAME ? `最多 ${MAX_NAME} 个字符` : null} />}
          {op.kind === "rotate" && <p>换一个新值，旧的马上失效。用它的应用要跟着换成新的，才能接着用。</p>}
          {op.kind === "reveal" && <p>会显示 60 秒。先看看旁边有没有别人看着屏幕。</p>}
          {op.kind === "delete" && <p>用它的应用马上用不了 Meridian，别的密钥不受影响。删了找不回来。</p>}
          {error && <BoxError>{error}</BoxError>}
        </Box>
      )}
      {shown !== null && <Value name={shown.name} value={shown.value} onClose={hide} />}
    </>
  );
}
