import { useState } from "react";
import { KeyRoundIcon } from "lucide-react";
import type { Access } from "../../api/types";
import { Box, BoxError, ConfirmButton, type Result } from "../../components/dialogs";
import { Row, Rows, Section, ToneBadge } from "../../components/page";
import { Button } from "../../components/ui/button";
import { Spinner } from "../../components/ui/spinner";
import { Textarea } from "../../components/ui/textarea";
import { useReauth } from "../../lib/reauth";
import type { EnvironmentActions } from "./actions";

const publicKey = /^(ssh-ed25519|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/]+={0,3}( .*)?$/;

function OwnKeyButton({ save }: { save: (key: string) => Promise<Result> }) {
  const reauth = useReauth();
  const [open, setOpen] = useState(false);
  const [key, setKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Result>(null);
  const valid = publicKey.test(key.trim());

  async function submit() {
    if (!valid || busy) return;
    if (!(await reauth())) return;
    setBusy(true);
    const failed = await save(key.trim());
    setBusy(false);
    setError(failed);
    if (failed === null) setOpen(false);
  }

  return (
    <>
      <Button
        type="button"
        size="sm"
        variant="outline"
        onClick={() => {
          setKey("");
          setError(null);
          setOpen(true);
        }}
      >
        填公钥
      </Button>
      <Box
        open={open}
        onClose={() => setOpen(false)}
        icon={KeyRoundIcon}
        title="换成自己的公钥"
        description="现在这把马上不能再用来登录。已经连着的不断。"
        onSubmit={() => void submit()}
        footer={
          <>
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              取消
            </Button>
            <Button type="submit" disabled={!valid || busy}>
              {busy && <Spinner aria-hidden />}
              换成这把
            </Button>
          </>
        }
      >
        <div className="space-y-1.5">
          <Textarea aria-label="公钥" rows={4} value={key} onChange={(e) => setKey(e.target.value)} spellCheck={false} placeholder="ssh-ed25519 AAAA…" className="font-mono text-xs" />
          <p className={key.trim() !== "" && !valid ? "text-xs text-danger-text" : "text-xs text-muted-foreground"}>
            {/PRIVATE KEY/.test(key) ? "这是私钥，不要贴到这里。贴 .pub 文件里的那一行。" : "一行，ed25519 或 ECDSA，一般在 .pub 结尾的文件里"}
          </p>
        </div>
        {error && <BoxError>{error}</BoxError>}
      </Box>
    </>
  );
}

export function KeyCard({ access, actions, onShowKey }: { access: Access; actions: EnvironmentActions; onShowKey: () => void }) {
  const reauth = useReauth();
  const guarded = (run: () => Promise<Result>) => async () => ((await reauth()) ? run() : "没有确认是你本人，什么都没改");
  const revoked = access.keySource === null;
  return (
    <Section title="登录密钥" description="机器只认这把钥匙。拿到私钥的人就能用 root 登录，请收好。">
      <Rows label="登录密钥">
        {revoked ? (
          <Row title={<ToneBadge tone="neutral">登录已停用</ToneBadge>} description="谁都连不上。生成一把新的，或者换成自己的公钥，就能再连。" />
        ) : (
          <Row
            title="现在用的"
            description={
              <>
                {access.keySource === "generated" ? "我们生成的" : "你自己的公钥"}
                <span className="block font-mono text-xs">{access.keyFingerprint}</span>
              </>
            }
            actions={
              access.privateKeyStored && (
                <Button type="button" size="sm" onClick={onShowKey}>
                  看私钥
                </Button>
              )
            }
          />
        )}
        {access.privateKeyStored && (
          <Row
            title="删掉我们存的私钥"
            description="现在随时能再来看。删掉之后只有你手里那一份，登录不受影响。"
            actions={
              <ConfirmButton label="删掉" title="删掉我们存的私钥？" confirmLabel="删掉" run={guarded(actions.deleteKeyCopy)}>
                <p>先确认你已经存好，并且能连上。之后再也看不到这把私钥，丢了只能重新生成。</p>
              </ConfirmButton>
            }
          />
        )}
        <Row
          title="重新生成"
          description="旧的马上不能再用来登录。已经连着的不断。"
          actions={
            <ConfirmButton label="重新生成" title="重新生成登录密钥？" confirmLabel="重新生成" run={guarded(actions.generateKey)}>
              <p>旧密钥马上不能再用来登录。新的要重新复制，照「连接」第 1 步放好。</p>
            </ConfirmButton>
          }
        />
        <Row title="换成自己的公钥" description="用你已经有的密钥登录。" actions={<OwnKeyButton save={actions.setPublicKey} />} />
        {!revoked && (
          <Row
            title="停用登录"
            description="怀疑私钥被别人拿到时先点这个：所有连接马上断开，谁都登不进来。"
            actions={
              <ConfirmButton label="停用" variant="outline-danger" danger title="停用登录？" confirmLabel="停用登录" run={guarded(actions.revokeKey)}>
                <p>
                  所有连着的会话马上断开，包括你自己的。机器照常运行，服务端口也照常。之后用「重新生成」或者自己的公钥恢复。
                </p>
              </ConfirmButton>
            }
          />
        )}
      </Rows>
    </Section>
  );
}
