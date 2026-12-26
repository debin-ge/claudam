// How to log in to the official Claude Code on the machine (08 §1.22, the
// steps from 07 §2.38). It happens in the user's own terminal and browser:
// this page never asks for anything of a Claude account.
import { Command } from "../../components/copy";
import { Mono, NumberedStep, Section } from "../../components/page";
import { installClaude } from "../../lib/connect";

export function ClaudeCard() {
  return (
    <Section title="登录 Claude Code" description="连上机器以后，在那个终端里做一次。用你自己的 Claude 账号。">
      <ol className="space-y-5">
        <NumberedStep n={1} title="运行 Claude Code">
          <Command text="claude" what="启动 Claude Code 的命令" />
          <p className="text-muted-foreground">提示找不到 claude，说明还没装。用官方的安装命令装上，再运行一次：</p>
          <Command text={installClaude} what="安装 Claude Code 的命令" />
        </NumberedStep>
        <NumberedStep n={2} title="在你电脑的浏览器里登录">
          <p className="text-muted-foreground">
            照提示走到登录，终端里会出现一个网址。按 <Mono>c</Mono> 复制，复制不到就用鼠标选中整段网址。在你自己电脑的浏览器里打开，登录你的 Claude 账号。
          </p>
        </NumberedStep>
        <NumberedStep n={3} title="把代码贴回终端">
          <p className="text-muted-foreground">
            浏览器会给一段代码，中间有 <Mono>#</Mono>，要复制全。贴到终端里 <Mono>Paste code here</Mono> 那一处，按回车。看到 <Mono>Login successful</Mono> 就好了。
          </p>
        </NumberedStep>
      </ol>
      <ul className="list-disc space-y-1 border-t pt-4 pl-5 text-muted-foreground">
        <li>要 Pro、Max、Ultra、Team、Enterprise 或 Console 账号，免费账号用不了 Claude Code。</li>
        <li>
          登录信息只存在你的机器里（<Mono>~/.claude</Mono>），我们不收也不看。机器删掉时一起删。
        </li>
        <li>
          要换账号，在 Claude Code 里输入 <Mono>/logout</Mono>，再登录一次。
        </li>
      </ul>
    </Section>
  );
}
