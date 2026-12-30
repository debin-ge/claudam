import { useState } from "react";
import { CircleAlertIcon, KeyRoundIcon } from "lucide-react";
import type { Access, Environment } from "../../api/types";
import { Command } from "../../components/copy";
import { Mono, NumberedStep, Section } from "../../components/page";
import { Alert, AlertDescription, AlertTitle } from "../../components/ui/alert";
import { Button } from "../../components/ui/button";
import { Spinner } from "../../components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "../../components/ui/tabs";
import { commands, systems, type OS } from "../../lib/connect";

function thisSystem(): OS {
  const ua = navigator.userAgent;
  if (/Windows/.test(ua)) return "windows";
  if (/Linux|X11/.test(ua) && !/Android/.test(ua)) return "linux";
  return "mac";
}

/** Whether the steps below work at this moment. */
function Now({ env, access }: { env: Environment; access: Access }) {
  if (access.state === "Preparing")
    return (
      <Alert variant="progress">
        <Spinner aria-hidden />
        <AlertTitle>正在生效</AlertTitle>
        <AlertDescription>一般几秒钟，好了就能连。</AlertDescription>
      </Alert>
    );
  // The notices at the top of the page say the rest.
  if (access.state === "Unavailable" && env.state === "Ready" && env.power !== "Stopped")
    return (
      <Alert variant="warning">
        <CircleAlertIcon />
        <AlertTitle>现在连不上，我们在处理</AlertTitle>
        <AlertDescription>机器和磁盘上的东西都在。下面的命令不用改，过一会儿再试。</AlertDescription>
      </Alert>
    );
  return null;
}

export function ConnectCard({ env, access, onShowKey }: { env: Environment; access: Access; onShowKey: () => void }) {
  const [os, setOS] = useState<OS>(thisSystem);
  const { login, knownHosts, keySource } = access;
  if (login === null || knownHosts === null)
    return (
      <Section title="连接">
        <p className="text-muted-foreground">机器准备好以后，这里写着怎么连。</p>
      </Section>
    );
  if (keySource === null)
    return (
      <Section title="连接">
        <p className="text-muted-foreground">登录已经停用，谁都连不上。要重新用，在下面「登录密钥」里生成一把，或者换成自己的公钥。</p>
      </Section>
    );
  return (
    <Section title="连接" description="首次连接会自动记下这个环境的服务器身份。以后用同一条命令就能登录。">
      <Now env={env} access={access} />
      <Tabs value={os} onValueChange={(v) => setOS(v as OS)} className="gap-5">
        <TabsList aria-label="你的电脑" className="max-sm:w-full">
          {systems.map((s) => (
            <TabsTrigger key={s.value} value={s.value} className="px-4">
              {s.label}
            </TabsTrigger>
          ))}
        </TabsList>
        {systems.map((s) => {
          const c = commands(s.value, env.id, { login, knownHosts, keySource });
          const connect = <Command text={c.connect} what="连接命令" />;
          const run = `在${s.shell}里运行`;
          return (
            <TabsContent key={s.value} value={s.value}>
              {c.keyFile === null ? (
                <div className="space-y-2">
                  <p className="font-medium">{run}</p>
                  {connect}
                </div>
              ) : (
                <ol className="space-y-5">
                  <NumberedStep n={1} title="保存登录密钥">
                    {access.privateKeyStored ? (
                      <>
                        <p className="text-muted-foreground">
                          把私钥存成 <Mono>{c.keyFile}</Mono>。已经存好就直接连接。
                        </p>
                        <Button type="button" size="sm" variant="outline" onClick={onShowKey}>
                          <KeyRoundIcon />
                          看私钥
                        </Button>
                      </>
                    ) : (
                      <p className="text-muted-foreground">
                        确认你保存的私钥在 <Mono>{c.keyFile}</Mono>。平台已不再保留这把私钥，找不到就在下面「登录密钥」里重新生成。
                      </p>
                    )}
                  </NumberedStep>
                  <NumberedStep n={2} title={run}>
                    {connect}
                  </NumberedStep>
                </ol>
              )}
            </TabsContent>
          );
        })}
      </Tabs>
      <div className="border-t pt-4 text-muted-foreground">
        <div className="mb-1 font-medium text-foreground">连上以后</div>
        <ul className="list-disc space-y-1 pl-5">
          <li>
            这条连接只有终端：<Mono>scp</Mono>、<Mono>sftp</Mono>、端口转发、远程执行单条命令都用不了。拿文件请在机器里用 <Mono>git</Mono> 或 <Mono>curl</Mono>。
          </li>
          <li>不许跑隧道（cloudflared、ngrok、frp 之类）。要让外面能访问，{env.canManage ? "在下面「服务端口」里开" : "联系我们开端口"}。</li>
          {!env.canManage && <li>别在机器里关机：现在自己开不回来，要联系我们。</li>}
        </ul>
      </div>
    </Section>
  );
}
