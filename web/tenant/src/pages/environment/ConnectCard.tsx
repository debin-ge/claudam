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
    <Section title="连接" description="在自己的电脑上按顺序操作。设置好后，以后直接用最后一条命令连接。">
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
          const first = c.keyFile === null ? 0 : 1;
          return (
            <TabsContent key={s.value} value={s.value}>
              <ol className="space-y-5">
                {c.keyFile !== null && (
                  <NumberedStep n={1} title="保存登录密钥">
                    {access.privateKeyStored ? (
                      <>
                        <p className="text-muted-foreground">
                          把私钥复制下来，存成 <Mono>{c.keyFile}</Mono>。{c.protect !== null && <>再在{s.shell}里运行下面这条，SSH 才肯用它。</>}
                        </p>
                        <Button type="button" size="sm" variant="outline" onClick={onShowKey}>
                          <KeyRoundIcon />
                          看私钥
                        </Button>
                      </>
                    ) : (
                      <p className="text-muted-foreground">我们这边已经没有私钥了，用你自己存的那一份。找不到就在下面「登录密钥」里重新生成。</p>
                    )}
                    {c.protect !== null && <Command text={c.protect} what="保护密钥文件的命令" />}
                  </NumberedStep>
                )}
                <NumberedStep n={first + 1} title="记下服务器的身份">
                  <p className="text-muted-foreground">SSH 按环境编号核对服务器身份。首次使用新命令前，先运行下面这条。以前按地址和端口保存的记录可以保留。</p>
                  <Command text={c.trust} what="记下服务器的命令" />
                </NumberedStep>
                <NumberedStep n={first + 2} title="连接">
                  <Command text={c.connect} what="连接命令" />
                </NumberedStep>
              </ol>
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
