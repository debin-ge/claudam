"""图 1–12：结构图与状态机，用 Graphviz 画。运行后在 out/ 下生成 fNN.dot、fNN.svg、fNN.png。"""
from style import FONT, C


def head(rankdir="TB", extra=""):
    return f'''digraph G {{
  graph [rankdir={rankdir}, fontname="{FONT}", fontsize=13, bgcolor="white", pad=0.25, nodesep=0.45, ranksep=0.55, {extra}];
  node  [fontname="{FONT}", fontsize=12, shape=box, style="rounded,filled", fillcolor="white", color="#555555", penwidth=1.2, margin="0.16,0.08"];
  edge  [fontname="{FONT}", fontsize=10.5, color="#555555", fontcolor="#333333", arrowsize=0.7, penwidth=1.1];
'''


def st(name, label, kind="run"):
    f, l = C[kind + "_fill"], C[kind + "_line"]
    return f'  {name} [label="{label}", fillcolor="{f}", color="{l}"];\n'


def note(name, label):
    return f'  {name} [shape=note, style=filled, fillcolor="#fffdf2", color="#c9b458", fontsize=11, label="{label}"];\n'


def table(title, line, rows, cols=2, head_bg=None, bg="white"):
    """rows: 每行是若干单元格文字的元组。"""
    head_bg = head_bg or line
    body = ""
    for r in rows:
        body += "<TR>" + "".join(f'<TD ALIGN="LEFT">{c}</TD>' for c in r) + "</TR>\n"
    return f'''<<TABLE BORDER="1" COLOR="{line}" CELLBORDER="0" CELLSPACING="0" CELLPADDING="4" BGCOLOR="{bg}">
<TR><TD COLSPAN="{cols}" BGCOLOR="{head_bg}"><FONT COLOR="white" POINT-SIZE="13"><B>{title}</B></FONT></TD></TR>
{body}</TABLE>>'''


FIGS = {}

# ---------------------------------------------------------------- 1 总体结构
FIGS["f01"] = head("TB", 'compound=true, ranksep=0.6, nodesep=0.35') + f'''
  you [label="你（管理员）", shape=ellipse, fillcolor="{C['ext_fill']}", color="{C['ext_line']}"];
  subgraph cluster_ctl {{
    label="你的电脑 · 控制面（Docker Compose）"; style="rounded,filled"; fillcolor="#f6f9ff"; color="{C['ctl_line']}"; fontcolor="{C['ctl_line']}";
    api   [label="对你的接口\\n127.0.0.1:7080 · 管理令牌 · 校验 Host 头", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
    sched [label="调度与准入\\n代理分配器", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
    sync  [label="同步器（每台宿主机一个）\\n下发 · 长轮询 · 对账\\n发起并确认防火墙事务", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
    enroll[label="接入器（SSH）\\n装 agent · 重装 agent · 应急", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
    pki   [label="证书与密钥\\n两个私有 CA · 发布签名密钥 · 主密钥文件", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
    pg    [label="PostgreSQL（端口不对外发布）\\n期望（唯一来源）· 状态镜像\\n代理池 · 事件 · 审计", shape=cylinder, style="filled", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
  }}
  subgraph cluster_host {{
    label="宿主机 pve01 · 数据面"; style="rounded,filled"; fillcolor="#f5fbf7"; color="{C['dp_line']}"; fontcolor="{C['dp_line']}";
    subgraph cluster_agent {{
      label="cc-agent（Go · root · systemd · 带看门狗）"; style="rounded"; color="{C['dp_line']}"; fontcolor="{C['dp_line']}";
      aapi  [label="接口 :9443\\n资源 · 密钥 · 动作 · 程序 · 状态 · 事件", fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
      store [label="本地库 SQLite\\n期望副本 · 状态 · 意图记录 · PVE 任务号\\n动作 · 密钥密文 · 事件", shape=cylinder, style="filled", fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
      ctrl  [label="控制器\\nHostConfig · Template · Tenant", fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
      obs   [label="观察器（定时巡检）\\n更新健康条件", fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
      exec  [label="执行器\\nPVE · 宿主机 · Guest", fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
    }}
    units [label="独立的 systemd 单元\\n防火墙回退与开机守卫 · 升级试用期回滚\\n关超线程 · 软件包升级", fillcolor="{C['wait_fill']}", color="{C['wait_line']}"];
    pve  [label="PVE\\n本机接口 127.0.0.1:8006\\nagent 自己的令牌", fillcolor="white", color="{C['dp_line']}"];
    os   [label="宿主机系统\\nsshd · sysctl · 防火墙文件 · 超线程", fillcolor="white", color="{C['dp_line']}"];
    gw   [label="网关 VM × N\\nAlpine · sing-box", fillcolor="{C['vm_fill']}", color="{C['vm_line']}"];
    work [label="工作 VM × N\\nUbuntu · 租户使用", fillcolor="{C['vm_fill']}", color="{C['vm_line']}"];
    plat [label="平台接入点 VM\\n（预留）", fillcolor="{C['end_fill']}", color="{C['end_line']}", style="rounded,filled,dashed"];
  }}
  socks [label="SOCKS5 代理\\n每组独占", shape=ellipse, fillcolor="{C['ext_fill']}", color="{C['ext_line']}"];

  you -> api [label="HTTP（本机）"];
  you -> pve [label="8006 网页\\n只有你 · 最后的应急", style=dashed, color="{C['ext_line']}", constraint=false];
  api -> pg; api -> sched; sched -> pg; sync -> pg [dir=both];
  pki -> sync [style=dashed, arrowhead=none]; pki -> enroll [style=dashed, arrowhead=none];
  sync -> aapi [label="HTTPS 9443 · TLS 1.3\\n双向证书 + 双向指纹固定\\n只由控制面发起", color="{C['ctl_line']}", fontcolor="{C['ctl_line']}", penwidth=1.8];
  enroll -> os [label="SSH 22 · 只收密钥\\n接入 · 重装 agent · 应急", color="{C['ctl_line']}", fontcolor="{C['ctl_line']}", style=dashed, constraint=false];
  aapi -> store; store -> ctrl; obs -> ctrl [label="发现偏差"]; ctrl -> exec;
  exec -> pve; exec -> os; obs -> pve [style=dashed, arrowhead=none];
  exec -> units [label="挂上 / 取消", style=dashed];
  units -> os [label="到点自己执行\\n不依赖 agent 进程"];
  pve -> gw; pve -> work;
  work -> gw [label="本组专用网"];
  gw -> socks [label="TCP · UDP · DNS"];
  plat -> gw [label="中转口 → 工作 VM 22", style=dashed];
}}
'''


# ---------------------------------------------------------------- 2 资源与对象模型
def res_box(title, line, spec_rows, status_rows):
    rows = "".join(f'<TR><TD ALIGN="LEFT">{r}</TD></TR>' for r in spec_rows)
    srows = "".join(f'<TR><TD ALIGN="LEFT">{r}</TD></TR>' for r in status_rows)
    return f'''<<TABLE BORDER="1" COLOR="{line}" CELLBORDER="0" CELLSPACING="0" CELLPADDING="4">
<TR><TD BGCOLOR="{line}"><FONT COLOR="white" POINT-SIZE="13"><B>{title}</B></FONT></TD></TR>
<TR><TD ALIGN="LEFT" BGCOLOR="{C['ctl_fill']}"><FONT COLOR="{C['ctl_line']}">spec（控制面写）· metadata.generation</FONT></TD></TR>
{rows}
<TR><TD ALIGN="LEFT" BGCOLOR="{C['dp_fill']}"><FONT COLOR="{C['dp_line']}">status（agent 写）· observedGeneration</FONT></TD></TR>
{srows}
</TABLE>>'''


def obj_box(title, line, rows):
    body = "".join(f'<TR><TD ALIGN="LEFT">{r}</TD></TR>' for r in rows)
    return f'''<<TABLE BORDER="1" COLOR="{line}" CELLBORDER="0" CELLSPACING="0" CELLPADDING="4" STYLE="ROUNDED">
<TR><TD BGCOLOR="{line}"><FONT COLOR="white" POINT-SIZE="13"><B>{title}</B></FONT></TD></TR>
{body}
</TABLE>>'''


FIGS["f02"] = head("LR", 'ranksep=1.1, nodesep=0.45') + f"""
  node [shape=plain, style="", fillcolor="white"];
  ten [label={res_box("资源 ｜ Tenant · 每组一份", C['ctl_line'],
      ["state（Present / Absent）· 号位 · 存储", "模板版本（网关 · 工作）· VNet",
       "gateway：VMID · 规格 · 出口地址 · 代理", "　中转 · 连接上限 · <B>incarnation</B>（加一 = 重建网关）",
       "work：VMID · 规格 · 密码哈希引用 · 平台公钥", "　磁盘限流 · power · <B>incarnation</B>（加一 = 重装）"],
      ["步骤条件：Admitted … WorkVerified（带 inputsDigest）", "健康条件：GatewayRunning · GatewayHealthy",
       "　ProxyHealthy · WorkPower · ConfigInSync", "everReady · 出口 IP · 主机公钥",
       "phase：Pending / Provisioning / Ready / Degraded", "　Updating / Blocked / Failed / Deleting / Deleted"])}];
  host [label={res_box("资源 ｜ HostConfig · 每台宿主机一份", C['dp_line'],
      ["身份（须与本机 agent.yaml 一致）", "SSH（exposure）· 内核 · 服务", "存储（local · 数据盘按序列号）",
       "防火墙（附加规则；底线规则由 agent 自己加）", "SDN（区域 · gwout · ccplat）· 资源池", "容量规则 · 策略"],
      ["各段条件：SSHHardened · KernelConfigured", "　ServicesConfigured · LocalStorageReady · DataDiskReady",
       "　FirewallConfirmed · SDNReady · PoolsReady", "健康条件：PVEHealthy · TimeSynced · DisksHealthy …",
       "防火墙：状态 · pendingChange · lastTransaction", "事实 · phase"])}];
  tpl [label={res_box("资源 ｜ Template · 每个版本一份", C['vm_line'],
      ["角色（网关 / 工作）· VMID（每版本一个）· 临时地址", "镜像（地址 · 校验值）· 配方 · 规格", "state；Ready 之后 spec 整体不可变"],
      ["phase：Pending / Downloading / Building / Installing", "　Sealing / Ready / Failed / Retired", "制品清单"])}];
  sec [label={obj_box("对象 ｜ Secret · （名字，版本）不可变", C['bad_line'],
      ["代理账号密码；工作 VM 的密码哈希", "只写不可读；不返回内容，也不返回摘要", "按引用按需补发；不再被引用后由控制面清除"])}];
  act [label={obj_box("对象 ｜ Action · 一次性操作", C['wait_line'],
      ["id · kind · target · issuedAt · ttlSeconds", "　preconditions · params", "只执行一次；有有效期和前置条件",
       "Accepted → Running → Succeeded / Failed", "　另有 Rejected · Expired",
       "宿主机：FirewallApply · FirewallConfirm · Reboot", "　UpgradePackages · RunChecks · AllowBulkDelete", "　Pause · Resume",
       "一组：Verify · RestartGatewayServices", "任何资源：Retry"])}];
  rel [label={obj_box("对象 ｜ AgentRelease · agent 应运行的版本", C['end_line'],
      ["版本 · 文件指纹 · 发布签名", "结构固定不变；走独立的升级通道", "两端版本不一致时也能用"])}];
  n1 [shape=note, style=filled, fillcolor="#fffdf2", color="#c9b458", fontsize=11, label="资源参与对账：控制面有的，agent 就该有同一版本。\\n对象不参与对账：Secret 按引用按需补发，\\nAction 发一次就完，AgentRelease 走独立的升级通道。\\n\\n控制面做决定前先核对版本：\\nstatus.observedGeneration 和所依据条件的\\nobservedGeneration 都等于数据库里的 generation 才算数。"];
  sec -> ten [dir=back, label="名字@版本"];
  act -> ten [label="target", style=dotted];
  rel -> ten [style=invis];
  ten -> tpl [label="引用版本\\n（只在代次加一时用到）"];
  ten -> host [label="前提：SDNReady · PoolsReady\\nFirewallConfirmed · KernelConfigured\\n所用存储对应的条件", style=dashed];
  tpl -> host [label="　　　　　　　　　前提：SDNReady\\n　　　　　　　　　　LocalStorageReady", style=dashed];
  ten -> n1 [style=invis];
  {{rank=same; tpl; host; n1}}
  {{rank=same; sec; act; rel}}
}}
"""

# ---------------------------------------------------------------- 3 控制面模块
FIGS["f03"] = head("TB", 'ranksep=0.5') + f'''
  node [fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
  you [label="你 / 以后的管理后台", shape=ellipse, fillcolor="{C['ext_fill']}", color="{C['ext_line']}"];
  api [label="对外接口\\n把请求转成资源 · 密钥 · 动作\\n破坏性操作要求确认 · 开通带幂等键"];
  sched [label="调度与准入\\n选宿主机 · 号位 · 存储\\n与 agent 共用同一个容量函数"];
  idg [label="编号生成\\n6 位随机 · 查重不分大小写 · 永不复用"];
  prox [label="代理池\\n导入 · 分配 · 出口 IP 查重\\n开通时自动换（≤3 次）· 熔断"];
  res [label="资源存储\\n期望（唯一来源）· 状态镜像\\n版本号 · 摘要 · 规范化字节"];
  stat [label="状态汇总\\n控制面视角的阶段\\n所有转换以版本对上为前提"];
  sync [label="同步器（每台宿主机一个）\\n下发 · 长轮询 · 事件 · 对账\\n防火墙事务的发起与确认 · agent 升级的确认 · 证书续期"];
  enroll [label="接入器（SSH）\\n接入 · 重装 agent · 应急命令"];
  pki [label="证书与密钥\\n两个 CA · 控制面客户端证书\\n发布签名 · 主密钥"];
  bak [label="备份\\n数据库 + 密钥目录\\n→ 加密的备份文件"];
  pg [label="PostgreSQL", shape=cylinder, style=filled];
  agent [label="各宿主机的 cc-agent", shape=box3d, style=filled, fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
  you -> api; api -> res; api -> sched; api -> stat [dir=back, label="查看"];
  sched -> idg; sched -> prox; sched -> res; prox -> res;
  res -> sync; sync -> stat; stat -> prox [label="ProxyVerified 为假\\n且版本与代理对得上"];
  sync -> agent [label="9443", color="{C['ctl_line']}", penwidth=1.8];
  enroll -> agent [label="SSH 22", style=dashed, color="{C['ctl_line']}"]; pki -> enroll [style=dashed]; pki -> sync [style=dashed];
  {{rank=same; res; stat}}
  res -> pg [style=dashed, arrowhead=none]; stat -> pg [style=dashed, arrowhead=none];
  bak -> pg [style=dashed, label="定时"]; bak -> pki [style=dashed, label="密钥目录"];
}}
'''

# ---------------------------------------------------------------- 4 agent 模块
FIGS["f04"] = head("TB", 'ranksep=0.5, nodesep=0.4') + f'''
  node [fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
  ctl [label="cc-control", shape=box3d, style=filled, fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
  srv [label="接口 :9443\\n校验（含底线）· 落盘 · 触发控制器"];
  store [label="本地库 SQLite（每次写入同步落盘）\\n期望副本 · 状态 · 意图记录 · PVE 任务号\\n动作 · 密钥密文 · 事件", shape=cylinder, style=filled];
  rec [label="调和框架\\n队列 · 退避 · 错误分类 · 条件读写\\n状态序号 · 意图记录"];
  c1 [label="HostConfig 控制器\\n含防火墙事务 · 一次一段"]; c2 [label="Template 控制器\\n一次一个"]; c3 [label="Tenant 控制器\\n开通位只有一个"];
  act [label="动作执行\\n按种类执行 Action · 记结果"];
  obs [label="观察器\\n定时巡检 · 更新健康条件"];
  q [label="PVE 串行执行队列\\n一次一个任务 · 任务号落盘 · 等它结束", shape=octagon, fillcolor="{C['wait_fill']}", color="{C['wait_line']}"];
  ep [label="PVE 执行器\\n127.0.0.1:8006 · agent 令牌"]; eh [label="宿主机执行器\\nsshd · sysctl · systemd 单元 · 超线程\\n磁盘健康 · 防火墙快照与回退"]; eg [label="Guest 执行器\\n经 PVE 调 Guest Agent\\n密钥走标准输入 · 硬超时 · 输出上限"];
  vault [label="密钥箱\\n数据密钥（只有 root 可读）"]; upg [label="升级器\\n版本目录 · 试用期 · 回滚"];
  units [label="独立的 systemd 单元\\n防火墙回退与开机守卫 · 试用期回滚\\n关超线程 · 软件包升级", fillcolor="{C['wait_fill']}", color="{C['wait_line']}"];
  ctl -> srv [label="资源 · 密钥 · 动作 · AgentRelease\\n长轮询状态", color="{C['ctl_line']}"];
  srv -> store; store -> rec; obs -> store; obs -> rec [label="入队"];
  srv -> act [label="Action"]; srv -> upg [label="AgentRelease"];
  rec -> c1; rec -> c2; rec -> c3;
  act -> c1 [label="FirewallApply\\nFirewallConfirm", style=dashed]; act -> eh [label="Reboot\\nUpgradePackages", style=dashed];
  c1 -> q; c2 -> q; c3 -> q; q -> ep;
  c1 -> eh; c2 -> eg; c3 -> eg;
  eg -> vault [style=dashed, arrowhead=none, label="解密"];
  eh -> units [label="挂上 / 取消", style=dashed]; upg -> units [style=dashed];
  {{rank=same; c1; c2; c3; act}}
}}
'''

# ---------------------------------------------------------------- 5 宿主机生命周期
FIGS["f05"] = head("TB", 'ranksep=0.45') + st("reg", "Registered\\n已登记（带你读到的指纹）", "wait") + st("enr", "Enrolling\\nSSH 装 agent · 预检") + st("ef", "EnrollFailed", "bad") + \
    st("conv", "Converging\\nHostConfig 收敛中") + st("ready", "Ready", "ok") + st("deg", "Degraded", "wait") + st("mnt", "Maintenance\\n重启 / 升级软件包") + \
    st("rm", "Removed", "end") + f'''
  start [shape=point, width=0.12, color="#333333"];
  start -> reg [label="POST /api/v1/hosts\\n地址 + SSH 主机密钥指纹"];
  reg -> enr [label="连上去看到的指纹一致\\n你提供一次 root 密码"];
  enr -> conv [label="agent 装好 · 预检通过\\n9443 连通且指纹对上\\n下发 HostConfig"];
  enr -> ef [label="任一步失败"]; ef -> enr [label="重试\\n已做的步骤会被认出来", style=dashed];
  conv -> ready [label="版本对上\\n且阶段 Ready"];
  ready -> deg [label="有条件为假"]; deg -> ready [label="恢复"];
  ready -> mnt [label="发出 Reboot 或\\nUpgradePackages 动作"]; deg -> mnt;
  mnt -> ready [label="动作有了结果\\n且版本对上"]; mnt -> deg;
  any [shape=plaintext, label="任一状态", fontsize=11, fontcolor="#666666"];
  any -> rm [label="已封存 · 这台上已没有组 · 你要求下线\\n删除指纹固定 · 卸载 agent", style=dotted];
''' + note("n1", "和阶段叠加的两个标志（不是阶段）\\n连接：Online 1 分钟内联系上 · Stale 1 到 10 分钟 · Offline 更久\\n封存 cordoned：cordon / uncordon 设置和取消\\n封存后不再开通新组，已有的组不受影响\\n另：agent 回报暂停开关生效时，阶段显示 Paused") + \
    note("n2", "可调度 = 阶段 Ready\\n且连接不是 Offline\\n且没有封存\\n且防火墙是 Confirmed\\n且 agent 版本不低于控制面要求") + '''
  {rank=same; ready; n1}
  {rank=same; mnt; n2}
}
'''

# ---------------------------------------------------------------- 6 HostConfig 各段独立收敛
secs = [("s1", "① SSHHardened", "sshd 只收密钥；本机回环确认密码登录被拒", None),
        ("s2", "② KernelConfigured", "超线程 · sysctl · KSM；开机时关超线程的单元", None),
        ("s3", "③ ServicesConfigured", "停止并禁用 rpcbind", None),
        ("s4", "④ LocalStorageReady", "local 的内容类型", None),
        ("s5", "⑤ DataDiskReady", "按 by-id 名字加容量认盘 · 必须完全空白才建", None),
        ("s6", "⑥ FirewallConfirmed", "防火墙事务（图 7）· 只由 FirewallApply 动作触发", C["wait_fill"]),
        ("s7", "⑦ SDNReady", "区域 · gwout · ccplat · 子网 · 本机网桥", None),
        ("s8", "⑧ PoolsReady", "资源池", None)]
rows6 = ""
for pid, name, desc, bg in secs:
    bgattr = f' BGCOLOR="{bg}"' if bg else ""
    rows6 += f'<TR><TD ALIGN="LEFT" BORDER="1" SIDES="T" COLOR="#c8dccf"{bgattr}><B>{name}</B></TD><TD ALIGN="LEFT" BORDER="1" SIDES="T" COLOR="#c8dccf" PORT="{pid}"{bgattr}>{desc}</TD></TR>\n'
secs_tbl = f"""<<TABLE BORDER="1" COLOR="{C['dp_line']}" CELLBORDER="0" CELLSPACING="0" CELLPADDING="7" BGCOLOR="#f5fbf7">
<TR><TD COLSPAN="2" BGCOLOR="{C['dp_line']}"><FONT COLOR="white" POINT-SIZE="13"><B>HostConfig 各段：独立收敛，互相没有依赖</B></FONT></TD></TR>
<TR><TD COLSPAN="2" ALIGN="LEFT"><FONT COLOR="{C['muted']}">编号只是首次收敛时的先后偏好；每一段：观察 → 不一致就动手 → 写自己的条件</FONT></TD></TR>
{rows6}</TABLE>>"""
FIGS["f06"] = head("LR", 'ranksep=1.5, nodesep=0.5') + f"""
  spec [label="触发\\nspec 新版本\\n定时（每 60 秒）\\n观察器发现偏差", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
  secs [shape=plain, style="", label={secs_tbl}];
  spec -> secs;
  health [label="HostConfig 的健康条件（持续观察）\\nPVEHealthy · FirewallEnforced · HostSettingsInSync\\nTimeSynced · DisksHealthy · StorageSpaceOK · CertificateValid\\nRootLoginProtected · NoOrphans\\nPVEVersionSupported", fillcolor="{C['ok_fill']}", color="{C['ok_line']}"];
  tpl [label="Template\\nPending → Downloading 的前提", fillcolor="{C['vm_fill']}", color="{C['vm_line']}"];
  ten [label="Tenant\\n离开 Pending 的前提", fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
  secs:s4:e -> tpl [color="{C['vm_line']}"]; secs:s7:e -> tpl [color="{C['vm_line']}"]; secs:s8:e -> tpl [color="{C['vm_line']}"];
  secs:s2:e -> ten [color="{C['ctl_line']}"]; secs:s6:e -> ten [color="{C['ctl_line']}"]; secs:s7:e -> ten [color="{C['ctl_line']}"]; secs:s8:e -> ten [color="{C['ctl_line']}"];
  secs:s4:e -> ten [color="{C['ctl_line']}", style=dashed, label="所用存储是 local 时"]; secs:s5:e -> ten [color="{C['ctl_line']}", style=dashed, label="所用存储是数据盘时"];
  secs:s1:e -> health [style=invis];
}}
"""

# ---------------------------------------------------------------- 7 防火墙事务
FIGS["f07"] = head("TB", 'ranksep=0.6, nodesep=0.7') + st("dis", "Disabled", "end") + st("arm", "Armed\\n现状已保存 · 回退定时器在跑") + \
    st("pend", "PendingConfirm\\n规则已写入并生效\\n已公布事务号和随机数", "wait") + st("conf", "Confirmed\\n这份规则记为基线", "ok") + \
    st("drift", "Drifted\\n规则与基线不一致（只报告）", "wait") + \
    st("rev", "回退：把事务开始时保存的文件原样写回\\n触发：写规则失败 · 定时器到点 · 开机守卫触发\\nagent 启动时发现回退单元不在\\n结果：从哪来回哪去\\n首次启用 → Disabled；改规则 → Confirmed，旧基线继续生效\\n从 Drifted 开始 → Drifted\\nlastTransaction.result = Reverted", "bad") + f'''
  dis -> arm [label="FirewallApply（首次启用）\\n保存现状 · 挂 5 分钟回退"];
  conf -> arm [label="FirewallApply（改规则）"];
  drift -> arm [label="FirewallApply"];
  arm -> pend [label="写规则（底线 + 附加）· 启用\\n读回逐条核对 · 等内核里生效"];
  pend -> conf [label="FirewallConfirm（事务号 + 随机数）\\nagent 核对：事务未决 · 回退没触发过\\n防火墙开着 · 规则摘要一致 · 内核里有规则\\n→ 取消定时器并核对已取消"];
  arm -> rev [color="{C['bad_line']}", style=dashed];
  pend -> rev [color="{C['bad_line']}", style=dashed];
  rev -> dis [color="{C['bad_line']}", style=dashed];
  rev -> conf [color="{C['bad_line']}", style=dashed];
  rev -> drift [color="{C['bad_line']}", style=dashed];
  conf -> conf [label="被关掉且规则等于基线\\n自动重新启用"];
  conf -> drift [label="巡检发现规则与基线不一致\\n（有人在网页里改过）"];
''' + note("n1", "只有 FirewallApply 动作能开始事务。\\nspec 里规则变了而没有动作：\\npendingChange = true，继续执行旧基线。\\n事务失败后 agent 不自己重试；\\n控制面自动重试一次，再失败等你处理。\\n超时按定时器的时长计，不比较墙上时间。") + '''
  {rank=same; dis; n1}
}
'''

# ---------------------------------------------------------------- 8 模板
FIGS["f08"] = head("TB", 'ranksep=0.4') + st("p", "Pending\\n等 SDNReady、LocalStorageReady、PoolsReady", "wait") + st("d", "Downloading\\n下载镜像并校验") + st("b", "Building\\n临时 VM · 配置光盘 · 开机 · Guest Agent 就绪") + \
    st("i", "Installing\\n经 Guest Agent 装软件 · 写文件 · 自检") + st("s", "Sealing\\n清理 · 关机 · 卸光盘 · 删 ISO · 转模板") + st("r", "Ready\\n制品清单写进 status", "ok") + \
    st("f", "Failed", "bad") + st("t", "Retired", "end") + '''
  start [shape=point, width=0.12, color="#333333"]; start -> p;
  p -> d [label="两个条件为真"]; d -> b [label="校验通过"]; b -> i; i -> s [label="自检通过"]; s -> r;
  d -> f [label="连续失败超过预算"]; b -> f; i -> f; s -> f;
  f -> p [label="Retry 动作\\n删掉半成品从头建", style=dashed];
  r -> t [label="spec.state 为 Absent\\n且没有组引用它"];
''' + note("n1", "Ready 之后 spec 整体不可变，要改就声明新版本。\\n每个版本有自己的 VMID 和临时地址，新旧可以并存。\\n已有的组不会因为出了新模板而自动重建。") + '''
  {rank=same; r; n1}
}
'''

# ---------------------------------------------------------------- 9 一组（数据面）
steps_tbl = table("步骤条件：做完就锁定，输入变了才重做（按顺序）", C['run_line'], [
    ("1 Admitted", "本机余量够（通过后锁定）"),
    ("2 NetworkReady", "本组 VNet 已应用、网桥已出现"),
    ("3 GatewayCreated", "网关已克隆（名称、备注、代次）"),
    ("4 GatewayFirewalled", "VM 防火墙：出只到本组代理，入只收中转"),
    ("5 GatewayConfigured", "开机，经标准输入下发配置"),
    ("6 ProxyVerified", "网关自检两轮通过，记下出口 IP"),
    ("7 WorkCreated", "工作 VM 已克隆（cloud-init、扩盘、限流）"),
    ("8 WorkBooted", "已开机，Guest Agent 就绪"),
    ("9 WorkVerified", "验收探测通过，主机公钥已记"),
], bg="#f6f9ff")
health_tbl = table("健康条件：每次巡检重新判断", C['ok_line'], [
    ("GatewayRunning", "网关停了：自动启动"),
    ("GatewayHealthy", "服务异常、配置摘要不符：自动纠正"),
    ("ProxyHealthy", "代理巡检不过：只报告，不自动换"),
    ("WorkPower", "按 spec.work.power；Unmanaged 不管"),
    ("ConfigInSync", "网关防火墙被改：写回；VM 规格被改：只报告"),
    ("防抖", "同一项一小时纠正超过 5 次：停止，原因 Flapping"),
], bg="#f5fbf7")
prio_tbl = table("阶段：从上到下取第一个成立的", C['end_line'], [
    ("1 Deleting / Deleted", "spec.state 为 Absent"),
    ("2 Blocked", "某一步在等外部决定"),
    ("3 Failed", "某一步连续失败超过预算"),
    ("4 Pending", "前提没满足：HostConfig 的条件、模板、密钥"),
    ("5 Provisioning", "有步骤没做完，everReady 为假"),
    ("6 Updating", "有步骤没做完，everReady 为真"),
    ("7 Degraded", "步骤都做完了，有健康条件为假"),
    ("8 Ready", "步骤都做完了，健康条件都为真或不适用"),
], bg="#fafafa")

# 图 9 由两张图上下拼成：f09a 是阶段的状态机，f09b 是两类条件和阶段优先级的表
FIGS["f09a"] = head("TB", 'ranksep=0.55, nodesep=0.55') + \
    st("pend", "Pending\\n等前提：HostConfig 的条件 · 模板 · 密钥", "wait") + st("prov", "Provisioning\\n有步骤没做完 · everReady 为假") + st("ready", "Ready\\neverReady = true", "ok") + \
    st("deg", "Degraded\\n步骤都做完了 · 有健康条件为假", "wait") + st("upd", "Updating\\n有步骤没做完 · everReady 为真") + \
    st("blk", "Blocked\\nProxyCheckFailed · InsufficientCapacity\\nDeleteQuotaExceeded · OwnershipConflict\\nPendingNetworkChanges", "wait") + \
    st("fail", "Failed\\n只停止动手，继续观察", "bad") + st("del", "Deleting", "end") + st("gone", "Deleted\\n清除后留墓碑", "end") + f"""
  start [shape=point, width=0.12, color="#333333"];
  start -> pend [label="采纳 Tenant"];
  pend -> prov [label="前提满足"];
  prov -> ready [label="步骤都做完\\n健康条件都为真"];
  ready -> deg [label="健康条件变假"]; deg -> ready [label="恢复"];
  ready -> upd [label="采纳新版本\\n有步骤的输入摘要变了"]; deg -> upd; upd -> ready [label="重做完"];
  prov -> blk [label="某一步在等外部决定"]; upd -> blk;
  blk -> prov [label="新版本（如换代理）· Retry\\n容量够了自动继续\\n→ 回到原来的阶段", style=dashed];
  prov -> fail [label="某步连续失败 8 次"]; upd -> fail;
  fail -> prov [label="Retry · 新版本改到这一步的输入\\n或观察到目标已满足\\n→ 回到原来的阶段", style=dashed];
  any [shape=plaintext, label="任一阶段", fontsize=11, fontcolor="#666666"];
  any -> del [label="spec.state 为 Absent\\n（在删除额度内）", style=dotted]; del -> gone [label="VM · 残留卷 · VNet 都已删"];
}}
"""

FIGS["f09b"] = head("LR", 'ranksep=0.5, nodesep=0.35') + f"""
  steps [shape=plain, style="", label={steps_tbl}];
  health [shape=plain, style="", label={health_tbl}];
  prio [shape=plain, style="", label={prio_tbl}];
  steps -> health [style=invis]; steps -> prio [style=invis];
}}
"""

# ---------------------------------------------------------------- 10 一组（控制面）
FIGS["f10"] = head("TB", 'ranksep=0.45, nodesep=0.5') + st("req", "Requested") + st("uns", "Unschedulable", "wait") + st("sch", "Scheduled\\n宿主机 · 号位 · 存储 · 代理 · 编号") + \
    st("dec", "Declared\\n密钥和 Tenant 已被收下") + st("conv", "Converging") + st("ready", "Ready", "ok") + st("deg", "Degraded", "wait") + \
    st("swap", "ProxySwapping\\n旧代理标 Bad · 分配新代理", "wait") + st("blk", "Blocked", "wait") + st("fail", "Failed", "bad") + st("upd", "Updating") + \
    st("pdel", "PendingDeletion\\n工作 VM 关机 · 保留期 24 小时", "wait") + st("dele", "Deleting", "end") + st("deld", "Deleted", "end") + st("pur", "Purged\\n清除记录和密钥 · 释放号位\\n代理标为 Used", "end") + f'''
  start [shape=point, width=0.12, color="#333333"];
  start -> req [label="POST /api/v1/tenants\\n（带幂等键）"];
  req -> sch [label="一个事务里选定并生成编号"]; req -> uns [label="没有可调度的宿主机\\n或代理池不够"];
  sch -> dec [label="agent 收下"];
  dec -> conv [label="observedGeneration 对上"];
  conv -> ready [label="版本对上且阶段 Ready"];
  conv -> swap [label="版本对上 · ProxyVerified 为假且测的就是当前代理\\n错误属于代理一侧 · everReady 为假\\n换过少于 3 次 · 宿主机没有被熔断"];
  swap -> dec [label="新的密钥版本\\n和新版本的 Tenant 已下发"];
  conv -> blk [label="agent 回报 Blocked\\n且不属于自动换的情况"];
  conv -> fail [label="agent 回报 Failed"]; swap -> fail [label="换满 3 次"];
  blk -> conv [label="不再 Blocked：容量够了\\n冲突解除 · 或 Retry", style=dashed];
  fail -> conv [label="Retry", style=dashed];
  uns -> sch [label="每分钟重新调度", style=dashed];
  ready -> deg [label="agent 回报 Degraded\\n代理不通只报告"]; deg -> ready [label="恢复"];
  ready -> upd [label="你改了这组"]; deg -> upd; blk -> upd; fail -> upd; upd -> conv [label="新版本被收下"];
  any [shape=plaintext, label="任一状态", fontsize=11, fontcolor="#666666"];
  any -> pdel [label="DELETE …?confirm=编号", style=dotted];
  pdel -> any2 [label="你撤销（undelete）", style=dashed];
  any2 [shape=plaintext, label="之前的阶段", fontsize=11, fontcolor="#666666"];
  pdel -> dele [label="保留期到\\n或你要求立即删除（grace=0）"];
  dele -> deld [label="agent 回报 Deleted"]; deld -> pur;
}}
'''

# ---------------------------------------------------------------- 11 agent 升级
FIGS["f11"] = head("TB", 'ranksep=0.45, nodesep=0.8') + st("run", "Running\\n最后确认的版本", "ok") + st("stg", "Staged\\n文件指纹和发布签名已核对") + \
    st("drn", "Draining\\n不接新的改动 · 等手上的 PVE 任务\\n（最多 5 分钟）") + st("tri", "Trial\\n新版本在跑 · 只观察不做新的改动\\n试用期定时器 10 分钟", "wait") + \
    st("new", "Running\\n新版本（记为最后确认的版本）", "ok") + st("rb", "RollingBack\\n切回最后确认的版本并重启", "bad") + f'''
  run -> stg [label="收到新的 AgentRelease · 程序已在程序仓\\n这个指纹不在失败名单里"];
  stg -> drn;
  drn -> tri [label="启动试用期定时器（独立的 systemd 单元）\\n切换到新版本 · 重启"];
  tri -> new [label="本机自检通过\\n并且 外部确认：控制面从外面连上后发来确认\\n→ 取消定时器", color="{C['ok_line']}", fontcolor="{C['ok_line']}", penwidth=1.8];
  tri -> rb [label="本机自检失败 · 连续启动失败\\n或定时器到点还没收到确认", color="{C['bad_line']}", style=dashed];
  rb -> run [label="失败的指纹记进名单\\n不再自动尝试", color="{C['bad_line']}", style=dashed];
''' + note("n1", "升级期间各组不受影响：VM 不依赖 agent 运行。\\n本地库的表结构：先加后删、跨两个版本，\\n回滚后的旧版本仍能读库。\\n升级通道坏了：接入器经 SSH 重装。") + '''
  {rank=same; stg; n1}
}
'''

# ---------------------------------------------------------------- 12 信任与证书
FIGS["f12"] = head("LR", 'ranksep=1.3, nodesep=0.3, compound=true') + f'''
  subgraph cluster_ctl {{
    label="你的电脑：密钥目录（不在数据库里，不进容器镜像，只有你可读）"; style="rounded,filled"; fillcolor="#f6f9ff"; color="{C['ctl_line']}"; fontcolor="{C['ctl_line']}";
    node [fillcolor="{C['ctl_fill']}", color="{C['ctl_line']}"];
    caA [label="CA ①（10 年）\\n只签 agent 的服务端证书\\n只被控制面信任"];
    caC [label="CA ②（10 年）\\n只签控制面的客户端证书\\n只被 agent 信任"];
    ccert [label="控制面客户端证书与私钥（2 年）"];
    pins [label="按宿主机固定的\\nagent 证书公钥指纹"];
    rsk [label="发布签名私钥（ed25519）"];
    sshk [label="SSH 私钥（接入器）"];
    mk [label="主密钥文件\\n加密数据库里的密钥"];
    misc [label="管理令牌\\n实例标识 controllerId 与代际号 epoch"];
  }}
  subgraph cluster_host {{
    label="宿主机 /etc/cc-agent（只有 root 可读）"; style="rounded,filled"; fillcolor="#f5fbf7"; color="{C['dp_line']}"; fontcolor="{C['dp_line']}";
    node [fillcolor="{C['dp_fill']}", color="{C['dp_line']}"];
    acert [label="agent 服务端证书（2 年）\\n私钥在宿主机上生成，不外传"];
    apins [label="agent.yaml\\n固定的控制面证书公钥指纹（当前 + 下一个）\\ncontrollerId · epoch"];
    rpk [label="发布签名公钥\\n升级前核对 agent 程序"];
    ak [label="root 的授权密钥\\n（控制面的 SSH 公钥）"];
    dk [label="数据密钥 data.key\\n加密本地库里的密钥，不离开宿主机"];
  }}
  caA -> acert [label="签发：只取证书请求里的公钥\\n名称 · 用途 · 有效期由控制面填"];
  caC -> ccert [label="签发"];
  ccert -> apins [label="9443 握手：agent 验 CA ② 签名 + 指纹", color="{C['ctl_line']}", fontcolor="{C['ctl_line']}", penwidth=1.6];
  pins -> acert [dir=back, label="9443 握手：控制面验 CA ① 签名 + 指纹", color="{C['dp_line']}", fontcolor="{C['dp_line']}", penwidth=1.6];
  rsk -> rpk [label="给 agent 程序签名 → 公钥在接入时装到宿主机"];
  sshk -> ak [label="SSH 22：接入时装上公钥", style=dashed];
  mk -> misc [style=invis];
''' + note("n1", "续期：证书过半时同步器自动续期，\\nagent 生成新密钥和请求 → 签发 → 写回 → 更新固定的指纹。\\n作废：删除固定的指纹即作废，不需要吊销列表。\\n一个 agent 的私钥泄露，不能用来冒充控制面去连别的 agent。") + '''
}
'''

if __name__ == "__main__":
    import subprocess, os, sys
    os.makedirs("out", exist_ok=True)
    only = set(sys.argv[1:])
    for k, src in FIGS.items():
        if only and k not in only:
            continue
        open(f"out/{k}.dot", "w").write(src)
        r = subprocess.run(["dot", "-Tsvg", f"out/{k}.dot", "-o", f"out/{k}.svg"], capture_output=True, text=True)
        subprocess.run(["dot", "-Tpng", "-Gdpi=110", f"out/{k}.dot", "-o", f"out/{k}.png"], capture_output=True, text=True)
        print(k, "ok" if r.returncode == 0 else "ERR", (r.stderr or "").strip()[:400])
