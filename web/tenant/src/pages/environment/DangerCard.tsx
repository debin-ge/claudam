import { useState } from "react";
import { ClockIcon } from "lucide-react";
import type { Environment, SoftwareItem } from "../../api/types";
import { ConfirmButton, type Result } from "../../components/dialogs";
import { SoftwareChecks } from "../../components/form";
import { Row, Rows, Section, Time } from "../../components/page";
import { Alert, AlertDescription, AlertTitle } from "../../components/ui/alert";
import { useReauth } from "../../lib/reauth";
import { installOrder } from "../../lib/software";

export function DangerCard({ env, software, reset }: { env: Environment; software: SoftwareItem[]; reset: (software: string[]) => Promise<Result> }) {
  const reauth = useReauth();
  const [chosen, setChosen] = useState(env.software);
  const blocked = env.resetAvailableAt;
  const left = env.resetsLeft ?? 0;
  return (
    <Section title="危险操作" danger>
      {blocked && (
        <Alert variant="warning">
          <ClockIcon />
          <AlertTitle>
            <Time at={blocked} /> 以后才能重装
          </AlertTitle>
          <AlertDescription>{left === 0 ? "24 小时内最多重装 2 次，已经用完。" : "现在排不上，到时候再来。"}</AlertDescription>
        </Alert>
      )}
      <Rows>
        <Row
          title="重装"
          description={
            <>
              磁盘上的东西全部清空，装回刚拿到时的样子，没有备份，不能撤销。编号、登录密钥、连接命令、出口 IP、开着的端口都不变。
              {!blocked && <span className="block pt-1">24 小时内还能重装 {left} 次。</span>}
            </>
          }
          actions={
            <ConfirmButton
              label="重装"
              variant="outline-danger"
              danger
              disabled={blocked !== undefined}
              title="清空并重装？"
              confirmLabel="清空并重装"
              typeToConfirm={{ what: "编号", value: env.id }}
              onOpen={() => setChosen(env.software)}
              run={async () => ((await reauth()) ? reset(installOrder(software, chosen)) : "没有确认是你本人，什么都没改")}
            >
              <Alert variant="danger">
                <AlertDescription className="text-foreground">
                  <ul className="list-disc space-y-0.5 pl-5">
                    <li>磁盘上的东西全部没有，找不回来</li>
                    <li>连着的会话马上断开，服务停到重装完</li>
                  </ul>
                </AlertDescription>
              </Alert>
              {software.length > 0 && (
                <div className="space-y-1.5">
                  <div className="text-sm font-medium">重装后先装好这些</div>
                  <SoftwareChecks items={software} chosen={chosen} onChange={setChosen} />
                </div>
              )}
            </ConfirmButton>
          }
        />
      </Rows>
    </Section>
  );
}
