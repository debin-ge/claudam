// POST /api/v1/system/backup: taken while read-only too (11 §6, 06 M9 "只读").
import { DatabaseBackupIcon } from "lucide-react";
import { backupNow } from "../api/ops";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { Fields } from "../components/status";
import { BackupResult } from "./Overview";

function size(bytes: number | undefined): string {
  if (bytes === undefined) return "—";
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MiB`;
}

export function BackupNow() {
  const gate = useWriteGate({ readOnlyOK: true });
  const ops = useOps();
  return (
    <div>
      <OpBar gate={gate}>
        <OpButton
          ops={ops}
          gate={gate}
          label="立即备份控制面"
          verb="备份"
          icon={<DatabaseBackupIcon />}
          hint="把控制面的数据库导出、加密成一个文件存到本机；配置了上传就再传一份。不打断任何组，控制面只读时也能做"
          run={async () => {
            const r = await backupNow();
            return {
              kind: "done",
              body: (
                <Fields
                  rows={[
                    ["文件", <code className="font-mono break-all">{r.path}</code>],
                    ["sha256", <code className="font-mono text-xs break-all">{r.sha256}</code>],
                    ["大小", size(r.sizeBytes)],
                    [
                      "上传",
                      r.remote ? (
                        <span>
                          <code className="font-mono break-all">{r.remote.object}</code>
                          <BackupResult result={r.remote.result} />
                        </span>
                      ) : (
                        "没传（没配置上传，或控制面只读）"
                      ),
                    ],
                  ]}
                />
              ),
            };
          }}
        />
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}
