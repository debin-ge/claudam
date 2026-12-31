// The terms and the privacy policy (12 §8.2). They describe what the program
// does: when it stores something else, or for longer, this text and
// TERMS_VERSION change with it. Until the operator has settled the text the
// version starts with "draft-" and the page says so (M14-13).
import type { ReactNode } from "react";
import { FilePenLineIcon } from "lucide-react";
import { WriteToUs } from "../components/contact";
import { PublicLayout } from "../components/layout";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { TERMS_VERSION } from "../lib/terms";

interface Section {
  title: string;
  text?: ReactNode;
  points?: { name?: string; text: ReactNode }[];
}

function Outside({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} target="_blank" rel="noreferrer" className="underline underline-offset-4">
      {children}
    </a>
  );
}

const terms = (contact: string | null): Section[] => [
  {
    title: "我们是谁",
    text: (
      <>
        这项服务由 Claudam（下面写作「我们」）运营，面向所有地区。有事
        <WriteToUs contact={contact} />。
      </>
    ),
  },
  {
    title: "我们提供什么",
    text: "支付成功并开通之后，你得到一套工作环境：一台 Linux 虚拟机，和一个只分给它的出口 IP。虚拟机里你有 root 权限，里面装什么、跑什么由你决定，也由你负责。",
  },
  {
    title: "你的账号",
    text: "注册要用你自己能收信的邮箱。账号和登录密钥由你保管，用它们做的事算你做的。怀疑被别人拿到了，先在页面上换掉，再告诉我们。",
  },
  {
    title: "你的 Claude 账号",
    text: (
      <>
        我们不提供 Claude 账号，也不替你登录。你用自己的账号，要遵守 Anthropic 的
        <Outside href="https://www.anthropic.com/legal/consumer-terms">服务条款</Outside>、
        <Outside href="https://www.anthropic.com/legal/aup">使用政策</Outside>和它对
        <Outside href="https://www.anthropic.com/supported-countries">地区</Outside>
        的规定。我们面向所有地区，不等于 Anthropic 也支持你所在的地区。你的 Claude 账号被限制或停用，我们处理不了。Claudam 不是 Anthropic 的产品。
      </>
    ),
  },
  {
    title: "不能用来做什么",
    points: [
      { text: "违法的事，包括诈骗、入侵、攻击别人的系统、发垃圾邮件。" },
      { text: "绕过 Claude 的安全限制（常说的「破甲」「越狱」），以及其他违反 Anthropic 规定的事。" },
      { text: "用服务网址放假的登录页、恶意程序或其他有害的内容。" },
      { text: "在虚拟机里跑隧道、内网穿透，或者用别的办法绕开分给你的网络。" },
      { text: "影响其他用户或者这个平台的运行。" },
    ],
  },
  {
    title: "从外面访问的服务",
    text: "要给虚拟机里的服务开端口，联系我们。开了以后，这个网址对整个互联网公开，我们不加登录，谁能用由你的服务自己把关。AI服务的入口例外：它是我们替你装在虚拟机里的第三方程序，用你自己登录的 Claude 账号回答你的应用；要带你在「API 密钥」页建的密钥，谁拿到密钥谁就能用，由你保管。",
  },
  {
    title: "费用",
    text: (
      <>
        按确认订单时显示的金额一次付款，按自然月计费，不自动续费。首次可用时起算，提前续费从原到期时间延长。到期暂停，数据保留 7
        天，期间续费从恢复时起算。超过保留期限将进入销毁流程，数据无法找回。付款后不支持退款。我们因管理需要停掉你的环境时，占用的时间不补。模拟支付不扣款。对订单有疑问，
        <WriteToUs contact={contact} />。
      </>
    ),
  },
  {
    title: "数据和中断",
    text: "你的虚拟机只在一台服务器上，我们不备份它的磁盘。要紧的东西请自己另存一份。维护或故障时服务会中断，我们不保证一直可用。",
  },
  {
    title: "停用和结束",
    text: "违反上面的规定，我们可以关掉端口、停用账号或删除环境。你不想用了，先联系我们删除环境，再在账号页注销。环境删除之后，磁盘上的东西就找不回来了。",
  },
  {
    title: "责任",
    text: "在法律允许的范围内，我们不对数据丢失、服务中断，以及 Anthropic 或其他第三方的处理给你造成的损失负责。法律规定不能免除的责任不受影响。",
  },
  {
    title: "条款的改动",
    text: "条款或隐私政策改了会换一个版本号。下次登录时先看新的一版，同意了才能继续用。",
  },
];

const privacy = (contact: string | null): Section[] => [
  {
    title: "先说结论",
    text: "我们只存运行这项服务要用的东西，不卖，也不拿来做广告。你在虚拟机里登录的 Claude 账号、和 Claude 的对话、放的文件，这个网站都不收集。",
  },
  {
    title: "我们存什么、存多久",
    points: [
      {
        name: "账号",
        text: "邮箱、密码的哈希（不存密码本身）、你同意的条款版本和时间、注册和最近一次登录的时间；用 Google 登录时，另有 Google 给的账号标识。注销时删除。",
      },
      { name: "登录中的设备", text: "浏览器的标识、来源 IP、登录和最近使用的时间。会话结束 30 天后删除。" },
      { name: "订单和付款", text: "保留订单号、内部用户编号、产品与价格、付款和争议状态、服务期限，用于交付和核账。注销后保留交易记录。我们不收集银行卡号。" },
      {
        name: "环境",
        text: "编号、出口 IP、规格、装了什么、开着的端口、登录用的公钥。由我们生成登录密钥时，私钥加密存着，方便你再次查看，你可以随时在页面上删掉它，环境删除时也一起删除。环境删除后，编号和分配过的 IP 留着查账。",
      },
      {
        name: "API 密钥",
        text: "名称，加密存着的密钥（方便你再次查看）和核对用的哈希，创建、轮换和最近一次使用的时间。你删掉它、环境删除或重装、账号停用时删除。不进备份。",
      },
      { name: "操作记录", text: "谁在什么时候做了什么、来源 IP。一直保留，出了问题要靠它查。注销以后，记录里只剩一个不会再用的编号。" },
      { name: "网站的访问记录", text: "来源 IP、访问的地址、时间。不记你提交的内容。按服务器日志的容量滚动，旧的被新的盖掉。" },
      { name: "SSH 登录记录", text: "环境编号、来源 IP 和端口、时间。不记你在终端里输入的内容。最多留 30 天。" },
      {
        name: "虚拟机的上网记录",
        text: "从你的虚拟机往外建立的连接：时间、目标地址和端口、查询过的域名。不记传输的内容。只存在这套环境自己的网关里，最多留 30 天，环境删除时一起删除。",
      },
      {
        name: "备份",
        text: "上面这些（登录中的设备、三种日志除外）每天加密备份一次，本机留最近 14 份。另存一份到存储服务时，留多久按那边的设置。你删掉的东西，要等旧的备份换完才彻底没有。",
      },
    ],
  },
  {
    title: "我们接触得到什么",
    points: [
      {
        text: "服务器由我们管理，所以我们在技术上能接触到虚拟机的磁盘。环境交付以后，平台平时不进你的虚拟机，也不读里面的文件；查网络问题时，可能在里面跑一次联网检查。",
      },
      {
        text: "开了AI服务入口的：你打开「当前订阅」页时，我们向你机器里的AI服务（装在里面的第三方程序）读它登录的邮箱、套餐和额度，把邮箱遮住再给你看，不存下来。带着 API 密钥来的请求经我们的服务器转给它，我们核对路径和密钥，不看也不记请求和回答的内容。",
      },
    ],
  },
  {
    title: "会经过别人的",
    points: [
      { name: "网络出口", text: "虚拟机的上网流量经过代理服务商。它看得到你连了哪些地址；用 https 的内容它看不到。ping 不走代理，直接从我们的服务器发出。" },
      {
        name: "Cloudflare",
        text: "从外面访问你的服务网址时，流量经过 Cloudflare，它看得到其中的内容；经AI服务入口的，包括 API 密钥和对话。没有开端口就没有这一项。",
      },
      { name: "邮件服务商", text: "我们给你发的邮件（验证、找回密码、通知）经过它，它看得到你的邮箱和邮件内容。" },
      { name: "Google", text: "只在你选择用 Google 登录时。我们只要你的账号标识和邮箱，不要别的权限。" },
      { name: "存储服务", text: "加密后的备份可能另存一份到这里，它没有解开的密钥。" },
    ],
  },
  {
    title: "Cookie",
    text: "只有登录要用的几个，没有统计、广告和第三方脚本。",
  },
  {
    title: "你能做什么",
    text: (
      <>
        在账号页可以看登录中的设备、退出它们、换密码、注销账号；操作记录页能看最近的操作。要查我们存了你的什么、要更正或删除，
        <WriteToUs contact={contact} />。
      </>
    ),
  },
];

const pages = {
  terms: { title: "使用条款", sections: terms },
  privacy: { title: "隐私政策", sections: privacy },
};

export function LegalPage({ page, contact, registrationOpen }: { page: keyof typeof pages; contact: string | null; registrationOpen: boolean }) {
  const { title, sections } = pages[page];
  const draft = TERMS_VERSION.startsWith("draft-");
  return (
    <PublicLayout registrationOpen={registrationOpen}>
      <article className="max-w-3xl space-y-8 py-10 leading-relaxed">
        <header className="space-y-4">
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
          <p className="text-sm text-muted-foreground">版本 {TERMS_VERSION.replace(/^draft-/, "")}</p>
          {draft && (
            <Alert>
              <FilePenLineIcon />
              <AlertTitle>这是草稿</AlertTitle>
              <AlertDescription>正式开放之前还会改。改过以后要重新同意。</AlertDescription>
            </Alert>
          )}
        </header>
        {sections(contact).map(({ title, text, points }) => (
          <section key={title} className="space-y-2">
            <h2 className="text-lg font-semibold tracking-tight">{title}</h2>
            {text && <p>{text}</p>}
            {points && (
              <ul className="list-disc space-y-2 pl-5">
                {points.map((point, i) => (
                  <li key={i}>
                    {point.name && <strong className="font-semibold">{point.name}：</strong>}
                    {point.text}
                  </li>
                ))}
              </ul>
            )}
          </section>
        ))}
      </article>
    </PublicLayout>
  );
}
