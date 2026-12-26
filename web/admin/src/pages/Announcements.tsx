// Announcements (11 §5 M14, 03 §4.13): what every user sees on the portal,
// from when to when; making, changing and deleting them (first tier). Mail
// is chosen when one is made, and goes out when it starts.
import { useId, useState } from "react";
import { MegaphoneIcon } from "lucide-react";
import {
  createAnnouncement,
  deleteAnnouncement,
  patchAnnouncement,
  useAnnouncements,
  usePortalMail,
  type Announcement,
  type AnnouncementPatch,
} from "../api/portal";
import { TextField } from "../components/form";
import { FormDialog } from "../components/FormDialog";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate, type Ops } from "../components/ops";
import { Written } from "../components/portal";
import { Loaded, None, PageHeader, Section, Time } from "../components/status";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { Field, FieldLabel } from "../components/ui/field";
import { Textarea } from "../components/ui/textarea";
import { BODY_MAX, fromInput, lineProblem, shown, textProblem, TITLE_MAX, toInput } from "../lib/portal";

export function AnnouncementsPage() {
  const list = useAnnouncements();
  const gate = useWriteGate();
  const ops = useOps();
  const [writing, setWriting] = useState(false);
  const recipients = list.data?.recipients ?? 0;
  return (
    <>
      <PageHeader title="公告" description="登录了用户端的人都看得到，从开始时间到结束时间。正文是纯文本，换行照样显示，网址不会变成链接。" />
      <Section title={list.data ? `公告 (${(list.data.items ?? []).length})` : "公告"} description="开始时间晚的在上">
        <OpBar gate={gate} inline className="mb-4">
          <Button type="button" size="sm" disabled={gate.disabled || ops.pending} title={gate.reason} onClick={() => setWriting(true)}>
            <MegaphoneIcon />
            写公告…
          </Button>
        </OpBar>
        <OpOutcome ops={ops} />
        {writing && !gate.disabled && (
          <Write
            recipients={recipients}
            onClose={() => setWriting(false)}
            onSaved={(text) => {
              setWriting(false);
              void ops.run("写公告", async () => ({ kind: "done", body: <p className="text-success-text">{text}</p> }));
            }}
          />
        )}
        <Loaded q={list}>
          {(d) =>
            (d.items ?? []).length === 0 ? (
              <None text="还没有公告" />
            ) : (
              <ul className="divide-y" aria-label="公告">
                {(d.items ?? []).map((a) => (
                  <Row key={a.id} a={a} ops={ops} />
                ))}
              </ul>
            )
          }
        </Loaded>
      </Section>
    </>
  );
}

const when = { before: ["还没开始", "progress"], now: ["正在显示", "success"], over: ["已经结束", "neutral"] } as const;

function Row({ a, ops }: { a: Announcement; ops: Ops }) {
  const gate = useWriteGate();
  const [editing, setEditing] = useState(false);
  const [label, variant] = when[shown(a)];
  return (
    <li className="space-y-2 py-4 text-sm first:pt-0 last:pb-0" aria-label={a.title}>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="font-medium break-words [overflow-wrap:anywhere]">{a.title}</span>
        <Badge variant={variant}>{label}</Badge>
        <span className="text-xs text-muted-foreground">
          <Time at={a.startsAt} /> 起，{a.endsAt ? <>到 <Time at={a.endsAt} /></> : "没有结束时间"}
          {a.updatedAt !== a.createdAt && <>，改于 <Time at={a.updatedAt} /></>}
        </span>
      </div>
      <Written text={a.body} className="max-w-3xl" />
      <OpBar gate={gate} inline>
        <Button type="button" size="sm" variant="outline" disabled={gate.disabled || ops.pending} title={gate.reason} onClick={() => setEditing(true)}>
          改…
        </Button>
        <OpButton
          ops={ops}
          gate={gate}
          label="删除"
          run={async () => {
            await deleteAnnouncement(a.id ?? "");
            return {
              kind: "done",
              body: (
                <p className="text-success-text">
                  已删除「{a.title}」：用户端不再显示，还没发出去的邮件不发了
                </p>
              ),
            };
          }}
        />
      </OpBar>
      {editing && !gate.disabled && (
        <Edit
          a={a}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            void ops.run("改公告", async () => ({ kind: "done", body: <p className="text-success-text">已改</p> }));
          }}
        />
      )}
    </li>
  );
}

interface Fields {
  title: string;
  body: string;
  starts: string;
  ends: string;
}

function problemOf(f: Fields, now: Date): string | null {
  const starts = f.starts === "" ? now : new Date(f.starts);
  return (
    lineProblem("标题", f.title, TITLE_MAX) ??
    textProblem("正文", f.body, BODY_MAX) ??
    (f.ends !== "" && new Date(f.ends) <= starts ? "结束时间要晚于开始时间" : null)
  );
}

function Editor({ f, onChange, startHint }: { f: Fields; onChange: (f: Fields) => void; startHint: string }) {
  const bodyId = useId();
  const set = (k: keyof Fields) => (v: string) => onChange({ ...f, [k]: v });
  return (
    <>
      <TextField label="标题" value={f.title} onValueChange={set("title")} hint={`一行，最多 ${TITLE_MAX} 个字`} />
      <Field className="gap-1.5">
        <FieldLabel htmlFor={bodyId}>正文</FieldLabel>
        <Textarea id={bodyId} rows={8} value={f.body} onChange={(e) => set("body")(e.target.value)} />
        <div className="text-xs text-muted-foreground">
          {[...f.body.trim()].length} / {BODY_MAX} 个字，纯文本
        </div>
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <TextField label="开始时间" type="datetime-local" value={f.starts} onValueChange={set("starts")} hint={startHint} />
        <TextField label="结束时间" type="datetime-local" value={f.ends} onValueChange={set("ends")} hint="空着就一直显示，直到你删掉" />
      </div>
    </>
  );
}

function Write({ recipients, onSaved, onClose }: { recipients: number; onSaved: (text: string) => void; onClose: () => void }) {
  const [f, setF] = useState<Fields>({ title: "", body: "", starts: "", ends: "" });
  const [mail, setMail] = useState(false);
  const smtp = usePortalMail();
  const starts = fromInput(f.starts);
  const later = starts !== undefined && new Date(starts) > new Date();
  return (
    <FormDialog
      wide
      title="写公告"
      api="POST /api/v1/announcements"
      submit={mail ? `发布，并发邮件给 ${recipients} 人` : "发布"}
      invalid={problemOf(f, new Date())}
      onClose={onClose}
      onSubmit={async () => {
        const ends = fromInput(f.ends);
        await createAnnouncement({
          title: f.title.trim(),
          body: f.body.trim(),
          ...(starts && { startsAt: starts }),
          ...(ends && { endsAt: ends }),
          ...(mail && { sendMail: true }),
        });
        onSaved(`${later ? "已存好，到开始时间显示" : "已发布，用户端现在就看得到"}${mail ? `；邮件${later ? "到那时" : "这就"}发给 ${recipients} 人` : ""}`);
      }}
    >
      <Editor f={f} onChange={setF} startHint="空着就是现在，按这台电脑的时区" />
      <div className="space-y-1">
        <FieldLabel className="items-start font-normal">
          <Checkbox checked={mail} onCheckedChange={(v) => setMail(v === true)} className="mt-0.5" />
          <span>也发邮件，现在会发给 {recipients} 人（没停用的用户）</span>
        </FieldLabel>
        {mail && (
          <p className="text-xs text-muted-foreground">到开始时间才发，发的是那时候的标题和正文。发布之后不能再改成发邮件，也收不回已经发出去的。</p>
        )}
        {mail && smtp.data === null && <p className="text-xs text-warning-text">还没配置邮件：先存着等，24 小时内没配好就不发了（系统页「用户端」里配置）</p>}
      </div>
    </FormDialog>
  );
}

function Edit({ a, onSaved, onClose }: { a: Announcement; onSaved: () => void; onClose: () => void }) {
  const [was] = useState<Fields>(() => ({ title: a.title ?? "", body: a.body ?? "", starts: toInput(a.startsAt), ends: toInput(a.endsAt) }));
  const [f, setF] = useState(was);
  // Only what was changed: the times here are cut to the minute.
  const starts = fromInput(f.starts);
  const patch: AnnouncementPatch = {
    ...(f.title.trim() !== was.title && { title: f.title.trim() }),
    ...(f.body.trim() !== was.body && { body: f.body.trim() }),
    ...(f.starts !== was.starts && starts && { startsAt: starts }),
    ...(f.ends !== was.ends && { endsAt: fromInput(f.ends) ?? null }),
  };
  const problem = f.starts === "" ? "开始时间要填" : (problemOf(f, new Date()) ?? (Object.keys(patch).length === 0 ? "没改" : null));
  return (
    <FormDialog
      wide
      title="改公告"
      api="PATCH /api/v1/announcements/{id}"
      submit="保存"
      description="用户端马上换成新的；勾过发邮件、还没发出去的，发改过的这一版。"
      invalid={problem}
      onClose={onClose}
      onSubmit={async () => {
        await patchAnnouncement(a.id ?? "", patch);
        onSaved();
      }}
    >
      <Editor f={f} onChange={setF} startHint="按这台电脑的时区" />
    </FormDialog>
  );
}
