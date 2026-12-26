import { KeyRoundIcon } from "lucide-react";
import { CopyButton } from "../../components/copy";
import { Box, BoxError } from "../../components/dialogs";
import { Mono } from "../../components/page";
import { Button } from "../../components/ui/button";
import { useCountdown } from "../../lib/countdown";

const SHOWN_SECONDS = 60;

/** Why the key cannot be shown. */
export function KeyFailed({ error, onClose }: { error: string; onClose: () => void }) {
  return (
    <Box
      open
      onClose={onClose}
      icon={KeyRoundIcon}
      title="看不了私钥"
      footer={
        <Button type="button" variant="outline" onClick={onClose}>
          关上
        </Button>
      }
    >
      <BoxError>{error}</BoxError>
    </Box>
  );
}

/** The private key, for 60 seconds (12 §7). Mounted only while shown. */
export function KeyDialog({ fileName, privateKey, onClose }: { fileName: string; privateKey: string; onClose: () => void }) {
  const left = useCountdown(SHOWN_SECONDS, onClose);
  return (
    <Box
      open
      onClose={onClose}
      icon={KeyRoundIcon}
      title="登录密钥（私钥）"
      description={`谁拿到它，谁就能登录你的机器。${left} 秒后自动关上，可以再打开。`}
      footer={
        <>
          <Button type="button" variant="outline" onClick={onClose}>
            关上
          </Button>
          <CopyButton size="default" text={privateKey} what="私钥" />
        </>
      }
    >
      <pre tabIndex={0} className="max-h-60 overflow-auto rounded-lg border bg-muted/50 p-3 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-anywhere outline-none focus-visible:ring-3 focus-visible:ring-ring/50">
        {privateKey}
      </pre>
      <p className="text-xs text-muted-foreground">
        复制下来，存成 <Mono>{fileName}</Mono>，放到哪里见「连接」第 1 步。内容会留在剪贴板里，存好以后复制点别的盖掉它。
      </p>
    </Box>
  );
}
