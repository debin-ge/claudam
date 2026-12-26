// Templates (11 §6): retry a stuck one (first tier); declare a new one
// behind the typed host name, retire one behind its own (second tier).
import { useState, type FormEvent } from "react";
import { createTemplate, deleteTemplate, templateRetry, type CreateTemplateBody } from "../api/ops";
import { useHosts } from "../api/queries";
import type { TemplateRow } from "../api/types";
import { ConfirmDialog, ConfirmOp } from "../components/confirm";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { ChooseField, TextField } from "../components/form";
import { Button } from "../components/ui/button";
import { RotateCcwIcon } from "lucide-react";

type Role = "Gateway" | "Work" | "Access";

/**
 * POST /api/v1/templates. The control plane picks the name, VMID and build
 * address. Gateway needs sing-box (URL and checksum), the others must not
 * carry it; a Work image without checksum takes SHA256SUMS next to it.
 */
export function CreateTemplate() {
  const hosts = useHosts();
  const [host, setHost] = useState("");
  const [role, setRole] = useState<Role>("Gateway");
  const [image, setImage] = useState({ url: "", checksum: "" });
  const [singBox, setSingBox] = useState({ url: "", checksum: "" });
  const names = (hosts.data?.hosts ?? []).map((h) => h.name ?? "");
  const chosen = host || names[0] || "";
  const gate = useWriteGate({ host: chosen || null });
  const ops = useOps();
  const [asking, setAsking] = useState(false);

  const missing = (() => {
    if (!chosen) return "先选宿主机";
    if (!image.url.trim()) return "要填镜像地址";
    if (role !== "Work" && !image.checksum.trim()) return "网关和接入点的镜像要填校验和";
    if (role === "Gateway" && (!singBox.url.trim() || !singBox.checksum.trim())) return "网关模板要填 sing-box 的地址和校验和";
    return null;
  })();

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (missing || gate.disabled) return;
    setAsking(true);
  };

  const send = () => {
    setAsking(false);
    if (missing) return;
    const body: CreateTemplateBody = {
      host: chosen,
      role,
      image: { url: image.url.trim(), ...(image.checksum.trim() && { checksum: image.checksum.trim() }) },
      ...(role === "Gateway" && { singBox: { url: singBox.url.trim(), checksum: singBox.checksum.trim() } }),
    };
    void ops.run(`建 ${role} 模板`, async () => {
      const r = await createTemplate(body);
      return {
        kind: "done",
        body: (
          <p className="text-success-text">
            已声明 <code>{r.name}</code>（{r.host}，第 {r.generation} 版）：在下面的列表里等它 Ready
          </p>
        ),
      };
    });
  };

  const field = (label: string, value: string, set: (v: string) => void, placeholder: string, hint?: string) => (
    <TextField label={label} value={value} onValueChange={set} placeholder={placeholder} hint={hint} mono />
  );

  return (
    <form onSubmit={submit} className="space-y-4 text-sm" aria-label="建模板">
      <div className="flex flex-wrap gap-4">
        <ChooseField label="宿主机" value={chosen} onValueChange={setHost} items={names.map((n) => ({ value: n, label: n }))} triggerClassName="font-mono" />
        <ChooseField
          label="角色"
          value={role}
          onValueChange={(v) => setRole(v as Role)}
          items={[
            { value: "Gateway", label: <>网关 <code className="text-xs text-muted-foreground">Gateway</code></> },
            { value: "Work", label: <>工作 VM <code className="text-xs text-muted-foreground">Work</code></> },
            { value: "Access", label: <>接入点 <code className="text-xs text-muted-foreground">Access</code></> },
          ]}
          hint="网关、工作 VM、接入点各用各的模板"
        />
      </div>
      <div className="grid gap-4 md:grid-cols-2">
        {field("镜像地址", image.url, (url) => setImage({ ...image, url }), "https://…/image.qcow2")}
        {field(
          "镜像校验和",
          image.checksum,
          (checksum) => setImage({ ...image, checksum }),
          "sha256:…",
          role === "Work" ? "可不填：取镜像旁边的 SHA256SUMS" : role === "Access" ? "接入点的镜像同网关模板（09 第 9.1 节）" : undefined,
        )}
        {role === "Gateway" && (
          <>
            {field("sing-box 地址", singBox.url, (url) => setSingBox({ ...singBox, url }), "https://…/sing-box.tar.gz")}
            {field("sing-box 校验和", singBox.checksum, (checksum) => setSingBox({ ...singBox, checksum }), "sha256:…")}
          </>
        )}
      </div>
      <OpBar gate={gate} inline>
        <Button type="submit" size="sm" disabled={gate.disabled || ops.pending || missing !== null}>
          建模板…
        </Button>
        {missing && <span className="text-xs text-muted-foreground">还不能建：{missing}</span>}
      </OpBar>
      <OpOutcome ops={ops} />
      <ConfirmDialog
        open={asking && !gate.disabled}
        label="建模板"
        name={chosen}
        what="宿主机名"
        api="POST /api/v1/templates"
        blocked={ops.pending}
        consequences={
          <ul className="list-disc space-y-1 pl-5">
            <li>
              宿主机 {chosen} 从 <code className="break-all">{image.url.trim()}</code> 下载镜像，建成{role === "Gateway" ? "网关" : role === "Work" ? "工作 VM" : "接入点"}模板
            </li>
            <li>以后用它建的每一台 VM 都从这个镜像开始：先确认地址和校验和是你要的</li>
            <li>建好之后不会自动启用，已有的组不变</li>
          </ul>
        }
        onConfirm={send}
        onCancel={() => setAsking(false)}
      />
    </form>
  );
}

/** retry {scope: Steps} for one template. */
export function TemplateRetry({ t }: { t: TemplateRow }) {
  const host = t.host ?? "";
  const gate = useWriteGate({ host });
  const ops = useOps();
  return (
    <div className="flex flex-col items-start gap-2 md:items-end">
      <OpBar gate={gate} inline>
        <OpButton
          ops={ops}
          gate={gate}
          label="重试失败的步骤"
          title="让 agent 从卡住的那一步重新做"
          icon={<RotateCcwIcon />}
          run={async () => ({ kind: "action", actionId: (await templateRetry(t.name ?? "", host)).actionId })}
        />
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

/**
 * Retire a template (second tier, the name typed). Greyed with the reason
 * while it is used or a default: the API answers 409 then (03 §4.4).
 */
export function TemplateDelete({ t }: { t: TemplateRow }) {
  const host = t.host ?? "";
  const name = t.name ?? "";
  const gate = useWriteGate({ host });
  const ops = useOps();
  const used = t.usedBy?.tenants ?? 0;
  const ap = t.usedBy?.accessPoint ?? null;
  const why =
    used > 0 ? `${used} 组用着，不能删` : ap ? `接入点 ${ap} 用着，不能删` : t.default ? "是这台宿主机的默认模板：先在宿主机详情换默认，再删" : undefined;
  return (
    <div className="flex flex-col items-start gap-1.5 md:items-end">
      <OpBar gate={gate} inline>
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="删除模板"
          name={name}
          what="模板名"
          disabled={!!why}
          title={why}
          api="DELETE /api/v1/templates/{name}"
          consequences={
            <ul className="list-disc pl-5">
              <li className="text-danger-text">
                宿主机 {host} 上的这个模板（VM {t.vmid}）删掉，不能恢复；以后要用同样的镜像，得重新建（名字是新的）
              </li>
              <li>以后开通、重建、重装都不能再选它</li>
            </ul>
          }
          run={async () => ({ kind: "generation", generation: (await deleteTemplate(name, host)).generation })}
        />
        {why && <span className="text-xs text-muted-foreground">{why}</span>}
      </OpBar>
      <OpOutcome ops={ops} observed={t.status?.observedGeneration} />
    </div>
  );
}
