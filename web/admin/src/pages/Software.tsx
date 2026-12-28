// Install items (11 §5 "安装项", 03 §4.10): the list, each script on
// request, and creating, changing and deleting one behind its typed name
// (second tier, 11 §6). The editor marks what 02 §4.3 does not take as it
// is typed; claudam-control checks again, secret patterns included.
import { useId, useState, type ReactNode } from "react";
import { ChevronRightIcon } from "lucide-react";
import { deleteSoftware, putSoftware, type SoftwareAnswer } from "../api/ops";
import { useSoftwareItem, useSoftwareList } from "../api/queries";
import type { SoftwareItem, SoftwareItemFull } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { OpBar, OpError, OpOutcome, useOps, useWriteGate, type Ops } from "../components/ops";
import { TextField } from "../components/form";
import { Fields, Loaded, None, PageHeader, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Checkbox } from "../components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "../components/ui/collapsible";
import { Field, FieldLabel, FieldLegend, FieldSet } from "../components/ui/field";
import { Spinner } from "../components/ui/spinner";
import { Textarea } from "../components/ui/textarea";
import {
  badChars,
  checkItem,
  DESCRIPTION_MAX,
  leadsTo,
  SCRIPT_MAX,
  size,
  TIMEOUT_DEFAULT,
  TIMEOUT_MAX,
  TIMEOUT_MIN,
  utf8Bytes,
  VERIFY_MAX,
  type ItemFields,
} from "../lib/software";

export function SoftwarePage() {
  const list = useSoftwareList();
  const ops = useOps();
  const items = list.data?.items ?? [];
  return (
    <>
      <PageHeader
        title="安装项"
        description="开通或重装时选了的组，交付之前在工作 VM 里以 root 按次序执行脚本，再跑核对命令。脚本是明文，不要放密钥；改了不影响已经有声明的组。"
      />
      <Section title="新建">
        <CreateItem items={items} />
      </Section>
      <Section title={list.data ? `安装项 (${items.length})` : "安装项"} description="改和删都要输入安装项的名字确认">
        <OpOutcome ops={ops} />
        <Loaded q={list}>
          {() =>
            items.length === 0 ? (
              <None text="还没有安装项：在上面新建" />
            ) : (
              <ul className="divide-y">
                {items.map((it) => (
                  <Item key={it.name} it={it} items={items} ops={ops} />
                ))}
              </ul>
            )
          }
        </Loaded>
      </Section>
    </>
  );
}

function Item({ it, items, ops }: { it: SoftwareItem; items: SoftwareItem[]; ops: Ops }) {
  const [shown, setShown] = useState(false);
  const full = useSoftwareItem(it.name, shown);
  return (
    <li className="grid gap-x-6 gap-y-2 py-4 text-sm first:pt-0 last:pb-0 md:grid-cols-[minmax(0,1fr)_auto]" aria-label={it.name}>
      <div className="min-w-0 space-y-2">
        <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          <span className="font-mono font-semibold">{it.name}</span>
          <Badge variant="outline">第 {it.revision} 版</Badge>
          {it.usedBy > 0 ? <Badge variant="secondary">{it.usedBy} 组选着</Badge> : <span className="text-muted-foreground">没有组选</span>}
          <span className="text-xs text-muted-foreground">
            改于 <Time at={it.updatedAt} />
          </span>
        </div>
        {it.description && <div className="break-words">{it.description}</div>}
        <Fields
          rows={[
            ...(it.requires.length > 0 ? [["要先装", <span className="font-mono">{it.requires.join("、")}</span>] as [string, ReactNode]] : []),
            ["核对命令", <code className="font-mono text-xs break-all">{it.verify}</code>],
            ["时限", `${it.timeoutSeconds} 秒`],
            [
              "脚本",
              <span>
                {size(it.scriptBytes)} · SHA-256 <code className="font-mono text-xs break-all">{it.scriptSha256}</code>
              </span>,
            ],
          ]}
        />
        <Collapsible open={shown} onOpenChange={setShown}>
          <CollapsibleTrigger className="group/script inline-flex items-center gap-1 rounded-sm text-muted-foreground outline-none select-none hover:text-foreground focus-visible:ring-3 focus-visible:ring-ring/50">
            <ChevronRightIcon className="size-3.5 transition-transform group-data-[panel-open]/script:rotate-90" />
            看脚本
          </CollapsibleTrigger>
          <CollapsibleContent className="mt-2">
            {shown && (
              <Loaded q={full}>
                {(f) => (
                  <>
                    {f.revision !== it.revision && (
                      <p className="mb-1 text-xs text-warning-text">
                        列表里是第 {it.revision} 版，这里是第 {f.revision} 版：刚被改过，列表一会儿就跟上
                      </p>
                    )}
                    <pre className="max-h-[32rem] overflow-auto rounded-lg border bg-canvas p-3 font-mono text-xs" data-testid="software-script">
                      {f.script}
                    </pre>
                  </>
                )}
              </Loaded>
            )}
          </CollapsibleContent>
        </Collapsible>
      </div>
      <ItemOps it={it} items={items} ops={ops} />
    </li>
  );
}

const empty: ItemFields = { name: "", description: "", requires: [], script: "", verify: "", timeoutSeconds: "" };

const fromFull = (f: SoftwareItemFull): ItemFields => ({
  name: f.name,
  description: f.description,
  requires: f.requires,
  script: f.script,
  verify: f.verify,
  timeoutSeconds: String(f.timeoutSeconds),
});

const body = (f: ItemFields) => ({
  ...(f.description !== "" && { description: f.description }),
  ...(f.requires.length > 0 && { requires: f.requires }),
  script: f.script,
  verify: f.verify,
  ...(f.timeoutSeconds.trim() !== "" && { timeoutSeconds: Number(f.timeoutSeconds.trim()) }),
});

/** The first thing wrong, for the box's send button. */
function firstProblem(f: ItemFields): string | null {
  const p = checkItem(f);
  return p.name ?? p.description ?? p.script ?? p.verify ?? p.timeoutSeconds ?? null;
}

const plaintext = (
  <li className="text-warning-text">脚本是明文：存在控制面，抄进组的声明、备份和工作 VM 里的文件，只读的会话也看得到。不要放密钥（claudam-control 认出常见的密钥写法会拒收）</li>
);

function CreateItem({ items }: { items: SoftwareItem[] }) {
  const gate = useWriteGate();
  const ops = useOps();
  const [f, setF] = useState<ItemFields>(empty);
  const taken = items.some((i) => i.name === f.name) ? `已经有 ${f.name}：要改它，在下面的列表里点「修改安装项」` : null;
  return (
    <div>
      <OpBar gate={gate}>
        <ConfirmOp
          ops={ops}
          gate={gate}
          label="新建安装项"
          verb="新建"
          hint="填名字、脚本和核对命令，存进控制面；以后开通或重装时可以选它，已经开通的组不受影响"
          api="PUT /api/v1/software/{name}"
          wide
          name={f.name}
          what="安装项的名字"
          onOpen={() => setF(empty)}
          invalid={taken ?? firstProblem(f)}
          consequences={
            <ul className="list-disc pl-5">
              <li>以后开通或重装时选了它的组，交付之前在工作 VM 里以 root 执行这段脚本，再跑核对命令，退出码 0 才算装上</li>
              <li>已经有声明的组不受影响：要用它，在组详情里改那一组的安装项，或重装时选上</li>
              {plaintext}
            </ul>
          }
          run={async () => ({ kind: "done", body: <Saved a={await putSoftware(f.name, body(f))} before={null} /> })}
        >
          <Editor f={f} items={items} onChange={setF} />
        </ConfirmOp>
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
  );
}

function ItemOps({ it, items, ops }: { it: SoftwareItem; items: SoftwareItem[]; ops: Ops }) {
  const gate = useWriteGate();
  const full = useSoftwareItem(it.name, false);
  const [f, setF] = useState<ItemFields | null>(null);
  const requiredBy = items.filter((i) => i.requires.includes(it.name)).map((i) => i.name);
  return (
    <OpBar gate={gate} inline className="md:max-w-sm">
      <ConfirmOp
        ops={ops}
        gate={gate}
        label="修改安装项"
        api="PUT /api/v1/software/{name}"
        wide
        name={it.name}
        what="安装项的名字"
        onOpen={() => {
          // Edited from the script as it is when the box opens.
          setF(null);
          // A failed fetch keeps the old data: show the error, not that.
          void full.refetch().then((r) => {
            if (r.status === "success") setF(fromFull(r.data));
          });
        }}
        invalid={f === null ? "正在取现在的脚本" : firstProblem(f)}
        consequences={
          <ul className="list-disc pl-5">
            <li>脚本、核对命令或时限变了，修订号加一（现在第 {it.revision} 版）；只改说明或要先装的项不加</li>
            <li>
              改了不影响已经有声明的组：它们的声明里是改之前的内容（{it.usedBy} 组选着）。要让一组用新内容，在组详情里改它的安装项（还没装完的组下一次做这一步时用到），或重装它的工作 VM
            </li>
            <li>还没调度的组，调度时抄进去的是新内容；加了要先装的项，而那一组没选它的，调度不了，要在组详情里补上</li>
            {plaintext}
          </ul>
        }
        run={async () => ({ kind: "done", body: <Saved a={await putSoftware(it.name, body(f!))} before={it.revision} /> })}
      >
        {f !== null ? (
          <Editor f={f} items={items} onChange={setF} nameFixed />
        ) : full.isError ? (
          <OpError error={full.error} />
        ) : (
          <p className="flex items-center gap-2 text-muted-foreground">
            <Spinner />
            正在取现在的脚本…
          </p>
        )}
      </ConfirmOp>
      <ConfirmOp
        ops={ops}
        gate={gate}
        label="删除安装项"
        api="DELETE /api/v1/software/{name}"
        name={it.name}
        what="安装项的名字"
        disabled={requiredBy.length > 0}
        title={`${requiredBy.join("、")} 要先装它：先在那里去掉`}
        consequences={
          <ul className="list-disc pl-5">
            <li>已经有声明的组不受影响：它们的声明里有这一项的内容，照样装</li>
            {it.usedBy > 0 && (
              <li className="text-warning-text">
                还有 {it.usedBy} 组选着它：已经调度了的组下次改安装项或重装时，要先把它从列表里去掉（不然被拒，details.unknown 列出它）；还没调度的组调度时跳过它，照常开通，记一条事件
              </li>
            )}
            <li>名字以后可以再用，修订号接着往上加</li>
          </ul>
        }
        run={async (typed) => {
          await deleteSoftware(it.name, typed);
          return { kind: "done", body: <p className="text-success-text">已删除 {it.name}</p> };
        }}
      />
    </OpBar>
  );
}

/** PUT's answer: the item as it is now. */
function Saved({ a, before }: { a: SoftwareAnswer; before: number | null }) {
  return (
    <div className="space-y-1">
      <p className="text-success-text">
        {before === null
          ? `已存 ${a.name}，第 ${a.revision} 版`
          : a.revision !== before
            ? `已改 ${a.name}，现在第 ${a.revision} 版`
            : `已存 ${a.name}，修订号没变（第 ${a.revision} 版）：只改了说明或要先装的项，或者内容和原来一样`}
      </p>
      <p className="text-muted-foreground">
        脚本 {size(a.scriptBytes)} · SHA-256 <code className="break-all">{a.scriptSha256}</code> · 时限 {a.timeoutSeconds} 秒 · {a.usedBy} 组选着
      </p>
    </div>
  );
}

function Hint({ children, bad }: { children: ReactNode; bad?: string }) {
  return (
    <div className="flex flex-wrap gap-x-3 text-xs font-normal">
      <span className="text-muted-foreground">{children}</span>
      {bad && <span className="text-danger-text">{bad}</span>}
    </div>
  );
}

/** The items this one needs in front of it. One that needs this one itself cannot be ticked: the two would wait for each other. */
function Requires({ f, items, onChange }: { f: ItemFields; items: SoftwareItem[]; onChange: (names: string[]) => void }) {
  const others = items.filter((i) => i.name !== f.name);
  if (others.length === 0) return null;
  return (
    <FieldSet className="gap-1.5" aria-label="要先装">
      <FieldLegend variant="label" className="mb-0">
        要先装（可不选）
      </FieldLegend>
      <ul className="space-y-1 text-sm">
        {others.map((i) => {
          const on = f.requires.includes(i.name);
          const back = !on && leadsTo(items, i.name, f.name);
          return (
            <li key={i.name} className="flex flex-wrap items-center gap-x-2">
              <label className="flex items-center gap-2">
                <Checkbox checked={on} disabled={back} onCheckedChange={() => onChange(on ? f.requires.filter((n) => n !== i.name) : [...f.requires, i.name])} />
                <span className="font-mono">{i.name}</span>
              </label>
              {back && <span className="text-xs text-muted-foreground">它要先装 {f.name}，不能反过来</span>}
            </li>
          );
        })}
      </ul>
      <Hint>脚本要用到它们装的东西就勾上。选这一项时一起选上、排在前面；缺了的，claudam-control 不收</Hint>
    </FieldSet>
  );
}

/** The fields of an item; what 02 §4.3 does not take is marked as typed. */
function Editor({ f, items, onChange, nameFixed = false }: { f: ItemFields; items: SoftwareItem[]; onChange: (f: ItemFields) => void; nameFixed?: boolean }) {
  const p = checkItem(f);
  const set = (k: Exclude<keyof ItemFields, "requires">) => (v: string) => onChange({ ...f, [k]: v });
  const chars = badChars(f.script, true);
  const scriptBytes = utf8Bytes(f.script);
  const scriptId = useId();
  return (
    <div className="space-y-4">
      {!nameFixed && (
        <TextField
          label="名字"
          aria-label="名字"
          value={f.name}
          onValueChange={set("name")}
          mono
          className="max-w-64"
          aria-invalid={f.name !== "" && p.name ? true : undefined}
          hint={<Hint bad={f.name !== "" ? p.name : undefined}>小写字母、数字、连字符，字母开头，最长 32 个字符</Hint>}
        />
      )}
      <TextField
        label="说明（可不填）"
        aria-label="说明"
        value={f.description}
        onValueChange={set("description")}
        aria-invalid={p.description ? true : undefined}
        hint={
          <Hint bad={p.description}>
            {utf8Bytes(f.description)} / {DESCRIPTION_MAX} 字节，只在控制面，不发给 agent
          </Hint>
        }
      />
      <Requires f={f} items={items} onChange={(requires) => onChange({ ...f, requires })} />
      <Field className="gap-1.5">
        <FieldLabel htmlFor={scriptId}>脚本</FieldLabel>
        <Textarea
          id={scriptId}
          aria-label="脚本"
          value={f.script}
          onChange={(e) => set("script")(e.target.value)}
          spellCheck={false}
          autoComplete="off"
          rows={Math.min(24, Math.max(8, f.script.split("\n").length + 1))}
          className="max-h-[28rem] font-mono text-xs"
          aria-invalid={chars.total > 0 || scriptBytes > SCRIPT_MAX}
        />
        <Hint bad={p.script}>
          {scriptBytes} / {SCRIPT_MAX} 字节。第一行是 <code className="font-mono">#!</code> 就按它执行，否则用 /bin/sh。只收可打印的 ASCII、制表符、换行：别的字符进 VM 会变样
        </Hint>
        {chars.total > 0 && (
          <ul className="space-y-0.5 text-xs text-danger-text" data-testid="script-bad-chars">
            {chars.found.map((c) => (
              <li key={`${c.line}:${c.column}`}>
                第 {c.line} 行第 {c.column} 列：「<span className="font-mono">{c.shown}</span>」{c.code}
              </li>
            ))}
            {chars.total > chars.found.length && <li>还有 {chars.total - chars.found.length} 个</li>}
          </ul>
        )}
      </Field>
      <TextField
        label="核对命令"
        aria-label="核对命令"
        value={f.verify}
        onValueChange={set("verify")}
        mono
        aria-invalid={(f.verify !== "" || f.script !== "") && p.verify ? true : undefined}
        hint={
          <Hint bad={f.verify !== "" || f.script !== "" ? p.verify : undefined}>
            一行，最长 {VERIFY_MAX} 字节；脚本成功之后跑，限 60 秒，退出码 0 才算装上
          </Hint>
        }
      />
      <TextField
        label="时限（秒）"
        aria-label="时限（秒）"
        value={f.timeoutSeconds}
        onValueChange={set("timeoutSeconds")}
        inputMode="numeric"
        placeholder={String(TIMEOUT_DEFAULT)}
        className="w-28"
        aria-invalid={p.timeoutSeconds ? true : undefined}
        hint={
          <Hint bad={p.timeoutSeconds}>
            {TIMEOUT_MIN} 到 {TIMEOUT_MAX}，空着是 {TIMEOUT_DEFAULT}
          </Hint>
        }
      />
    </div>
  );
}
