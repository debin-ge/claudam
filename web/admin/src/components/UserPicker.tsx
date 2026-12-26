// Choosing a portal user (11 §5 M14): type part of the address or the whole
// id, pick one of at most 10. In a box of its own (PickUser: the audit
// log's filter) or inside another one (UserSearch: a tenant's owner).
import { useEffect, useId, useState } from "react";
import { UserIcon } from "lucide-react";
import { PICK_MAX, useUserSearch, type PortalUser } from "../api/portal";
import { Loaded } from "./status";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Dialog, DialogContent, DialogTitle } from "./ui/dialog";
import { Field, FieldLabel } from "./ui/field";
import { Input } from "./ui/input";

/** How long after the last key the list is asked for. */
const SETTLE_MS = 300;

export function UserSearch({ onPick, refuse }: { onPick: (u: PortalUser) => void; refuse?: (u: PortalUser) => string | null }) {
  const [text, setText] = useState("");
  const [q, setQ] = useState("");
  const id = useId();
  useEffect(() => {
    const t = setTimeout(() => setQ(text.trim()), SETTLE_MS);
    return () => clearTimeout(t);
  }, [text]);
  const found = useUserSearch(q);
  return (
    <div className="space-y-2">
      <Field className="gap-1.5">
        <FieldLabel htmlFor={id}>找用户</FieldLabel>
        <Input
          id={id}
          value={text}
          onChange={(e) => setText(e.target.value)}
          autoComplete="off"
          spellCheck={false}
          placeholder="邮箱的一段，或完整的用户标识"
          // Enter would send the form around it.
          onKeyDown={(e) => {
            if (e.key === "Enter") e.preventDefault();
          }}
        />
      </Field>
      {q !== "" && (
        <Loaded q={found}>
          {(d) =>
            (d.items ?? []).length === 0 ? (
              <p className="text-muted-foreground">没有这样的用户</p>
            ) : (
              <>
                <ul aria-label="找到的用户" className="divide-y overflow-hidden rounded-lg border">
                  {(d.items ?? []).map((u) => {
                    const why = refuse?.(u) ?? null;
                    return (
                      <li key={u.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2">
                        <span className="min-w-0 flex-1">
                          <span className="block break-all">{u.email}</span>
                          <span className="block font-mono text-xs break-all text-muted-foreground">{u.id}</span>
                        </span>
                        {u.disabledAt && <Badge variant="neutral">停用</Badge>}
                        {why && <span className="text-xs text-muted-foreground">{why}</span>}
                        <Button type="button" size="sm" variant="outline" disabled={why !== null} aria-label={`选 ${u.email}`} onClick={() => onPick(u)}>
                          选
                        </Button>
                      </li>
                    );
                  })}
                </ul>
                {d.nextBefore != null && <p className="text-xs text-muted-foreground">只列出最新的 {PICK_MAX} 个，写长一点再找</p>}
              </>
            )
          }
        </Loaded>
      )}
    </div>
  );
}

/** A button that opens the search in a box of its own. */
export function PickUser({ onPick }: { onPick: (u: PortalUser) => void }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button type="button" size="sm" variant="outline" onClick={() => setOpen(true)}>
        <UserIcon />
        选用户…
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent showCloseButton={false} className="sm:max-w-lg">
          <DialogTitle className="text-base font-semibold">选用户</DialogTitle>
          {open && (
            <UserSearch
              onPick={(u) => {
                setOpen(false);
                onPick(u);
              }}
            />
          )}
          <div className="flex justify-end">
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              取消
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}
