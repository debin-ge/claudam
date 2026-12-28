// Install items (11 §5 "安装项", 03 §4.10): every tenant gets all of them
// (08 §5.24), so their order comes first (first tier); then the list, each
// script on request, and creating, changing and deleting one behind its
// typed name (second tier, 11 §6). The editor marks what 02 §4.3 does not take as it
// is typed; claudam-control checks again, secret patterns included.
import { useId, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ArrowDownIcon, ArrowUpIcon, ChevronRightIcon } from "lucide-react";
import { deleteSoftware, orderSoftware, putSoftware, type SoftwareAnswer } from "../api/ops";
import { useSoftwareItem, useSoftwareList } from "../api/queries";
import type { SoftwareItem, SoftwareItemFull } from "../api/types";
import { ConfirmOp } from "../components/confirm";
import { OpBar, OpButton, OpError, OpOutcome, useOps, useWriteGate, type Ops } from "../components/ops";
import { TextField } from "../components/form";
import { Fields, Loaded, None, PageHeader, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "../components/ui/collapsible";
import { Field, FieldLabel, FieldLegend, FieldSet } from "../components/ui/field";
import { Spinner } from "../components/ui/spinner";
import { Textarea } from "../components/ui/textarea";
import {
  badChars,
  checkItem,
  checkList,
  checkTogether,
  DESCRIPTION_MAX,
  keepUp,
  lacking,
  moveProblem,
  sameList,
  SCRIPT_MAX,
  size,
  sums,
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
        description="每开通或重装一组，都自动装下面的全部安装项：交付之前在工作 VM 里以 root 按次序执行脚本，再跑核对命令；有一项装不上，这一组就不交付。脚本是明文，不要放密钥；改了不影响已经有声明的组。"
      />
      {items.length > 0 && (
        <Section title="安装次序" description="全部组共用；要先装的必须在前面">
          <Order items={items} />
        </Section>
      )}
      <Section title="新建">
        <CreateItem items={items} />
      </Section>
      <Section title={list.data ? `安装项 (${items.length})` : "安装项"} description="改和删都要输入安装项的名字确认">
        <OpOutcome ops={ops} />
        <Loaded q={list}>
          {() =>
            items.length === 0 ? (
              <None text="还没有安装项：开通的组什么都不装。在上面新建" />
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

/**
 * The install order, moved here and stored in one go. An arrow that would
 * put an item in front of one it requires is off and says why; until it is
 * stored, the list below and new tenants keep the old order.
 */
function Order({ items }: { items: SoftwareItem[] }) {
  const gate = useWriteGate();
  const ops = useOps();
  const qc = useQueryClient();
  const [moved, setMoved] = useState<string[] | null>(null);
  const saved = items.map((i) => i.name);
  const order = moved === null ? saved : keepUp(moved, saved);
  const changed = !sameList(order, saved);
  const byName = new Map(items.map((i) => [i.name, i]));
  const move = (i: number, d: -1 | 1) => {
    const next = [...order];
    [next[i], next[i + d]] = [next[i + d]!, next[i]!];
    setMoved(next);
  };
  // Only when the items were changed elsewhere while moving.
  const lack = lacking(items, order);
  const total = sums(items);
  const over = checkList(total);
  const arrow = (n: string, i: number, d: -1 | 1) => {
    const end = d === -1 ? i === 0 : i === order.length - 1;
    const why = end ? null : moveProblem(items, order, i, d);
    return (
      <Button
        type="button"
        size="icon-xs"
        variant="ghost"
        aria-label={`${n} ${d === -1 ? "往前" : "往后"}`}
        title={gate.reason ?? why ?? (d === -1 ? "往前挪：先装" : "往后挪：后装")}
        disabled={gate.disabled || ops.pending || end || why !== null}
        onClick={() => move(i, d)}
      >
        {d === -1 ? <ArrowUpIcon /> : <ArrowDownIcon />}
      </Button>
    );
  };
  return (
    <div className="space-y-3 text-sm">
      <ol className="divide-y overflow-hidden rounded-lg border" aria-label="安装次序">
        {order.map((n, i) => {
          const requires = byName.get(n)?.requires ?? [];
          return (
            <li key={n} className="flex flex-wrap items-center gap-x-3 gap-y-1 bg-background px-3 py-2">
              <span className="w-5 text-right text-xs text-muted-foreground tabular-nums">{i + 1}.</span>
              <span className="font-mono font-medium">{n}</span>
              {requires.length > 0 && <span className="text-xs text-muted-foreground">要先装 {requires.join("、")}，不能排到它前面</span>}
              <span className="ml-auto flex gap-0.5">
                {arrow(n, i, -1)}
                {arrow(n, i, 1)}
              </span>
            </li>
          );
        })}
      </ol>
      <p className="text-xs text-muted-foreground" data-testid="software-sums">
        共 {total.count} 项，脚本合计 {size(total.scriptBytes)}，时限合计 {total.timeoutSeconds} 秒
      </p>
      {over && <p className="text-xs text-danger-text">{over}：现在开通和重装都会被拒，先改小或删掉一项</p>}
      <OpBar gate={gate} inline>
        <OpButton
          ops={ops}
          gate={gate}
          label="存次序"
          variant={changed ? "default" : "outline"}
          disabled={!changed || lack !== null}
          title={lack ? `${lack.name} 要先装 ${lack.requires.join("、")}` : changed ? undefined : "次序没有改过"}
          run={async () => {
            const list = await orderSoftware(order);
            qc.setQueryData(["software"], list);
            setMoved(null);
            return { kind: "done", body: <p className="text-success-text">已存次序：{(list.items ?? []).map((i) => i.name).join("、")}。以后开通和重装都按它装</p> };
          }}
        />
        {changed && (
          <>
            <Button type="button" size="sm" variant="ghost" disabled={ops.pending} onClick={() => setMoved(null)}>
              放弃
            </Button>
            <span className="text-xs text-warning-text">还没存：现在开通的组仍按原来的次序装</span>
          </>
        )}
        {lack && (
          <span className="text-xs text-danger-text">
            {lack.name} 要先装 {lack.requires.join("、")}：把它排到后面才能存
          </span>
        )}
      </OpBar>
      <OpOutcome ops={ops} />
    </div>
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
          {it.usedBy > 0 ? <Badge variant="secondary">{it.usedBy} 组的声明里有它</Badge> : <span className="text-muted-foreground">还没有组的声明里有它</span>}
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

/** What is wrong with the item itself, else with all of them together. */
const problems = (f: ItemFields, items: SoftwareItem[]) => ({ ...checkTogether(items, f), ...checkItem(f) });

/** The first thing wrong, for the box's send button. */
function firstProblem(f: ItemFields, items: SoftwareItem[]): string | null {
  const p = problems(f, items);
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
          hint="填名字、脚本和核对命令，存进控制面，排在最后；以后每开通或重装一组都会装它，已经开通的组不受影响"
          api="PUT /api/v1/software/{name}"
          wide
          name={f.name}
          what="安装项的名字"
          onOpen={() => setF(empty)}
          invalid={taken ?? firstProblem(f, items)}
          consequences={
            <ul className="list-disc pl-5">
              <li>以后每开通或重装一组，交付之前都在工作 VM 里以 root 执行这段脚本，再跑核对命令，退出码 0 才算装上</li>
              <li className="text-warning-text">装不上，那一组就不交付，之后开的每一组也一样：存了先开一组试</li>
              <li>排在最后装；要提前，存了之后在「安装次序」里挪</li>
              <li>已经有声明的组不受影响：重装工作 VM 时才装上它</li>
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
        invalid={f === null ? "正在取现在的脚本" : firstProblem(f, items)}
        consequences={
          <ul className="list-disc pl-5">
            <li>脚本、核对命令或时限变了，修订号加一（现在第 {it.revision} 版）；只改说明或要先装的项不加</li>
            <li>
              改了不影响已经有声明的组：它们的声明里是改之前的内容（{it.usedBy} 组的声明里有它）。停在装它这一步的组，在组详情里把安装项再存一次，就用上新内容；装完了的，重装工作 VM 才用到
            </li>
            <li>以后开通和重装的每一组都用新内容，还在等位置的组也是</li>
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
            <li>以后开通和重装的组都不再装它</li>
            <li>已经有声明的组不受影响：声明里有这一项的内容，照样装</li>
            {it.usedBy > 0 && (
              <li className="text-warning-text">
                还有 {it.usedBy} 组的声明里有它：以后在组详情里改其中一组的安装项，要先把它从那一组里去掉才能存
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
        脚本 {size(a.scriptBytes)} · SHA-256 <code className="break-all">{a.scriptSha256}</code> · 时限 {a.timeoutSeconds} 秒 · {a.usedBy} 组的声明里有它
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

/** The items this one needs in front of it. One behind it in the install order cannot be ticked; a new item goes last, so nothing is behind it. */
function Requires({ f, items, onChange }: { f: ItemFields; items: SoftwareItem[]; onChange: (names: string[]) => void }) {
  const others = items.filter((i) => i.name !== f.name);
  if (others.length === 0) return null;
  const at = items.findIndex((i) => i.name === f.name);
  return (
    <FieldSet className="gap-1.5" aria-label="要先装">
      <FieldLegend variant="label" className="mb-0">
        要先装（可不选）
      </FieldLegend>
      <ul className="space-y-1 text-sm">
        {others.map((i) => {
          const on = f.requires.includes(i.name);
          const behind = at >= 0 && items.indexOf(i) > at;
          return (
            <li key={i.name} className="flex flex-wrap items-center gap-x-2">
              <label className="flex items-center gap-2">
                <Checkbox checked={on} disabled={behind && !on} onCheckedChange={() => onChange(on ? f.requires.filter((n) => n !== i.name) : [...f.requires, i.name])} />
                <span className="font-mono">{i.name}</span>
              </label>
              {behind && <span className="text-xs text-muted-foreground">排在它后面：先在「安装次序」里挪到前面</span>}
            </li>
          );
        })}
      </ul>
      <Hint>脚本要用到它们装的东西就勾上：排次序时它们一定在这一项前面，还被要着的不能删</Hint>
    </FieldSet>
  );
}

/** The fields of an item; what 02 §4.3 does not take is marked as typed. */
function Editor({ f, items, onChange, nameFixed = false }: { f: ItemFields; items: SoftwareItem[]; onChange: (f: ItemFields) => void; nameFixed?: boolean }) {
  const p = problems(f, items);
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
        <p className="text-xs text-muted-foreground">
          脚本里写 <code className="font-mono">@SERVICE_PORT@</code>，开组时随机挑一个端口填在这里，同时开成这一组的 Meridian 端口。只能有一个安装项这样写
        </p>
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
