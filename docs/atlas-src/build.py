"""把 out/ 下的 SVG 汇总成单文件 out/atlas.html。先运行 figs_dot.py 和 seq.py。"""
import re, html
from style import FONT_STACK, C

DOC = "01-architecture.md"

# (卡片 id, 用到的 SVG（可多张，上下排列）, 图题, 对应 01 的章节, 说明)
FIGS = [
 ("f01", ["f01"], "图 1　总体结构", "第 3 节",
  "控制面在你的电脑上，数据面在每台宿主机上。三条通道：9443（双向证书加双向指纹固定，日常的一切，只由控制面发起）、22（只收密钥，接入、重装 agent、应急）、8006（只有你用的网页）。可能把自己锁在外面的回退动作放在独立的 systemd 单元里，agent 进程崩了也照样发生。"),
 ("f02", ["f02"], "图 2　资源与对象模型", "第 4.1、4.2、4.4 节",
  "三种资源参与对账，spec 只由控制面写，status 只由 agent 写。三种对象不参与对账：Secret 按引用补发，Action 只执行一次，AgentRelease 走独立的升级通道。重建网关、重装工作 VM 不是动作，而是把 Tenant 里对应的 incarnation 加一。"),
 ("f03", ["f03"], "图 3　控制面内部模块", "第 8.1 节",
  "你的请求先变成资源存储里的期望，再由每台宿主机的同步器下发。状态汇总只用版本对得上的状态算阶段；代理池据此在开通时决定换不换代理。"),
 ("f04", ["f04"], "图 4　cc-agent 内部模块", "第 9.1 节",
  "接口收下后先校验（含底线）再落盘。会改动 PVE 的调用全部经过一个串行的执行队列，任务号落盘。动作由单独的模块执行。升级器和宿主机执行器把回退、回滚交给独立的 systemd 单元。"),
 ("f05", ["f05"], "图 5　宿主机的生命周期（控制面视角）", "第 5.1 节",
  "从登记、接入到就绪、维护、下线。连接状态和封存是叠加在阶段上的两个标志，不是阶段，只影响显示和调度。"),
 ("f06", ["f06"], "图 6　HostConfig 各段独立收敛", "第 5.2 节",
  "八段各自观察、各自收敛、各写各的条件，互相没有依赖；编号只是第一次配置时的先后偏好。其他资源依赖的是具体条件，不是整个 HostConfig 的阶段。防火墙那一段只由 FirewallApply 动作触发，展开为图 7。"),
 ("f07", ["f07"], "图 7　防火墙事务的状态", "第 5.3 节",
  "第一次启用和改规则走同一个事务：先保存现状并挂好回退，再写规则，外面确认过才算数。回退是从哪来回哪去：首次启用回到 Disabled，改规则回到旧基线，从 Drifted 开始的回到 Drifted。时序见图 14。"),
 ("f08", ["f08"], "图 8　模板的状态机", "第 5.4 节",
  "下载、建临时 VM、安装、封装。中途失败一律删掉半成品从头建。"),
 ("f09", ["f09a", "f09b"], "图 9　一组的状态机（数据面）", "第 4.3、5.5、6.5 节",
  "上图是阶段之间的转换；下图左边是开通时按顺序做的九个步骤条件，右边是持续观察的健康条件和阶段的判定优先级。步骤条件做完就锁定，输入摘要变了才重做；健康条件每次巡检重新判断。"),
 ("f10", ["f10"], "图 10　一组的状态机（控制面视角）", "第 5.6 节",
  "所有转换都以版本对得上为前提。开通时代理自检的结论属于代理一侧，控制面才自动换，最多 3 次；在用的组代理不通只报告。销毁先进入保留期，可以撤销。"),
 ("f11", ["f11"], "图 11　agent 自身升级", "第 5.7 节",
  "新版本本机自检通过还不够，必须有控制面从外面连上后发来的确认，才记为最后确认的版本；否则试用期定时器到点自动回滚。时序见图 18。"),
 ("f12", ["f12"], "图 12　信任与证书", "第 11.3、11.4 节",
  "两个互不信任的 CA，各签一类证书；握手时除了 CA 签名，双方还要核对固定的公钥指纹。agent 程序带发布签名。左边这些密钥材料都在你电脑的密钥目录里，这台电脑等于所有宿主机的 root。"),
 ("f13", ["f13"], "图 13　时序：接入一台宿主机", "第 10.1 节",
  "指纹由你先从 PVE 网页读出并提交，控制面连上去看到的一致才继续。root 密码只用一次。agent 启动前先跑只读的预检。防火墙那一段见图 14。"),
 ("f14", ["f14"], "图 14　时序：防火墙事务", "第 5.3 节",
  "步骤号与正文的表一致。确认必须来自外面新建的连接；agent 接受确认前还要核对防火墙确实开着、回退没有触发过、规则没有变。黄色框是没有确认时由独立单元执行的回退。"),
 ("f15", ["f15"], "图 15　时序：开通一组（含开通时换代理）", "第 10.2、10.3 节",
  "黄色框是自检结论属于代理一侧时的分支：控制面先核对版本和代理对得上，再换代理；agent 从 GatewayFirewalled 起重做三步，网关不用重建。"),
 ("f16", ["f16"], "图 16　时序：控制面离线时的纠偏", "第 10.4 节",
  "网关停了自动启动；租户自己关掉工作 VM 不管；开通到一半的组照样做完。控制面上线后拿到的是每个变过的资源现在的状态。"),
 ("f17", ["f17"], "图 17　时序：同步协议", "第 7 节",
  "先认身份（库标识、状态序号、结构修订号），再按资源下发控制面定好的字节；回报是「序号之后变过的资源的当前状态」；对账遇到只可能来自数据库回滚或两个控制面的冲突，一律停下等你接管。"),
 ("f18", ["f18"], "图 18　时序：agent 升级的试用与确认", "第 5.7、10.9 节",
  "试用期定时器在切换之前就启动，由独立的单元负责回滚。10 分钟内没有外部确认就回到最后确认的版本。"),
]


def prep(svg, key):
    svg = re.sub(r'<\?xml[^>]*\?>', '', svg)
    svg = re.sub(r'<!DOCTYPE[^>]*>', '', svg, flags=re.S)
    svg = re.sub(r'<!--.*?-->', '', svg, flags=re.S)
    svg = re.sub(r'font-family="[^"]*"', f'font-family="{FONT_STACK}"', svg)
    m = re.search(r'<svg[^>]*>', svg)
    tag = m.group(0)
    w = re.search(r'width="([\d.]+)(pt|px)?"', tag)
    width = float(w.group(1)) * (1.333 if (w.group(2) == "pt") else 1.0) if w else 1000
    newtag = re.sub(r'\s(width|height)="[^"]*"', '', tag)
    newtag = newtag.replace('<svg', f'<svg style="width:100%;max-width:{width:.0f}px;height:auto" role="img"', 1)
    svg = svg.replace(tag, newtag, 1)
    svg = re.sub(r'id="([^"]+)"', lambda m: f'id="{key}_{m.group(1)}"', svg)
    svg = re.sub(r'xlink:href="#([^"]+)"', lambda m: f'xlink:href="#{key}_{m.group(1)}"', svg)
    return svg.strip()


def legend():
    items = [("ctl", "控制面"), ("dp", "数据面（agent、PVE、宿主机）"), ("vm", "虚拟机"), ("ext", "外部、你、独立的 systemd 单元")]
    st = [("run", "进行中"), ("ok", "正常、完成"), ("wait", "等待、需注意"), ("bad", "失败、回退"), ("end", "结束、删除")]
    a = "".join(f'<span class="chip" style="background:{C[k+"_fill"]};border-color:{C[k+"_line"]}">{t}</span>' for k, t in items)
    b = "".join(f'<span class="chip" style="background:{C[k+"_fill"]};border-color:{C[k+"_line"]}">{t}</span>' for k, t in st)
    return f'<div class="legend"><div><b>组件</b>　{a}</div><div><b>状态</b>　{b}</div><div><b>线条</b>　实线箭头：调用或转换；虚线箭头：返回、回退、或需要外部条件的转换；点线：从任一状态都可以发生</div></div>'


def main():
    toc = "".join(f'<li><a href="#{k}">{html.escape(t)}</a> <span class="ref">{r}</span></li>' for k, _, t, r, _ in FIGS)
    cards = []
    n_svg = 0
    for k, files, t, r, d in FIGS:
        figs = ""
        for f in files:
            figs += f'<div class="fig">{prep(open(f"out/{f}.svg").read(), f)}</div>'
            n_svg += 1
        cards.append(f'<section class="card" id="{k}"><h2>{html.escape(t)}</h2><p class="desc">{html.escape(d)}<span class="ref">　对应 {DOC} {r}</span></p>{figs}<p class="top"><a href="#toc">回到目录</a></p></section>')
    page = f'''<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>claudam 架构设计 v0.4 图册</title>
<style>
:root {{ color-scheme: light; }}
body {{ margin:0; background:#f5f6f8; color:#222; font-family:{FONT_STACK}; line-height:1.6; }}
header {{ background:white; border-bottom:1px solid #e2e4e8; padding:28px 40px 18px; }}
h1 {{ margin:0 0 6px; font-size:24px; }}
.sub {{ color:#555; font-size:14px; }}
main {{ max-width:1500px; margin:0 auto; padding:24px 32px 60px; }}
.legend {{ background:white; border:1px solid #e2e4e8; border-radius:10px; padding:12px 18px; font-size:13px; margin-bottom:18px; }}
.legend div {{ margin:4px 0; }}
.chip {{ display:inline-block; border:1.2px solid; border-radius:6px; padding:1px 8px; margin:2px 6px 2px 0; font-size:12px; }}
#toc {{ background:white; border:1px solid #e2e4e8; border-radius:10px; padding:12px 18px 12px 18px; margin-bottom:22px; }}
#toc ol {{ columns:2; margin:6px 0; padding-left:22px; font-size:14px; list-style:none; }}
#toc a {{ color:#2457c5; text-decoration:none; }}
.ref {{ color:#888; font-size:12px; white-space:nowrap; }}
.card {{ background:white; border:1px solid #e2e4e8; border-radius:12px; padding:18px 22px 10px; margin:0 0 22px; }}
.card h2 {{ font-size:18px; margin:0 0 4px; }}
.desc {{ margin:0 0 12px; color:#444; font-size:14px; }}
.fig {{ overflow-x:auto; text-align:center; padding:6px 0; }}
.fig + .fig {{ border-top:1px dashed #e2e4e8; margin-top:6px; padding-top:14px; }}
.top {{ text-align:right; font-size:12px; margin:4px 0 0; }}
.top a {{ color:#888; }}
@media print {{ .card {{ page-break-inside: avoid; }} .top {{ display:none; }} }}
</style></head><body>
<header><h1>claudam 架构设计 v0.4 图册</h1>
<div class="sub">配套《{DOC}》（claudam 架构设计 v0.4，2026-12-09）。图中的状态名、条件名、动作名与正文一致；每张图下注明对应的正文章节。</div></header>
<main>
{legend()}
<nav id="toc"><b>目录</b><ol>{toc}</ol></nav>
{''.join(cards)}
</main></body></html>'''
    open("out/atlas.html", "w").write(page)
    print("figures", len(FIGS), "svgs", n_svg, "bytes", len(page.encode()))


main()
