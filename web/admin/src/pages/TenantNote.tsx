// A tenant's note (03 §4.9, first tier): it lives in the control plane
// only, adds no generation and is sent to no agent, so a host whose writes
// are stopped does not grey it out.
import { useState } from "react";
import type { TenantDetail } from "../api/types";
import { NOTE_MAX, noteProblem, patchTenantNote } from "../api/secondbatch";
import { OpBar, OpButton, OpOutcome, useOps, useWriteGate } from "../components/ops";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";

export function TenantNote({ t }: { t: TenantDetail }) {
  const id = t.id ?? "";
  const gate = useWriteGate();
  const ops = useOps();
  const [draft, setDraft] = useState<string | null>(null);
  const purged = Boolean(t.purgedAt);
  const problem = draft === null ? null : noteProblem(draft);
  const unchanged = draft === (t.note ?? "");

  return (
    <div className="space-y-1">
      {draft === null ? (
        <div className="flex flex-wrap items-baseline gap-2">
          <span className="break-all whitespace-pre-wrap">{t.note ? t.note : <span className="text-muted-foreground">—</span>}</span>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="h-6 px-2 text-xs"
            disabled={gate.disabled || purged}
            title={purged ? "已清除的组不能改备注" : gate.reason}
            onClick={() => {
              ops.reset();
              setDraft(t.note ?? "");
            }}
          >
            改备注
          </Button>
        </div>
      ) : (
        <form
          aria-label="改备注"
          className="space-y-1"
          onSubmit={(e) => {
            e.preventDefault();
          }}
        >
          <Input
            aria-label="备注"
            className="h-8 max-w-md"
            value={draft}
            autoFocus
            onChange={(e) => setDraft(e.target.value)}
            placeholder="只在控制面，不下发；空着就是清掉"
          />
          <div className={problem ? "text-xs text-destructive" : "text-xs text-muted-foreground"} data-testid="note-hint">
            {problem ?? `${[...draft].length} / ${NOTE_MAX} 字`}
          </div>
          <OpBar gate={gate}>
            <OpButton
              ops={ops}
              gate={gate}
              label="保存备注"
              variant="default"
              disabled={problem !== null || unchanged}
              title={problem ?? (unchanged ? "没改" : undefined)}
              run={async () => {
                const sent = draft;
                await patchTenantNote(id, sent);
                setDraft(null);
                return { kind: "done", body: <p className="text-success">{sent ? "备注已改" : "备注已清掉"}</p> };
              }}
            />
            <Button type="button" size="sm" variant="ghost" onClick={() => setDraft(null)}>
              取消
            </Button>
          </OpBar>
        </form>
      )}
      <OpOutcome ops={ops} />
    </div>
  );
}
