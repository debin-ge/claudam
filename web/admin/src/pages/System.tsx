// The system page (11 §5 "系统"): the controller, read-only, backups and
// their upload with every backup's record, the control plane's SSH public
// key, the agent versions it carries, this session and the others, and the
// audit log (the lists are in SystemLists).
import { useState } from "react";
import { CheckIcon, CopyIcon } from "lucide-react";
import { useBackupRemote, useSSHPublicKey, useStatus, useWhoAmI } from "../api/queries";
import { Fields, Loaded, None, PageHeader, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { BackupNow } from "./BackupNow";
import { BackupResult } from "./Overview";
import { AgentVersions, AuditLog, BackupRecords, SessionList } from "./SystemLists";

export function SystemPage() {
  const status = useStatus();
  const remote = useBackupRemote();
  const key = useSSHPublicKey();
  const who = useWhoAmI();
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied("ok");
    } catch {
      setCopied("failed");
    }
  }

  return (
    <>
      <PageHeader title="系统" description="控制面自己：版本和只读、备份和上传、SSH 公钥、带的 agent 版本、登录的会话、审计日志。" />

      <div className="grid gap-6 lg:grid-cols-2">
        <Section title="控制面">
          <Loaded q={status}>
            {(s) => (
              <Fields
                rows={[
                  ["标识", <code className="font-mono">{s.controller?.id}</code>],
                  ["代际", <code className="font-mono">{s.controller?.epochLabel}</code>],
                  ["版本", <code className="font-mono">{s.controller?.version}</code>],
                  [
                    "只读",
                    s.controller?.readOnly ? (
                      <span className="text-danger-text">
                        是：<span className="break-all">{s.controller.readOnly}</span>（09 第 3.1 节）
                      </span>
                    ) : (
                      <span className="text-success-text">否：接受改动</span>
                    ),
                  ],
                ]}
              />
            )}
          </Loaded>
        </Section>

        <Section title="当前的会话" description="这个浏览器登录用的会话">
          <Loaded q={who}>
            {(w) =>
              w.session ? (
                <Fields
                  rows={[
                    [
                      "范围",
                      w.session.scope === "read" ? (
                        <span>
                          只能看 <code className="font-mono text-xs text-muted-foreground">read</code>
                        </span>
                      ) : (
                        <span>
                          能操作 <code className="font-mono text-xs text-muted-foreground">operate</code>
                        </span>
                      ),
                    ],
                    ["标签", w.session.label ? <span className="break-all">{w.session.label}</span> : <None text="—" />],
                    ["登录于", <Time at={w.session.createdAt} />],
                    ["最长到", <Time at={w.session.expiresAt} />],
                    ["不用会在", <Time at={w.session.idleExpiresAt} />],
                  ]}
                />
              ) : (
                <None text="用的是管理令牌，不是会话" />
              )
            }
          </Loaded>
        </Section>
      </div>

      <Section title="备份" description="控制面数据库的备份；没有成功的备份，控制面坏了就恢复不了（09 第 8 节）">
        <Loaded q={status}>
          {(s) => (
            <Fields
              rows={[
                ["最近一次成功", s.backup?.lastOkAt ? <Time at={s.backup.lastOkAt} relative /> : <span className="font-medium text-danger-text">还没有成功的备份</span>],
                [
                  "最近一次",
                  s.backup?.lastAt ? (
                    <span>
                      <Time at={s.backup.lastAt} />
                      <BackupResult result={s.backup.lastResult} />
                    </span>
                  ) : (
                    <None text="—" />
                  ),
                ],
              ]}
            />
          )}
        </Loaded>
        <BackupNow />
      </Section>

      <Section title="备份记录" description="每一份备份和它的上传结果，新的在上">
        <BackupRecords />
      </Section>

      <Section title="备份上传" description="只能看：上传的配置经接口改（09 第 8 节）">
        <Loaded q={remote}>
          {(r) =>
            r === null ? (
              <None text="没配置：备份只在本机" />
            ) : (
              <Fields
                rows={[
                  ["地址", <code className="font-mono break-all">{r.endpoint}</code>],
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
            )
          }
        </Loaded>
      </Section>

      <Section title="控制面的 SSH 公钥" description="重新接入宿主机时，要手动加到宿主机的 /etc/pve/priv/authorized_keys（09 第 3.3 节）">
        <Loaded q={key}>
          {(k) => (
            <div className="space-y-2">
              <pre className="overflow-x-auto rounded-lg border bg-canvas p-3 font-mono text-xs break-all whitespace-pre-wrap">{k.trim()}</pre>
              <div className="flex items-center gap-2">
                <Button variant="outline" size="sm" onClick={() => void copy(k.trim())}>
                  {copied === "ok" ? <CheckIcon /> : <CopyIcon />}
                  复制公钥
                </Button>
                {copied === "ok" && <span className="text-xs text-success-text">已复制</span>}
                {copied === "failed" && <span className="text-xs text-danger-text">浏览器不让复制，请手动选中</span>}
              </div>
            </div>
          )}
        </Loaded>
      </Section>

      <Section title="有效的会话" description="所有还没过期的登录；撤销别的会话是第一档操作，只读时也能做">
        <SessionList />
      </Section>

      <Section title="控制面带的 agent 版本" description="登记在控制面的 agent 程序；接入宿主机和升级 agent 时从这里选">
        <AgentVersions />
      </Section>

      <Section title="审计日志" description="谁在什么时候改了什么，新的在上">
        <AuditLog />
      </Section>
    </>
  );
}
