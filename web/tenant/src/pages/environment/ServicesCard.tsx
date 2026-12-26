import { useId, useState } from "react";
import { InfoIcon, PencilIcon, PlusIcon, WaypointsIcon } from "lucide-react";
import { Link } from "react-router";
import type { Environment, Protocol, ServicePort, ServiceSetting } from "../../api/types";
import { CopyButton } from "../../components/copy";
import { Box, BoxError, ConfirmButton, type Result } from "../../components/dialogs";
import { CheckField, TextField } from "../../components/form";
import { Mono, Row, Rows, Section, ToneBadge } from "../../components/page";
import { Alert, AlertDescription, AlertTitle } from "../../components/ui/alert";
import { Button } from "../../components/ui/button";
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "../../components/ui/empty";
import { RadioGroup, RadioGroupItem } from "../../components/ui/radio-group";
import { Spinner } from "../../components/ui/spinner";
import { MAX_NOTE, MAX_PORTS, portProblem, protocols } from "../../lib/ports";
import type { Tone } from "../../lib/labels";
import { useReauth } from "../../lib/reauth";

const setting = ({ port, protocol, plainHttp, note }: ServicePort): ServiceSetting => ({ port, protocol, plainHttp, note });

/** Opens a port, or changes an open one (then the number stays). */
function PortButton({ env, change, save, disabled }: { env: Environment; change?: ServicePort; save: (services: ServiceSetting[]) => Promise<Result>; disabled?: boolean }) {
  const reauth = useReauth();
  const name = useId();
  const [open, setOpen] = useState(false);
  const [port, setPort] = useState("");
  const [protocol, setProtocol] = useState<Protocol>("http");
  const [note, setNote] = useState("");
  const [plainHttp, setPlainHttp] = useState(false);
  const [agreed, setAgreed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Result>(null);

  const problem = change ? null : portProblem(port, env.services.map((s) => s.port));
  const longNote = [...note].length > MAX_NOTE;
  // Opening a port, or also taking http://, lets more in than before.
  const opensMore = !change || (plainHttp && !change.plainHttp);
  const ready = !problem && !longNote && (change !== undefined || agreed) && !busy;

  function start() {
    setPort(change ? String(change.port) : "");
    setProtocol(change?.protocol ?? "http");
    setNote(change?.note ?? "");
    setPlainHttp(change?.plainHttp ?? false);
    setAgreed(false);
    setError(null);
    setOpen(true);
  }

  async function submit() {
    if (!ready) return;
    if (opensMore && !(await reauth())) return;
    const next: ServiceSetting = { port: Number(port), protocol, plainHttp, note: note.trim() };
    setBusy(true);
    const failed = await save(change ? env.services.map((s) => (s.port === change.port ? next : setting(s))) : [...env.services.map(setting), next]);
    setBusy(false);
    setError(failed);
    if (failed === null) setOpen(false);
  }

  return (
    <>
      {change ? (
        <Button type="button" size="icon-sm" variant="ghost" aria-label={`改端口 ${change.port}`} title="改" onClick={start}>
          <PencilIcon />
        </Button>
      ) : (
        <Button type="button" size="sm" disabled={disabled} onClick={start}>
          <PlusIcon />
          开一个端口
        </Button>
      )}
      <Box
        open={open}
        onClose={() => setOpen(false)}
        icon={WaypointsIcon}
        title={change ? `改端口 ${change.port}` : "开一个端口"}
        description={change ? <span className="font-mono text-xs">{change.url ?? `端口 ${change.port}`}</span> : "开好之后给你一个 https 网址，对整个互联网开放。我们不在前面加登录。"}
        onSubmit={() => void submit()}
        footer={
          <>
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              取消
            </Button>
            <Button type="submit" disabled={!ready}>
              {busy && <Spinner aria-hidden />}
              {change ? "保存" : "开端口"}
            </Button>
          </>
        }
      >
        {!change && (
          <TextField
            label="端口号"
            mono
            inputMode="numeric"
            autoComplete="off"
            placeholder="3000"
            value={port}
            onValueChange={setPort}
            hint="你的服务在机器里听的端口，1024 到 65535"
            error={port !== "" ? problem : null}
            className="max-w-32"
          />
        )}
        <div className="space-y-2">
          <div id={`${name}-protocol`} className="text-sm font-medium">
            服务说的是
          </div>
          <RadioGroup aria-labelledby={`${name}-protocol`} value={protocol} onValueChange={(v) => setProtocol(v as Protocol)} className="gap-2.5">
            {protocols.map((p) => (
              <label key={p.value} className="flex items-start gap-2.5 text-sm">
                <RadioGroupItem value={p.value} className="mt-0.5" />
                <span>
                  {p.label}
                  <span className="block text-xs text-muted-foreground">{p.hint}</span>
                </span>
              </label>
            ))}
          </RadioGroup>
        </div>
        <TextField label="备注（可以不写）" autoComplete="off" placeholder="给自己看的，比如「文档预览」" value={note} onValueChange={setNote} error={longNote ? `最多 ${MAX_NOTE} 个字符` : null} />
        <div className="space-y-3 border-t pt-4">
          {(env.plainHttpAvailable || change?.plainHttp) && (
            <CheckField checked={plainHttp} onCheckedChange={setPlainHttp} label="也收 http://" hint="这样发的内容不加密，密钥也在内，路上谁都看得到" />
          )}
          {!change && <CheckField checked={agreed} onCheckedChange={setAgreed} label={<span className="font-medium">这个服务自己有登录或密钥，或者就是要公开</span>} />}
        </div>
        {error && <BoxError>{error}</BoxError>}
      </Box>
    </>
  );
}

/** A port that is not live is on its way while the environment changes, else the platform keeps it closed. */
function portState(env: Environment, { live }: ServicePort): { text: string; tone: Tone } {
  if (live) return { text: "已生效", tone: "success" };
  return env.state === "Updating" ? { text: "正在生效", tone: "progress" } : { text: "停着", tone: "warning" };
}

/** Without `save` the ports are only shown (12 §7). */
export function ServicesCard({ env, save }: { env: Environment; save?: (services: ServiceSetting[]) => Promise<Result> }) {
  const full = env.services.length >= MAX_PORTS;
  return (
    <Section
      title="服务端口"
      description={save ? `开着的端口各有一个网址，谁都能访问。最多 ${MAX_PORTS} 个，现在 ${env.services.length} 个。` : `开着的端口各有一个网址，谁都能访问${env.services.some((s) => s.meridian) ? "；Meridian 的那个要带密钥" : ""}。`}
      actions={save && <PortButton env={env} save={save} disabled={!env.canOpenPorts || full} />}
    >
      {save && !env.canOpenPorts && (
        <Alert variant="warning">
          <InfoIcon />
          <AlertTitle>暂时不能开新端口</AlertTitle>
          <AlertDescription>我们这边看得到原因，正在处理。已经开着的照常能用，也能关。</AlertDescription>
        </Alert>
      )}
      {env.services.length === 0 ? (
        <Empty className="border py-8">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <WaypointsIcon />
            </EmptyMedia>
            <EmptyTitle className="text-base">一个都没开</EmptyTitle>
            <EmptyDescription>从外面访问不到这台机器上的任何服务。</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <Rows label="开着的端口">
          {env.services.map((s) => (
            <Row
              key={s.port}
              title={
                <>
                  {s.url === null ? (
                    `端口 ${s.port}`
                  ) : s.meridian ? (
                    <span className="font-mono text-[0.92em]">{s.url}</span>
                  ) : (
                    <a href={s.url} target="_blank" rel="noreferrer" className="font-mono text-[0.92em] underline-offset-4 hover:underline">
                      {s.url}
                    </a>
                  )}
                  <ToneBadge tone={portState(env, s).tone}>{portState(env, s).text}</ToneBadge>
                </>
              }
              description={
                <>
                  {s.url === null ? "现在没有网址" : `端口 ${s.port}`}
                  {s.note && ` · ${s.note}`}
                  {s.plainHttp && <span className="text-warning-text"> · 也收 http://，不加密</span>}
                  {s.meridian && (
                    <>
                      {" · "}Meridian，要带{" "}
                      <Link to={`/api-keys?env=${env.id}`} className="underline underline-offset-4">
                        API 密钥
                      </Link>
                    </>
                  )}
                </>
              }
              actions={
                <>
                  {s.url !== null && <CopyButton iconOnly variant="ghost" text={s.url} what={`端口 ${s.port} 的网址`} />}
                  {save && (
                    <>
                      <PortButton env={env} change={s} save={save} />
                      <ConfirmButton
                        label="关掉"
                        title={`关掉端口 ${s.port}？`}
                        confirmLabel="关掉"
                        run={() => save(env.services.filter((o) => o.port !== s.port).map(setting))}
                      >
                        <p>这个网址马上打不开，已经连着的一两分钟内断。机器里的服务不受影响，以后可以再开。</p>
                      </ConfirmButton>
                    </>
                  )}
                </>
              }
            />
          ))}
        </Rows>
      )}
      <div className="text-muted-foreground">
        <div className="mb-1 font-medium text-foreground">网址打不开时看这几条</div>
        <ul className="list-disc space-y-1 pl-5">
          {save && (
            <li>
              服务要听 <Mono>0.0.0.0</Mono>，只听 <Mono>127.0.0.1</Mono> 不行。
            </li>
          )}
          <li>125 秒没有任何回应会被切断，耗时长的请用流式返回。</li>
          <li>一次上传最多 100 MB。</li>
          <li>流量经过 Cloudflare，在那里解密。</li>
        </ul>
      </div>
    </Section>
  );
}
