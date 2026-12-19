"""图 13–18：时序图。自写的生成器，按汉字 1em、ASCII 约 0.55em 估算文字宽度。"""
import html
from style import FONT_STACK, C

FS = 12.5          # message font size
LH = 16            # line height

def tw(s, fs=FS):
    w = 0.0
    for ch in s:
        o = ord(ch)
        if o >= 0x2E80 or ch in "，。：；（）、「」·→←×≤≥…":
            w += 1.0
        elif ch == " ":
            w += 0.3
        elif ch in "il.,:;|'!()[]{}/":
            w += 0.32
        elif ch.isupper() or ch in "mwMW@%&":
            w += 0.66
        else:
            w += 0.55
    return w * fs

def lines_w(text, fs=FS):
    return max(tw(l, fs) for l in text.split("\n"))

KIND = {"user": ("ext_fill", "ext_line"), "ctl": ("ctl_fill", "ctl_line"), "agent": ("dp_fill", "dp_line"),
        "vm": ("vm_fill", "vm_line"), "ext": ("ext_fill", "ext_line"), "pve": ("dp_fill", "dp_line")}

def render(title, parts, steps, numbered=True):
    n = len(parts)
    pw = [lines_w(lbl, 13) + 28 for _, lbl, _ in parts]
    gaps = [max((pw[i] + pw[i + 1]) / 2 + 24, 150) for i in range(n - 1)]
    idx = {k: i for i, (k, _, _) in enumerate(parts)}
    def need(i, j, w):
        if i > j: i, j = j, i
        if i == j: return
        cur = sum(gaps[i:j])
        if cur < w:
            d = (w - cur) / (j - i)
            for k in range(i, j): gaps[k] += d
    for st in steps:
        t = st[0]
        if t in ("msg", "ret"):
            need(idx[st[1]], idx[st[2]], lines_w(st[3]) + 36)
        elif t == "self":
            i = idx[st[1]]; w = lines_w(st[2]) + 24
            if i < n - 1: gaps[i] = max(gaps[i], w / 2 + 30)
            if i > 0: gaps[i - 1] = max(gaps[i - 1], w / 2 + 30)
        elif t == "note":
            pass
    # 首尾两个参与者身上的自处理框可能比表头宽，边距要按它们留
    selfw = [0.0] * n
    k = 0
    for st in steps:
        if st[0] in ("msg", "ret", "self"):
            k += 1
        if st[0] == "self":
            w = lines_w(st[2]) + 22 + (tw(f"{k}. ") if numbered else 0)
            selfw[idx[st[1]]] = max(selfw[idx[st[1]]], w)
    left = max(pw[0] / 2, selfw[0] / 2, 60) + 30
    xs = [left]
    for g in gaps: xs.append(xs[-1] + g)
    width = xs[-1] + max(pw[-1] / 2, selfw[-1] / 2, 60) + 30
    # second pass: compute y
    y = 30
    out = []
    head_y = y
    head_h = max(len(lbl.split("\n")) for _, lbl, _ in parts) * LH + 16
    y += head_h + 24
    frames = []
    body = []
    def text_block(x, y0, text, anchor="middle", fs=FS, color=C["text"], weight="normal"):
        res = []
        for k, l in enumerate(text.split("\n")):
            res.append(f'<text x="{x:.1f}" y="{y0 + k * LH:.1f}" font-size="{fs}" fill="{color}" text-anchor="{anchor}" font-weight="{weight}">{html.escape(l)}</text>')
        return "".join(res)
    num = 0
    for st in steps:
        t = st[0]
        if t in ("msg", "ret"):
            a, b, text = idx[st[1]], idx[st[2]], st[3]
            num += 1
            nl = len(text.split("\n"))
            ty = y + 2
            xa, xb = xs[a], xs[b]
            mid = (xa + xb) / 2
            lab = (f"{num}. " if numbered else "") + text.split("\n")[0]
            rest = text.split("\n")[1:]
            body.append(text_block(mid, ty + 10, "\n".join([lab] + rest)))
            ay = y + nl * LH + 8
            dash = ' stroke-dasharray="6,4"' if t == "ret" else ""
            col = C["ctl_line"] if st[1] in CTL else ("#555555")
            body.append(f'<line x1="{xa:.1f}" y1="{ay:.1f}" x2="{xb:.1f}" y2="{ay:.1f}" stroke="{col}" stroke-width="1.4"{dash}/>')
            d = 1 if xb > xa else -1
            body.append(f'<polygon points="{xb:.1f},{ay:.1f} {xb - d * 9:.1f},{ay - 4.5:.1f} {xb - d * 9:.1f},{ay + 4.5:.1f}" fill="{col}"/>')
            y = ay + 14
        elif t == "self":
            a, text = idx[st[1]], st[2]
            num += 1
            nl = len(text.split("\n"))
            w = lines_w(text) + 22 + (tw(f"{num}. ") if numbered else 0)
            h = nl * LH + 12
            kind = parts[a][2]
            f, l = C[KIND[kind][0]], C[KIND[kind][1]]
            body.append(f'<rect x="{xs[a] - w / 2:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h:.1f}" rx="5" fill="{f}" stroke="{l}" stroke-width="1"/>')
            lines = text.split("\n"); lines[0] = (f"{num}. " if numbered else "") + lines[0]
            body.append(text_block(xs[a], y + 16, "\n".join(lines)))
            y += h + 12
        elif t == "frame":
            a, b, label = idx[st[1]], idx[st[2]], st[3]
            fx1 = 8 if min(a, b) == 0 else min(xs[a], xs[b]) - 70          # 贴到最左的参与者时，框一直画到左边缘
            fx2 = width - 8 if max(a, b) == n - 1 else max(xs[a], xs[b]) + 70
            frames.append([fx1, fx2, y, None, label, st[4] if len(st) > 4 else "alt"])
            y += 30
        elif t == "end":
            fr = [f for f in frames if f[3] is None][-1]
            fr[3] = y + 2
            y += 16
        elif t == "gap":
            y += st[1]
    height = y + 30
    # lifelines
    out.append(f'<rect x="0" y="0" width="{width:.0f}" height="{height:.0f}" fill="white"/>')
    for fr in frames:
        x1, x2, y1, y2, label, kind = fr
        x1 = max(x1, 8); x2 = min(x2, width - 8)
        stroke = C["wait_line"] if kind == "alt" else C["muted"]
        fill = "#fffbea" if kind == "alt" else "#f7f7f7"
        out.append(f'<rect x="{x1:.1f}" y="{y1:.1f}" width="{x2 - x1:.1f}" height="{y2 - y1:.1f}" fill="{fill}" stroke="{stroke}" stroke-width="1.2" stroke-dasharray="5,3" rx="4"/>')
        lw = tw(label, 12) + 18
        out.append(f'<path d="M{x1:.1f},{y1:.1f} h{lw:.1f} v14 l-8,8 h{-(lw - 8):.1f} z" fill="{stroke}"/>')
        out.append(f'<text x="{x1 + 8:.1f}" y="{y1 + 15:.1f}" font-size="12" fill="white" font-weight="bold">{html.escape(label)}</text>')
    for i, (k, lbl, kind) in enumerate(parts):
        f, l = C[KIND[kind][0]], C[KIND[kind][1]]
        out.append(f'<line x1="{xs[i]:.1f}" y1="{head_y + head_h:.1f}" x2="{xs[i]:.1f}" y2="{height - 14:.1f}" stroke="{l}" stroke-width="1" stroke-dasharray="3,4" opacity="0.8"/>')
        out.append(f'<rect x="{xs[i] - pw[i] / 2:.1f}" y="{head_y:.1f}" width="{pw[i]:.1f}" height="{head_h:.1f}" rx="7" fill="{f}" stroke="{l}" stroke-width="1.3"/>')
        nl = len(lbl.split("\n"))
        out.append(text_block(xs[i], head_y + head_h / 2 - (nl - 1) * LH / 2 + 5, lbl, fs=13, weight="bold"))
    out.extend(body)
    svg = f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {width:.0f} {height:.0f}" width="{width:.0f}" height="{height:.0f}" font-family="{FONT_STACK}">' + "".join(out) + "</svg>"
    return svg

CTL = {"ctl", "sync"}

SEQ = {}

# ---------------------------------------------------------------- 13 接入（01 第 10.1 节）
SEQ["f13"] = ("接入一台宿主机",
    [("you", "你", "user"), ("ctl", "cc-control", "ctl"), ("ssh", "宿主机\n（SSH · 系统）", "ext"), ("agent", "cc-agent", "agent"), ("pve", "PVE\n本机接口", "pve")],
    [("self", "you", "在 PVE 网页的节点 Shell 里用只读命令\n读出 SSH 主机密钥指纹和 8006 证书指纹"),
     ("msg", "you", "ctl", "POST /api/v1/hosts（地址 + 你读到的指纹）"),
     ("msg", "ctl", "ssh", "连过去：看到的两个指纹\n都与你提交的一致才继续"),
     ("ret", "ctl", "you", "Registered"),
     ("msg", "you", "ctl", "enroll（一次 root 密码）→ Enrolling"),
     ("msg", "ctl", "ssh", "用密码登录一次 · 装 SSH 公钥\n用密钥新开一条连接确认 · 密码不保存"),
     ("msg", "ctl", "ssh", "上传 agent 并核对指纹 · 写 agent.yaml 和 controller.json\n装 systemd 单元和回退脚本"),
     ("msg", "ssh", "agent", "初始化"),
     ("self", "agent", "生成 TLS 私钥和证书请求\n数据密钥 · 库标识"),
     ("msg", "agent", "pve", "建用户 cc-agent@pve · 角色 CCAgent · 令牌"),
     ("msg", "ctl", "ssh", "取证书请求（只取公钥）· 签发 · 写回证书"),
     ("msg", "ssh", "agent", "预检（只读）：PVE 版本 · 令牌权限\nsshd 片段目录 · 磁盘序列号 · 待应用的网络改动"),
     ("frame", "ctl", "agent", "预检有不过的项", "alt"),
     ("ret", "ssh", "ctl", "EnrollFailed，说明原因；修好后可重试"),
     ("end",),
     ("msg", "ssh", "agent", "启动 agent"),
     ("msg", "ctl", "agent", "9443 连上 · 核对证书指纹\n下发 HostConfig → Converging"),
     ("msg", "agent", "pve", "各段独立收敛：SSH · 内核 · 服务 · 存储 · 数据盘 · SDN · 资源池"),
     ("msg", "ctl", "agent", "FirewallApply → 防火墙事务（图 14）"),
     ("ret", "agent", "ctl", "全部条件为真：HostConfig Ready"),
     ("ret", "ctl", "you", "宿主机 Ready"),
     ("msg", "ctl", "agent", "声明两个模板（图 8）"),
     ("msg", "ctl", "agent", "放第一位租户之前：UpgradePackages，再 Reboot\n确认重启后一切自己恢复"),
    ], True)

# ---------------------------------------------------------------- 14 防火墙事务（01 第 5.3 节，步骤号与正文一致）
SEQ["f14"] = ("防火墙事务",
    [("ctl", "cc-control\n（从外面）", "ctl"), ("agent", "cc-agent", "agent"), ("unit", "回退定时器\n开机守卫", "ext"), ("pve", "PVE 防火墙\n8006 · 22 · 探测端口", "pve")],
    [("frame", "ctl", "pve", "只在第一次启用时", "loop"),
     ("msg", "ctl", "pve", "步骤 0：从外面连 agent 的探测端口，确认此时是通的"),
     ("end",),
     ("msg", "ctl", "agent", "FirewallApply 动作"),
     ("self", "agent", "步骤 1：保存现状\ncluster.fw · host.fw · 启用状态 → 事务目录"),
     ("msg", "agent", "unit", "步骤 2：启动 5 分钟定时器，确认在跑 → Armed"),
     ("msg", "agent", "pve", "步骤 3：写规则（底线规则 + 附加规则）· 启用 · 读回逐条核对"),
     ("self", "agent", "步骤 4：等规则在内核里生效\n公布事务号、随机数 → PendingConfirm"),
     ("ret", "agent", "ctl", "长轮询看到 PendingConfirm"),
     ("msg", "ctl", "agent", "步骤 5：新建连接，9443 完成双向证书握手并取回随机数"),
     ("msg", "ctl", "pve", "步骤 5：新建连接，8006 的证书指纹一致 · 22 能用密钥登录"),
     ("msg", "ctl", "pve", "步骤 5（第一次启用）：探测端口必须变得不通"),
     ("msg", "ctl", "agent", "步骤 6：FirewallConfirm 动作（事务号 + 随机数）"),
     ("self", "agent", "步骤 7：核对 事务仍未决 · 回退没有触发过\n防火墙开着 · 规则摘要等于事务的 · 内核里有规则"),
     ("msg", "agent", "unit", "取消定时器，核对已取消"),
     ("self", "agent", "这份规则记为基线 → Confirmed"),
     ("frame", "ctl", "pve", "没有确认 · 确认核对不过 · agent 崩了 · 宿主机重启", "alt"),
     ("msg", "unit", "pve", "定时器到点或开机守卫触发：\n把步骤 1 保存的文件原样写回"),
     ("self", "agent", "回到事务之前的状态\nlastTransaction.result = Reverted"),
     ("end",),
    ], False)

# ---------------------------------------------------------------- 15 开通含换代理（01 第 10.2、10.3 节）
SEQ["f15"] = ("开通一组（含开通时代理不通自动换）",
    [("you", "你", "user"), ("ctl", "cc-control", "ctl"), ("agent", "cc-agent", "agent"), ("pve", "PVE", "pve"), ("gw", "网关 VM", "vm"), ("work", "工作 VM", "vm")],
    [("msg", "you", "ctl", "POST /api/v1/tenants（组数，带幂等键）"),
     ("self", "ctl", "一个事务：宿主机 · 号位 · 存储 · 代理 · 编号\n→ Scheduled"),
     ("msg", "ctl", "agent", "下发密钥 ×2（代理账号密码 · 密码哈希）"),
     ("msg", "ctl", "agent", "下发 Tenant generation=1 → Declared"),
     ("self", "agent", "采纳（一个事务）：落盘 · observedGeneration=1\n标出待做的步骤"),
     ("msg", "agent", "pve", "Admitted · NetworkReady（SDN 锁 · 建 VNet · 应用 · 确认）"),
     ("msg", "agent", "pve", "GatewayCreated（克隆带名称、备注、资源池）\nGatewayFirewalled（出只到本组代理）"),
     ("msg", "agent", "gw", "GatewayConfigured：开机 · ccgw apply（标准输入）"),
     ("msg", "agent", "gw", "ProxyVerified：ccgw selfcheck 两轮，间隔 30 秒"),
     ("frame", "ctl", "gw", "分支：结论是代理一侧的问题（开通中，最多换 3 次）"),
     ("self", "agent", "ProxyVerified 为假（details.proxy · 错误类别）\n→ Blocked，让出开通位"),
     ("ret", "agent", "ctl", "长轮询：ProxyCheckFailed"),
     ("self", "ctl", "核对：版本对得上 · 失败的就是当前代理\n旧代理标 Bad · 分配新代理 → ProxySwapping"),
     ("msg", "ctl", "agent", "下发密钥新版本 · Tenant generation=2"),
     ("msg", "agent", "pve", "重做 GatewayFirewalled（按新代理地址放行）"),
     ("msg", "agent", "gw", "重做 GatewayConfigured · ProxyVerified（网关不重建）"),
     ("end",),
     ("msg", "agent", "pve", "WorkCreated（克隆 · cloud-init · 扩盘 · 磁盘限流）"),
     ("msg", "agent", "work", "WorkBooted · WorkVerified（验收探测 · 读主机公钥）"),
     ("self", "agent", "everReady = true → Ready\n之后默认不再对工作 VM 调 Guest Agent"),
     ("ret", "agent", "ctl", "长轮询：observedGeneration = generation · Ready"),
     ("msg", "you", "ctl", "GET /api/v1/tenants"),
     ("ret", "ctl", "you", "编号 · 阶段 · 出口 IP"),
    ], True)

# ---------------------------------------------------------------- 16 离线纠偏（01 第 10.4 节）
SEQ["f16"] = ("控制面离线时的纠偏",
    [("ctl", "cc-control\n（你的电脑）", "ctl"), ("agent", "cc-agent", "agent"), ("pve", "PVE", "pve"), ("gw", "网关 VM", "vm"), ("work", "工作 VM", "vm")],
    [("frame", "ctl", "work", "你的电脑离线期间", "loop"),
     ("msg", "agent", "pve", "观察器（30 秒内）：网关 VM 停了 → GatewayRunning 为假"),
     ("msg", "agent", "pve", "自动纠正：启动网关"),
     ("msg", "agent", "gw", "等 Guest Agent · 核对配置摘要"),
     ("self", "agent", "条件恢复 · 记事件\n一小时内第 6 次：停止纠正这一项，Flapping → Degraded"),
     ("msg", "agent", "pve", "观察器：工作 VM 被租户关机"),
     ("self", "agent", "spec.work.power 是 Unmanaged：不管\n状态里如实显示"),
     ("self", "agent", "开通到一半的组：继续按声明做完"),
     ("end",),
     ("msg", "ctl", "agent", "上线：GET /v1/status/changes?store=…&since=…&wait=30"),
     ("ret", "agent", "ctl", "每个变过的资源现在的状态"),
     ("msg", "ctl", "agent", "按编号拉取事件"),
     ("ret", "agent", "ctl", "期间的事件"),
     ("self", "ctl", "只用版本对得上的状态算阶段\nGET /api/v1/status 显示期间发生了什么"),
    ], True)

# ---------------------------------------------------------------- 17 同步协议（01 第 7 节）
SEQ["f17"] = ("同步协议：身份、下发、回报、对账",
    [("sync", "同步器\n（cc-control）", "ctl"), ("api", "agent 接口\n:9443", "agent"), ("store", "本地库", "agent"), ("ctrl", "控制器", "agent")],
    [("msg", "sync", "api", "GET /v1/info"),
     ("ret", "api", "sync", "storeId · statusSeq · schemaRevision"),
     ("frame", "sync", "store", "库标识变了：本地库被重建过", "alt"),
     ("self", "sync", "重新播种：重发全部资源和密钥\n没有结果的动作标为 Lost"),
     ("end",),
     ("msg", "sync", "api", "下发 Tenant aB3xQ9：generation=N\n规范化 JSON 字节 + 摘要 · controllerId · epoch"),
     ("self", "api", "校验：登记的控制面且代际号不低 · 严格解析\n底线 · 唯一性 · 墓碑 · 版本只增"),
     ("msg", "api", "store", "采纳（一个事务）：原样保存字节和摘要\nobservedGeneration · 标出待重做的步骤"),
     ("ret", "api", "sync", "成功（落盘后才返回）"),
     ("msg", "api", "ctrl", "入队"),
     ("self", "ctrl", "落盘意图 → 动手 → 任务号落盘\n→ 再观察 → 更新条件"),
     ("msg", "ctrl", "store", "写 status；有实质变化 statusSeq 才加一"),
     ("msg", "sync", "api", "GET /v1/status/changes?store=…&since=R&wait=30"),
     ("ret", "api", "sync", "序号大于 R 的资源的当前状态（不是变更日志）"),
     ("frame", "sync", "ctrl", "每 10 分钟，以及每次重新连上：全量对账", "loop"),
     ("msg", "sync", "api", "取清单"),
     ("ret", "api", "sync", "名字 · 版本 · 摘要"),
     ("self", "sync", "数据库有而 agent 没有或更旧：重新下发\nagent 有而数据库没有：只记事件"),
     ("end",),
     ("frame", "sync", "ctrl", "冲突：agent 的版本更新，或版本相同而摘要不同", "alt"),
     ("self", "sync", "严重事件 · 停止对这台宿主机的写入\n等你执行「接管」（从 agent 导入）"),
     ("end",),
     ("frame", "sync", "ctrl", "写请求来自代际号更低的控制面", "alt"),
     ("ret", "api", "sync", "拒绝：StaleController，对方转为只读"),
     ("end",),
    ], True)

# ---------------------------------------------------------------- 18 agent 升级（01 第 5.7、10.9 节）
SEQ["f18"] = ("agent 升级：试用与外部确认",
    [("ctl", "cc-control", "ctl"), ("old", "cc-agent\n最后确认的版本", "agent"), ("unit", "试用期定时器\n回滚单元", "ext"), ("new", "cc-agent\n新版本", "agent")],
    [("msg", "ctl", "old", "上传程序到程序仓"),
     ("msg", "ctl", "old", "下发 AgentRelease"),
     ("self", "old", "核对文件指纹和发布签名\n指纹不在失败名单里 → Staged"),
     ("self", "old", "停止接新的改动步骤 · 等手上的 PVE 任务\n（最多 5 分钟）→ Draining"),
     ("msg", "old", "unit", "启动试用期定时器（10 分钟）"),
     ("msg", "old", "new", "切换到新版本 · 重启 → Trial"),
     ("self", "new", "本机自检\n试用期内只观察、不做新的改动"),
     ("msg", "ctl", "new", "外部确认：从外面连上 9443（证书指纹对上）后发来确认"),
     ("msg", "new", "unit", "取消定时器"),
     ("self", "new", "记为「最后确认的版本」→ Running"),
     ("frame", "ctl", "new", "分支：本机自检失败 · 连续启动失败 · 10 分钟内没收到确认", "alt"),
     ("msg", "unit", "old", "切回最后确认的版本并重启\n→ RollingBack → Running"),
     ("self", "old", "失败的指纹记进名单，不再自动尝试"),
     ("ret", "old", "ctl", "回报：已回滚及原因"),
     ("end",),
     ("frame", "ctl", "new", "升级通道坏了", "alt"),
     ("msg", "ctl", "old", "接入器经 SSH 22 重装 agent"),
     ("end",),
    ], True)

if __name__ == "__main__":
    import os, sys
    os.makedirs("out", exist_ok=True)
    only = set(sys.argv[1:])
    for k, (title, parts, steps, numbered) in SEQ.items():
        if only and k not in only:
            continue
        open(f"out/{k}.svg", "w").write(render(title, parts, steps, numbered))
        print(k, "ok")
