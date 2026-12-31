# 04 数据面实现规格

> 2026-12-30 · [购买与续费](14-commerce.md)更新　已到期的服务路由和 AI 密钥入口拒绝新连接。SSH 撤权和 VM 停机依赖 agent 采纳。重试不会替换原组。

日期：2026-12-09（北京时间）
配套：《01-architecture.md》v0.4。本文是它第 9 节的展开，名称、状态、条件、动作、底线都以 01 为准；两处有出入时以 01 为准并应修正本文。
读者：实现 claudam-agent 以及控制面接入器的人。

本文里每条 PVE 行为都标了来源：

| 标记 | 含义 |
|---|---|
| 已核 | 对照过 PVE 9.3.1 的源码（核对时各仓库 master 即 9.3.1），或在沙箱里实测过 |
| 待核 | 推断或只在文档里见过，要在真机预检或对应阶段验证，清单汇总在第 13 节 |
| 建议值 | 之前没有定过，本文给的起始值，可以改 |

以本机为例的固定数字：节点名 `pve01`，机器号 1，公网地址 203.0.113.121/26，对外网桥 `vmbr0`，`gwout` 10.200.1.0/24，`plat` 10.221.1.0/24。

---

## 1. 宿主机上的目录与文件

本节和第 2 节是新布局的名字。改名之前接入的宿主机上，目录、单元、文件仍是 `cc-` 开头的旧名字，agent 照旧用，见第 15.1 节。

| 路径 | 内容 | 权限 | 谁写 |
|---|---|---|---|
| `/etc/claudam-agent/agent.yaml` | 本机身份，见下 | 0600 root | 接入器在接入时写一次；agent 只读，从不改 |
| `/etc/claudam-agent/controller.json` | 控制面实例标识、见过的最大代际号、控制面证书的公钥指纹（当前和下一个） | 0600 | 接入器写初值；之后由 agent 在续期和接管时原子替换，重新接入时由接入器替换 |
| `/etc/claudam-agent/tls/agent.key`、`agent.crt` | agent 的 TLS 私钥（本机生成，不外传）和证书 | 0600 / 0644 | `claudam-agent init` 生成私钥；接入器或续期接口写证书 |
| `/etc/claudam-agent/tls/control-ca.crt` | 只签控制面客户端证书的那个 CA | 0644 | 接入器 |
| `/etc/claudam-agent/tls/agent-ca.crt` | agent CA 的证书（不含私钥）。续期时用它核对新证书确由 agent CA 签发（03 第 2.8 节） | 0644 | 接入器 |
| `/etc/claudam-agent/data.key` | 32 字节随机数，本地密钥密文的数据密钥 | 0400 | `claudam-agent init`，不离开宿主机 |
| `/etc/claudam-agent/pve-token` | 一行：`claudam-agent@pve!agent=<密钥>` | 0400 | `claudam-agent init` |
| `/etc/claudam-agent/release.pub` | 发布签名的 ed25519 公钥 | 0444 | 接入器 |
| `/etc/claudam-agent/pause` | 本机暂停开关。存在即暂停；内容可为空，或一行 `until=<RFC 3339 时间>` | 0644 | 你手动、或 `Pause` / `Resume` 动作 |
| `/opt/claudam-agent/releases/<版本>/claudam-agent` | 各版本的程序，旁边是 `claudam-agent.sig` | 0755 | 接入器（首个版本）、升级器 |
| `/opt/claudam-agent/current` | 符号链接，指向正在用的版本目录 | — | 升级器、回滚脚本 |
| `/opt/claudam-agent/last-confirmed` | 符号链接，指向最后确认的版本目录 | — | 升级器 |
| `/usr/local/lib/claudam-agent/fw-rollback.sh` | 防火墙回退脚本 | 0755 | 接入器 |
| `/usr/local/lib/claudam-agent/agent-rollback.sh` | agent 版本回滚脚本 | 0755 | 接入器 |
| `/var/lib/claudam-agent/agent.db` | 本地库（SQLite，WAL，`synchronous=FULL`） | 0600 | agent |
| `/var/lib/claudam-agent/artifacts/<sha256>` | 程序仓：控制面上传的 agent 程序 | 0600 | agent |
| `/var/lib/claudam-agent/fw-tx/<事务号>/` | 防火墙事务目录，见第 9 节 | 0700 | agent、回退脚本 |
| `/var/lib/claudam-agent/fw-tx/pending` | 符号链接，指向未决事务的目录；不存在表示没有未决事务 | — | agent、回退脚本 |
| `/var/lib/claudam-agent/upgrade/trial.json`、`failed.json` | 升级试用期记录、失败指纹名单 | 0600 | 升级器、回滚脚本 |
| `/var/lib/claudam-agent/host-backup/` | agent 第一次改某个宿主机文件之前的原件 | 0700 | agent |
| `/var/lib/claudam-agent/tmp/` | 生成配置光盘等临时文件 | 0700 | agent |

`agent.yaml` 的字段（底线第 2 条：身份只认这个文件）：

```yaml
schema: 1
node: pve01
hostNumber: 1
publicAddress: 203.0.113.121
wanBridge: vmbr0
listen: ["203.0.113.121:9443", "127.0.0.1:9443"]
canaryPort: 9444              # 防火墙事务用的探测端口
pve:
  endpoint: https://127.0.0.1:8006
  tokenFile: /etc/claudam-agent/pve-token
  certFingerprint: "3A:91:5C:…:A0:9F"   # 本机 pveproxy 证书的 SHA-256，接入时记录
dataDir: /var/lib/claudam-agent
releaseDir: /opt/claudam-agent
```

两个回退脚本是独立的 shell 脚本，不调用 agent 程序。原因是它们要在 agent 程序本身坏掉的时候照样能用。它们随接入安装，内容极少变动；需要更新时由接入器经 SSH 替换，不走 agent 升级通道。

agent 管理的宿主机文件都带一行头注释 `# managed by claudam-agent`，清单：`/etc/ssh/sshd_config.d/00-claudam-hardening.conf`、`/etc/sysctl.d/90-claudam.conf`、`/etc/systemd/system/claudam-*.service`。要写的位置上已经有一个不带这行头注释的文件（不是 agent 写的）时，先把它原样复制到 `/var/lib/claudam-agent/host-backup/<路径里的 / 换成 _>.<UTC 时间>` 再覆盖；每个位置只备份第一次。

---

## 2. systemd 单元

| 单元 | 类型 | 何时安装 | 触发 | 做什么 | 与 agent 的关系 |
|---|---|---|---|---|---|
| `claudam-agent.service` | 常驻，`Type=notify` | 接入 | 开机；手动 | 运行 `/opt/claudam-agent/current/claudam-agent run` | 就是 agent |
| `claudam-agent-rollback.service` | 一次性 | 接入 | `claudam-agent.service` 进入失败状态（`OnFailure=`）；试用期定时器；agent 自检失败时主动启动 | 运行 `agent-rollback.sh` | 独立脚本，不依赖 agent 程序 |
| `claudam-agent-trial.timer`（临时单元） | 定时器，`--on-active=600` | 每次升级切换版本之前由旧版本用 `systemd-run` 建 | 10 分钟到点 | 启动 `claudam-agent-rollback.service` | 新版本收到确认后把它停掉 |
| `claudam-fw-rollback-<事务号>.timer`（临时单元） | 定时器，`--on-active=300` | 每次防火墙事务第 2 步由 agent 用 `systemd-run` 建 | 5 分钟到点 | 运行 `fw-rollback.sh <事务号> timer` | agent 接受确认后把它停掉 |
| `claudam-fw-guard.service` | 一次性 | 接入，启用 | 开机，且 `fw-tx/pending` 存在 | 运行 `fw-rollback.sh --pending boot` | 排在 `pve-cluster` 之后、`pve-firewall` 和 `claudam-agent` 之前 |
| `claudam-smt-off.service` | 一次性 | `KernelConfigured` 这一段 | 开机 | 往超线程开关写 `off` | 排在 `pve-guests.service` 之前（已核：该单元负责开机启动 VM） |
| `claudam-upgrade-<动作号>.service`（临时单元） | 一次性 | `UpgradePackages` 动作 | 动作开始 | 非交互的软件包完整升级 | agent 只看它的结果；agent 重启不影响它 |

`claudam-agent.service` 的要点：

```ini
[Unit]
After=network-online.target pve-cluster.service pveproxy.service claudam-fw-guard.service
Wants=network-online.target
OnFailure=claudam-agent-rollback.service
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
Type=notify
ExecStartPre=/usr/local/lib/claudam-agent/agent-rollback.sh --if-trial-interrupted
ExecStart=/opt/claudam-agent/current/claudam-agent run --config /etc/claudam-agent/agent.yaml
WatchdogSec=60
Restart=always
RestartSec=3
LimitNOFILE=65536
```

| 行为 | 说明 |
|---|---|
| 看门狗 | agent 主循环每 20 秒向 systemd 报一次活；60 秒没报，systemd 杀掉重启 |
| 连续启动失败 | 300 秒内启动 5 次都失败，单元进入失败状态。**更正（已核，07 第 2.8 节）：`OnFailure` 不只在这时触发，每次崩溃（包括被杀、看门狗超时）在自动重启之前都会触发一次回滚脚本。** 脚本发现当前版本就是最后确认的版本时什么都不做，只记日志，所以平时无害；但在升级试用期内（当前版本还不是最后确认的），新版本崩溃一次就会被立即回滚，而不是等到启动满 5 次。负责人定接受这个行为，回滚脚本不改（08 第 6.9 条） |
| `ExecStartPre` | 试用期内宿主机重启过（`trial.json` 里记的开机标识和现在的不同），直接回滚。临时定时器不跨重启，所以用这一条兜住 |
| 不加沙箱限制 | agent 要以 root 改宿主机，systemd 的保护选项大多不能开 |

临时单元都用 `systemd-run` 建，时长用单调时钟（`--on-active`），不比较墙上时间。建完必须用 `systemctl is-active` 确认在跑，确认不了就不继续往下做。

---

## 3. PVE 身份与权限清单

### 3.1 身份

`claudam-agent init` 在本机执行下面四步，每步先查再做，可重复执行。命令用 `pvesh`（与 `pveum` 同样以 root@pam 身份在本机运行，不需要网页会话和二次验证；它的 JSON 输出就是接口文档里的返回结构，见 07 第 2.1 节），要求以 root 运行（已核：pve-common `RESTEnvironment.pm`）。

| 步骤 | 命令 | 幂等观察 |
|---|---|---|
| 建角色 | `pvesh create /access/roles --roleid ClaudamAgent --privs "<下表全部>"`；已存在而权限不同则 `pvesh set /access/roles/ClaudamAgent --privs "<下表全部>"`（整体替换） | `pvesh get /access/roles --output-format json` |
| 建用户 | `pvesh create /access/users --userid claudam-agent@pve --comment "claudam agent"` | `pvesh get /access/users --output-format json` |
| 授权 | `pvesh set /access/acl --path / --users claudam-agent@pve --roles ClaudamAgent --propagate 1` | `pvesh get /access/acl --output-format json` |
| 建令牌 | `pvesh create /access/users/claudam-agent@pve/token/agent --privsep 0 --output-format json`，把返回的 `value` 写进 `pve-token` | `pvesh get /access/users/claudam-agent@pve/token --output-format json`。令牌已存在而 `pve-token` 文件不在：`pvesh delete` 删掉令牌重建 |

令牌不做权限分离（`privsep 0`），权限等于用户的权限。这是 agent 唯一一处用 PVE 命令行改东西；此后一切经 `https://127.0.0.1:8006` 加令牌，TLS 证书按 `agent.yaml` 里记录的指纹校验。

### 3.2 权限

| 权限 | 用在哪 | 核对 |
|---|---|---|
| `Sys.Audit` | 读节点状态、任务、网络、防火墙、软件源；「从网址下载」 | 已核（下载接口的权限检查） |
| `Sys.Modify` | 写数据中心和宿主机防火墙；在空盘上建目录存储；「从网址下载」；VM 的 `startup` 配置项 | 已核 |
| `Sys.PowerMgmt` | 重启节点 | 已核 |
| `Sys.AccessNetwork` | 「从网址下载」的新式权限；与上面 `/` 上的 `Sys.Audit` 加 `Sys.Modify` 二选一即可，一并加上以防以后旧式的被去掉 | 接口检查已核；9.3.1 的角色能否写入这个权限名待核 |
| `SDN.Allocate` | 取锁、释放锁、回滚、应用；建删区域、VNet、子网 | 已核 |
| `SDN.Audit`、`SDN.Use` | 读 SDN；把 VM 网卡接到 VNet | 已核（网桥访问检查） |
| `VM.Allocate` | 建、删 VM | 已核 |
| `VM.Clone` | 克隆 | 待核 |
| `VM.Audit` | 读 VM 配置与状态；读 VM 的历史数据 `rrddata`（工作 VM 的监控，03 第 2.1 节；07 第 2.43 节对照源码核过要这一项） | 待核 |
| `VM.PowerMgmt` | 开机、关机、停止 | 待核 |
| `VM.Config.CPU`、`VM.Config.Memory`、`VM.Config.Disk`、`VM.Config.Network`、`VM.Config.Options`、`VM.Config.HWType`、`VM.Config.CDROM`、`VM.Config.Cloudinit` | 克隆后的各项配置；VM 级防火墙规则用的是 `VM.Config.Network`（已核） | 其余待核 |
| `VM.GuestAgent.Audit` | Guest Agent 的 `ping`、`info` | 已核 |
| `VM.GuestAgent.Unrestricted` | Guest Agent 的 `exec`、`exec-status` | 已核 |
| `Datastore.Audit` | 读存储内容 | 待核 |
| `Datastore.Allocate` | 改存储配置（`local` 的内容类型；给 `data2` 设内容类型）；建目录存储时把它登记为存储 | 已核 |
| `Datastore.AllocateSpace` | 克隆、扩盘、导入磁盘 | 待核 |
| `Datastore.AllocateTemplate` | 上传 ISO、「从网址下载」、删这些文件 | 已核 |
| `Pool.Allocate`、`Pool.Audit` | 建资源池、把 VM 放进池 | 待核 |

两个配置项的权限没有查到出处，放在预检里专门试：`allow-ksm`（估计是 `VM.Config.Options`）和磁盘值里的 `import-from`（从导入类型的卷导入）。预检用令牌调 `GET /access/permissions` 读出实际权限与上表比对，缺项即预检不过。

### 3.3 不经令牌、直接在本机做的事

| 事项 | 方式 |
|---|---|
| sshd 配置、sysctl、超线程开关、rpcbind、systemd 单元 | 写文件、`systemctl`、写 `/sys` |
| 固态盘健康 | `smartctl -d megaraid,N`（接口读不到 RAID 卡后面的盘）。做法见第 4.7 节 |
| 防火墙文件的快照与恢复 | 复制 `/etc/pve/firewall/cluster.fw` 和 `/etc/pve/nodes/<节点>/host.fw` |
| 读内核里的防火墙规则 | `iptables -S` |
| 平台接入点的端口转发 | `iptables-restore -w -T nat -n` 写 agent 自己的链 `CLAUDAM-AP`，`iptables -w -t nat` 加删挂钩、读回（第 14.4 节）。PVE 没有端口转发的接口 |
| 查有没有待应用的网络改动 | 看 `/etc/network/interfaces.new` 是否存在 |
| 核对 `vmbr0` 的地址和默认路由 | `ip -j addr`、`ip -j route` |
| root 是否开了二次验证 | 读 `/etc/pve/priv/tfa.cfg`（JSON，判断见第 4.7 节，07 第 2.18 节） |
| 软件包升级 | `apt-get`，跑在临时单元里 |

---

## 4. PVE 操作对照表

### 4.1 通用约定

**写操作的固定流程。** ①把意图记录落盘（资源、对象类型、对象标识、代次）→ ②发请求 → ③把返回的任务号落盘 → ④轮询 `GET /nodes/{节点}/tasks/{任务号}/status`，直到 `status` 为 `stopped`，`exitstatus` 为 `OK` 才算成功 → ⑤重新观察 → ⑥更新条件。不返回任务号的同步接口跳过③④。

**故障注入点的命名。** 每个写操作有一个操作名（下面各表最后一列），加四个固定位置：

| 注入点 | 位置 |
|---|---|
| `<操作名>:pre` | 意图已落盘，请求还没发 |
| `<操作名>:sent` | PVE 已收下请求，任务号还没落盘 |
| `<操作名>:tracked` | 任务号已落盘，任务还没结束 |
| `<操作名>:done` | 任务已结束，条件还没更新 |

测试要证明：在任何一个点上杀掉 agent，重启后收敛到同一个结果，没有重复的对象，没有碰别人的东西。`:sent` 是最难的一个：重启后没有任务号，要靠「目标 VMID 上有带锁的 VM，或者有针对它的活动任务」认出上次的请求还在进行。

**观察用的只读接口。**

| 用途 | 接口 |
|---|---|
| 本机所有 VM 的电源与名称 | `GET /nodes/{节点}/qemu` |
| 一台 VM 的配置 | `GET /nodes/{节点}/qemu/{vmid}/config` |
| 一台 VM 的运行状态与锁 | `GET /nodes/{节点}/qemu/{vmid}/status/current` |
| 针对某台 VM 的活动任务 | `GET /nodes/{节点}/tasks?vmid={vmid}&source=active` |
| 存储上某台 VM 的卷 | `GET /nodes/{节点}/storage/{存储}/content?vmid={vmid}` |
| VNet、子网、是否有未应用的改动 | `GET /cluster/sdn/vnets?pending=1`、`GET /cluster/sdn/vnets/{vnet}/subnets` |

**「进行中」的判定。** VM 配置里有 `lock`，或者有针对它的活动任务，一律视为进行中：重新入队等待，不计失败，不去删它。

**在等什么要看得到。** 判定为进行中时同时记下原因：锁的种类，或每个活动任务的类型、发起人、开始时间（07 第 2.15 节）。发起人加令牌名等于 agent 自己的 API 令牌的，是 agent 自己的任务；其余任务，以及没有 agent 自己的活动任务却带着锁的，算「别人的」。类型是 `vncproxy` 的，消息里加一句「控制台开着，关掉即可」。看得到的地方：

| 场合 | 怎么体现 |
|---|---|
| 步骤（开通、重装、重建网关……） | 这一步的条件为假，原因 `InProgress`，消息写明在等什么，`details.busy` 是同样的内容；同时填 `status.waiting` |
| 删除 | 删除没有步骤条件，原来这时状态里什么都没有；现在填 `status.waiting`（`step` 为 `Delete`） |
| 健康巡检 | 带锁或有活动任务的 VM 这一轮仍然不判断、健康条件沿用上一次的值，同时填 `status.waiting`（`step` 为 `Health`），说明这几个值是旧的 |

`status.waiting` 的字段见 02 第 4.2 节；没有在等时没有这一项。同一个 VMID、同一个场合连着等，`since` 保留第一次看到的时刻（墙上时间，只用于显示）。在等「别人的」任务或锁满 5 分钟（agent 的单调时钟，从这个进程第一次看到算起，agent 重启后重新计时），`waiting.overdue` 变真，记一条 `TENANT_VM_BUSY`；之后不再等了，记一条 `TENANT_VM_BUSY_CLEARED`，带等了多久。不足 5 分钟的、只在等 agent 自己的任务的，都不提示。模板控制器同样在消息里写明在等什么，但不填 `waiting`、不记事件。agent 从不替你关控制台，也不结束任何任务。

**客户端注意。** pveproxy 的长连接空闲 5 秒就关、一条连接最多 100 个请求（已核）。HTTP 客户端的空闲连接保留时间要设得比 5 秒短，并且不对写请求做自动重试（不开 go-proxmox 的 `WithRetry`）。需要绕开 go-proxmox 直接发请求的几处见《07-facts-and-environment.md》第 2.3 节。

**执行队列。** 所有写操作经过同一个串行队列，一次一个，等任务结束再做下一个。等 Guest Agent、等自检这类只读等待不占队列。

### 4.2 SDN 事务

`SDNReady`、`NetworkReady`、删除 VNet 和清理留在内核里的网桥（本节最后，`ObjectsMigrated` 和删除一组用）共用这一套步骤。

| # | 做什么 | 接口或命令 | 失败时 |
|---|---|---|---|
| 1 | 确认宿主机上没有待应用的网络改动 | 本机：`/etc/network/interfaces.new` 不存在 | 原因 `PendingNetworkChanges`。一组停在 `Blocked`；`HostConfig` 的 `SDNReady` 保持未完成。都不计失败，定时重看，消失后自动继续 |
| 2 | 取锁 | `POST /cluster/sdn/lock`，不带 `allow-pending`。SDN 里有别人未应用的改动时这一步会失败（已核） | 原因 `ForeignPendingSDNChanges`，处理同上 |
| 3 | 把锁令牌落盘 | 本地库 | — |
| 4 | 增删改 | 各写接口都带 `lock-token` | 走第 8 步 |
| 5 | 预看差异 | `GET /cluster/sdn/dry-run?node={节点}`，`interfaces-diff` 里改动的行（加的、删的）只应涉及本次要动的 VNet（已核：`data` 里有 `interfaces-diff` 和 `frr-diff` 两个统一差异格式的字符串，07 第 2.6 节；上下文行不算改动，07 第 2.12 节） | 走第 8 步 |
| 6 | 应用 | `PUT /cluster/sdn`，带 `lock-token`，`release-lock=1`。返回的是「全部节点重载」任务的任务号，它再给每个节点起一个 `srvreload networking` 任务（已核） | 走第 8 步 |
| 7 | 等节点上的任务 | 先等第 6 步的任务结束；再用 `GET /nodes/{节点}/tasks?typefilter=srvreload&since={第 6 步之前的时间}` 找到本节点的重载任务并等它结束，`exitstatus` 必须是 `OK` | 记严重事件；走第 9 步核对 |
| 8 | 回滚 | `POST /cluster/sdn/rollback`，带 `lock-token`，`release-lock=1` | 锁放不掉：`DELETE /cluster/sdn/lock` 带 `lock-token` |
| 9 | 核对 | `vmbr0` 的地址和默认路由与 `agent.yaml` 一致：本机 `ip -j`。网桥已出现（或已消失）：看内核，本机 `ip -j link show`（按 `ifname` 看有没有，按 `master` 看谁挂在上面）。不看 PVE 的网桥列表 `GET /nodes/{节点}/network`：它读的是配置，删掉的 VNet 的网桥还挂着 VM 网卡时内核里还在，列表里已经没有了（07 第 2.31 节） | `vmbr0` 不对：严重事件 `HOST_UPLINK_CHANGED`，停止一切改动。该出现的网桥不在：暂时失败，原因 `BridgeMissing`。该消失的网桥还在：见下面「留在内核里的网桥」 |

为什么有第 1 步：节点重载网络的第一个动作是把 `/etc/network/interfaces.new` 改名成正式配置（已核：pve-manager `API2/Network.pm`），而应用 SDN 会在每个节点上触发这个重载（已核：pve-network `API2/Network/SDN.pm`）。不查的话，别人在网页里改了一半没点应用的网络配置会被我们一起生效。

崩溃恢复。本地库的元数据 `sdn_tx` 记事务走到哪一步：发取锁请求之前记 `locking` 和当时的毫秒时间；拿到令牌后把令牌和 `locked` 一起落盘；发应用请求之前记 `applying` 和当时的秒级时间；第 9 步做完清空。重启后按记下的状态处理，处理完清空，再从第 1 步重做：

- `locking`：请求可能已经被 PVE 收下而令牌没落盘。读本机 `/etc/pve/sdn/.lock`（令牌明文存在这里，是 UUIDv7，已核）：文件在、且令牌里的时间不早于记下的时间减 2 秒，就当作自己的令牌，带它回滚；否则什么都不做。不用 `force` 放锁，免得放掉别人的锁。
- `locked`：锁文件的内容等于自己的令牌，就带令牌回滚（未应用的改动一定是自己的）；不等，说明锁已经被别人放掉，只记一行日志。
- `applying`：锁文件的内容还等于自己的令牌，说明应用没发出去，按 `locked` 处理；否则应用已经发出，等 `since` 之后本节点的 `srvreload` 任务结束（还在跑就当作进行中，下一轮再看），然后做第 9 步的 `vmbr0` 核对。

操作名：`sdn.lock`、`sdn.write`、`sdn.apply`、`sdn.rollback`。

留在内核里的网桥（07 第 2.31 节，嵌套 PVE 实测）。PVE 打过补丁的 ifupdown2 重载时，对配置里已经没有、但还挂着名字以 `tap`、`veth`、`fwpr` 开头的端口的网桥只记一条警告：不删、不执行它的 `post-down`；之后哪一次重载时它上面没有这种端口了，才删掉它。所以：

- 本次删掉的 VNet，第 9 步要它的网桥从内核消失。还在、上面挂着网卡：`Blocked`，原因 `BridgeNotRemoved`，`details` 写网桥和挂着的网卡（`bridge`、`ports`），消息写明网卡拿走后下一轮会再应用一次；不计失败，不重载。还在、上面没有网卡：暂时失败，同一个原因，按重试预算退避再试。
- 本次删掉、但明知它的网桥上还挂着 VM 网卡的 VNet（平台 VNet 换名字时的 `ccplat`，接入点的网卡要等新网桥出现才能挪过去，第 15.4 节），事务把它列为「可以留下的」：第 5 步照删掉的处理，第 9 步不核它；网卡挪走之后由调用方清理。
- 清理（`Sweep`）：对给定的网桥，内核里没有就什么都不做；SDN 的配置里（运行中的和未应用的）还有这张 VNet，也什么都不做（不是留下的）；上面挂着网卡：`Blocked`，`BridgeNotRemoved`，同上，不重载；上面没有网卡：再做一次本节的事务，不带任何写（第 1 步查 `interfaces.new`，取锁，预看差异，应用，等本节点的重载，第 9 步核对 `vmbr0` 并要这些网桥消失）。这一次应用就是一次节点重载，嵌套 PVE 上实测能删掉留下的网桥并执行它的 `post-down`（07 第 2.31 节）。重载之后还在：按上一条报，不在同一轮里再应用。

第 9 步发现 `vmbr0` 不对时的「停止一切改动」：agent 拒绝一切改动 PVE 和宿主机的操作（原因 `UplinkChanged`），只读观察照常。这个状态不落盘，而是从观察得出：agent 启动时和此后每分钟用 `ip -j` 核对一次 `vmbr0` 的地址和默认路由，不对就停，恢复正常（负责人处理之后，处置见《09》第 2 节）就自动解除。停下时记一次 `HOST_UPLINK_CHANGED`，解除时只记日志。

第 5 步的检查：把 `interfaces-diff` 按统一差异格式解析，只看加的行和删的行（文件头、`@@` 行、上下文行都不算）；本次不动的 VNet 名（运行中和未应用的都算）和 `vmbr0` 都不能在这些行里以完整单词出现。解析不了就当作不通过（走第 8 步）。上下文行是没变的配置：PVE 按 VNet 名排序写这个文件，新段落插在别人的段落前面时，差异会带上后面那一段的 `auto`、`iface` 两行作上下文，这不是改动（R7，07 第 2.12 节）。这一步是额外的保险，查不出别的段落里不带名字的行（例如地址）被改：别人未应用的改动已由第 2 步挡住，`vmbr0` 的实际状态由第 9 步核对。

这一步看不到子网的改动（07 第 2.20 节，对照源码）：PVE 的预看按**已应用**的子网生成网桥的地址行、SNAT 和连接跟踪分区的钩子行，待应用的子网（新建、修改、删除）带来的行不进差异，到应用时才写进文件。所以新建带 SNAT 的子网时，带 `vmbr0` 的 SNAT 行不会被这一步挡住（R3 就是这样）。本期子网只在接入宿主机时建一次，`gwout`、`plat` 的网段不可变（02 第 2.1 节），租户的 VNet 不带子网，接受这个限制，子网改动只靠第 9 步事后核对 `vmbr0`。以后要支持改子网、出口网卡或公网地址时，要另行设计保护，不能指望这一步。

第二个例外：本次删掉的 VNet（第 9 步要它的网桥消失的那几张，和「可以留下的」那几张）整段被删的行不查。差异里删掉的行按它在旧文件里属于哪一段归属：段从 `auto <名字>` 或 `iface <名字>` 起，到空行或下一个 `auto`、`iface` 为止；只有这一段的段头在同一处差异里能看到、名字是本次删掉的 VNet 时，这一段删掉的行才不查。删一张带子网的 VNet，它那一段里有 SNAT 行，带着 `vmbr0`（预看的旧一侧是现在的文件，07 第 2.30 节）；不这样，平台 VNet 换名字（第 15.4 节）过不了这一步。加的行、别的段删掉的行照常检查。

例外：同一处改动里（中间没有上下文行），第 k 个删掉的行和第 k 个加上的行，如果都是 ifupdown2 交给 shell 执行的钩子行（第一个词是 `pre-up`、`up`、`post-up`、`pre-down`、`down`、`post-down`），按 shell 规则拆词、去掉引号后逐词相同，并且两边都没有不在单引号里的展开或特殊字符（`$`、反引号、反斜杠、通配符、`;`、`&`、`|`、重定向、括号等），这一对不算改动；其余照常检查。这是因为 PVE 升级会只改钩子行的引号写法（`libpve-network-perl` 1.6.16 去掉了 SNAT 行里网段的引号，07 第 2.20 节），而这样的改动对 shell 来说是同一条命令。

其他已核的 SDN 事实：应用任务返回成功不代表节点上已生效，所以才有第 7、9 步；删 VNet 不检查是否还有网卡接着，要自己查；未应用的 VNet 上 VM 起不来；VNet 名 2 到 8 个字符、字母开头、允许大写；VNet 的 `alias` 字段允许字母数字和 `:;=` 等符号，最长 256，归属标记写在这里。

### 4.3 HostConfig 各段

| 条件 | 观察 | 改动 | 完成判据 | 操作名 |
|---|---|---|---|---|
| `SSHHardened` | 本机 `sshd -T` | 第 12.1 节 | 生效值符合；回环探测只剩公钥一种认证方式 | `host.ssh` |
| `KernelConfigured` | `/sys/devices/system/cpu/smt/control`、`sysctl`、KSM 开关 | 第 12.2 节 | 值符合；`claudam-smt-off.service` 已启用 | `host.kernel` |
| `ServicesConfigured` | `systemctl is-active/is-enabled rpcbind.service rpcbind.socket` | 第 12.3 节 | 都不在跑、都没启用；111 端口没人监听 | `host.services` |
| `LocalStorageReady` | `GET /storage/local` 的 `content` | `PUT /storage/local`，`content=images,iso,vztmpl,backup,import` | 读回一致 | `host.storage.local` |
| `DataDiskReady` | `GET /storage/{名称}`；`GET /nodes/{节点}/storage/{名称}/status`；本机核对挂载点底下的设备 | 第 12.5 节 | 存储存在、已激活、挂载点底下是声明的那块盘、内容类型一致 | `host.storage.datadisk` |
| `FirewallConfirmed` | 第 9 节 | 第 9 节 | 状态 `Confirmed` | `host.fw.*` |
| `SDNReady` | `GET /cluster/sdn/zones`、`…/vnets`、`…/subnets`；本机网桥 | 第 4.2 节的事务。区域：`POST /cluster/sdn/zones`（`zone=claudam`，`type=simple`）；VNet：`POST /cluster/sdn/vnets`（`gwout` 带 `isolate-ports=1`）；子网：`POST /cluster/sdn/vnets/{vnet}/subnets`（`type=subnet`，带 `gateway`、`snat=1`）。从旧家族迁过来时是第 15.4 节的那一次事务 | 区域、两张 VNet、两个子网都在且无未应用改动；两个网桥在本机存在且有网关地址（本机 `ip -j addr show dev <网桥>`；PVE 网络接口对 VNet 不返回地址，已核，07 第 2.7 节）；新家族的宿主机上没有放着平台 VNet 的旧区域 | `host.sdn` |
| `PoolsReady` | `GET /pools`；迁家族时 `GET /pools?poolid=<旧池>` | `POST /pools`（`poolid` 依次为 `claudam-work`、`claudam-gw`、`claudam-tpl`）；迁家族时把旧池的成员挪过来、删掉旧池（第 15.4 节） | 三个池都在；新家族的宿主机上没有旧家族的三个池 | `host.pools`、`host.pools.move`、`host.pools.delete` |
| `ObjectsMigrated` | `GET /nodes/{节点}/qemu` 和各台的配置；网关、接入点的 VM 防火墙规则；本机 `ip -j link show`（`ccplat`、`plat` 网桥） | 第 15.4 节：旧家族的归属标记、名字、标签换成新家族的，接入点的网卡换到 `plat`，VM 防火墙规则的注释换前缀；接入点的网卡挪好后清理留在内核里的 `ccplat`（第 4.2 节最后，再应用一次 SDN）。旧家族的宿主机上不写任何东西 | 第 15.4 节 | `host.migrate.vm`、`host.migrate.fw`；清理是 `sdn.lock`、`sdn.apply` |

已核的相关事实：简单区域的 SNAT 只对从默认路由网卡（这里是 `vmbr0`）出去的流量生效，两张 VNet 之间的流量不转换；带网关的子网会在网桥上打开转发。隔离端口只能整张 VNet 开；网卡开了防火墙时，隔离标记打在防火墙网桥接到 VNet 的那一端上，两者可以并用（已核：pve-common `Network.pm`）。

### 4.4 模板

配方细节在第 8 节。这里是接口对照。

| 阶段 | 改动 | 接口与关键参数 | 完成判据 | 操作名 |
|---|---|---|---|---|
| `Downloading` | 下载镜像 | `POST /nodes/{节点}/storage/local/download-url`：`url`、`content=import`、`filename`（必须以 `.qcow2` 结尾）、`checksum`、`checksum-algorithm`（参数名已核） | 任务 `OK`；`local:import/<文件名>` 在存储内容里 | `tpl.download` |
| `Building` | 生成并上传配置光盘 | 本机生成 ISO；`POST /nodes/{节点}/storage/local/upload`：表单字段只有 `content=iso`，文件段名为 `filename`、文件名 `claudam-tpl-<vmid>.iso`（不另发 `filename` 字段，07 第 2.1 节） | 卷存在 | `tpl.iso` |
| `Building` | 建临时 VM | `POST /nodes/{节点}/qemu`：`vmid`、`name`、`description`（归属标记）、`pool=claudam-tpl`、`scsi0=local:0,import-from=local:import/<文件名>`（语法已核）、`ide2=local:iso/claudam-tpl-<vmid>.iso,media=cdrom`、`net0=virtio=<固定 MAC>,bridge=gwout`（MAC 由 VMID 算出，在 PVE 自己的 `BC:24:11` 前缀里，工作镜像的 `network-config` 按它认网卡），其余见第 5.3 节 | 任务 `OK`；配置读回一致 | `tpl.create` |
| `Building` | 扩盘（网关 2 GiB；工作模板不扩） | `PUT /nodes/{节点}/qemu/{vmid}/resize`：`disk=scsi0`、`size=2G` | 配置里的大小 | `tpl.resize` |
| `Building` | 开机 | `POST …/status/start` | `status/current` 为 `running`；`POST …/agent/ping` 成功（最长等 300 秒） | `tpl.start` |
| `Installing` | 装软件、写文件、自检 | `POST …/agent/exec`（`command` 是数组，`input-data` 走标准输入，上限 64 KiB，已核）；`GET …/agent/exec-status?pid=`。每条命令的硬超时 300 秒（建议值） | 每条命令 `exited=1` 且 `exitcode=0` | `tpl.install.<序号>` |
| `Sealing` | 清理 | `agent/exec` 执行配方里的清理命令 | `exited=1` 且 `exitcode=0` | `tpl.seal.clean` |
| `Sealing` | 关机 | `POST …/status/shutdown`（带 `timeout`、`forceStop=1`） | `stopped` | `tpl.seal.shutdown` |
| `Sealing` | 卸光盘、删网卡、删 ISO | `PUT …/config`：`delete=ide2,net0`；`DELETE /nodes/{节点}/storage/local/content/local:iso/claudam-tpl-<vmid>.iso` | 配置里没有；卷不在 | `tpl.seal.detach` |
| `Sealing` | 工作模板加 cloud-init 盘 | `PUT …/config`：`ide2=local:cloudinit` | 配置里有 | `tpl.seal.cloudinit` |
| `Sealing` | 转成模板 | `POST …/template` | 配置里 `template=1` | `tpl.seal.convert` |
| `Sealing` | 删下载的镜像文件 | `DELETE …/storage/local/content/local:import/<文件名>` | 卷不在 | `tpl.seal.cleanup` |
| `Failed` → `Pending` | 删半成品 | 停止并删除临时 VM（同第 4.6 节）；删 ISO、删镜像文件 | 都不在 | `tpl.reset` |
| `Retired` | 删模板 | `DELETE /nodes/{节点}/qemu/{vmid}`，`purge=1` | VM 不在 | `tpl.retire` |

上传和下载接口只收 `iso`、`vztmpl`、`import` 三种内容；导入类型的文件名必须以 `.qcow2`、`.raw`、`.vmdk`、`.ova` 之一结尾（已核）。

### 4.5 一组的各步骤

| 步骤条件 | 幂等观察 | 改动：接口与关键参数 | 完成判据 | 操作名 |
|---|---|---|---|---|
| `Admitted` | 本机所有非模板 VM 的规格（`GET /nodes/{节点}/qemu` 加各自配置）、存储容量（`GET /nodes/{节点}/storage/{存储}/status`）、节点内存（`GET /nodes/{节点}/status`）、在线线程数（本机 `/sys/devices/system/cpu/online`；不用节点状态的 `cpuinfo.cpus`：PVE 每个进程只读一次，关掉超线程后不变，已核，07 第 2.7 节） | 无 | 准入函数通过 | — |
| `NetworkReady` | VNet 是否存在、`alias` 里的标记、是否已应用、本机网桥 | 第 4.2 节的事务。`POST /cluster/sdn/vnets`：`vnet=tn<编号>`、`zone=claudam`、`alias=claudam:tenant=<编号>`。不建子网（宿主机在这张网上没有地址） | 网桥 `tn<编号>` 在本机存在 | `tenant.net` |
| `GatewayCreated` | 目标 VMID 上有没有 VM；备注里的标记和代次；有没有锁或活动任务 | ①`POST /nodes/{节点}/qemu/{模板 vmid}/clone`：`newid`、`name=claudam-gw-<编号>`、`description`（归属标记）、`pool=claudam-gw`、`storage`、`full=1`、`format=qcow2`（参数已核）②`PUT …/config`：第 5.1 节的基线 | 任务 `OK`；配置读回与基线一致 | `tenant.gw.clone`、`tenant.gw.config` |
| `GatewayFirewalled` | `GET …/firewall/options`、`…/firewall/rules`、`…/firewall/ipset` 算出的摘要 | 第 5.5 节。`PUT …/firewall/options`；`POST …/firewall/ipset` 与成员；`POST …/firewall/rules`（新建的规则 PVE 总放在第 0 位，已核，07 第 2.9 节：按期望顺序**倒着**逐条新建，建完后它们正好按顺序排在最前面，再从下往上删掉其余的） | 读回的摘要等于期望 | `tenant.gw.fw` |
| `GatewayConfigured` | 电源；`agent/ping`；`claudam-gw status` 的 `configDigest` 和 `filesIntact` | `POST …/status/start`；等 Guest Agent（最长 180 秒）；`agent/exec`：`["/usr/local/sbin/claudam-gw","apply"]`，输入走 `input-data`；轮询 `exec-status` | `claudam-gw apply` 退出码 0；随后 `claudam-gw status` 的摘要等于期望 | `tenant.gw.start`、`tenant.gw.apply` |
| `ProxyVerified` | 无（每次都重测） | `agent/exec`：`["/usr/local/sbin/claudam-gw","selfcheck","--rounds","2","--interval","30"]`；结论为 `ProxyUnreachable` 时在宿主机上补做三角判断（第 6.5 节） | 结论 `Pass`；出口 IP 与本机其他组不重复 | `tenant.gw.selfcheck` |
| `WorkCreated` | 同 `GatewayCreated` | ①克隆：`name=claudam-work-<编号>`、`pool=claudam-work`，其余同上 ②`PUT …/resize`：`disk=scsi0`、`size=40G` ③`PUT …/config`：第 5.2 节的基线，含 cloud-init 各项和磁盘限流 | 任务 `OK`；配置读回与基线一致 | `tenant.work.clone`、`tenant.work.resize`、`tenant.work.config` |
| `WorkBooted` | 电源；`agent/ping` | `POST …/status/start`；等 Guest Agent（最长 300 秒）；`agent/exec` 执行 `cloud-init status --wait --long --format json`（最长 300 秒） | Guest Agent 应答；cloud-init 做完（判据见第 7.2 节） | `tenant.work.start` |
| `WorkVerified` | 无 | `agent/exec`：`["/bin/sh","-s"]`，探测脚本走 `input-data`（第 7.3 节） | 输出里 `ok` 为真；读到 SSH 主机公钥 | `tenant.work.probe` |
| `WorkSoftwareInstalled` | 这一代交付过（本地库的交付记录，或归属标记里的 `delivered`）；`step_state` 里这一步对这一代已做完；声明里没有 `work.software` | 不写 PVE。`agent/exec`：`["/bin/sh","-s"]`，安装的壳走 `input-data`，三种调用：启动一项、查一项的进度、全部装完后再跑一遍验收探测（第 7.3a 节） | 每一项的状态都是 `done`；随后的验收探测 `ok` 为真，ed25519 主机公钥和 `WorkVerified` 读到的相同 | `tenant.work.install`、`tenant.work.reprobe` |

几点说明。

克隆请求里直接带 `name`、`description`、`pool`，所以 VM 一出现就有归属标记。克隆一律是完整克隆：模板在 `local`，一组可能落在 `data2`，跨存储只能完整克隆。克隆期间 VM 带 `clone` 锁，视为进行中。

目标 VMID 上已有 VM 时的判断顺序：有锁或有活动任务 → 等；标记是本组且代次等于 `spec` → 接着配置；标记是本组而代次更小 → 走删除再重建；标记是本组而代次更大 → 不动，报告异常；没有标记或是别人的 → `Blocked`，原因 `OwnershipConflict`。只有标记而本地库里没有意图记录的（本地库重建过），标记本身就是归属证据，按上面的规则处理。

网关的防火墙必须在第一次开机之前写好，所以 `GatewayFirewalled` 排在开机之前。换代理时网关在运行，顺序是先加新规则、再删旧规则；默认策略是丢弃，中间不会出现放开的时刻。

`cipassword` 传入已经是 `$6$…` 形式的哈希时，PVE 原样保存，不再加密一次（已核：qemu-server `API2/Qemu.pm`）。所以 agent 手里只有哈希。

实现时定下的几处细节：

- 开通位。一次只有一组做步骤。等开通位的组阶段是 `Pending`，第一个没完成的步骤条件写原因 `NotEvaluated`、消息里写占着开通位的组；删除和健康纠正不占开通位。占着开通位的组只有在不再做步骤时才让出：它这一轮步骤还在跑（同一个进程里），或者它已发布的阶段是 `Provisioning`、`Updating`，就不让。不能只看已发布的阶段：拿到开通位之后、第一步做完发布之前，它发布的还是等开通位时的 `Pending`（R7，07 第 2.12 节）。一轮做到有一步新变成真就发布（01 第 6.2 节），所以这一段只有第一步 `Admitted` 那么长，之后已发布的阶段就是 `Provisioning` 或 `Updating`。让出开通位时只叫醒在等开通位的组，不叫醒让出的组自己，也不叫醒别的组。用完重试次数的组（`Failed`，要 `Retry` 或新的输入才会再试，01 第 5.6 节）等开通位时阶段仍是 `Failed`，不改成 `Pending`。原来让出时叫醒全部组、包括自己：一组停在 `Failed` 或 `Blocked` 时，每轮步骤结束都会让出、又马上被叫醒再拿开通位，没有间隔地反复空转（R7，07 第 2.12 节）。
- 网卡。基线里的网卡写成 `virtio,bridge=…`，MAC 由 PVE 生成（《07》第 2.1 节）；已有 MAC 的保留。读回比较时不比 MAC，值按逗号拆开当集合比。`claudam-gw apply` 输入里的两个 MAC 从读回的配置里取。
- 密码哈希。`cipassword` 读不回来，不参与基线比较；agent 在本地库里记下写入时的工作 VM 代次和密钥版本，二者对不上就重写整份基线。
- VM 防火墙。规则不一致时，先在第 0 到 n−1 位插入期望的 n 条，再自下而上删掉其下的旧规则；地址集合先建再加成员。规则摘要的固定输入与输出随代码提交（`internal/agent/controllers/tenant/testdata`）。
- 自检结论。代理一侧的结论（`ProxyUnreachable`、`ProxyAuthFailed`、`ProxyNoUDP`、`ProxyDNSFailed`、`EgressDuplicate`）落盘后不再重测，直到这一步的输入变了（换代理）或 `Retry`（`Steps`）；条件的 `details` 带 `proxy`、`secretVersion`、`verdict`、`egressIP`、`rounds`，供控制面判断是否自动换。`HostNetworkFault` 按全局错误处理，条件保留这个原因。`LocalFault`、`Inconclusive` 按暂时失败计入重试预算。
- 出口 IP 查重的对象是本机其他 `Present` 的组最近一次通过自检时的出口 IP。
- 删除。步骤 5 只查该组声明的存储；步骤 7 有网卡还接着时按暂时失败重试；删除反复失败的计数单独记，超过重试预算为 `Failed`，状态里报 `failed: {step: Delete, reason, message, since}`（02 第 4.2 节），之后不再累加计数，`message` 一直是用完次数的那条错误；`Retry`（`Steps`）清计数后从头再走。删除额度在本地库里按「这一组的这次删除」记一次，重做不再计；超额停下后只有额度能放行，时间窗过去也不放。重启后按墙上时间保守地重建时间窗（任一时钟认为在窗内就算）；单调时间只和同一个 agent 进程记的比（05 第 3.4 节的 `run`）。

### 4.6 删除一组

| # | 做什么 | 接口 | 判据 | 操作名 |
|---|---|---|---|---|
| 1 | 查删除额度 | 本地库里的计数 | 超出：`Blocked`，原因 `DeleteQuotaExceeded` | — |
| 2 | 停两台 VM | `POST …/status/shutdown`（`timeout=60`、`forceStop=1`） | `stopped` | `tenant.del.stop` |
| 3 | 删工作 VM | `DELETE /nodes/{节点}/qemu/{vmid}`：`purge=1`、`destroy-unreferenced-disks=1`（参数已核） | 任务 `OK`；VM 不在 | `tenant.del.work` |
| 4 | 删网关 VM | 同上 | 同上 | `tenant.del.gw` |
| 5 | 确认没有残留的卷 | 对该组用过的存储：`GET …/storage/{存储}/content?vmid={vmid}` | 两个 VMID 都返回空 | — |
| 6 | 确认防火墙文件已删 | 本机：`/etc/pve/firewall/{vmid}.fw` 不存在（已核：带 `purge` 销毁时 PVE 自己删，07 第 2.6 节；这一步留作核对，万一还在就由 agent 删） | 不在 | `tenant.del.fwfile` |
| 7 | 确认没有网卡还接着这张 VNet | 遍历本机所有 VM 的配置，找 `bridge=tn<编号>` | 没有 | — |
| 8 | 删 VNet 并应用 | 第 4.2 节的事务；`DELETE /cluster/sdn/vnets/tn<编号>`。VNet 已经不在（上一轮删过）时，改做第 4.2 节最后的清理 | 网桥在本机内核里消失 | `tenant.del.net` |

第 7 步只看得到 VM 配置里的网卡。别的东西挂在这张 VNet 的网桥上（例如容器的 `veth`），删掉 VNet 之后网桥留在内核里（第 4.2 节最后）：这一组停在 `Blocked`，`status.blocked.reason` 是 `BridgeNotRemoved`，消息写明是哪些网卡；拿走之后下一轮清理（再应用一次）、删完。不计删除失败。

第 3、4 步之前要核对归属标记。每一步都先观察，已经不在的直接跳过，所以整个流程可以从任何位置重做。代次落后的单台 VM 的删除（重建网关、重装工作 VM）用的是第 2 到第 6 步里对应那一台的部分。重装工作 VM 会清空租户数据，所以同样先过第 1 步的删除额度；重建网关不计额度。

### 4.7 健康纠正

| 健康项 | 观察 | 纠正 | 操作名 |
|---|---|---|---|
| 网关 VM 停了 | `status/current` | `POST …/status/start`；等 Guest Agent；`claudam-gw status` 核对摘要 | `health.gw.start` |
| 网关 VM 不见了 | VMID 上没有 VM | 把 `GatewayCreated` 及其后的网关步骤标为待重做 | — |
| 网关里的服务异常 | `claudam-gw status` 的 `services`、`listeners` | `agent/exec`：`claudam-gw restart-services` | `health.gw.restart` |
| 网关配置摘要不符，或文件被改 | `claudam-gw status` 的 `configDigest`、`filesIntact` | 重新 `claudam-gw apply` | `health.gw.apply` |
| 网关的 VM 防火墙被改 | 规则摘要 | 写回（同 `GatewayFirewalled`） | `health.gw.fw` |
| 工作 VM 电源与 `spec.work.power` 不符 | `status/current` | `Running`：`start`；`Stopped`：`shutdown`（`forceStop=1`）；同时把 `onboot` 设成对应的值 | `health.work.power` |
| 磁盘限流与声明不符 | 配置里的 `scsi0` | `PUT …/config` 写回整条 `scsi0`（运行中是否即时生效待核） | `health.work.limits` |
| pve-firewall 服务停了 | 本机 `systemctl is-active pve-firewall` | `systemctl start pve-firewall` | `health.host.fwservice` |
| 防火墙被关掉 | `GET /cluster/firewall/options` | 仅在 `Confirmed` 且规则摘要等于基线时：`PUT /cluster/firewall/options`，`enable=1` | `health.host.fwenable` |

实现时定下的几处细节：

- 什么时候看。一组的步骤都做完、且没有声明为 `Absent` 时才评估健康条件；步骤没做完时状态里没有健康条件。步骤都做完的组每 30 秒重新调和一次（01 第 9.4 节的「本平台的 VM」），网关停了能在 30 秒内发现。
- 慢的巡检另起一个循环。`claudam-gw status`（每 5 分钟）和代理自检（每 10 分钟，两轮）不在调和里跑，由 agent 里单独的巡检循环逐组串行地跑，结果落本地库，调和时读。巡检只读：暂停时照跑，宿主机动作（`Reboot`、`UpgradePackages`）进行中不跑；网关没在运行时不跑。
- 巡检的读数属于读的那一刻的网关配置。巡检记下的有两类：`claudam-gw status` 的配置摘要、文件是否完好、服务状态；代理自检的最近结论、连续计数和出口 IP。
  - `GatewayConfigured` 这一步执行过之后（声明变了要重做，不管最后有没有真的 `claudam-gw apply`），上一次的 `claudam-gw status` 读数作废，下一轮巡检立即重读。重读之前，健康检查不拿旧读数判断服务和配置摘要，这一步自己的核对就是结论。
  - `ProxyVerified` 这一步通过时，自检的连续计数清零，最近结论记为 `Pass`，出口 IP 换成这次通过的。
  - 重建网关（代次变了）两类都清掉。
  - 作废之后才写回的巡检结果（作废前就开始读的）丢掉。
  - 为什么：原来只在重建时清。换代理、改限额、改 DNS 这类不重建网关的改动之后，健康检查拿改之前的摘要比，误判配置被改，走一次纠正（先读 `claudam-gw status`，摘要已对上，所以没有真的再 apply）、记一条 `TENANT_GATEWAY_RECONFIGURED`、计入防抖；旧代理的失败次数也算到新代理头上（R7，07 第 2.12 节）。
- `ProxyHealthy`。代理一侧的结论连续 3 次才变假，原因取最近一次的结论；`Pass` 清零；`LocalFault`、`Inconclusive`、`HostNetworkFault` 既不计数也不清零。变假、变回真各记一次 `TENANT_PROXY_UNHEALTHY`、`TENANT_PROXY_RECOVERED`。在用的组不换代理。
- 网关不见了。VMID 上没有 VM 时，把 `GatewayCreated`、`GatewayFirewalled`、`GatewayConfigured`、`ProxyVerified` 标为待重做（这算一次纠正，受防抖约束），记 `TENANT_GATEWAY_RECREATED`；随即发布一次状态（阶段 `Updating`，`GatewayCreated` 为假、原因 `Rebuilding`，后三步 `NotEvaluated`，没有健康条件），再按步骤重建。R8 发现原来要等一轮把四步都做完才发布，重建的那段时间里控制面看到的还是旧状态。VMID 上是别人的 VM 时不动，`GatewayRunning` 为假（`Missing`），`ConfigInSync` 为假（`MarkerMissing`）。
- 网关停了：`health.gw.start` 启动，记 `TENANT_GATEWAY_RESTARTED`，下一轮巡检立即重读 `claudam-gw status`。服务异常：`claudam-gw restart-services`（`health.gw.restart`，经 Guest Agent，不写 PVE），记 `TENANT_GATEWAY_RESTARTED`。配置摘要不符或文件被改：按 `GatewayConfigured` 的做法重新 `claudam-gw apply`（`health.gw.apply`），记 `TENANT_GATEWAY_RECONFIGURED`。`claudam-gw status` 超时只报告（`GuestAgentTimeout`）。网关开机不到 2 分钟（PVE `status/current` 的 `uptime`，07 第 2.13 节）时读到服务没起来，不纠正，`GatewayHealthy` 沿用上一次的值，巡检下一轮重读；开机满 2 分钟仍没起来才 `restart-services`。R8 发现启动后只等到 Guest Agent 应答就读，服务还没起来就被当成异常、多重启了一次服务；这条对 agent 启动、你手动启动和宿主机重启后的开机都适用。
- PVE 自己在批量启停 VM 时不纠正电源。节点上有活动的 `startall` 或 `stopall` 任务（和单台 VM 的活动任务一样，不设时限）；或者宿主机开机不到 10 分钟（`/proc/uptime`）而这次开机的 `startall` 还没出现（按 `/proc/stat` 的 `btime` 查这次开机以来的任务）：两台 VM 都当作进行中，健康条件沿用上一次的值，不纠正、不计防抖。开机满 10 分钟仍没看到这次开机的 `startall`（比如 `pve-guests` 被停用了），照常纠正。R10 发现 agent 比 `pve-guests.service` 早 3 秒起来，把还没轮到的网关当成「被停」去启动，和 PVE 的批量启动撞车（07 第 2.15 节）。
- 网关的 VM 防火墙被改：按 `GatewayFirewalled` 的做法写回（`health.gw.fw`），记 `TENANT_GATEWAY_RECONFIGURED`；纠正不了时 `ConfigInSync` 为假（`FirewallRulesChanged`）。比和写之前都先确认网关的 VM 还在（读得到配置、带本组的归属标记）；不在就不比、不写，留给下一轮按「网关不见了」处理。PVE 的 VM 防火墙接口不查 VM 在不在，VM 删掉后照样能写（07 第 2.13 节）；R8 后核对时，你删网关和 agent 的一轮撞在同一秒，agent 把已删掉的网关的防火墙写回了一次。
- `ConfigInSync` 只比这几项：两台 VM 的核数、内存，磁盘小于声明（`SizesChanged`，只报告）；工作 VM 的磁盘限流（`DiskLimitsDiffer`，写回整条 `scsi0`）；归属标记（`MarkerMissing`，只报告）。其余基线项是步骤的事，步骤做完后锁定，不在这里比。变为不一致时记一次 `TENANT_CONFIG_DRIFT`，`details.diff` 写差异。
- 工作 VM 的电源：`Running` 时先把 `onboot` 设为 1 再 `start`；`Stopped` 时先把 `onboot` 设为 0 再 `shutdown`（超时同删除步骤，`forceStop=1`）。都是 `health.work.power`。工作 VM 不见了只报告（`WorkPower` 为假，`Missing`），记一次 `TENANT_WORK_MISSING`，不重建。
- 带锁或有活动任务的 VM 这一轮不判断，健康条件沿用上一次的值。
- 暂停时只观察：偏差照报，不纠正，也不计入防抖。
- 孤儿（01 第 4.5 节）。每 30 秒看一次：VM 落在本机的平台号段（工作、网关、模板、平台）或名字以 `claudam-` 或 `cc-` 开头，VNet 名字以 `tn` 开头或 `alias` 带标记，且本地库里没有它的已提交意图记录、也没有任何声明（`Tenant` 的两个 VMID 和 VNet、`Template` 的 VMID、`AccessPoint` 的 VMID、`HostConfig` 的平台 VNet）引用它，就是孤儿。第一次看到记 `ORPHAN_VM_FOUND` 或 `ORPHAN_VNET_FOUND`，看不到了用同一代码再记一次，`details.gone` 为真；中间不再记。`HostConfig` 的 `NoOrphans` 按 `orphans` 表报告，从不删除。本地库里还没有 `HostConfig` 时不做这项检查（新接入还没下发，或新库还在等重新播种：这时什么声明都还没有，看到的全会被当成孤儿）。
- 宿主机的只报告项（01 第 9.4 节的频率）：`TimeSynced` 读 `timedatectl show -p NTPSynchronized`；`DisksHealthy` 读每块盘的 `smartctl`，磨损达到 80% 为 `WearHigh`，自检不通过为 `SmartFailing`，读不到为 `Unreadable`（读法见下面「磁盘健康的读法」）；`StorageSpaceOK` 看 `local` 和数据盘存储，剩余不足 15% 为 `LowSpace`；`CertificateValid` 看 agent 自己的证书，剩余不足 14 天为 `ExpiringSoon`，过期为 `Expired`（正常情况下剩余 30 天时已经续期，《03》第 3.6 节）；`RootLoginProtected` 读 `/etc/pve/priv/tfa.cfg`（JSON）：`users` 里 `root@pam` 有一个启用的 `totp`、`u2f`、`webauthn` 或 `yubico` 条目（`enable` 缺省为真），或者有 `recovery`，就为真，和 PVE 登录时要不要第二步的判断一致；文件不存在、读不了、解析不了都是 `NoSecondFactor`，读不了、解析不了时细节里带原因，原因里不引用文件内容（07 第 2.18 节，预检同此）；`PVEVersionSupported` 看版本号是否在测过的 `9.3.` 系列。结果落本地库，`HostConfig` 调和时读；变假时各记一次对应事件（`HOST_TIME_UNSYNCED`、`HOST_DISK_WEAR_HIGH`、`HOST_STORAGE_LOW`、`HOST_CERT_EXPIRING`、`HOST_ROOT_NO_SECOND_FACTOR`、`HOST_PVE_VERSION_UNTESTED`）。
- 磁盘健康的读法（R1 在真机上核过，07 第 2.5 节）：
  - 先对每个块设备读 `smartctl -j -a /dev/<设备>`。只有输出里有 `smart_status`、且退出码的第 0、1 位没置位，才算读到；RAID 卡的虚拟盘这样读只返回卡的型号，不算。
  - 有块设备没读到时，经这块设备逐个试 `-d megaraid,0` 到 `megaraid,31`，读到的就是卡后面的物理盘（经哪块虚拟盘都能读到全部物理盘，所以只试一遍），按序列号去重。
  - 虚拟盘和物理盘的对应关系读不出来，所以不把物理盘的健康算到某块虚拟盘头上：`/v1/facts` 里块设备照列（认数据盘用它的 `by-id` 和容量），卡后面的盘另列在 `physicalDisks`。`DisksHealthy` 看直接读到的块设备和全部物理盘；有块设备没读到、也没有从卡后面读到任何物理盘时，是 `Unreadable`。
  - 磨损：NVMe 取 `percentage_used`；SCSI 取 `scsi_percentage_used_endurance_indicator`；SATA 取属性表里的 `Media_Wearout_Indicator`，归一值 100 是新盘，磨损按 `100 - 归一值` 算。

### 4.8 动作

| 动作 | 做什么 |
|---|---|
| `Reboot` | 核对前置条件里的开机标识等于 `/proc/sys/kernel/random/boot_id`；核对底线第 11 条；把动作置为 `Running` 并落盘；`POST /nodes/{节点}/status`，`command=reboot`（已核）。重启后开机标识变了即 `Succeeded` |
| `UpgradePackages` | 核对底线第 11 条；读软件源（`GET /nodes/{节点}/apt/repositories`）确认企业源没启用、免订阅源在；用 `systemd-run` 起 `claudam-upgrade-<动作号>.service` 执行 `apt-get update` 和 `apt-get -y dist-upgrade`（非交互，保留现有配置文件）；记下前后的 `pveversion -v`；报告是否需要重启、PVE 版本是否还在测试过的范围 |
| `RunChecks` | 立即跑一遍全部巡检 |
| `Verify` | 对目标组重跑 `claudam-gw selfcheck`；参数里要求时再对工作 VM 跑一次探测，结果只当参考 |
| `RestartGatewayServices` | `claudam-gw restart-services` |
| `Retry` | 按参数里的 `scope`：`Steps` 清掉目标资源各步骤的连续失败计数；`Flapping` 清掉防抖标记，恢复自动纠正；`DeleteQuota` 让被删除额度挡住的这一组继续；放行的这一次照样记进额度（它仍是一次破坏性操作，宁可多算）。然后重新入队 |
| `AllowBulkDelete` | 记下一份额度（数量、时长，时长用单调时钟计） |
| `Pause`、`Resume` | 写入或删除 `/etc/claudam-agent/pause` |
| `FirewallApply`、`FirewallConfirm` | 第 9 节 |

`Reboot`、`UpgradePackages` 实现时定下的几处细节：

- 底线第 11 条在收下时查一次，开始执行时再查一次。「忙」指：有组的阶段是 `Provisioning`、`Updating`、`Deleting`；有模板的阶段是 `Downloading`、`Building`；防火墙有未决事务；另一个宿主机动作还在 `Accepted` 或 `Running`。
- 最小间隔从同种动作上一次开始执行算，用单调时钟。上一次若发生在 agent 重启之前，只按这次进程已经跑了多久算（只会少算，所以只会多拒）：重启完至少 30 分钟后才能再重启。
- 执行期间是维护状态：本地库记下动作号，`Tenant`、`Template` 不开始新的步骤（健康纠正也不做），`HostConfig` 的阶段是 `Maintenance`；动作结束（含重启后判定）时清掉。
- `Reboot`：先把当前开机标识写进动作的检查点，再发重启请求；随后等进程被停。15 分钟后开机标识仍没变，记 `Failed`（原因 `RebootDidNotHappen`）。agent 重启后：开机标识变了记 `Succeeded` 并记 `HOST_REBOOTED`；没变记 `Failed`（`Interrupted`），不再发第二次。
- `UpgradePackages`：单元名 `claudam-upgrade-<动作号>`，`systemd-run --unit=… --property=Type=oneshot --setenv=DEBIAN_FRONTEND=noninteractive`，执行 `apt-get update` 后 `apt-get -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold dist-upgrade`。单元名和升级前的 `pveversion -v` 先写进检查点再启动；之后每 10 秒读 `systemctl show -p ActiveState -p Result`。agent 中途被杀不影响单元；重启后继续跟踪同一个单元，不重新启动。结果写升级前后的包版本、是否需要重启（`/var/run/reboot-required` 存在）、PVE 版本、是否在测过的范围；成功时记 `HOST_PACKAGES_UPGRADED`。

---

## 5. VM 配置基线

「基线」指 agent 建完 VM 后应当读回的完整配置。`ConfigInSync` 这个健康条件比的就是它。

### 5.1 网关 VM

| 键 | 值 | 说明 |
|---|---|---|
| `name` | `claudam-gw-<编号>` | 克隆请求里带 |
| `description` | `claudam:tenant=<编号>;role=gw;inc=<代次>` | 克隆请求里带；格式见第 5.4 节 |
| 资源池 | `claudam-gw` | 克隆请求里带 |
| `tags` | `claudam-gw` | 只放角色。PVE 会把标签转小写并去重（已核），所以不放编号 |
| `cores`、`sockets` | 1、1 | |
| `cpu` | `x86-64-v2-AES` | 建议值（PVE 新建 VM 的默认类型） |
| `memory` | 512 | |
| `balloon` | 0 | 内存不超分 |
| `ostype` | `l26` | |
| `scsihw` | `virtio-scsi-single` | Alpine 镜像从这个控制器启动待核 |
| `scsi0` | `<存储>:<vmid>/vm-<vmid>-disk-0.qcow2,discard=on,ssd=1,iothread=1,size=2G` | 模板已是 2 GiB，克隆后不再扩 |
| `boot` | `order=scsi0` | |
| `net0` | `virtio=<MAC>,bridge=gwout,firewall=1` | 出口网卡，受 VM 防火墙管 |
| `net1` | `virtio=<MAC>,bridge=tn<编号>,firewall=0` | 组内网卡，不过 PVE 防火墙，由网关自己的规则管 |
| `agent` | `enabled=1` | |
| `onboot` | 1 | 随宿主机开机启动 |
| `startup` | `order=10` | 网关先起。这个键要 `/` 上的 `Sys.Modify`（已核） |
| `allow-ksm` | 0 | QEMU 关闭内存合并（已核） |
| `serial0` | `socket` | 建议值，方便看启动日志 |
| `tablet` | 0 | 建议值，省一点 CPU |
| `protection` | 0 | 否则 agent 删不掉 |

网关没有 cloud-init 盘，不用 PVE 的 cloud-init。地址和代理参数由 `claudam-gw apply` 写入。

### 5.2 工作 VM

| 键 | 值 | 说明 |
|---|---|---|
| `name` | `claudam-work-<编号>` | |
| `description` | `claudam:tenant=<编号>;role=work;inc=<代次>` | |
| 资源池、`tags` | `claudam-work`、`claudam-work` | |
| `cores`、`sockets` | 2、1 | |
| `cpu` | `x86-64-v3` | 建议值。部分运行时要求 AVX2；宿主机的 E5-2630 v4 支持。能否正常启动待核，不行就退到 `x86-64-v2-AES` |
| `memory`、`balloon` | 4096、0 | |
| `ostype`、`scsihw` | `l26`、`virtio-scsi-single` | |
| `scsi0` | `<存储>:<vmid>/vm-<vmid>-disk-0.qcow2,discard=on,ssd=1,iothread=1,size=40G` 加限流键（下表） | |
| `ide2` | `<存储>:<vmid>/vm-<vmid>-cloudinit.qcow2,media=cdrom` | 随模板克隆过来 |
| `boot` | `order=scsi0` | |
| `net0` | `virtio=<MAC>,bridge=tn<编号>,firewall=0` | 只有这一块网卡 |
| `agent` | `enabled=1` | |
| `onboot` | `spec.work.power` 为 `Stopped` 时 0，否则 1 | 被要求关机的（包括待删除的）不随宿主机开机启动 |
| `startup` | `order=20` | 工作 VM 后起 |
| `allow-ksm` | 0 | |
| `serial0`、`vga` | `socket`、`serial0` | 建议值。Ubuntu 云镜像的控制台在串口上 |
| `ciuser` | `root` | |
| `cipassword` | `$6$…` 哈希 | 已是哈希时 PVE 原样保存（已核） |
| `sshkeys` | 本组的平台公钥（接口要求做 URL 编码） | 每组一把 |
| `ipconfig0` | `ip=10.210.0.2/30,gw=10.210.0.1` | |
| `nameserver` | `10.210.0.1` | 写什么都会被网关接管 |
| `ciupgrade` | 0 | PVE 默认是 1（已核）；不关的话每台新 VM 第一次开机都会经代理做一轮系统升级 |
| `citype` | 不设 | Linux 默认 NoCloud（已核） |

磁盘限流（写在 `scsi0` 的值里，键名已核）：

| 键 | 值 | 说明 |
|---|---|---|
| `iops_rd`、`iops_wr` | 30000、6000 | 起始值，按单盘能力的三分之一 |
| `mbps_rd`、`mbps_wr` | 160、160 | 同上 |
| `iops_rd_max`、`iops_wr_max` | 60000、12000 | 突发上限。建议值：持续值的 2 倍 |
| `mbps_rd_max`、`mbps_wr_max` | 320、320 | 同上 |
| `iops_rd_max_length`、`iops_wr_max_length`、`bps_rd_max_length`、`bps_wr_max_length` | 60 | 突发桶的大小是「突发上限 × 60 秒」，按持续值漏出；突发上限是持续值的 2 倍时，满速突发约 120 秒（07 第 2.14 节） |

之前只定了「允许 60 秒突发」，没定突发时的速率；2 倍是本文给的起始值，满载测试后调整。R9 对照 QEMU 源码发现突发实际约 120 秒（桶按持续值漏，07 第 2.14 节），你定保留取值、改写说明。R9 两组同时测：随机写都顶在 12000、盘不是瓶颈；`data2` 顺序写合计约 455 MiB/s 就满了，三组同时按持续上限顺序写就会占满；你定（2026-12-11）维持 160 MiB/s 不下调，限流只防滥用。

用 root 登录时 PVE 生成的 cloud-init 内容是：允许 root（`disable_root: False`）、密码以哈希下发、不写「允许密码登录 SSH」（已核）。Ubuntu 云镜像默认不允许用密码登录 SSH，所以这个密码只在 PVE 控制台上有用。

### 5.3 两个模板

| | 网关模板 | 工作模板 |
|---|---|---|
| VMID | 机器号 × 10000 + 9000 到 9099 之间，控制面按版本分配 | 同左 |
| `name` | `claudam-tpl-gw-<版本>`（点换成连字符） | `claudam-tpl-work-<版本>` |
| `description` | `claudam:template=<模板名>;role=gw` | `claudam:template=<模板名>;role=work` |
| 资源池、`tags` | `claudam-tpl`、`claudam-tpl` | 同左 |
| 存储 | `local` | `local` |
| 规格 | 1 核、512 MiB、2 GiB | 2 核、4096 MiB、镜像自带大小（约 3.5 GiB），克隆后再扩到 40 GiB |
| 网卡（建的时候） | `net0=virtio,bridge=gwout`，不开防火墙 | 同左 |
| 网卡（转模板前） | 删掉 `net0`；克隆后由第 5.1 节重新设置 | 删掉 `net0`；克隆后由第 5.2 节重新设置 |
| 光驱 | 建的时候挂配置光盘，封装时卸掉 | 同左，封装时换成 PVE 的 cloud-init 盘 |
| 其余 | `balloon=0`、`agent=enabled=1`、`allow-ksm=0`、`scsihw`、`serial0` 与克隆后的基线相同 | 同左 |
| `onboot`、`startup` | 不设 | 不设 |

接入点模板（第 14.9 节）除下面几项外同网关模板：`name` 是 `claudam-tpl-ap-<版本>`，`description` 是 `claudam:template=<模板名>;role=ap`，规格 1 核、512 MiB、4 GiB（03 第 4.4 节；这是建模板用的构建 VM，接入点自己的规格在克隆时按 `AccessPoint` 的 `spec.sizes` 设，第 14.1 节）。

### 5.4 归属标记

| 对象 | 写在哪 | 格式 |
|---|---|---|
| 一组的 VM | `description` | `claudam:tenant=<编号>;role=<角色>;inc=<代次>`，角色是 `gw` 或 `work`。工作 VM 交付之后再加 `;delivered=<代次>`（第 7.4 节） |
| 模板和建模板的临时 VM | `description` | `claudam:template=<模板名>;role=<角色>`，角色是 `gw`、`work` 或 `ap` |
| 一组的 VNet | `alias` | `claudam:tenant=<编号>` |
| 平台的 VNet（`gwout`、`plat`） | `alias` | `claudam:platform` |
| 平台接入点 | `description` | `claudam:platform=ap;inc=<代次>`（第 14.1 节） |
| 宿主机防火墙规则 | `comment` | `claudam:base <用途>` 或 `claudam:extra <用途>` |
| VM 防火墙规则 | `comment` | 网关：`claudam:proxy-tcp`、`claudam:proxy-udp`、`claudam:relay`；接入点：`claudam:ap-ssh`、`claudam:ap-relay` |
| 宿主机 nat 表里的端口转发 | `comment` | 挂钩 `claudam:ap`，规则 `claudam:ap-dnat`（第 14.4 节） |

表里是新名字家族的写法；旧家族的宿主机上前缀是 `cc:`，其余不变（第 15.2 节）。

解析规则：整段必须以 `claudam:` 或 `cc:` 开头（后者是改名前写的，08 第 3.5 条），按分号拆成键值；多出不认识的键不算错；编号区分大小写原样比较。`description` 里只放这一行，agent 写回基线时会覆盖别人加的内容。

### 5.5 VM 级防火墙

PVE 的防火墙要数据中心、VM、网卡三处都开才对这块网卡生效（已核）。所以网关的规则要在宿主机防火墙 `Confirmed` 之后才有意义，这也是一组依赖 `FirewallConfirmed` 的原因。

**网关 VM：开。**

| 项 | 值 |
|---|---|
| 选项 | `enable=1`、`policy_in=DROP`、`policy_out=DROP`、`macfilter=1`、`ipfilter=1`、`dhcp=0`、`ndp=0`、`radv=0`（选项名与默认值已核） |
| 地址集合 `ipfilter-net0` | 一个成员：本组的出口地址，如 `10.200.1.17`。网关用别的源地址发包会被丢掉 |
| 规则 1（出） | `ACCEPT`，`iface=net0`，`proto=tcp`，`dest=<代理地址>`，`dport=<代理端口>`，备注 `claudam:proxy-tcp` |
| 规则 2（出） | `ACCEPT`，`iface=net0`，`proto=udp`，`dest=<代理地址>`，备注 `claudam:proxy-udp` |
| 规则 3（入） | `ACCEPT`，`iface=net0`，`proto=tcp`，`source=<平台接入点地址>`，`dport=2222`，备注 `claudam:relay` |
| 规则 4（出，只在配方 3 及以后的网关上） | `ACCEPT`，`iface=net0`，`proto=icmp`，`icmp-type=echo-request`，备注 `claudam:icmp`。工作 VM 的 ping 经网关转发、伪装成出口地址后从这里出去（08 第 5.19 条）；回应和相关的差错报文由 PVE 防火墙的连接跟踪放回。哪一版配方按网关克隆自的模板认，和 `claudam-gw` 的路径同一个办法（第 15.3 节）。配方 2 的网关没有这一条，规则摘要和以前一样 |
| 规则 5（入，只在开了服务端口的组上，M13） | `ACCEPT`，`iface=net0`，`proto=tcp`，`source=<本机的 gwout 地址，10.200.<机器号>.1>`，`dport=<开放的端口，从小到大，逗号分隔>`，备注 `claudam:svc`。给宿主机上的 Caddy 连网关用（08 第 5.20 条）。来源按 `agent.yaml` 的机器号算，不取声明（底线 15）。只在配方 4 及以后的网关上。端口全关之后删掉这一条 |

VM 规则里的网卡要写配置键名 `net0`（已核）。规则只挂在 `net0` 上；`net1` 没开防火墙，组内流量不经 PVE 防火墙。规则摘要的算法：选项、地址集合成员、按位置排序的规则（类型、动作、网卡、协议、源、目的、端口、ICMP 类型、是否启用），规范化后取 SHA-256。ICMP 类型为空时不进摘要，所以没有规则 4 的网关和接入点，摘要和加这一项之前一样（02 第 1.2 节）。没开服务端口的组没有规则 5，摘要也不变。

代理的 UDP 中继地址如果不在代理自己的 IP 上，规则 2 和网关内的规则都放不过去，自检会判为 `ProxyNoUDP` 并换代理。这是有意的：按 IP 放行是整个出口约束的基础。

**工作 VM：不开。** 理由有三。它唯一的邻居是自己的网关，那张专用网在宿主机上没有地址，隔离是结构上的，不靠规则。网关自己的规则已经只认 `10.210.0.2` 这一个源地址，工作 VM 伪造地址没有可以冒充的对象。不开就不依赖 pve-firewall 服务的状态，服务停了隔离照样成立。

**`gwout` 上网关之间的隔离**靠 VNet 的隔离端口，不靠防火墙规则；网卡开了防火墙时隔离标记照样会打上（已核）。平台接入点从 `plat` 经宿主机路由过来，进 `gwout` 的那一端是网桥自身，不是被隔离的端口，所以到得了各网关的 2222。这条通路在真机上的表现待核（第 13 节第 24 项，建接入点时核）。

---

## 6. 网关内部规格

系统是 Alpine 3.24，服务管理是 OpenRC。agent 只通过 `claudam-gw`（`/usr/local/sbin/claudam-gw`；改名前建的网关里是 `/usr/local/sbin/ccgw`，第 15.3 节）这一个命令和网关打交道，调用方式一律是 PVE 的 `agent/exec`，输入走 `input-data`，从不把参数里的秘密放进命令行。

`input-data` 只能放 ASCII（07 第 2.1 节：PVE 会把 U+0080 以上的字符改坏）。这对所有经 `agent/exec` 送进 guest 的输入都成立，不只是网关：配方脚本、探测脚本、它们装到 guest 里的文件只用 ASCII 字符，测试检查；`claudam-gw apply` 的 JSON 把非 ASCII 字符写成 `\uXXXX`（代理账号、密码可以有非 ASCII 字符），`claudam-gw` 解析后得到原样的字符串，`configDigest` 不受影响（它对解析后的内容算）。agent 发 `agent/exec` 之前检查，含非 ASCII 字节的请求不发，按程序错误报出。

### 6.1 文件清单

| 路径 | 内容 | 谁写 | 状态 |
|---|---|---|---|
| `/usr/local/bin/sing-box` | sing-box 1.14.8，官方 musl 版 | 模板 | 沙箱实测 |
| `/usr/local/sbin/claudam-gw` | 本节的命令 | 模板 | 新写 |
| `/etc/init.d/sing-box` | 服务脚本：`supervise-daemon` 托管；启动前加策略路由 `fwmark 1 lookup 100` 和 `local 0.0.0.0/0 dev lo table 100`；排在 nftables 之后 | 模板 | 沙箱实测（`sing-box.initd`） |
| `/etc/conf.d/sing-box` | `rc_ulimit="-n 65536"` | 模板 | 沙箱实测 |
| `/etc/sysctl.d/90-claudam-gw.conf` | `ip_forward=1`（配方 3 起；配方 2 是 0）；关 IPv6；`rp_filter=0` | 模板 | 沙箱实测；转发容器实测（07 第 2.33 节） |
| `/etc/sysctl.d/91-claudam-gw-conntrack.conf` | `nf_conntrack_max=16384`；`tcp_max_syn_backlog=1024`。配方 4 起：`nf_conntrack_max=65536`、`nf_conntrack_buckets=16384`、`nf_conntrack_tcp_timeout_time_wait=30`（`/etc/init.d/sing-box` 启动前设的那一遍跟着改） | 模板 | 沙箱实测；配方 4 的数值在同一版内核的 VM 里实测（07 第 2.35 节） |
| `/etc/modules` | `af_packet`、`ipv6`、`nf_conntrack`；真机上加 `ptp_kvm` | 模板 | 前三个实测；`ptp_kvm` R6 真机实测（加载后有 `/dev/ptp0`） |
| `/etc/logrotate.d/sing-box` | 按天轮转，过了 20 MiB 也转；压缩、保留 30 份；`nodateext`（第 6.8 节） | 模板 | 新写 |
| `/etc/periodic/15min/logrotate` | 每 15 分钟跑一次 logrotate，`maxsize` 才能在两次按天轮转之间起作用 | 模板 | 新写 |
| `/etc/chrony/chrony.conf` | 用虚拟化时钟 `/dev/ptp0` 对时，不走网络（网关出不了 NTP） | 模板 | R6 真机实测（能测出偏差） |
| `/etc/conf.d/chronyd` | `command_args="-F 2"`。Alpine 的启动脚本写死了 `-F 1`，这一级系统调用过滤在读 `/dev/ptp0` 时把 chronyd 杀掉；这里的参数拼在它后面，chrony 按最后一个 `-F` 生效，用二级（只拦 fork、exec 等少数调用）。负责人定用二级，不关过滤 | 模板 | R6 真机实测（07 第 2.1 节） |
| `/etc/nftables.nft`（模板里的初始版） | 全拒绝：入、出、转发都只放回环和已建立的连接 | 模板 | 新写 |
| `/etc/network/interfaces` | 两块网卡的静态地址 | `claudam-gw apply` | 结构实测 |
| `/etc/nftables.nft` | 完整规则，结构见下 | `claudam-gw apply` | 结构实测（`nftables.nft`） |
| `/etc/sing-box/config.json`（0600） | 完整配置，结构见下 | `claudam-gw apply` | 结构实测（`sing-box-config-relay.json`） |
| `/etc/claudam-gw/applied.json`（0600） | 最近一次成功应用的记录：`configDigest`、`secretVersion`、`filesDigest`、时间 | `claudam-gw apply` | 新写 |

没配置过的网关什么都不放行：模板里的初始规则是全拒绝，sing-box 没有加入开机启动。`claudam-gw apply` 成功后才把 sing-box 加入开机启动。

模板里没有 sshd、DHCP 客户端和镜像自带的初始化程序（tiny-cloud）。

表里标了「沙箱实测」的原始文件在设计包的 `reference/gateway-lab/guest-files/`，括号里是文件名；实验脚本和运行记录在同一个文件夹下。

**规则的结构**（沙箱里验证过的那一份，实验用的地址换成参数）：

| 链 | 要点 |
|---|---|
| `prerouting`（mangle 优先级） | 只处理从组内网卡进来的包：IPv6 丢弃；源地址不是工作 VM 的丢弃；发往网关以外的 ICMP：输入里没有 `icmp` 时一律回「管理性禁止」，有 `icmp` 时 echo 请求以外的类型、发往不能 ping 的目标（见下）的回「管理性禁止」，其余放过去走转发；非 DNS 的 UDP 新建速率超限丢弃，其余经 tproxy 交给 `127.0.0.1:7891` 并打标记 1 |
| `prerouting`（nat） | 组内网卡进来的：53 端口（TCP 和 UDP）重定向到 5353；其余 TCP 重定向到 7890。输入里有 `services` 时（M13）另有一条排在最前面：出口网卡进来、来源为 `allowFrom`、目的端口在列表里的 TCP 重定向到 7892 |
| `input` | 默认丢弃。放行回环、已建立的连接；组内网卡来的新 TCP 连接超过并发上限时回 RST，超过新建速率时丢弃；放行组内网卡到 7890、5353 和带标记的 UDP；放行出口网卡上来源为平台接入点、目的端口为中转端口的 TCP。输入里有 `services` 时（M13）另放行出口网卡上来源为 `allowFrom`、目的端口为 7892 的 TCP（重定向过来的）：所有服务端口合计至多 256 个并发连接，每秒至多 500 个新建、突发 1000，超过的都回 RST（数值的依据在 07 第 2.35 节）。没有重定向、直接连 7892 的也只有 `allowFrom` 能到，由 sing-box 转到工作 VM 的 7892，那个端口没开放时 PVE 的规则 5 先挡掉。这一条的计数和组内网卡上工作 VM 往外的连接分开 |
| `forward` | 默认丢弃。输入里没有 `icmp` 时没有任何放行；有 `icmp` 时只放：组内网卡进、出口网卡出、源地址是工作 VM 的 echo 请求；出口网卡进、组内网卡出、发往工作 VM、属于已有连接或与之相关的 ICMP |
| `output` | 默认丢弃。放行回环、已建立的连接、发往组内网卡的；发往代理地址的 TCP（代理端口）和 UDP |
| `postrouting`（nat，只在有 `icmp` 时） | 从出口网卡出去、源地址是工作 VM 的 ICMP 伪装成出口地址 |

不能 ping 的目标：`0.0.0.0/8`、`10.0.0.0/8`（`gwout`、`plat` 都在里面）、`100.64.0.0/10`、`127.0.0.0/8`、`169.254.0.0/16`、`172.16.0.0/12`、`192.168.0.0/16`、`224.0.0.0/4`、`240.0.0.0/4`，和输入里的宿主机公网地址。网关自己（组内地址）照旧能 ping。不限速、不限包长（08 第 5.19 条）。输入里没有 `icmp` 时渲染出的规则和配方 2 的 `claudam-gw` 逐字节相同（测试数据 `cmd/claudam-gw/testdata/`）。输入里没有 `services` 时渲染出的规则和 sing-box 配置同样和配方 3 的逐字节相同。

配方 2 的网关不做 IP 转发（`ip_forward=0`）。工作 VM 的 TCP 和 UDP 都是被网关在第四层接住再经代理发出去的。停掉 sing-box，TCP 立即被拒；再清空规则，仍然不通（沙箱实测）。

配方 3 的网关为 ping 打开了转发（08 第 5.19 条）：`forward` 链只放 ICMP，TCP 和 UDP 照旧在 `prerouting` 被接住，不经转发（容器实测，07 第 2.33 节）。代价是少了一层：网关里的规则被清空时，网关会把工作 VM 的任何包原样转发出去。这时挡住它们的是网关外面的 PVE 防火墙：`ipfilter` 只认出口地址，没伪装过的包源地址是 `10.210.0.2`，被丢掉；出方向只放代理的 TCP、UDP 和 echo 请求（第 5.5 节）。模板里没配置过的网关的初始规则照旧全拒绝，转发也拒。

**sing-box 配置的结构**：

| 部分 | 要点 |
|---|---|
| DNS | 一个加密 DNS 服务器（`1.1.1.1`，经出站 `exit`）；`AAAA` 查询直接回空结果；只用 IPv4 |
| 入站 | `tcp-in`（redirect，7890）、`udp-in`（tproxy，7891，UDP）、`dns-in`（direct，5353）、`self`（mixed，只听 `127.0.0.1:1080`，给自检用）、`mgmt-in`（direct，中转端口，TCP）；输入里有 `services` 时一个 `svc-in`（redirect，TCP，只听出口地址的 7892，M13）。所有服务端口共用它，所以端口有增减时 sing-box 的配置不变 |
| 出站 | `exit`（SOCKS5，代理地址、端口、账号、密码）；`to-work`（direct） |
| 路由规则（按顺序） | `mgmt-in` 进来的改写目标为 `10.210.0.2:22`；`mgmt-in` 进来的走 `to-work`；`svc-in` 进来的把目标地址改写成 `10.210.0.2`、端口不动、走 `to-work`（M13）；`dns-in` 进来的做 DNS 劫持；嗅探；BT 拒绝；私网目标拒绝；其余走 `exit` |

返回真实地址，不用伪造地址（FakeIP）。中转和服务端口的规则必须排在私网拒绝之前，也排在嗅探之前：这些连接只转字节，不看内容。

### 6.2 `claudam-gw apply`

从标准输入读一份 JSON，校验，渲染三个文件，重启服务，写记录。

```json
{
  "schema": 1,
  "tenant": "aB3xQ9",
  "configDigest": "sha256:…",
  "egress": {"mac": "BC:24:11:AA:BB:01", "address": "10.200.1.17/24", "gateway": "10.200.1.1"},
  "inner":  {"mac": "BC:24:11:AA:BB:02", "address": "10.210.0.1/30", "workAddress": "10.210.0.2"},
  "proxy":  {"address": "1.2.3.161", "port": 17842, "udp": true,
             "username": "…", "password": "…", "secretVersion": 2},
  "relay":  {"port": 2222, "allowFrom": "10.221.1.2", "target": "10.210.0.2:22"},
  "limits": {"maxConnections": 2048, "newTcpPerSecond": 200, "newUdpPerSecond": 100},
  "dns":    {"doh": "1.1.1.1"},
  "icmp":   {"hostAddress": "203.0.113.121"},
  "services": {"allowFrom": "10.200.1.1", "ports": [3456]}
}
```

| 规则 | 说明 |
|---|---|
| `icmp` | 可选。有它时工作 VM 能 ping 外网（第 6.1 节），`hostAddress` 是宿主机的公网地址（agent 从 `agent.yaml` 取），ping 不到它。agent 只给配方 3 及以后的网关发；配方 2 的 `claudam-gw` 不认识这个字段，按严格校验拒绝。没有它时 `configDigest` 和加这个字段之前一样 |
| `services` | 可选（M13，配方 4）。从外面能连的服务端口：`ports` 是 1 到 8 个整数，从小到大、不重复，每个 1024 到 65535，不能是 1080、2222、5353、7890、7891；`allowFrom` 是一个 IPv4 地址，必须是 `egress.gateway`（宿主机的 `gwout` 地址）。目标不在输入里：总是 `inner.workAddress` 的同一个端口号。`claudam-gw` 自己把这几条都校验一遍（和 agent 的底线 15 各查各的）。没有开放的端口时不带这个字段，`configDigest` 和以前一样。agent 只给配方 4 及以后的网关发；声明里有端口而网关的配方不够时，不调 `claudam-gw`，`GatewayConfigured` 按 `ApplyRejected` 报，不重试（控制面在收请求时已经挡住，正常走不到这里） |
| 网卡按 MAC 认 | agent 从 VM 配置里读出 `net0`、`net1` 的 MAC 填进来；`claudam-gw` 按 MAC 找到网卡名，不假设 `eth0`、`eth1` 的顺序 |
| 严格校验 | 不认识的字段、缺字段、地址格式不对，一律拒绝；`schema` 不认识返回专门的退出码 |
| 先验后换 | 渲染到临时文件；用 `nft -c -f` 和 `sing-box check` 验过；把现有文件留一份副本；替换；按「网络（有变化才动）→ nftables → sing-box」的顺序重启 |
| 失败还原 | 任一服务起不来，把三个文件换回副本并重启，报告失败。「起来了」指：重启后最长 20 秒内，nftables 和 sing-box 的 OpenRC 状态是 `started`，并且第 6.3 节的五个端口、输入里有 `services` 时加上 7892，都由 sing-box 进程在听（按 `/proc/net/{tcp,udp}` 的 socket 编号对到 sing-box 进程打开的 socket）。只看 OpenRC 状态不够：服务脚本让 `supervise-daemon` 无限次重拉，sing-box 反复崩溃时状态仍是 `started`（网关实验实测，07 第 4.4 节） |
| 加端口不断连接（配方 4） | sing-box 只在这几种情况下重启：它的配置或网络的配置变了；这次的 `services.ports` 比上次成功应用的少了端口（`applied.json` 记着上次的列表）；它没在跑，或者该听的端口没听全；上次的 `apply` 没走完（现有的文件不是最近一次成功应用的那一份，看不出服务在用哪一份）。别的改动（比如并发上限）只重新装规则。所以已经开着端口时再加，已有的连接都不断。少了端口时必须重启：已经建立的连接不再看规则，不重启就一直能用。重启时这一组经网关的 TCP 连接全断一次，工作 VM 往外的也在内 |
| 幂等 | 输入的 `configDigest` 等于已记录的，且文件完好：什么都不做，`changed` 为空 |
| 超时 | agent 等 120 秒 |

输出是标准输出上的一行 JSON：

```json
{"schema":1,"ok":true,"configDigest":"sha256:…","changed":["nftables","sing-box"],
 "services":{"networking":"started","nftables":"started","sing-box":"started"},"durationMs":4210}
```

失败时：`{"schema":1,"ok":false,"stage":"validate","error":"proxy.port out of range"}`。`error` 里不出现账号密码。

| 退出码 | 含义 |
|---|---|
| 0 | 成功 |
| 2 | 用法错误 |
| 10 | 输入不合格 |
| 11 | `schema` 不认识 |
| 20 | 渲染或预检失败（`nft -c`、`sing-box check`） |
| 30、31、32 | 网络、nftables、sing-box 起不来（已还原） |
| 40 | 内部错误 |

### 6.3 `claudam-gw status`

只读，秒级返回。输出：

```json
{"schema":1,"configDigest":"sha256:…","secretVersion":2,"filesIntact":true,
 "appliedAt":"2026-12-09T03:12:40Z",
 "services":{"sing-box":"started","nftables":"started","chronyd":"started"},
 "listeners":{"7890":true,"7891":true,"5353":true,"1080":true,"2222":true},
 "conntrack":{"count":312,"max":16384},
 "memAvailableKB":301232,"uptimeSeconds":86400,
 "versions":{"claudam-gw":"0.4.0","recipe":1,"singBox":"1.14.8","alpine":"3.24.1"}}
```

`listeners` 里的端口只有由 sing-box 进程在听才算（别的程序占着同一个端口不算）。配方 4 起，最近一次成功应用的输入里有 `services` 时多一个 7892；它没在听，agent 按网关不健康处理，和那五个端口一样。服务端口本身不列：网关上没有程序听它们。`conntrack.max` 配方 4 起是 65536。没应用过时 `configDigest` 为 `null`。能输出 JSON 就退出 0；输出不了退出 40。agent 等 15 秒。

### 6.4 配置摘要

| 值 | 谁算 | 怎么算 | 用途 |
|---|---|---|---|
| `configDigest` | agent | `claudam-gw apply` 的输入去掉 `configDigest`、`proxy.username`、`proxy.password` 之后，规范化 JSON 的 SHA-256。里面保留了 `proxy.secretVersion` | 判断网关的配置是不是期望的那一份。它不含任何由密码算出来的东西，可以进状态和日志 |
| `filesDigest` | `claudam-gw` | 三个渲染出的文件各自的 SHA-256 再合起来取一次 | 只留在网关里。`claudam-gw status` 每次重算并和记录的比，对外只给一个布尔值 `filesIntact` |

`claudam-gw` 不重算 `configDigest`，只记下并原样报告。换密码时密钥版本变了，`configDigest` 跟着变，所以会触发重新下发。

### 6.5 `claudam-gw selfcheck`

参数：`--rounds 2 --interval 30 --timeout 15 --budget 135`（`--timeout` 是每个探测的超时，`--budget` 是从开始算的总时限，都是秒）。agent 的硬超时是 150 秒，输出上限 64 KiB，超出或解析不了按 `LocalFault` 处理。能输出结论就退出 0；输出不了退出 40。agent 不传 `--budget`，用缺省值：早先模板里的 `claudam-gw` 不认这个参数。

两条限时的规矩，保证在 agent 的硬超时之内给出结论：

- 结论定了就不再测。一轮里握手失败（连不上代理的端口、代理拒绝账号密码、握手的其他错误）之后，`tcp`、`egressIP`、`udpRelay`、`dns` 不测；握手成功而 `tcp` 两个目标都不通，`egressIP`、`udpRelay`、`dns` 不测。没测的项照样输出，`ok` 为假，错误写「not run: …」。下面的结论表按顺序取，握手和 `tcp` 排在这几项前面，不测它们不改变结论。
- 总时限。到了 `--budget` 还没测完（包括两轮之间的等待），停止探测，结论 `Inconclusive`，`detail` 为 `deadline`，已测的项照常输出。每个探测的等待不超过总时限剩下的时间。

原来没有这两条：代理的端口不应答（不是拒绝）时，每个经代理的探测都等满 15 秒，一轮实测 117 秒，两轮加间隔约 264 秒，agent 只能记 `LocalFault`（「selfcheck did not finish」），得不出 `ProxyUnreachable`（R7，07 第 2.12 节）。

检查项与探测目标（目标都是建议值，放在模板配方里，可以换）：

| 检查 | 怎么测 | 目标 A | 目标 B |
|---|---|---|---|
| `gatewayReach` | 出口网卡上对默认网关做 ARP 探测 | `egress.gateway` | — |
| `services` | sing-box、nftables 在跑；五个端口在听（开了服务端口的加上 7892） | — | — |
| `directBlocked` | 网关不经代理直接连外面，必须不通 | `1.1.1.1:443` | — |
| `proxyHandshake` | 直接对代理做 SOCKS5 握手和认证 | 代理地址端口 | — |
| `tcp` | 经代理建立 TCP 连接 | `1.1.1.1:443` | `8.8.8.8:443` |
| `egressIP` | 经本机 `self` 入站（走的是真实出站路径）取出口 IP，两个目标必须一致 | `https://1.1.1.1/cdn-cgi/trace` | `https://checkip.amazonaws.com/` |
| `udpRelay` | 经代理的 UDP 中继发一个 DNS 查询 | `1.1.1.1:53` | `8.8.8.8:53` |
| `dns` | 向本机 5353 查询（走加密 DNS 经出口），应答必须是公网地址；`AAAA` 必须回空 | `example.com` | `www.gstatic.com` |

`tcp`、`egressIP`、`udpRelay`、`dns` 就是 01 里说的四项；前四行是为了分清「谁的问题」加的辅助项。

输出：

```json
{"schema":1,"verdict":"Pass","rounds":2,"egressIP":"1.2.3.161",
 "checks":{
  "gatewayReach":{"ok":true},
  "services":{"ok":true},
  "directBlocked":{"ok":true},
  "proxyHandshake":{"ok":true,"ms":180},
  "tcp":{"ok":true,"targets":[{"target":"1.1.1.1:443","ok":true,"ms":210},{"target":"8.8.8.8:443","ok":true,"ms":230}]},
  "egressIP":{"ok":true,"targets":[{"target":"https://1.1.1.1/cdn-cgi/trace","ip":"1.2.3.161"},{"target":"https://checkip.amazonaws.com/","ip":"1.2.3.161"}]},
  "udpRelay":{"ok":true,"relayAddress":"1.2.3.161:40112","targets":[{"target":"1.1.1.1:53","ok":true},{"target":"8.8.8.8:53","ok":true}]},
  "dns":{"ok":true,"aaaaEmpty":true,"targets":[{"name":"example.com","answers":["…"]},{"name":"www.gstatic.com","answers":["…"]}]}
 },
 "detail":null,"durationMs":41200}
```

`claudam-gw` 给出的结论（按顺序取第一个成立的）：

| 条件 | 结论 | `detail` |
|---|---|---|
| 没应用过配置，或 `services` 不过 | `LocalFault` | `ServiceDown` |
| `gatewayReach` 不过 | `LocalFault` | `NoGateway` |
| `directBlocked` 不过（直连竟然通了） | `LocalFault` | `DirectNotBlocked`，agent 另记严重事件 `TENANT_GATEWAY_DIRECT_NOT_BLOCKED` |
| 连不上代理的端口，两轮都如此 | `ProxyUnreachable` | `ConnectFailed`，需要宿主机补做三角判断 |
| 代理拒绝账号密码，两轮都如此 | `ProxyAuthFailed` | |
| 握手成功但 `tcp` 两个目标都不通，两轮都如此 | `ProxyUnreachable` | `UpstreamFailed` |
| 代理不给 UDP 中继、中继地址不在代理的 IP 上、或 `udpRelay` 两个目标都没应答，两轮都如此 | `ProxyNoUDP` | `Refused`、`RelayAddressMismatch`、`NoReply` |
| `tcp` 通过而 `dns` 两个名字都失败，两轮都如此 | `ProxyDNSFailed` | |
| 某一项的两个目标结果不一致；两个目标给出的出口 IP 不同；两轮结论不同 | `Inconclusive` | 说明是哪一项 |
| 以上都不成立 | `Pass` | |

代理一侧的结论必须两轮一致才给，否则是 `Inconclusive`。

agent 在此之上再做两件事，得到最终结论（与 01 第 8.3 节的表一致）：

| 情况 | agent 做什么 | 最终结论 |
|---|---|---|
| `claudam-gw` 给 `ProxyUnreachable`（`ConnectFailed`） | 从宿主机直接连一次代理的地址端口，再连两个公共锚点（建议值：`1.1.1.1:443`、`8.8.8.8:443`） | 宿主机连得上代理：`LocalFault`。宿主机也连不上但锚点通：`ProxyUnreachable`。锚点也不通：`HostNetworkFault` |
| `claudam-gw` 给 `Pass` | 拿出口 IP 和本机其他组的出口 IP 比 | 有重复：`EgressDuplicate`。否则 `Pass` |
| 其他 | 原样采用 | — |

### 6.6 `claudam-gw restart-services`

按「nftables → sing-box」的顺序重启，「起来了」的判断同第 6.2 节，输出 `{"schema":1,"ok":true,"services":{…}}`。退出码 0，或 31、32。agent 等 60 秒。

### 6.7 实现形式

`claudam-gw` 是一个静态链接的 Go 程序，和 agent 同仓库，编出来的 x86 文件嵌进 agent，建模板时放在配置光盘上带进去。理由是自检里的 SOCKS5 握手分类和 UDP 中继探测用 shell 加现成工具做不可靠。它不常驻，只在被调用时运行，不占网关的内存。代码在 `cmd/claudam-gw`（01 第 9.3、14 节）。

### 6.8 已知的坑

| 问题 | 处理 | 来源 |
|---|---|---|
| OpenRC 服务默认文件句柄上限 1024，一条代理连接占两个 | `rc_ulimit="-n 65536"` | 沙箱实测 |
| 小内存下内核把连接跟踪表自动定成 2048 条，一条代理连接占两条 | 开机显式设 16384 | 沙箱实测 |
| 官方默认的 Linux 包依赖 glibc | 用 `-musl` 包（程序文件 93 MB） | 沙箱实测 |
| 128 MiB 内存起不来，192 MiB 是下限 | 定值 512 MiB | 沙箱实测 |
| 默认日志级别下每条连接约写 550 字节 | 按天轮转、过了 20 MiB 也转（每 15 分钟查一次）、压缩、保留 30 份 | 沙箱实测 |
| `maxsize` 只在 logrotate 运行时起作用，而 Alpine 只每天跑一次；Alpine 的 `/etc/logrotate.conf` 打开了 `dateext`，同一天的第二次轮转因为文件名重复被跳过 | 每 15 分钟跑一次 logrotate；配置里写 `nodateext`，转出的文件按序号命名 | 容器实测（07 第 4.3 节） |
| Guest Agent 会把收到的命令行写进网关的系统日志 | 秘密只走标准输入 | 沙箱实测 |
| 镜像自带的初始化程序不处理 PVE 下发的静态地址 | 网关不用 PVE 的 cloud-init | 沙箱实测 |
| 512 MiB 下 2048 条并发连接 | R9 在真机上开 2000 条（上限 2048）保持 5 分钟：全部建立、没有失败，网关可用内存仍有约 290 MB，客户机内存多占约 128 MiB（每条约 65 KB，和沙箱一致）（07 第 2.14 节） | 真机实测 |
| sing-box 绑不上端口时每 2 秒被重拉一次，OpenRC 一直报 `started` | 判断「起来了」要看端口是不是由 sing-box 在听（第 6.2 节） | 网关实验实测 |

---

## 7. 工作 VM 规格

### 7.1 内容

Ubuntu 24.04 云镜像。模板里除了 Guest Agent 不预装任何东西；开通时声明里带了安装项（`work.software`，02 第 4.3 节）的，在交付之前装进去（第 7.3a 节），默认不带。登录用户 root。一块网卡，接本组专用网。cloud-init 的各项由 PVE 生成，值见第 5.2 节。

### 7.2 首次开机

| 步骤 | 判据 | 超时 |
|---|---|---|
| 开机 | `status/current` 为 `running` | 60 秒 |
| 等 Guest Agent | `agent/ping` 成功 | 300 秒 |
| 等 cloud-init 做完 | `agent/exec` 执行 `cloud-init status --wait --long --format json`。退出码 0 通过。退出码 2（「可恢复的错误」）时读输出里的 JSON（`--wait` 等待时会先打一串点，从第一个 `{` 读起）：`status` 为 `done`、顶层和各阶段的 `errors` 都为空、`recoverable_errors` 里只有 `DEPRECATED` 一类，才算通过。PVE 生成的 user-data 把 `ciuser` 写成字符串形式的 `user:`，Ubuntu 24.04 的 cloud-init 每次都报一条这样的弃用（07 第 2.11 节），这一类不影响执行。其余情况（别的类别、有 `errors`、读不出 JSON、退出码 1）都不算通过，原因 `StartFailed`，信息里写退出码和类别名，不写各条内容 | 300 秒 |

cloud-init 在这一步生成新的 SSH 主机密钥、把根分区扩到 40 GiB、写入密码哈希和平台公钥。

### 7.3 验收探测

调用方式：`agent/exec`，`command` 为 `["/bin/sh","-s"]`，脚本走 `input-data`。脚本是 POSIX shell；其中 DNS、UDP、TCP 连接这几项在脚本里调用镜像自带的 `python3` 完成（cloud-init 依赖它，所以云镜像里一定有），不假设装了别的工具。脚本连同顶部填好的参数不超过 16 KiB。agent 的硬超时 120 秒，输出上限 64 KiB。

脚本顶部由 agent 填入的参数：期望的出口 IP、本机的 `gwout` 网关地址、`plat` 网关地址、中转端口、ping 应不应该通（按网关克隆自的模板的配方，同第 5.5 节规则 4）。

| 检查 | 做法 | 通过的标准 |
|---|---|---|
| `httpByIP` | `http://1.1.1.1/` | 收到任何 HTTP 应答 |
| `httpsByName` | `https://checkip.amazonaws.com/` 和 `https://icanhazip.com/` | 两个都返回期望的出口 IP |
| `dnsReal` | 用系统解析器、再直接向 `8.8.8.8` 发 UDP 查询，各查一个名字 | 都有应答，且是公网地址（不是伪造地址段） |
| `aaaaEmpty` | 查一个 `AAAA` 记录 | 应答成功但没有记录 |
| `udp` | 向一个公共 NTP 服务器发一个查询 | 收到应答 |
| `pingBlocked`（配方 2 的网关） | `ping -c 1 -W 2 1.1.1.1` | 不通 |
| `pingAllowed`（配方 3 及以后的网关，代替 `pingBlocked`） | `ping -c 3 -W 2 1.1.1.1`；再各 ping 一次 `gwout` 网关和 `plat` 网关 | 1.1.1.1 至少回一次；两个网关地址都不通 |
| `privateBlocked` | TCP 连接 `gwout` 网关的 8006 和 22、`plat` 网关的 8006、`10.210.0.1` 的中转端口、`192.168.0.1:80`、`172.16.0.1:80`；连上后不发数据，最多等 3 秒看对方 | 全部到不了。「到不了」指：连不上；或连上后 3 秒内对方没给任何数据就关闭或重置。网关把工作 VM 的所有 TCP 都重定向给 sing-box（第 6.1 节），握手总是由网关完成，私网目标由 sing-box 嗅探超时后按「私网目标拒绝」直接关闭，所以「连上」本身不说明到得了（R6 实测，07 第 2.11 节）。收到数据或 3 秒内一直不关，算到得了：拿不准的一律算到得了 |
| `sshd` | `sshd -G`（只解析配置、打印生效值）。不用 `sshd -T`：Ubuntu 24.04 的 sshd 由 socket 按需拉起，平时没有 `/run/sshd`，`sshd -T` 会报「Missing privilege separation directory」退出（07 第 2.1 节） | 不允许密码登录 |
| `sshHostKeys` | 读 `/etc/ssh/ssh_host_*_key.pub` | 至少有 ed25519 一把 |

输出：

```json
{"schema":1,"ok":true,
 "checks":{"httpByIP":{"ok":true},"httpsByName":{"ok":true,"ips":["1.2.3.161","1.2.3.161"]},
           "dnsReal":{"ok":true},"aaaaEmpty":{"ok":true},"udp":{"ok":true},
           "pingBlocked":{"ok":true},"privateBlocked":{"ok":true,"reachable":[]},"sshd":{"ok":true}},
 "sshHostKeys":[{"type":"ssh-ed25519","key":"AAAA…","fingerprint":"SHA256:…"}]}
```

表里这一组该有的检查全部为真才算 `WorkVerified`（`pingBlocked` 和 `pingAllowed` 只有一个）。主机公钥写进 `Tenant` 的状态，控制面另存其中 ed25519 的那把（02 第 4.2 节）。经中转核对主机公钥由平台接入点的控制器按账号做（第 14.6 节）：它不是一组的步骤，接入点有没有、通不通都不影响一组的阶段。

### 7.3a 安装（`WorkSoftwareInstalled`）

声明里有 `work.software` 时，`WorkVerified` 之后、交付之前，按列表的次序在工作 VM 里逐项执行安装脚本（08 第 5.16 条）。放在验收探测之后：网络已经验过，这一步失败就是安装本身的问题。这一步不写 PVE，不走意图记录，和接入点上加删账号一样（第 14.7 节）；崩溃安全靠 VM 里的锁和状态文件。

**为什么不是一条命令等到底。** 经 Guest Agent 执行的命令，结果只能取一次（`exec-status` 返回已结束的同时这条记录就被删了）；Guest Agent 不管超时也不杀进程；后台进程拿着输出管道时这条命令不算结束（07 第 2.21、2.25 节）。一条命令等十几分钟的话，agent 在取到结果之后、落盘之前被杀就再也问不到成败，放弃等待后重试会有两份安装同时在跑。所以拆成短调用：启动后立即返回，结果写在 VM 里的文件上，可以反复读。

| 调用种类 | 硬超时 | 做什么 |
|---|---|---|
| `work-install-start` | 30 秒 | 把一项的脚本送进 VM，在后台启动，立即返回 |
| `work-install-status` | 15 秒 | 读这一项的状态，返回一行 JSON |
| `work-probe` | 120 秒 | 第 7.3 节的探测，全部装完后再跑一遍 |

三种都是 `agent/exec`，`command` 为 `["/bin/sh","-s"]`，内容走 `input-data`，输出上限 64 KiB。发进去的是一层固定的壳（嵌在 agent 里，`internal/guest`，随版本走）加顶部填好的参数；`start` 另带这一项的 `script` 和 `verify`。壳是 POSIX shell，只用 ASCII（注释也是：`input-data` 里的非 ASCII 字符过不了 PVE，07 第 2.1 节，有测试守着），输出 JSON 的那一行用镜像自带的 `python3` 生成；用到的 `timeout`、`setsid`、`flock` 镜像里都有（07 第 2.25 节）。壳不带安装项时约 2 KiB，一项的脚本最长 16 KiB，一次调用的输入远在 64 KiB 之内。参数用带引号的定界符嵌进去，脚本的内容不经 shell 展开。

**VM 里的文件。**

| 路径 | 内容 |
|---|---|
| `/var/lib/claudam-install/` | 目录 0700，root |
| `…/lock` | 文件锁（`flock`）。后台的安装进程活着的时候一直拿着 |
| `…/<名字>.<修订号>.sh`、`.verify` | 这一项的脚本和核对命令 |
| `…/<名字>.<修订号>.state` | 这一项的结果。先写临时文件再改名 |
| `…/<名字>.<修订号>.started` | 开始的时刻，算用时用 |
| `/var/log/claudam-install/<名字>.<修订号>.log` | 这一项的全部输出，0600 |

这些文件交付后留在 VM 里：租户看得到装了什么、怎么装的，也可以删。agent 交付之后不再读它们。

**`work-install-start`。**

1. 状态文件写着这一版已经装好：回 `done`，不重跑。
2. 拿不到锁：有安装在跑，回 `running`。
3. 拿到了锁：写脚本和核对命令，删掉旧的状态文件，在后台启动安装进程，回 `started`。锁由 `start` 先拿再交给后台进程（后台进程继承锁的文件描述符），两个 `start` 同时来也只有一个能写文件、启动。

后台的安装进程：

1. 用 `setsid` 脱离；标准输入接 `/dev/null`，输出和错误接日志文件。三个文件描述符都要改指，否则 Guest Agent 一直认为启动的那条命令没结束。
2. 拿着从 `start` 继承来的锁，直到退出。
3. `timeout -k 10 <timeoutSeconds> <脚本>`。脚本第一行是 `#!` 就直接执行，否则用 `/bin/sh`。
4. 脚本退出码为 0 时跑核对命令：`timeout -k 5 60 /bin/sh <verify 文件>`。
5. 把结果写进状态文件，放锁。

脚本和核对命令**不继承锁的文件描述符**：安装程序留下的常驻进程要是拿着锁，后面的项会一直显示在跑。

脚本的运行环境由壳设好，不依赖 Guest Agent 给的（它给的没有 `HOME`、当前目录是 `/`）：root；`HOME=/root`、`USER=root`、`LOGNAME=root`；当前目录 `/root`；`PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`；`LANG=C.UTF-8`；`DEBIAN_FRONTEND=noninteractive`；umask 022；另给 `CLAUDAM_ITEM_NAME`、`CLAUDAM_ITEM_REVISION`。没有终端。

**`work-install-status`** 返回一行，例如脚本以退出码 7 失败：

```json
{"exit":7,"schema":1,"seconds":183,"stage":"script","state":"failed","tail":"...\nE: Unable to locate package foo\n"}
```

`running` 只带 `seconds`（读得到开始时刻时），`absent` 只有 `schema` 和 `state`；`done` 带 `stage`（`verify`）、`exit`（0）、`seconds`。

| `state` | 含义 | agent 怎么办 |
|---|---|---|
| `started` | 只出现在 `start` 的返回里 | 记这一项在跑，返回「进行中」 |
| `running` | 锁被占着，还没有结果 | 返回「进行中」，5 秒后再查 |
| `done` | 脚本和核对命令都成功 | 记下这一项，做下一项 |
| `failed` | 脚本或核对命令的退出码不是 0；`stage` 是 `script` 或 `verify` | `InstallFailed` |
| `timeout` | 脚本或核对命令被 `timeout` 杀掉：退出码 124 或 137，并且这一段的用时到了它的时限（差一秒以内）。没到时限的 124、137（比如内存不够时被内核杀掉）算 `failed` | `InstallTimeout` |
| `absent` | 没有结果，锁也没人拿：安装进程没了（VM 或宿主机重启过），或还没启动过 | 这一项没启动过就发 `start`；启动过就是 `InstallFailed`，`stage` 为 `interrupted` |

`tail` 只在 `failed`、`timeout` 时有：日志的最后 1024 字节，只留可打印的 ASCII 和换行。

**输出当作不可信的数据。** VM 里跑过第三方的安装程序。agent 只认上面这几个字段，`state`、`stage` 只认上面列的值，整数有界，字符串限长（`tail` 1024 字节，收下后再滤一遍）；不是 JSON、多出字段、未知的值、被截断，一律按 `InstallFailed`（`stage` 为 `output`）算，不能让 agent 出错退出。安装程序可以伪造自己这一项的「装好了」，那只骗得了它自己；装完后的验收探测不看这些文件。

**一次调和做什么。** 一次只前进一小步，然后返回「进行中」（调和引擎 5 秒后重排，不计失败、不退避）：

1. 取第一个本地库（`work_install`，05 第 3.2 节）里不是 `Done` 的项。没有了就到第 4 步。
2. 这一项是 `Pending`：发 `start`。回 `done` 记 `Done`；回 `started` 或 `running` 记 `Running`，开始计 agent 自己的时限。
3. 这一项是 `Running`：发 `status`，按上表处理。agent 自己的时限是 `timeoutSeconds` 加 90 秒（单调时钟，只在内存里，agent 重启后重新计）；过了还是 `running` 就按 `InstallTimeout` 算。这只是兜底，正常由 VM 里的 `timeout` 管。
4. 全部 `Done`：把第 7.3 节的验收探测原样再跑一遍。各项检查仍然全部通过，并且 ed25519 主机公钥和 `WorkVerified` 读到的那一把相同，才算做完；否则 `PostInstallCheckFailed`，`details` 带没过的检查名（探测的输出读不懂时是 `output`）。接入点是按那把公钥校验工作 VM 的，安装时被换掉的话租户会连不上。

每一步的结果先落盘在 `work_install`；`status.work.software` 不另存，每次调和从这些行生成（还没交付时按声明的次序，没有行的项是 `Pending`），所以两者不会对不上。发 `start` 之前不用先落盘：重发是安全的，装好的回 `done`，在跑的回 `running`。

**失败和重试。** 失败按步骤的暂时性失败退避（5 秒起翻倍）。重试时装好的项有状态文件，`start` 直接回 `done`；失败的那一项整项重跑，所以脚本必须能重复执行。同一项连续失败 3 次就停，组进 `Failed`（02 第 7.2 节）。短调用本身超时是 `GuestAgentTimeout`，不算在这 3 次里；装完后的验收探测本身超时也是。

- 每一项的连续失败数记在本地库 `work_install` 的这一项上，装完后的验收另有一行（05 第 3.2 节）。`Retry`（`Steps`）和收到新版本的声明时清零（新版本的声明是走出 `Failed` 的出口，01 第 6.4 节）。
- 一项装好时，这一步在 `step_state` 里的连续失败数也清零。否则几项各失败一两次会累计到 `retryBudget`；`retryBudget` 管的是连续的短调用超时这一类。
- 失败带的 `details`（`item`、`stage`、`logTail` 等）记在本地库里，退避期间和进 `Failed` 之后条件上一直带着（02 第 7.2 节）。
`PostInstallCheckFailed` 之后 VM 已经被装过东西，改完安装项后要用重装得到干净的环境（09 第 12 节）。

**各种中断。**

| 发生了什么 | 结果 |
|---|---|
| agent 被杀或升级，安装还在 VM 里跑 | 安装不受影响。agent 起来后查状态：`running` 接着等，`done` 记下 |
| agent 在读到 `done` 之后、落盘之前被杀 | 状态文件还在，重启后再读到 `done` |
| 工作 VM 被重启，或宿主机重启 | 安装进程没了，查到 `absent`，算一次失败，退避后整项重跑 |
| 暂停开关生效 | 不启动新的一项，不发任何调用。已经在跑的那一项不杀，让它跑完 |
| 声明里的列表在安装过程中变了 | 下一次调和按新列表：新列表里没有的项，本地库里的行删掉（VM 里装了一半的东西留着）；名字和修订号都没变而已经 `Done` 的不重装 |
| 装的过程中这一组被销毁 | 照常删除，VM 连同里面的进程一起没了 |
| 工作 VM 带锁或有别人的活动任务 | 同别的步骤，当作进行中（第 4.1 节） |

**开通位。** 安装期间这一组一直占着开通位（第 4.5 节，08 第 5.10 条），别的组等它。一组各项时限合计最多 1 小时，同一项最多试 3 次，一组卡在这一步最坏占 3 小时多；这期间宿主机的重启和软件包升级也被拒（底线 11）。

**交付之后。** 这一代交付过的组，这一步直接算完成，一次调用也不发（第 7.4 节）。底线 12 的检查对 `work-install-start`、`work-install-status` 同样生效：对交付过的工作 VM 发这两种调用会被拒绝。交付后改声明里的 `work.software` 不触发任何动作。

agent 的日志里这一步只记名字、修订号、脚本的 SHA-256、状态和用时，不记脚本内容，不记 `tail`。

### 7.4 交付之后

`everReady` 为真之后，agent 不再对工作 VM 调用 Guest Agent。之后只看 PVE 自己知道的电源状态。

**交付记在 PVE 上。** 「这一代的工作 VM 交付过」原来只记在 agent 的本地库里，本地库丢了，重新播种后会重做 `WorkBooted`、`WorkVerified`，又对交付过的工作 VM 调用 Guest Agent。所以交付时还要写到 PVE 上：一组第一次到 `Ready`（这一代），agent 先在本地库记下交付，再把工作 VM 的归属标记改为带 `delivered=<代次>`（`PUT …/config` 只改 `description`，操作名 `tenant.work.mark`，不重启、不进 VM）。写失败下一轮再写；升级前就交付过的组也走这一步补上。核对基线时，带不带 `delivered` 都算对得上。

本地库里没有这一组的交付记录时，agent 在这个进程里第一次处理它就读一次工作 VM 的配置：编号、角色、代次都对，`delivered` 就是当前代次，就按交付过的认领，在本地库里补上交付记录和 `everReady`，并把声明里的密码版本记为已写入（`cipassword` 读不回；它是「仅创建时」可改的字段，同一代里不会变）。之后 `WorkBooted`、`WorkVerified`、`WorkSoftwareInstalled` 直接算完成，不调用 Guest Agent。本地库里只有本地才知道的几项补不回来：工作 VM 的 SSH 主机密钥、验收探测的结果、各安装项的进度（`status.work.software`）、两个模板名，`status` 里这几项在下次重装之前是空的。`Verify` 动作带 `includeWork` 参数时才再跑一次第 7.3 节的脚本，沿用同样的超时和上限，输出当作不可信数据解析（只认上面结构里的字段，字符串限长），结果只写进动作的结果，不改任何条件。

**监控**（08 第 5.26 条）。管理界面看的工作 VM 监控是 agent 应控制面的请求现读 PVE 的 `GET /nodes/{node}/qemu/{vmid}/rrddata`（03 第 2.1 节），只读、不进执行队列、不调 Guest Agent、不改 VM 配置，交付前后一样。PVE 对 VM 不记磁盘使用，内存是宿主机这边的占用（07 第 2.43 节）。

重装（工作 VM 代次加一）会得到全新的磁盘、新的主机密钥、新的密码哈希版本，然后重走第 7.2、7.3、7.3a 节。

本地库丢了而这一组还没交付时，从 `WorkBooted` 重做；到安装这一步，VM 里各项的状态文件还在，逐项发 `start` 读到 `done`，不会重装。

agent 从没有 `WorkSoftwareInstalled` 的版本升上来时，已有的组第一次调和会多出这一步：交付过的按上面直接算完成；还在开通中的组没有安装项（旧版本收不下带安装项的声明），也直接算完成。

---

## 8. 模板构建配方与制品清单

### 8.1 制品

| 制品 | 来源 | 校验 |
|---|---|---|
| Alpine 云镜像 | `generic_alpine-3.24.1-x86_64-bios-tiny-r0.qcow2`，Alpine 官方下载站的 `v3.24/releases/cloud/` 目录 | sha512 `c245c259397defd353095ee4416a1e4cffdb68aa57e5c8bb1bf06f019322c4f72eca9b1c6372e1ee1432bd4fa83669863e28f13817915387b743ea3782e3327e` |
| sing-box | `sing-box-1.14.8-linux-amd64-musl.tar.gz`，官方发布页 `v1.14.8` | sha256 `b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee` |
| Ubuntu 云镜像 | `cloud-images.ubuntu.com/releases/noble/release-<日期>/ubuntu-24.04-server-cloudimg-amd64.img`，固定到一个具体的发布目录（写本文时最新的是 `release-20261017`） | 同目录 `SHA256SUMS` 里的值。控制面在声明模板时取一次并写进 `Template` 的 `spec`，之后不再变 |
| Alpine 软件包 | 镜像自带的 3.24 软件源：`qemu-guest-agent`、`nftables`、`chrony`、`logrotate`、`ca-certificates` | 包管理器自己校验；装完把包名和版本记进状态 |
| Ubuntu 软件包 | `qemu-guest-agent` | 同上 |
| `claudam-gw` 和各配置文件 | 嵌在 agent 程序里，随配方版本走 | 随 agent 的发布签名 |

镜像和 sing-box 的地址、校验值都写在 `Template` 的 `spec` 里，由控制面定；上表是当前的取值。

### 8.2 号段与临时地址

| 项 | 规则 |
|---|---|
| 模板 VMID | 机器号 × 10000 + 9000 到 9099，控制面按版本顺序分配，写进 `spec`；用过的不复用 |
| 临时地址 | `gwout` 上的 10.200.机器号.2 到 .9 留给建模板用，控制面分配，写进 `spec`。模板一次只建一个，所以不会同时用 |

### 8.3 配置光盘

agent 在本机生成一张卷标为 `cidata` 的 ISO（带 Rock Ridge 和 Joliet 扩展），上传到 `local`。不用 go-proxmox 自带的那个功能，因为它会给 VM 打一个自己的标签并自行管理 ISO 的生命周期。

生成首选纯 Go 的库，不调用宿主机上的命令。具体用哪个库，在 M4 开头做一次技术验证后定：候选是 `go-diskfs`（它已经是 go-proxmox 的间接依赖），在网关实验环境里确认 Alpine 的初始化程序和 Ubuntu 的 cloud-init 都认它生成的盘。不行再评估别的做法，并更新本节。

| 光盘内容 | 网关模板 | 工作模板 |
|---|---|---|
| `meta-data` | `instance-id`、`local-hostname` | 同左 |
| `user-data` | 一段 `#!/bin/sh` 脚本（Alpine 的初始化程序会执行它，沙箱实测）：给第一块网卡配临时地址和默认路由，写 `resolv.conf`，装并启动 Guest Agent | `#cloud-config`：装并启动 `qemu-guest-agent` |
| `network-config` | 不用 | 版本 1 格式的静态地址、网关、DNS |
| `claudam/` 目录 | `claudam-gw`、服务脚本、sysctl 文件、模块列表、初始规则、日志轮转配置 | 不用 |

接入点模板的光盘同网关模板：`user-data` 是同一段脚本；`claudam/` 目录里是 `claudam-ap`、对时的三个文件（同网关）、自己的初始规则、日志轮转和 syslog 的配置（第 14.9 节）。

### 8.4 网关模板的步骤

| # | 在哪做 | 做什么 |
|---|---|---|
| 1 | 接口 | 下载镜像，带校验（第 4.4 节） |
| 2 | agent、接口 | 生成并上传配置光盘 |
| 3 | 接口 | 建临时 VM，从镜像导入磁盘，扩到 2 GiB，挂光盘，接 `gwout`，开机 |
| 4 | 光盘脚本 | 配临时地址，装 Guest Agent |
| 5 | Guest Agent | 确认根分区已经扩到 2 GiB，没有就手动扩 |
| 6 | Guest Agent | 装软件包；下载 sing-box 的压缩包，核对 sha256，解出程序放到 `/usr/local/bin` |
| 7 | Guest Agent | 把光盘 `claudam/` 目录里的文件拷到第 6.1 节的位置（`/etc/periodic/15min` 先建好）；设置开机启动：Guest Agent、nftables、chronyd、定时任务；sing-box 不加 |
| 8 | Guest Agent | 自检：`sing-box version` 是 1.14.8；`nft -c -f` 能通过初始规则；`claudam-gw status` 能输出；需要的内核模块能加载 |
| 9 | Guest Agent | 清理：卸掉 sshd、DHCP 客户端、镜像自带的初始化程序及其状态；把网卡配置改回只有回环；清日志、包缓存、机器标识 |
| 10 | 接口 | 关机，卸光盘，删 ISO，删 `net0`，转成模板，删镜像文件 |
| 11 | agent | 把制品清单写进状态：镜像校验值、sing-box 版本与校验值、软件包版本列表、配方版本、`claudam-gw` 版本 |

### 8.5 工作模板的步骤

| # | 在哪做 | 做什么 |
|---|---|---|
| 1 | 接口 | 下载镜像，文件名以 `.qcow2` 结尾（内容本来就是 qcow2），带校验 |
| 2 | agent、接口 | 生成并上传配置光盘 |
| 3 | 接口 | 建临时 VM，从镜像导入磁盘，不扩盘，挂光盘，接 `gwout`，开机 |
| 4 | 镜像里的 cloud-init | 配临时地址，装 Guest Agent |
| 5 | Guest Agent | 等 cloud-init 做完；确认 Guest Agent 已设为开机启动 |
| 6 | Guest Agent | 清理：`cloud-init clean --logs --seed`；删 SSH 主机密钥；清空机器标识；删 cloud-init 生成的网络配置；清包缓存；整理磁盘空闲块 |
| 7 | 接口 | 关机，卸光盘，删 ISO，挂上 PVE 的 cloud-init 盘，删 `net0`，转成模板，删镜像文件 |
| 8 | agent | 把制品清单写进状态 |

### 8.6 失败

任何一步连续失败超过预算，模板进入 `Failed`。`Retry` 之后先删掉半成品（临时 VM、ISO、镜像文件，每样都凭归属标记或文件名认），再从 `Pending` 从头建。不做断点续建。

几种失败不靠重试改变，直接进 `Failed`、不耗预算（01 第 6.4 节）：镜像校验不符（下载任务以 `checksum mismatch` 结束，原因 `ChecksumMismatch`）；sing-box 校验不符（安装命令以退出码 42 结束，原因 `ArtifactChecksumMismatch`）。安装命令以退出码 43 结束是自检不过，原因 `SelfTestFailed`，按普通失败计预算；其余非零退出码是 `InstallFailed`。

agent 重启后看到一台属于本模板、还没转成模板的临时 VM，而本进程没建过它（中途崩溃留下的），同样当半成品处理：停掉并删掉它和 ISO，保留已下载的镜像，从建临时 VM 重来。已经转成模板、只差删 ISO 或镜像文件的，接着删，不重建。

制品清单：配方里的「列软件包」命令输出 `名字-版本` 各一行；网关模板另输出 `#sing-box <版本>` 和 `#claudam-gw <版本>` 两行，接入点模板另输出 `#claudam-ap <版本>` 一行。agent 只记配方列出的那几个包，清单在安装做完时存进本地库，到 `Ready` 时写进 `status`。

---

## 9. 防火墙事务的实现

对应 01 第 5.3 节。这里写到文件和命令。

### 9.1 规则集

事务写入的规则集是「底线规则加 `spec.firewall` 里的附加规则」，写完后宿主机上的规则必须和它完全相等；多出来的规则会被删掉（它们在快照里，回退时会回来）。

| 位置 | 内容 | 来源 |
|---|---|---|
| 数据中心选项 | `enable=1`、`policy_in=DROP`、`policy_out=ACCEPT` | 底线 |
| 数据中心别名 | `local_network` = 宿主机公网地址加 `/32` | 底线 |
| 宿主机规则 1 | 入，`ACCEPT`，`iface=vmbr0`，TCP，目的端口 9443，备注 `claudam:base agent` | 底线 |
| 宿主机规则 2 | 入，`ACCEPT`，`iface=vmbr0`，TCP，目的端口 8006，备注 `claudam:base web` | 底线 |
| 宿主机规则 3 | 入，`ACCEPT`，`iface=vmbr0`，TCP，目的端口 22，备注 `claudam:base ssh` | 底线（`ssh.exposure` 为 `Open` 时） |
| 之后的规则 | `spec` 里的附加规则，备注前缀 `claudam:extra`。本机现有两条：`vmbr0` 上的 ping；第二块网卡 `enp3s0f1` 上的 DHCP 应答（UDP 源端口 67、目的端口 68） | `spec` |

别名为什么设成 `/32`：不设的话，PVE 取节点地址所在的路由网段（这里是 /26）当作本地网络，放进管理地址集合，而管理地址集合里的来源会被自动放行 8006、22、控制台和迁移端口（已核）。那样同一个 /26 里服务商的其他客户就能绕过我们的规则。

附加规则里不允许出现针对 9443、8006、22 的丢弃或拒绝，也不允许把这三条底线规则的来源收窄（你的管理 IP 不固定）。违反的 `HostConfig` 直接拒收。

规则摘要：选项、别名、按位置排序的规则（类型、动作、网卡、协议、源、目的、端口、ICMP 类型、是否启用），规范化后取 SHA-256。具体口径：

| 部分 | 取哪些 | 规范化 |
|---|---|---|
| 选项 | 只取 `enable`、`policy_in`、`policy_out` 三项；读不到的项按空串 | 值转成字符串（`enable` 为 `0` 或 `1`） |
| 别名 | 只取 `local_network` | 小写名字对应 `cidr`；读回的地址不带前缀长度时补上 `/32`（IPv6 补 `/128`）：PVE 读配置时会去掉满长度前缀（已核，07 第 2.9 节）。声明里固定是 `/32`，所以摘要和原来的算法一致 |
| 规则 | 宿主机 `host.fw` 的全部规则，按位置 | 每条取 `type`、`action`、`iface`、`proto`、`source`、`dest`、`sport`、`dport`、`icmp-type`、`enable`；缺省的字段按空串；`enable` 缺省按 `1`；备注不参与 |

三部分组成一个对象 `{"aliases":…,"options":…,"rules":[…]}`，按第 02 第 1.2 节的规范化 JSON 取 SHA-256，写成 `sha256:<十六进制>`。控制面（`FirewallApply` 的前置条件）和 agent 用同一份代码算（`internal/resources`），固定输入对固定输出的测试数据随代码提交。巡检时数据中心里其他选项、其他别名的变化不算漂移。

### 9.2 事务目录

`/var/lib/claudam-agent/fw-tx/<事务号>/`：

| 文件 | 内容 |
|---|---|
| `manifest.json` | 事务号、发起它的动作号、是否首次启用、目标规则摘要、随机数、超时秒数、定时器单元名 |
| `cluster.fw.before` 或 `cluster.fw.absent` | `/etc/pve/firewall/cluster.fw` 的原样副本；原来不存在就放一个空的 `.absent` 标记 |
| `host.fw.before` 或 `host.fw.absent` | `/etc/pve/nodes/<节点>/host.fw`，同上 |
| `host.fw.path` | 一行：`host.fw` 的绝对路径。回退脚本从这里取路径，不自己推断节点名 |
| `result` | 事务结束时写：`Confirmed`，或 `Reverted` 加原因（`timer`、`boot`、`agent`）和时间。这个文件存在就表示事务已经了结 |

`fw-tx/pending` 是指向未决事务目录的符号链接。`fw-tx/.lock` 是回退脚本和 agent 确认共用的文件锁。保留最近 10 个事务目录供排查。

### 9.3 步骤

| 01 的步骤 | agent 具体做什么 |
|---|---|
| 0（控制面） | 防火墙状态为 `Disabled` 时，agent 一直在公网地址的探测端口（`agent.yaml` 的 `canaryPort`）上监听，来了连接就回一行固定的字符串再断开。控制面先连一次，记下通不通 |
| 1 保存现状 | 收到 `FirewallApply`；核对动作里的规则摘要等于当前 `spec` 算出来的；建事务目录；复制两个文件（或写 `.absent`）；写 `manifest.json`；同步落盘 |
| 2 挂回退 | 建 `pending` 链接；`systemd-run --unit=claudam-fw-rollback-<事务号> --on-active=300 /usr/local/lib/claudam-agent/fw-rollback.sh <事务号> timer`；用 `systemctl is-active` 确认定时器在跑；确认不了就删掉 `pending` 并让动作失败，什么都没改。状态 `Armed` |
| 3 写规则 | 经本机接口：别名（`/cluster/firewall/aliases`）→ 宿主机规则（`/nodes/{节点}/firewall/rules`）→ 数据中心选项（`PUT /cluster/firewall/options`），`enable=1` 放在最后。改规则时的顺序是先加缺的、再删多的，三条底线规则从不删。比较第 i 位的规则时连备注一起比（备注不进摘要，但要写成本家族的前缀，第 15.4.5 节）：备注不同的也在第 i 位加一条新的，旧的被挤到下面、最后作为多出来的删掉，所以任何时候按内容算底线规则都在。新建的规则 PVE 总放在第 0 位（不认 `pos`，已核，07 第 2.9 节）；要放在第 i 位（i > 0）时，建好后 `PUT /nodes/{节点}/firewall/rules/0` 带 `moveto=i+1`。读回，摘要必须等于目标 |
| 4 等生效 | 最长 30 秒：`pve-firewall status` 报告已启用且在运行，**并且不报告未应用的改动**（输出里没有 `(pending changes)`，07 第 2.1 节）；`iptables -S` 里宿主机入站链有 9443 和 8006 的放行（已核，07 第 2.9 节：`-A PVEFW-HOST-IN -i vmbr0 -p tcp -m tcp --dport 9443 -j RETURN`，放行在这条链里写成 `RETURN`；agent 只认链名和 `--dport` 的值）。状态 `PendingConfirm`，在状态里公布事务号、随机数、是否首次启用。为什么要看未应用的改动：守护进程每 10 秒才把配置编译进内核一次；改规则（不是首次启用）时旧规则本来就满足另外两条，只看那两条会在新规则进内核之前就进 `PendingConfirm`，控制面的外部核对核到的是旧规则，确认之后新规则才生效 |
| 3、4 的时限 | 两步合计超过 60 秒没做完，agent 不等定时器，自己立刻执行回退脚本（原因 `agent`）。具体：第 3 步每发一个写请求之前先查两件事，合计还没到 60 秒、事务还没了结（`pending` 指向它、没有 `result` 文件），任一不满足就不再写，按失败回退；第 4 步看到已生效时合计已超过 60 秒，仍按超时回退。第 4 步过了之后、进 `PendingConfirm` 之前，拿文件锁再核对一次事务没了结；已了结（定时器先到点了）就照 `result` 记结果，不进 `PendingConfirm`。这样定时器到点回退之后，agent 不会再往 PVE 写这次事务的规则，状态也不会停在一个已经回退的事务上 |
| 5、6（控制面） | 见 01 |
| 7 接受确认 | 拿文件锁，然后逐项核对：`pending` 指向这个事务；没有 `result` 文件；定时器单元仍在跑；动作里的事务号和随机数对得上；`GET /cluster/firewall/options` 的 `enable` 为 1；现在读回的规则摘要等于目标；内核里仍有规则。全过：写 `result` 为 `Confirmed`（这是提交点）→ 删 `pending` → 停掉定时器并确认已停 → 把目标摘要记为基线 → 关掉探测端口。状态 `Confirmed`。先写 `result` 再停定时器：两者之间崩溃时定时器还在，到点后脚本看到 `result` 直接退出；反过来的顺序会留下「规则已改、定时器已停、事务未了结」的空档。任一项不过：动作 `Rejected` 并写明是哪一项，不动定时器 |

### 9.4 回退脚本

`fw-rollback.sh <事务号> <原因>`，或 `fw-rollback.sh --pending <原因>`（自己从 `pending` 链接找事务）：

1. 拿文件锁。
2. 事务目录里已有 `result`：直接退出（已经确认过，或已经回退过）。
3. 对两个文件分别处理：有 `.before` 就写回（先写到同目录的临时文件再改名）；有 `.absent` 就把现有的删掉。
4. 写 `result` 为 `Reverted` 加原因；删 `pending` 链接。
5. 不重启 pve-firewall：它没有「重读」命令，守护进程每 10 秒自己重读一次；重启和 `stop` 反而会先清掉全部规则（07 第 2.1 节）。pve-firewall 在跑时，脚本最多等 20 秒，直到 `pve-firewall status` 不再报告未应用的改动；没在跑（开机守卫的场景）就直接退出。

脚本只用到 `cp`、`mv`、`rm`、`flock`、`systemctl` 和 PVE 自带的命令，不依赖 agent。文件锁保证了定时器到点和确认同时发生时只有一个生效：谁先拿到锁谁算数，后到的看到 `result` 就退出。

第一次启用失败时，快照里防火墙是关的，所以回退的结果是关闭；改规则失败时，快照是上一份已确认的规则，所以回退的结果是旧规则继续生效。

### 9.5 兜底

| 情况 | 谁处理 |
|---|---|
| 事务未决时宿主机重启 | `claudam-fw-guard.service` 开机时看到 `pending`，在 pve-firewall 启动之前执行回退 |
| 事务未决时 agent 崩溃或被杀 | 定时器是独立单元，照常到点回退 |
| agent 启动时发现 `pending` 存在而定时器不在跑 | 立即执行回退脚本 |
| agent 启动时发现 `pending` 存在且定时器在跑 | 恢复到 `PendingConfirm`，继续等确认 |
| 回退之后 | agent 读到 `result`，状态回到事务之前的（`Disabled`、`Confirmed` 或 `Drifted`），`lastTransaction.result` 记 `Reverted` 和原因；不自己重试 |
| 本地库被重建，没有基线 | 防火墙开着且生效的规则等于声明：直接记为基线，状态 `Confirmed`；开着但不等：`Drifted`；关着：`Disabled`。这一判断要有声明：agent 启动时库里还没有 `HostConfig`（新库要等重新播种）的，等 `HostConfig` 收到后第一次处理它时再做，每个进程做一次 |

### 9.6 巡检

每分钟：先收尾已经结束的事务（定时器回退后 `result` 已写好，agent 照第 9.5 节「回退之后」一行把状态改回去并记 `HOST_FIREWALL_REVERTED`；不靠 agent 重启或控制面来触发）。然后读数据中心选项、别名、宿主机规则，算摘要。`Confirmed` 状态下，防火墙被关而摘要等于基线：重新启用。摘要不等于基线：状态 `Drifted`，只报告。`Drifted` 状态下摘要又等于基线（有人在网页里改回去了）：回到 `Confirmed`，不动任何规则。`spec` 的规则摘要不等于基线：`pendingChange` 为真，继续执行基线。巡检不碰进行中的事务。

---

## 10. 接入的实现

### 10.1 经 SSH 的步骤

接入器的每一步都先查再做，中途失败后整个流程可以从头重跑。接入的进度只在 claudam-control 的内存里；claudam-control 在接入途中退出或重启的，下次启动时把仍是 `Enrolling` 的宿主机改成 `EnrollFailed`（01 第 5.1 节），重跑即可。远程命令都是固定的字符串，不拼接外来数据；root 密码只用于 SSH 认证，不出现在任何命令行和日志里。

| # | 做什么 | 幂等观察 |
|---|---|---|
| 1 | 连 22，读主机密钥指纹；连 8006，读证书指纹。两个都与你提交的比对，有一个对不上就不继续 | — |
| 2 | 用 root 密码登录一次，把控制面的 SSH 公钥追加到 `/etc/pve/priv/authorized_keys`（root 的授权密钥文件是指向它的链接，体检已确认）。重新接入时没有这一步：宿主机已经不收密码，新的公钥由你事先手动加进去（《09-operations.md》第 3.3 节） | 公钥已在文件里 |
| 3 | 用密钥新开一条连接，执行一条空命令，确认可用。之后不再用密码 | — |
| 4 | 上传 agent 程序和签名到 `/opt/claudam-agent/releases/<版本>/`，在远端算 sha256 核对；建 `current` 和 `last-confirmed` 两个链接 | 文件存在且校验值相同 |
| 5 | 装两个回退脚本和各 systemd 单元；`systemctl daemon-reload`；启用 `claudam-fw-guard.service` | 文件内容相同 |
| 6 | 写 `agent.yaml`、`controller.json`、`control-ca.crt`、`release.pub` | 内容相同 |
| 7 | 执行 `claudam-agent init`（第 10.2 节），读回证书请求 | 已有私钥就复用 |
| 8 | 控制面签发证书（只取请求里的公钥），写到 `tls/agent.crt` | — |
| 9 | 执行 `claudam-agent probe --record <临时目录>`（第 10.3 节），读回报告。有不过的必过项：停在 `EnrollFailed`，报告原样交给你。配置了录制目录时，再把临时目录用 `tar` 经 SSH 取回，控制面一侧再脱敏一遍，存到 `<录制目录>/<节点名>/<时间>/`，删掉远端临时目录；取回失败只记日志，不影响接入 | — |
| 10 | `systemctl enable --now claudam-agent`；控制面连 9443，核对证书的公钥指纹，读 `/v1/info` | 服务已在跑 |

### 10.2 `claudam-agent init`

输出一份 JSON。可重复执行，已有的东西不重新生成。

| 做什么 | 说明 |
|---|---|
| 生成 TLS 私钥（没有才生成），输出证书请求 | 私钥不离开宿主机 |
| 生成数据密钥（没有才生成） | |
| 建本地库（没有才建），生成库标识 | |
| 建 PVE 用户、角色、令牌（第 3.1 节） | |
| 建各数据目录并设权限 | |

### 10.3 `claudam-agent probe`

只读。输出一份 JSON 报告，每项有结果（通过、不过、警告）和读到的原始值。必过项不过就不能继续接入；警告项只提示。

| 类别 | 检查 | 级别 |
|---|---|---|
| 身份 | 以 root 运行；节点名、公网地址、对外网桥与 `agent.yaml` 一致；单节点，不在集群里 | 必过 |
| 版本 | PVE 版本在测试过的范围内（9.3.x）；内核、qemu-server、pve-firewall、网络组件的版本 | 版本超出范围是警告 |
| 令牌 | 用令牌读 `GET /access/permissions`，第 3.2 节的权限齐全 | 必过 |
| SSH | `sshd -T` 的当前值；主配置在开头引用了 `sshd_config.d` 目录；有没有会抢先生效的其他片段；root 的授权密钥文件是那个链接 | 必过 |
| 网络 | `vmbr0` 的地址和默认路由；`/etc/network/interfaces.new` 不存在；SDN 没有未应用的改动；装了 ifupdown2 | 必过 |
| 防火墙 | 当前是否启用；后端是 iptables（没开 nftables 后端）；pve-firewall 服务在跑；现有的规则和别名 | 后端不是 iptables：不过 |
| 存储 | 存储清单；`local` 的路径、内容类型、剩余空间 | 必过 |
| 磁盘 | 所有磁盘的设备名、`/dev/disk/by-id/` 下的名字、容量、分区、文件系统痕迹；哪块是系统盘；能否隔着 RAID 卡读到健康数据 | 读不到健康数据是警告 |
| CPU、内存 | 线程数、超线程开关的当前值和是否可写、物理内存、`/dev/kvm` 存在 | 必过 |
| 服务 | rpcbind、KSM 调节服务的状态；时间同步的状态 | 警告 |
| 现有对象 | 平台 VMID 号段里有没有 VM；有没有同名的资源池、区域、VNet | 有：警告并列出 |
| 软件源 | 企业源是否启用；免订阅源是否在 | 警告 |
| 对外端口 | 当前在公网地址上监听的端口 | 仅记录 |
| root 账号 | root@pam 有没有二次验证（读 `/etc/pve/priv/tfa.cfg`，判断同第 4.7 节，07 第 2.18 节） | 警告 |
| 出网 | 宿主机能否连到 Alpine 下载站、Ubuntu 云镜像站、sing-box 发布页 | 警告 |

`--record <目录>` 让预检把读过的每个 PVE 接口的响应存成一个文件（路径、状态码、响应体）。写盘之前脱敏：键名像票据、令牌、密码、私钥、密钥的值换成 `<redacted>`，不是 JSON 的响应体不存。负责人把取回的文件挑选后放进 `testdata/pve-9.3.1/`，一致性用例拿它比对模拟的 PVE 的响应形状。

报告里的磁盘 `by-id` 名字和容量，就是控制面写进 `HostConfig` 数据盘声明的值。

预检还有一个带显式开关的「试写」模式，用于第 13 节里标了「预检试写」的项：在模板号段里建一台最小的 VM 和一张临时 VNet，试完删掉，顺便把接口的真实响应录下来给模拟的 PVE 做校准。它不是只读的，只在你明确要求时才跑。

试写的做法（`claudam-agent probe --trial [--record <目录>]`）：

| 步骤 | 做什么 | 对应第 13 节 |
|---|---|---|
| 1 | 先清理上一次没跑完的试写：回滚它留下的 SDN 事务，删掉名为 `claudam-probe-trial` 的 VM 和区域 `cltrial` 下的一切 | — |
| 2 | 经第 4.2 节的 SDN 事务（同样的前后检查）建区域 `cltrial` 和 VNet `clTrialA`（故意带大写）；不行就记下原因，改用 `cltriala` | 9、10 |
| 3 | 在模板号段里从高往低取一个空号，建一台最小的 VM：64 MiB、1 核、`allow-ksm=0`、网卡接在这张 VNet 上并开网卡防火墙；再打开这台 VM 的防火墙，生成 `<vmid>.fw` | 2 |
| 4 | 销毁这台 VM（带 `purge`），看 `/etc/pve/firewall/<vmid>.fw` 还在不在 | 8 |
| 5 | 经 SDN 事务删掉 VNet 和区域；报告里列出没删干净的东西 | — |

试写由控制面启动（《03》第 4.3 节 `probe-trial`），负责人不在宿主机上敲命令：控制面用自己的密钥经 SSH 登录，运行 `claudam-agent probe --trial`（配置了录制目录时带 `--record`），取回报告记进事件，取回录制后删掉宿主机上的临时目录。和接入、重装共用同一把按宿主机的锁，三者不同时进行。agent 服务照常运行：试写的 SDN 事务和 agent 的都经 PVE 的 SDN 锁，拿不到锁的一方按 `Blocked` 处理，不会互相覆盖；试写的 VM 在模板号段里，存在的几分钟里 agent 可能把它报成孤儿，只报不动。

试写有自己的本地库 `/var/lib/claudam-agent/probe-trial.db`（SDN 锁令牌、意图记录），和 agent 的库分开；中途被打断，再跑一次试写就会先把上次的清掉。`import-from` 要有一个镜像卷才能试，放到第一次建模板时验证。

### 10.4 重装 agent

9443 的升级通道用不了时，接入器经 SSH：停服务 → 上传要装的版本并核对 → 把 `current` 和 `last-confirmed` 都指过去 → 删掉 `trial.json` → 启动 → 连 9443 核对。`/etc/claudam-agent/` 和 `/var/lib/claudam-agent/` 原样保留。要装的版本默认是 agent 现在的版本（控制面最后一次从 `/v1/info` 读到的，须在程序库里）；带「装控制面带的版本」选项（`bundledVersion`）时是控制面自己带的那一版。两种都不走第 11 节的试用期，所以换版本应走升级，重装只在 agent 起不来时用。带「重签证书」选项时，多做第 10.1 节的第 7、8 步（证书过期后 9443 连不上时用）。带「重置本地库」选项时，把 `agent.db` 改名留底，agent 启动后会生成新的库标识，控制面随之重新播种。改名之前接入、布局还没迁的宿主机上按旧布局的路径和单元做，「重签证书」在那里拒绝（第 15.1 节）。

---

## 11. agent 升级的实现

对应 01 第 5.7 节。

| 阶段 | 具体做什么 |
|---|---|
| 上传 | 控制面 `PUT /v1/artifacts/{sha256}`；agent 边收边算，校验值不符就丢弃 |
| `Staged` | 收到 `AgentRelease`（版本、sha256、签名）；指纹不在 `failed.json` 里（`force` 为真时不查）；用 `release.pub` 验签；`releases/<版本>/claudam-agent` 已经存在而 sha256 不同时拒收（原因 `VersionReused`，`force` 也不放过）：版本目录是回滚的目标，`last-confirmed` 和试用中的版本都按版本号找程序，同一个版本号换了程序，回滚会回到没确认过的程序，重启后还会把它当成已确认的；sha256 相同时照常（同一个程序再发一次）；拷到 `releases/<版本>/` |
| `Draining` | 停止从队列里取会改动 PVE 的步骤；等手上的任务结束，最多 5 分钟 |
| 进入 `Trial` | 写 `trial.json`：新版本、sha256、上一个确认的版本、当前的开机标识、超时 600 秒；`systemd-run --unit=claudam-agent-trial --on-active=600` 指向回滚单元，确认在跑；原子地把 `current` 换成新版本；让 systemd 重启自己 |
| 新版本启动 | 看到 `trial.json` 写的是自己，进入试用模式：打开本地库并做迁移；调一次本机 PVE 接口；9443 开始监听；向 systemd 报就绪。任一项失败：主动启动回滚单元后退出 |
| 试用期内 | 只观察、只回报，不做新的改动 |
| 确认 | 控制面从外面连上，`POST /v1/agent/release/confirm` 带版本号和文件指纹。agent 停掉试用期定时器并确认已停；把 `last-confirmed` 指向新版本；删 `trial.json`；恢复改动；清理更早的版本目录，只留当前和上一个 |
| 回滚（`agent-rollback.sh`） | `current` 已经等于 `last-confirmed`：只记日志后退出。否则：把 `current` 指回 `last-confirmed`；把失败的版本和指纹追加到 `failed.json`；删 `trial.json`；停掉试用期定时器；`systemctl reset-failed claudam-agent` 后重启 |

回滚的四个入口：试用期定时器到点；`claudam-agent.service` 每次崩溃（被杀、看门狗超时、启动失败）都经 `OnFailure=` 触发回滚脚本，所以试用期内新版本崩溃一次就回滚（07 第 2.8 节，08 第 6.9 条；试用期外脚本发现当前版本已确认，什么都不做）；`ExecStartPre` 发现试用期内宿主机重启过；新版本启动时自检失败主动触发。

两个文件的格式要让回滚脚本不用 JSON 解析器也能读：

| 文件 | 格式 |
|---|---|
| `trial.json` | 一个 JSON 对象，每行一个键，值都是字符串：`version`、`sha256`、`previous`、`bootId`、`timeoutSeconds`、`startedAt` |
| `failed.json` | 每行一个 JSON 对象：`{"version":…,"sha256":…,"at":…}`，只追加 |
| `releases/<版本>/` | `claudam-agent`、`claudam-agent.sig`；`current`、`last-confirmed` 是指向版本目录的绝对路径链接 |

本地库的表结构变化遵守「先加后删、跨两个版本」：某个版本只能加表、加列；删除和改名要等到上一个版本不再可能被回滚到之后。这样回滚后的旧版本仍能读库。新加的列要可空或带缺省值，旧版本不写它也能插入。旧版本打开一个比自己新的库（迁移编号大于自己认识的）时不报错、不做迁移，照常使用；`meta` 里的表结构版本保留较大的那个。

---

## 12. 宿主机设置各段的实现要点

### 12.1 SSH

文件 `/etc/ssh/sshd_config.d/00-claudam-hardening.conf`。文件名用 `00-` 前缀，是因为 sshd 对同一个选项取先读到的值，片段目录按文件名顺序读。

```
# managed by claudam-agent
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
PubkeyAuthentication yes
MaxAuthTries 3
LoginGraceTime 30
```

| 步骤 | 说明 |
|---|---|
| 声明允许密码登录 | `ssh.passwordAuthentication` 为 `true`（负责人在 R3 前定的过渡做法，02 第 2.1 节）：这一段什么都不写，不检查前提，不重新加载 `sshd`，不做漂移巡检；条件为假，原因 `PasswordAuthAllowed`。之前写下的加固片段不存在（字段不能由 `false` 改回 `true`），所以没有要撤的东西。改成 `false` 后按下面各步正常加固 |
| 前提 | ①root 的授权密钥文件（`/root/.ssh/authorized_keys`，指向 `/etc/pve/priv/authorized_keys`）里至少有一行能解析的公钥。agent 不知道哪一把是控制面的，所以只查「有」；是不是控制面那把、能不能登，由下面的外部确认负责。没有就不动，条件为假，原因 `NoAuthorizedKey`：绝不在没有可用密钥的情况下关掉密码登录 ②`/etc/ssh/sshd_config` 里有包含 `sshd_config.d/*.conf` 的 `Include` 行；没有就不动，原因 `DropInNotIncluded`（agent 不改主配置文件） |
| 写入 | 写到临时文件再改名到位 → `sshd -t` 检查整体配置（`sshd -t` 只读文件，不影响正在跑的 sshd）；不通过就恢复原来的片段（原来没有就删掉），不重新加载，原因 `SyntaxCheckFailed` → 通过才 `systemctl reload ssh` |
| 本机确认 | `sshd -T` 的生效值符合（`permitrootlogin` 显示为 `prohibit-password` 或旧写法 `without-password` 都算）；再从回环地址连一次 22，不带任何凭据，读服务器给出的「可继续使用的认证方式」，必须只有公钥一种，否则原因 `PasswordStillAccepted`。这一步不需要任何私钥，也不发送任何密码 |
| 失败 | `sshd -t` 不通过：见「写入」一行，恢复原片段、不重新加载。生效值或回环探测不符（多半是别的片段或主配置里更早的设置盖住了它）：保留片段（部分加固好过没有），条件为假并报告，生效值不符的原因记 `DropInNotIncluded` |
| 外部确认 | 密钥能不能登由控制面从外面验证：接入第 3 步、每次防火墙事务第 5 步 |

### 12.2 内核

| 项 | 做法 | 观察 |
|---|---|---|
| 超线程 | `kernel.smt` 为 `On` 时：写 `on`，停用并删除 `claudam-smt-off.service`。为 `Off` 时：立即往 `/sys/devices/system/cpu/smt/control` 写 `off`（写不进去：原因 `SMTControlUnavailable`）；装并启用 `claudam-smt-off.service`，每次开机在 VM 启动之前再写一次。不改内核启动参数：没有带外管理，引导出错没有补救 | 该文件的值是 `off`（或 `notsupported`、`forceoff`，都算满足） |
| IPv6 默认值 | `/etc/sysctl.d/90-claudam.conf` 写 `net.ipv6.conf.default.disable_ipv6 = 1`，并立即生效。只动 `default`，不动已有接口 | `sysctl` 读回 |
| KSM | 停止并禁用 KSM 调节服务；`/sys/kernel/mm/ksm/run` 为 0。每台 VM 另有 `allow-ksm=0` | 读回 |

往超线程开关写 `off` 在这台机器上是否可用待核。

### 12.3 服务

`systemctl disable --now rpcbind.socket rpcbind.service`。观察：两者都不在跑、都没启用，111 端口没人监听。本机不用 NFS 存储，停掉没有副作用。

### 12.4 `local` 存储

`PUT /storage/local`，`content=images,iso,vztmpl,backup,import`。需要 `import` 是因为云镜像以导入类型保存，需要 `images` 是因为一部分组的磁盘放在 `local`。

### 12.5 数据盘

| 步骤 | 说明 |
|---|---|
| 找盘 | 声明里写的是 `/dev/disk/by-id/` 下的名字和容量（字节）。两块盘在 RAID 卡后面各自呈现为一块虚拟盘，这个名字是虚拟盘的标识，在重启之间稳定；设备名 `/dev/sdb` 不稳定，不能用。固态盘本身的序列号只能隔着 RAID 卡用 `smartctl` 读，用于健康巡检，不用于认盘 |
| 身份核对 | 名字能解析到一个整盘设备；容量与声明相差不超过 1%；它不是根文件系统所在的盘，也不是任何 LVM 物理卷 |
| 空白核对 | 没有子分区；没有分区表；没有文件系统签名（`wipefs -n` 无输出）；PVE 的磁盘清单（`GET /nodes/{节点}/disks/list`）里它的「已用」一栏为空。任一项不满足就不动 |
| 创建 | 调用之前再解析一次名字到设备路径；`POST /nodes/{节点}/disks/directory`：`device`、`name=data2`、`filesystem=ext4`、`add_storage=1`（已核）。PVE 负责分区、格式化、挂到 `/mnt/pve/data2`、登记为存储 |
| 收尾 | `PUT /storage/data2`，`content=images` |
| 之后的观察 | 存储存在且已激活；挂载点底下的设备属于声明的那块盘。存储已存在而底下不是那块盘：条件为假，只报告 |

格式化后的实际容量以读到的为准（之前按约 440 GiB 估算）。

---

## 13. 仍需在真机上验证的项

「阶段」一栏：预检指 `claudam-agent probe` 的只读检查；预检试写指它的试写模式；其余是做到对应功能时验证。本文里标了「待核」的地方都汇总在这里。

| # | 待验证的事 | 阶段 |
|---|---|---|
| 1 | 第 3.2 节里标了待核的权限确实够用、没有多余的缺口；`Sys.AccessNetwork` 能写进角色（R1 已核：角色建成、读权限一项不缺；R2 到 R12 用到的写操作没有一次因权限被拒，控制面事件库自 2026-12-09 起没有 PVE 权限错误，07 第 2.5、2.6 节） | 预检 |
| 2 | `allow-ksm` 和磁盘 `import-from` 用令牌能设置（R2：`allow-ksm` 已核；R5：`import-from` 已核，07 第 2.10 节） | 预检试写；模板 |
| 3 | sshd 的片段目录被主配置在开头引用，`00-` 片段能生效（R1：主配置第一条有效指令就是引用片段目录；R6 已核：关密码登录后 `SSHHardened` 为真，它按 `sshd -T` 的生效值判断；注入「允许 SSH 密码」后被改回，07 第 2.5、2.11 节） | 预检 |
| 4 | 往超线程开关写 `off` 可用（R3 已核：可用；PVE 节点状态的线程数按进程缓存、仍报 40，线程数改读本机，07 第 2.7 节） | 预检（看是否可写）；`KernelConfigured` |
| 5 | 隔着 RAID 卡能读到两块固态盘的磨损数据；虚拟盘在 `by-id` 下有稳定的名字（R1 已核：直接读虚拟盘读不到，经 `megaraid,0`、`megaraid,1` 读到两块物理盘，agent 已改用这种读法，宿主机事实里 `physicalDisks` 两块都是 `ok`、磨损 0；R10 重启后两块虚拟盘的 `wwn-0x…` 名字不变，数据盘按它挂上、`DataDiskReady` 为真，07 第 2.5 节） | 预检 |
| 6 | 第二块盘格式化后的实际容量（R3 已核：470883037184 字节，07 第 2.7 节） | `DataDiskReady` |
| 7 | 防火墙事务在真机上按预期工作：生效时间、内核里规则的具体字样、回退脚本写回后多久失效、开机守卫的顺序（R4 已核：生效时间、内核字样；定时器回退确实生效但没有掐准失效用了多久；开机守卫只在容器里核过，真机重启未做。07 第 2.9 节。负责人定作为上线前接受的例外：接受 systemd 容器里的核对，不在真机上补做，因为补做要在事务未确认时重启没有带外管理的真机，06 第 6 节） | `FirewallConfirmed` |
| 8 | 销毁 VM 时 `/etc/pve/firewall/<vmid>.fw` 是否自动删除（R2 已核：自动删除） | 预检试写 |
| 9 | `GET /cluster/sdn/dry-run` 返回的差异格式；应用 SDN 后节点任务的查找方式（R2 已核，07 第 2.6 节；预看还带 `frr-diff`，但应用时没有改写 `/etc/frr/frr.conf`，frr 服务未启用） | 预检试写 |
| 10 | 带大写字母的 VNet 名在网桥、防火墙各环节都正常。不行的退路：VNet 名改用编号的小写形式（编号查重本来就不分大小写，小写形式不会撞）（R2：网桥环节已核；R6：防火墙环节不涉及，组内网卡 `firewall=0`，07 第 2.11 节） | 预检试写；开通第一组 |
| 11 | Ubuntu 的 `.img` 云镜像可以用 `.qcow2` 文件名下载并导入（R5 已核） | 模板 |
| 12 | Ubuntu 的 cloud-init 认我们自己生成的配置光盘；Alpine 的初始化程序在真机上执行光盘里的脚本（R5 已核，07 第 2.10 节） | 模板 |
| 13 | Alpine 镜像从 `virtio-scsi-single` 启动；导入后扩到 2 GiB，根分区跟着变大（R5 已核；镜像的根文件系统直接在整块盘上，没有分区，07 第 4.4 节） | 模板 |
| 14 | 网关在真正的硬件虚拟化下启动；`ptp_kvm` 能加载，chrony 用它对时（R5：启动已核；R6：`ptp_kvm` 已加载、`/dev/ptp0` 在；chronyd 被自己的一级系统调用过滤杀掉，配方改为二级后在新模板 `gw-2026.12.3` 上已核：参考源 PHC0、层级 1，07 第 2.11 节） | 模板；开通第一组 |
| 15 | 工作 VM 用 `x86-64-v3` 能启动（临时构建 VM 不设 `cpu`，只有克隆出的工作 VM 才用它）（R6 已核） | 开通第一组 |
| 16 | 经 PVE 的接口调 Guest Agent：`exec` 加 `input-data`、`exec-status` 的行为与沙箱里直接连套接字一致（R5 已核） | 模板 |
| 17 | PVE 的 VM 防火墙与网关自身规则叠加后，代理的 TCP、UDP 都通；隔离端口与网卡防火墙并用时网关之间确实不通（R6：TCP、UDP 已核；R7：网关之间不通已核，07 第 2.12 节） | 开通第一组 |
| 18 | 用真实的 SOCKS5 代理做自检：四项都过；UDP 中继地址的实际情况；`AAAA` 查询回空（R6 已核：中继地址就在代理自己的 IP 上） | 开通第一组 |
| 19 | 磁盘限流在运行中修改即时生效；带突发的键值组合被接受（R6 已核） | 开通第一组 |
| 20 | 接口的请求体（含代理密码、密码哈希）不会进入宿主机的日志（R6：代理密码已核；R7：密码哈希已核，07 第 2.12 节） | 开通第一组 |
| 21 | 512 MiB 的网关支撑 2048 条并发连接（R9 已核：2000 条保持 5 分钟，网关可用内存约 290 MB，07 第 2.14 节） | 满载测试 |
| 22 | 多组同时读写时固态盘的表现（限流起始值的依据）；8 组的开通总耗时（R9 已核：`data2` 上两组同时随机写都顶在突发上限 12000、延迟低，顺序写合计约 455 MiB/s 就满了；突发实际 120 秒，真机复测相符；开通按已有记录每组约 2 分钟，8 组串行约 16 到 17 分钟。07 第 2.14 节） | 满载测试 |
| 23 | 宿主机重启后：关超线程的单元先于 VM 启动；网关先起、工作 VM 后起；一切自己恢复（R10 已核：`claudam-smt-off` 先于 `pve-guests`，网关全部先于工作 VM，8 组发重启后 9 分 37 秒全部 `Ready`、防火墙 `Confirmed`；途中 agent 和开机批量启动撞车，已改，07 第 2.15 节） | 宿主机升级与重启 |
| 24 | 宿主机在 `plat` 与 `gwout` 之间路由，平台一侧能到各网关的中转端口，PVE 防火墙不拦（2026-12-14 起在范围内：负责人定平台接入点这一期做，08 第 5.11 条。原先记为本期不适用。R13 已核（2026-12-15）：接入点对两组网关中转口 2222 的核对 `claudam-ap check` 都是 `Pass`，两组的租户都经它登进了工作 VM） | 平台接入点 |
| 25 | root 二次验证状态的读取方式（R1：没配二次验证时 `/etc/pve/priv/tfa.cfg` 不存在。2026-12-14 已核：负责人给 root@pam 配上 TOTP 后贴回打码的结构，对照 `proxmox-tfa` 源码，文件是 JSON，按 `users["root@pam"]` 里启用的条目和恢复码判断，见第 4.7 节、07 第 2.18 节） | 预检 |
| 26 | 宿主机 nat 表里的端口转发（第 14.4 节）：从外面连公网地址的这个端口到得了接入点的 sshd，回包能换回原地址（含第 14.2 节末尾的连接跟踪分区）；应用 SDN、重载网络、重启 pve-firewall 之后规则还在；宿主机重启后 agent 一分钟内写回；接入点的 VM 防火墙出方向只到各网关的 2222，别的都不通（R13 已核，2026-12-15：从外面登录、回包换回原地址，含连接跟踪分区；删组开组的 4 次 SDN 应用和一次 pve-firewall 重启之后规则一直在，agent 没有写回过；出方向的规则读回只到各网关的 2222，按一致性用例 `TestAccessPointReadBack` 加沙箱 A10，不进接入点里面试。2026-12-15 计划内升级加重启：agent 起来的同一秒记了 `ACCESS_FORWARD_RESTORED`，把重启后没有了的链和挂钩写回，开机后约 84 秒） | 平台接入点 |
| 27 | 租户从外面经宿主机的公网端口、接入点、网关的中转口登进工作 VM，拿到的是终端；带命令、`scp`、`sftp`、端口转发都被拒绝；撤掉公钥后正在进行的会话立即断开（R13 已核，2026-12-15：两组各自登进工作 VM，拿到终端；带命令、新旧 `scp`、`sftp`、`-L`、`-R`、`-D` 都被拒；撤公钥时挂着的会话一秒内断开，再连被拒。第一次撤销暴露的问题修好后重做，第一轮就删掉） | 平台接入点 |
| 28 | 第 7.3a 节的安装经 PVE 的接口：后台启动后 `exec-status` 很快显示已结束；同一个进程号的结果取第二次时 PVE 返回什么（agent 不依赖第二次，但要认得这个错）；查进度的短调用连着发几百次不出问题。沙箱里直接连 Guest Agent 的套接字核过（07 第 2.25 节），没有经过 PVE 这一层（R14：经 PVE 的接口跑通了，`work-install-start` 都在硬超时之内显示已结束，07 第 2.26 节；第二次取同一个进程号在真机上没有触发，对照源码，PVE 把 qemu-ga 的错包成 `Agent error: …` 原样报错，07 第 2.21 节，agent 不取第二次也不按这句话判断；pveproxy 的日志里对这台 VM 的 `exec` 17 次、`exec-status` 50 次（含之前用过同一个 VMID 的一组），全是 200；两项都在 20 秒上下装完，「几百次」没有走到，等装得久的项再看） | 开通第一组带安装项的 |
| 29 | 经网关的透明代理装 `nodejs`、`meridian`：用时、流量。amd64 的工作 VM 里没有 `libatomic1`，已由负责人在 `ag3HVE` 上读到（07 第 2.24 节），脚本里装它的那一步在真机上会走到。沙箱是 arm64、直接出网（07 第 2.25 节）；负责人在 `ag3HVE` 里手动装成过（07 第 2.24 节）（R14：经代理 `nodejs` 20 秒、`meridian` 22 秒，一次装成，`libatomic1` 那一步走到了并装上；这一组在代理上下行约 511 MB、上行约 4.6 MB，其中工作 VM 收的 509 MB，比沙箱量的 343 MB 多，07 第 2.26 节） | 开通第一组带安装项的 |
| 30 | agent 升级后在试用期里被回滚到不认识 `work.software` 的版本，而本地库里已经收下了带安装项的声明：旧版本读这份声明时怎么表现。**已核（2026-12-17，对着代码）：会出错，而且不报错。** M10 之前的版本调和时用宽松解析读本地库里的声明（`internal/agent/controllers/tenant/tenant.go` 的 `Reconcile`），`work.software` 被直接忽略，九步做完就交付；交付之后不再进 VM，这一组就再也装不上了。所以控制面在宿主机的 agent 升级确认之前不给它发带安装项的组（03 第 3.2 节「带安装项的组」，M10-06 实现） | 实现 M10-03、M10-05 时，模拟 |
| 31 | 宿主机从自己的 `gwout` 地址（`10.200.<机器号>.1`）连网关的服务端口：源地址确实是它，PVE 防火墙的规则 5 放得进，回包认得回原连接（和第 14.2 节末尾同一类的连接跟踪分区问题）。Caddy 是宿主机上的普通进程，不是转发来的包，和第 24 项走的不是同一条链。沙箱里先核（方案 V5） | 服务端口（M13） |
| 32 | `gwout` 是隔离的 VNet：开了规则 5 之后，别组的网关、接入点都连不到这一组的服务端口，只有宿主机自己能连 | 服务端口（M13） |
| 33 | 加、关服务端口时只动网关里的规则和服务，工作 VM 不动；再加端口时已有的连接不断，关端口时断一次；重做从下发到 `live` 的用时；关掉之后网关不再听、规则 5 没了 | 服务端口（M13） |
| 34 | 经 Cloudflare 的边缘到工作 VM 里的服务：07 第 2.34 节里标了待核的各条（方案第 12 节的 C1 到 C12） | 服务端口（M13） |

---

## 14. 平台接入点

08 第 5.11 到 5.15 条。资源 `AccessPoint` 的字段在 02 第 10 节。

```
租户的电脑 ──ssh──> 宿主机公网地址:20007 ──宿主机 nat 表 DNAT（端口不变）──> 接入点 10.221.1.2:20007
                                                         │ 这一组自己的 sshd、主机密钥；账号 = 编号，强制命令 claudam-ap connect
                                                         └─ssh（平台私钥，校验主机公钥）──> 本组网关 10.200.1.x:2222 ──> 工作 VM 10.210.0.2:22
```

接入点是平台自己的 VM，和网关一样经 Guest Agent 管理；agent 只通过 `claudam-ap` 这一个命令和它打交道。外面进来的路是宿主机 nat 表里的一条端口转发（08 第 5.12 条，负责人选的甲）。每组一个对外端口 `basePort + 号位`（缺省 20001 到 20240），接入点上每组一个 sshd、一把主机密钥（08 第 5.14 条）：一个端口被扫描、被暴力尝试或 sshd 出问题，只影响那一组。接入点自己不连外网：它的出方向只到各网关的中转口。

### 14.1 VM 配置基线

| 键 | 值 | 说明 |
|---|---|---|
| `name` | `claudam-ap` | 克隆请求里带 |
| `description` | `claudam:platform=ap;inc=<代次>` | 克隆请求里带；解析规则同第 5.4 节 |
| 资源池 | 不放进任何池 | 池的集合在 `HostConfig` 里，加一个要改宿主机的声明；接入点每台只有一台，号段已经认得出它 |
| `tags` | `claudam-ap` | |
| `cores`、`sockets` | `spec.sizes.cores`（2）、1 | |
| `cpu` | `x86-64-v2-AES` | 同网关 |
| `memory`、`balloon` | `spec.sizes.memoryMiB`（2048）、0 | 沙箱量过（07 第 6.5 节 A8、B2）：240 个空闲的 sshd 约 230 MiB，加上系统本身（按 100 MiB 估）约 0.35 GiB；每个会话约 3.3 MiB。2048 MiB 够同时约 450 个会话；240 组都开满 4 个会话（960 个）约要 3.5 GiB，在平台预留的 8 GiB 之内，到时用 `PATCH` 改 `sizes` 再重建。负责人定缺省保持 2048 MiB（2026-12-14） |
| `ostype`、`scsihw` | `l26`、`virtio-scsi-single` | |
| `scsi0` | `local:10100/vm-10100-disk-0.qcow2,discard=on,ssd=1,iothread=1,size=4G` | 模板已是 4 GiB，克隆后不扩 |
| `boot` | `order=scsi0` | |
| `net0` | `virtio=<MAC>,bridge=plat,firewall=1` | 唯一一块网卡。`firewall=1` 和入站转发能并用：沙箱已核，真机待核（第 14.2 节末尾） |
| `agent` | `enabled=1` | |
| `onboot`、`startup` | 1、`order=30` | 宿主机开机时排在各组之后 |
| `allow-ksm`、`serial0`、`tablet`、`protection` | 0、`socket`、0、0 | 同网关 |

没有 cloud-init 盘。地址由 `claudam-ap apply` 写入，各组的主机密钥由 `claudam-ap account put` 写入。

### 14.2 VM 防火墙

| 项 | 值 |
|---|---|
| 选项 | `enable=1`、`policy_in=DROP`、`policy_out=DROP`、`macfilter=1`、`ipfilter=1`、`dhcp=0`、`ndp=0`、`radv=0` |
| 地址集合 `ipfilter-net0` | 一个成员：`10.221.<机器号>.2` |
| 规则 1（入） | `ACCEPT`，`iface=net0`，`proto=tcp`，`dport=<basePort+1>:<basePort+240>`（缺省 `20001:20240`），备注 `claudam:ap-ssh`。不限来源：转发不改源地址，进来的就是租户自己的地址。端口段只能写冒号的形式，PVE 存、读都不改写（07 第 2.17 节，源码已核） |
| 规则 2（出） | `ACCEPT`，`iface=net0`，`proto=tcp`，`dest=10.200.<机器号>.0/24`，`dport=2222`，备注 `claudam:ap-relay` |

接入点不连外网：没有 DNS、NTP、软件源的规则（对时用 `ptp_kvm`，同网关；软件更新靠出新模板、重建）。接入点里面的 nftables 是同样两条的第二层（第 14.8 节），另加按端口限制新建连接：同一个目标端口每秒超过 10 个、突发超过 20 个的新连接直接丢，已建立的连接不受影响（08 第 5.14 条；写法沙箱已核，07 第 6.5 节 B4）。同一个目标端口同时最多 16 个连接，再来的新连接回 TCP 重置，已建立的不受影响（R13 第 5 步发现第 2 条，负责人定；写法容器已核，07 第 6.5 节末尾）：认证过、不开会话的连接不受 `MaxStartups` 和每个账号 4 个会话的限制，没有这一条，一组用自己的密钥能攒很多连接，每个在接入点上占一个 sshd 进程。它挡得住打在单个端口上的洪水，挡不住整段一起打。改法、摘要算法同第 4.5 节的 `GatewayFirewalled`。

接入点被攻破，等于本机所有开了接入的组的工作 VM 都能以 root 进去（它手里有这些组的平台私钥）。所以它的出方向只到各网关的中转口：攻破了也连不到别处，PVE 防火墙在 VM 外面，VM 里改不了。

**连接跟踪分区（沙箱已核，真机已核）。** 简单区域开了 SNAT 时，PVE 会加一条 `iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1`（07 第 2.16 节，源码已核）：从开了防火墙的网卡进来的包放进连接跟踪的 1 号分区。转发是外面主动连进来，包先在 `vmbr0` 上按 0 号分区做目的地址转换，再经 `fwpr`、`fwln` 这对虚拟网卡进防火墙网桥；过这对网卡时包上的连接跟踪信息被清掉，到了防火墙网桥按 1 号分区另记一条。回包在防火墙网桥上命中 1 号分区那条（已建立），出了虚拟网卡到 `plat` 上命中 0 号分区那条，被换回公网地址和端口。沙箱照 PVE 的网桥接法和规则复现了这条路（07 第 6.5 节 A10）：从外面登录、双向传数据、长时间空闲后继续用、接入点同时连网关的中转口，都正常，两条退路都用不上。对照组去掉分区规则后也能连通，但两趟落在同一个分区里撞了，内核把客户端的源端口改掉了，所以分区规则在这里是有益的。真机上 R13 已核（第 13 节第 26 项）：从外面登录、带终端交互、撤销时断开都正常。原来备的两条退路（接入点的网卡改 `firewall=0`；在 `raw` 表里给接入点的地址加例外）不再需要，真机上不通时再拿出来请负责人定。

### 14.3 步骤

| 步骤条件 | 幂等观察 | 改动：接口与关键参数 | 完成判据 | 操作名 |
|---|---|---|---|---|
| `AccessPointCreated` | 目标 VMID 上有没有 VM；备注里的标记和代次；有没有锁或活动任务 | ①`POST /nodes/{节点}/qemu/{模板 vmid}/clone`：`newid`、`name=claudam-ap`、`description`（归属标记）、`storage=local`、`full=1`、`format=qcow2`，不带 `pool` ②`PUT …/config`：第 14.1 节的基线 | 任务 `OK`；配置读回与基线一致 | `ap.clone`、`ap.config` |
| `AccessPointFirewalled` | `GET …/firewall/options`、`…/rules`、`…/ipset` 算出的摘要 | 第 14.2 节，做法同 `GatewayFirewalled` | 读回的摘要等于期望 | `ap.fw` |
| `AccessPointConfigured` | 电源；`agent/ping`；`claudam-ap status` 的 `configDigest` 和 `filesIntact` | `POST …/status/start`；等 Guest Agent（最长 180 秒）；`agent/exec`：`["/usr/local/sbin/claudam-ap","apply"]`，输入走 `input-data` | `claudam-ap apply` 退出码 0；随后 `claudam-ap status` 的摘要等于期望 | `ap.start`、`ap.apply` |
| `AccessPointForwarded` | 本机 `iptables -w -t nat -S CLAUDAM-AP` 和 `-S PREROUTING` | 第 14.4 节 | 链的内容和挂钩与期望完全一致 | `ap.dnat` |

开始第一步之前要求 `HostConfig` 的 `SDNReady`、`FirewallConfirmed` 为真（否则 `WaitingForHost`），模板 `Ready`（否则 `TemplateNotReady`）。目标 VMID 上已有 VM 时的判断同第 4.5 节，标记换成 `claudam:platform=ap;inc=<代次>`。接入点不占开通位：写 PVE 的操作和一组的步骤共用同一个串行队列，但不等开通位。

转发排在最后：接入点配好之前，公网上的端口不通向任何东西。主机私钥按组，随账号写入（第 14.7 节），不是这几步的输入。`exposure.basePort` 变了，VM 防火墙、接入点里的 nftables 和宿主机上的转发都要跟着改：重做 `AccessPointFirewalled`、`AccessPointConfigured`、`AccessPointForwarded`，各账号按新端口重写（第 14.7 节）。

### 14.4 宿主机上的端口转发

本期唯一一处 agent 自己改宿主机 nat 表的地方。规则只有一条，匹配整段端口，放在 agent 自己的链 `CLAUDAM-AP` 里（旧名字家族的宿主机上是 `CC-AP`，注释是 `cc:ap`、`cc:ap-dnat`，第 15.2 节）：

```
*nat
:CLAUDAM-AP - [0:0]
-F CLAUDAM-AP
-A CLAUDAM-AP -i vmbr0 -d 203.0.113.121/32 -p tcp -m tcp --dport 20001:20240 -m comment --comment "claudam:ap-dnat" -j DNAT --to-destination 10.221.1.2
COMMIT
```

挂钩是 `nat` 表 `PREROUTING` 链里一条 `-m comment --comment "claudam:ap" -j CLAUDAM-AP`。网桥名、公网地址取自 `agent.yaml`（底线 2），端口段是 `spec.exposure.basePort` 加 1 到加 240，目标是 `spec.address` 的地址、不写端口：连接保持原来的目标端口，到接入点上就是那一组的 sshd 听的端口（07 第 6.5 节 B5）。加删账号不改这条规则：宿主机上的改动只在接入点建、删、改 `basePort` 时发生。还没开通的端口也会转到接入点，那里没有进程在听，VM 防火墙和 nftables 把包丢掉。

| 规则 | 说明 |
|---|---|
| 怎么读回 | `iptables -w -t nat -S CLAUDAM-AP` 和 `-S PREROUTING`。比对用 `iptables` 自己输出的规范写法，不用写入时的写法：参数顺序变成 `-d … -i … -p tcp -m tcp --dport …`，注释带引号，`-S CLAUDAM-AP` 第一行是 `-N CLAUDAM-AP`，`-S PREROUTING` 第一行是 `-P PREROUTING ACCEPT`（07 第 2.16 节，沙箱读回）。期望值按这个写法生成，逐行比 |
| 怎么写 | 链的内容用一次 `iptables-restore -w -T nat -n` 整体替换（`-n` 不清别的链，`-F CLAUDAM-AP` 只清自己的，07 第 2.16 节：pve-firewall 自己也这样用）；挂钩不在才用 `iptables -w -t nat -I PREROUTING 1 …` 加，加之前先 `-C` 查。先写链、再挂钩：挂钩从不指向半截的链 |
| 用哪个 `iptables` | `PATH` 里的 `iptables`、`iptables-restore`，和 PVE 的 SDN 写 SNAT 规则用的是同一个。本机是 legacy 后端（负责人读回，07 第 2.16 节）；不另用 `nft` 写 |
| 前提：转发开关 | 全局 `net.ipv4.ip_forward` 在本机是 0，转发靠各网卡自己的开关（07 第 2.16 节）。写规则之前读 `/proc/sys/net/ipv4/conf/vmbr0/forwarding` 和 `…/plat/forwarding`，都是 1 才写；不是就不写，`AccessPointForwarded` 为假（`ForwardingDisabled`），不计重试预算，每 5 分钟重看。agent 从不改任何转发开关：那是宿主机的网络配置 |
| 不做的事 | 不碰 nat 表里别的链和规则（包括 PVE 重复加的 SNAT，07 第 2.16 节）；不写 `filter`、`raw` 表；不改 sysctl；不保存到任何文件。宿主机防火墙（`PVEFW-HOST-IN`）不需要放行这个端口：转发发生在 `PREROUTING`，包走的是 `FORWARD`，不进宿主机的入站链 |
| 重启以后 | 规则不落盘，宿主机重启就没了。agent 启动后观察到不一致，按健康纠正写回（第 14.6 节）；这之前端口不通，不影响别的 |
| 删除 | 接入点 `Absent` 时第一步就删：摘掉挂钩，清空并删掉 `CLAUDAM-AP`（操作名 `ap.del.dnat`） |
| 不走防火墙事务 | 这条规则只匹配一段高位端口（底线 14：整段在 1024 到 32767 之间，段内没有 22、111、2222、3128、8006、9443），碰不到管理用的三个端口，写错的后果是接入点连不上，不会把宿主机锁在外面。所以和 SDN 的 SNAT 规则一样直接写，不挂回退（08 第 5.15 条） |

为什么 PVE 不会把它冲掉（07 第 2.16 节，对照源码）：pve-firewall 只管 `filter` 和 `raw` 两张表里 `PVEFW-` 等它自己的链，从不碰 `nat`；SDN 的 SNAT 是网络配置里 `post-up`、`post-down` 各加删自己那一条，应用 SDN、重载网络都不清 nat 表。

故障注入：`ap.dnat` 和 `ap.del.dnat` 是对宿主机的写操作，走意图记录，注入点是 `:pre`（意图已落盘，命令还没执行）和 `:done`（命令已执行，条件还没更新），对着 `test/fakehost` 测。

### 14.5 删除与重建

| # | 做什么 | 接口 | 判据 | 操作名 |
|---|---|---|---|---|
| 1 | 删端口转发 | 第 14.4 节 | 挂钩和链都不在 | `ap.del.dnat` |
| 2 | 关机 | `POST …/status/shutdown`（`timeout=60`、`forceStop=1`） | `stopped` | `ap.del.stop` |
| 3 | 删 VM | `DELETE /nodes/{节点}/qemu/10100`：`purge=1`、`destroy-unreferenced-disks=1` | 任务 `OK`；VM 不在 | `ap.del.vm` |
| 4 | 确认没有残留的卷 | `GET …/storage/local/content?vmid=10100` | 空 | — |
| 5 | 确认防火墙文件已删 | 本机：`/etc/pve/firewall/10100.fw` 不存在 | 不在 | `ap.del.fwfile` |

删 VM 之前核对归属标记。删除反复失败时和一组一样：超过重试预算为 `Failed`，状态里报 `failed`（02 第 10.2 节）。不计删除额度：接入点上没有租户的数据，账号和密钥都能从声明重建。`incarnation` 加一是走第 2 到 5 步、再走第 14.3 节的前三步，端口转发不动（目标地址不变，接入点不在的那段时间连不上）。删除和重建都会断开所有正在进行的租户会话，租户重连即可；各组的主机私钥来自声明（随账号重新写入），每一组看到的身份都不变，租户那边不会看到「主机密钥变了」。

### 14.6 健康纠正

| 健康项 | 观察 | 纠正 | 操作名 |
|---|---|---|---|
| 接入点停了 | `status/current` | `POST …/status/start`；等 Guest Agent；`claudam-ap status` 核对摘要；记 `ACCESS_POINT_RESTARTED` | `health.ap.start` |
| 接入点不见了 | VMID 上没有 VM | 前三步标为待重做（算一次纠正，受防抖约束），记 `ACCESS_POINT_RECREATED`；VMID 上是别人的 VM 时不动，`AccessPointRunning` 为假（`Missing`） | — |
| 服务异常 | `claudam-ap status` 的 `services`、`listeners`：nftables、chronyd，和要生效、且接入点上摘要已对上的各组（同 `SSHReachable` 的范围）的 `sshd.<编号>` 和各自的端口。别的组的 sshd 停着不算异常：该写的、该撤的由账号对齐（第 14.7 节）去做，撤到一半的组不能被这里又起来 | `agent/exec`：`claudam-ap restart-services`，输入带上这些组的编号，只重启其中不是 `started` 的（经 Guest Agent，不写 PVE），记 `ACCESS_POINT_RESTARTED`，`details` 列出编号 | `health.ap.restart` |
| 配置摘要不符，或文件被改 | `claudam-ap status` 的 `configDigest`、`filesIntact` | 重新 `claudam-ap apply`，记 `ACCESS_POINT_RECONFIGURED` | `health.ap.apply` |
| VM 防火墙被改 | 规则摘要 | 写回（同 `AccessPointFirewalled`），记 `ACCESS_POINT_RECONFIGURED` | `health.ap.fw` |
| 端口转发不在或被改（含宿主机重启后） | 每分钟读 `CLAUDAM-AP` 链和挂钩 | 写回（同第 14.4 节），记 `ACCESS_FORWARD_RESTORED`。挂钩、链之外的 nat 规则一概不看 | `health.ap.dnat` |
| 从宿主机连不到接入点上某一组的 sshd | 每 5 分钟从宿主机对每个已写入的账号连 `10.221.<机器号>.2:<basePort+号位>`，只做密钥交换，读到的主机公钥应是这一组的 | 不纠正，只报告 `SSHReachable`（`details` 列出编号）；变假、变回真各记一次 `ACCESS_UNREACHABLE`、`ACCESS_REACHABLE` | — |

何时评估、开机不到 2 分钟不判服务、PVE 批量启停时不纠正、带锁的 VM 不判断、暂停时只观察、写防火墙前先确认 VM 还在、防抖：都同第 4.7 节对网关的规定。端口转发的纠正也受防抖约束：一小时内写回超过 `flapLimitPerHour` 次就停下只报告（说明有别的东西在改 nat 表）。`claudam-ap status`（每 5 分钟）在慢巡检循环里跑，和网关的巡检共用那个循环、逐个串行。`AccessPointConfigured` 执行过之后，上一次的 `claudam-ap status` 读数作废，规则同第 4.7 节对网关的规定。

宿主机上能核的只到接入点的 sshd 为止：从宿主机自己发出的连接不经过 `PREROUTING`，测不到转发本身。从外面经公网端口连进来这一段由控制面每 10 分钟在你的电脑上按账号各测一次（03 第 3.2a 节），结果不进 agent 的条件。

### 14.7 账号

前三个步骤都做完（端口转发不要求）、接入点在运行、没有暂停、宿主机不在维护时，控制器每轮调和对齐账号：

1. 按 02 第 10.1 节的生效条件，从声明的 `accounts` 里挑出要生效的，算出每个的 `accountDigest`（第 14.8 节）。中转地址和端口取这一组 `Tenant` 声明里的 `gateway.egressAddress`、`gateway.relay.port`；对外端口是 `basePort` 加这一组 `Tenant` 声明里的号位。
2. 和最近一次 `claudam-ap status` 的 `accounts`（编号到摘要）比：接入点上有而不该有的，`claudam-ap account delete`；该有而没有的、摘要不同的，`claudam-ap account put`。一次一个账号，串行。平台私钥和这一组的主机私钥（`aphost-<编号>`）按引用从本地密钥箱取；有一把没收到，这个账号先跳过，状态 `Pending`（`WaitingForSecret`）。
3. 每次 `put` 成功后，对这个账号做一次中转核对 `claudam-ap check`；之后慢巡检每 30 分钟一次。工作 VM 没在运行时（`WorkPower` 观察到的电源不是 `running`）不核对，账号的中转结果沿用上一次。
4. 有写过的，立即重读一次 `claudam-ap status`。

`put`、`delete` 失败的账号按 5 秒起翻倍、最长 600 秒退避重试，不计重试预算、不让接入点进 `Failed`；有失败的账号时 `AccountsInSync` 为假（`ApplyFailed`），`details` 列出编号。写入和撤掉各记一次 `ACCESS_ACCOUNT_APPLIED`、`ACCESS_ACCOUNT_REMOVED`；中转核对由通过变成不通过时记 `ACCESS_RELAY_CHECK_FAILED`。

账号的操作是对平台自己的 VM 调 Guest Agent，不写 PVE，所以不走意图记录和四个注入点；崩溃安全靠 `claudam-ap` 的写法：每个文件先写临时文件再改名，账号的记录（`/etc/claudam-ap/accounts/<编号>.json`）最后写，`claudam-ap status` 只给有记录且文件完好的账号报摘要，接入点上有痕迹而记录缺或文件不完好的账号也列出来、摘要为空。中途被杀，下一轮看到摘要不对就重写；删到一半的也还在列表里，agent 再删一次，不会漏。

撤掉一组的接入（控制面 `DELETE …/access-key`、组删除、组进 `Deleting`、重装工作 VM）时，`claudam-ap account delete` 先删这一组的公钥文件、停这一组的 sshd、结束这个账号的全部进程，正在进行的会话立即断开，再删账号和文件。公钥文件最先删：删到一半失败时记录还在，这一组的 sshd 即使又被起来，也没有公钥可登。加删一个账号只启停这一组自己的 sshd，别的组不受影响。

第 14.3 到 14.7 节实现时定下的几处细节（M8-05）：

| 项 | 定下的做法 |
|---|---|
| 何时评估 | 步骤都做完以后每 60 秒调和一次（没做完时同一组的节奏）。每轮读一次 `CLAUDAM-AP` 链和挂钩，端口转发的「每分钟」就是这一读。`claudam-ap status`、从宿主机连各组 sshd 的探测、`claudam-ap check` 在一组的慢巡检循环里、排在各组之后串行地跑（第 4.7 节）：只读，暂停时照跑，宿主机在维护中不跑。巡检读到的记在本地库 `meta` 的 `ap_patrol:<名字>`，调和时读它；`everReady`、模板名、最近一次对上的 `configDigest`、已报过 `ACCESS_POINT_READY` 的代次记在 `ap_info:<名字>`。账号写失败的退避只在内存里，agent 重启后立即再试 |
| 账号的写入走哪条路 | 经引擎的串行锁（暂停时拒绝），不写意图记录、没有注入点；`claudam-ap apply`、`claudam-ap restart-services` 同网关的，走引擎、不写意图记录、有注入点 |
| 转发开关 | `AccessPointForwarded` 还没做完时，先读两个转发开关：不是 1 就不跑这一步，条件直接写 `ForwardingDisabled`（`details` 带读到的值），不进步骤的失败计数，5 分钟后再看。做完以后链被冲掉而开关不是 1：`PortForwardInSync` 为假，不写回，信息里写明转发开关 |
| 写 nat 的执行器 | 在 `executors/host`。写之前自己调底线 14：`iptables-restore` 之前 `Inv14Forward`，加挂钩之前 `Inv14NATHook`，控制器绕不过去。链不在时 `iptables -S CLAUDAM-AP` 报错退出，按「链不在」处理。`-S CLAUDAM-AP` 必须正好是 `-N CLAUDAM-AP` 加那一条；`PREROUTING` 里带 `claudam:ap` 注释、跳到 `CLAUDAM-AP` 的挂钩恰好一条：读到多条（只可能是我们自己加重了）时逐条 `-D` 删到一条；`PREROUTING` 里别的规则不看 |
| 意图记录 | `ap.clone` 重启后的判定同一组的克隆（第 4.1 节）。`ap.dnat`、`ap.del.dnat` 的意图对象写 `host:nat/CLAUDAM-AP`，重启后一律作废：链和挂钩按观察重新比对，重写一遍结果不变 |
| 克隆请求 | 不带 `pool` 这个参数，不是传空串 |
| 归属标记 | `claudam:platform=ap;inc=<代次>` 解析为平台对象、角色 `ap`。目标 VMID 上的 VM：带这个标记、代次等于声明的是自己的；代次更小的删了重建；没有标记、角色不对或代次更大是 `OwnershipConflict`，不动。`Absent` 时带这个标记的不论代次都删，不带的跳过不动（同第 4.6 节） |
| 账号的状态 | 摘要已对上且最近一次 `claudam-ap check` 为 `Pass`：`Active`。摘要对上、还没核对过：`Pending`（空原因）。写失败、在退避中：`Failed`（`ApplyFailed`）。核对结果 `RelayUnreachable`、`HostKeyMismatch`：`Failed` 带同名原因。前三步没做完、接入点没在运行、暂停或维护中：生效的账号都是 `Pending`（`AccessPointNotReady`），已写进去的不撤。`port` 按这一组的号位算；`sshd` 取 `claudam-ap status` 的 `services["sshd.<编号>"]`；`hostKeyFingerprint` 取 `claudam-ap status`，`hostKeyVersion` 取声明 |
| 对齐的顺序 | 先撤后写（号位换了组时旧组的记录先撤，端口才空出来）。一轮里写过或撤过的，这一轮末尾直接再跑一次 `claudam-ap status`，不等巡检。`claudam-ap status` 的读数在 `AccessPointConfigured` 重做、接入点重启或重建后作废，同网关（第 4.7 节）；巡检还没读过时，用步骤自己读的那一次 |
| `SSHReachable` | 只探测摘要已对上的账号。用 Go 的 SSH 库连 `10.221.<机器号>.2:<端口>`，只接受 `ssh-ed25519`，10 秒超时，拿到主机公钥就断开，指纹和从这一组主机私钥推出的比。没有这样的账号时为真。有 `HostKeyMismatch` 的报它，否则 `Unreachable`；各端口连续不过的次数记在巡检记录里 |
| `AccountsInSync` | 只在对齐账号的那几轮评估；不对齐的轮次沿用上一次 |
| 防抖条目 | `ap.vm`、`ap.power`、`ap.services`、`ap.config`、`ap.firewall`、`ap.forward`，规则同第 4.7 节 |
| `ConfigInSync` | `SizesChanged`：核数、内存和 `spec.sizes` 不同，或磁盘小于 `diskGiB`；`FirewallRulesChanged`：VM 防火墙偏了而这一轮没写回；`MarkerMissing`：目标 VMID 上的 VM 不带接入点的标记 |
| `ACCESS_POINT_READY` | 每个代次第一次到 `Ready` 记一次 |
| `ACCESS_UNREACHABLE`、`ACCESS_REACHABLE` | 和状态在同一个事务里记：`SSHReachable` 由真变假（含第一次评估就是假）记前者，由假变真记后者；`details.reason` 是假时的原因，前者另带各组连续不过的次数 |
| 巡检的节奏 | agent 起来后的第一轮只读 `claudam-ap status`，探测和中转核对等一个间隔（同网关的 `selfcheck`，第 4.7 节）。账号新写过、摘要变了而还没核对过的，下一轮巡检就核对，不等 30 分钟 |
| `waiting` | 同 `Tenant`：等别人的任务或锁超过 `WaitOverdue` 时标 `overdue`。02 第 8 节没有接入点的「VM 忙」事件，所以只标不记 |
| 失败步骤的 `details` | 引擎现在只在挡住（`Blocked`）时把错误的 `details` 带进条件，`GatewayConfigured` 也是这样（02 第 7.2 节写了 `claudam-gw` 的退出码与阶段）。`AccessPointConfigured` 的 `claudam-ap` 退出码与阶段、`AccessPointForwarded` 的退出码和错误输出头一行，目前写在条件的 `message` 里；要进 `details` 得让步骤记录带上它（TODO-owner） |

### 14.8 `claudam-ap`

和 `claudam-gw` 一样，是同一个仓库里编出来的静态 Go 程序（`cmd/claudam-ap`），嵌在 agent 里，建模板时装进去，装在 `/usr/local/sbin/claudam-ap`（改名前建的接入点里是 `/usr/local/sbin/ccap`，第 15.3 节）。agent 调它一律经 `agent/exec`，输入走 `input-data`，只用 ASCII（第 6 节的规定同样适用），私钥从不进命令行。输出是标准输出上的一行 JSON，`error`、`detail` 里不出现私钥。

`claudam-ap` 不依赖调用者的 umask：一启动就设成 022，自己建的目录也显式设权限（`/etc/claudam-ap` 及其下的公开目录 0755）。经 Guest Agent 起的进程继承 qemu-ga 的 umask（07 第 6.5 节末尾），按它建的目录会是 0700，sshd 以租户账号的身份读不到 `/etc/claudam-ap/keys/<编号>`，公钥登录被拒；它重启的 sshd 也和开机时 OpenRC 起的一样用 022。

**文件清单**

| 路径 | 内容 | 谁写 |
|---|---|---|
| `/usr/local/sbin/claudam-ap` | 本节的命令 | 模板 |
| `/etc/chrony/chrony.conf`、`/etc/conf.d/chronyd`、`/etc/modules` | 同网关（`ptp_kvm` 对时） | 模板 |
| `/etc/logrotate.d/claudam-ap` | sshd 和 `claudam-ap connect` 的日志（busybox 的 syslogd 写的 `/var/log/messages`），按天轮转、过了 20 MiB 也转、保留 30 份（第 14.9 节） | 模板 |
| `/etc/periodic/15min/logrotate` | 同网关（第 6.1 节） | 模板 |
| `/etc/conf.d/syslog` | `SYSLOGD_OPTS="-t -s 0"`：关掉 syslogd 自己的按大小轮转 | 模板 |
| `/etc/network/interfaces` | `net0` 的静态地址和默认路由（`plat` 的 `.1`） | `claudam-ap apply` |
| `/etc/nftables.nft` | 入方向只放回环、已建立的连接和 `net0` 上目标端口在 `listen.ports` 段内的 TCP，新建连接按目标端口限速（每秒 10 个、突发 20 个，超过的丢掉；07 第 6.5 节 B4），并按目标端口限并发连接数（每个端口最多 16 个，超过的新连接回 TCP 重置；集合 `ap_conns`，`ct count over 16`）；出方向只放回环、已建立的连接和 `gwout` 网段的 2222 | `claudam-ap apply` |
| `/etc/claudam-ap/sshd/common.conf` | 各组 sshd 共用的部分，见下 | `claudam-ap apply` |
| `/etc/claudam-ap/sshd/<编号>.conf` | 这一组 sshd 的配置：`Include` 公共部分，加本组的端口、账号和主机密钥，见下 | `claudam-ap account put` |
| `/etc/init.d/sshd.<编号>` | 这一组 sshd 的 OpenRC 服务：指向镜像自带 `/etc/init.d/sshd` 的符号链接（OpenRC 的多实例写法，pid 文件自动是 `/run/sshd.<编号>.pid`；07 第 6.5 节 B1） | `claudam-ap account put` |
| `/etc/conf.d/sshd.<编号>` | 三行：`cfgfile="/etc/claudam-ap/sshd/<编号>.conf"`；`sshd_disable_keygen="yes"`（不写的话，服务脚本每次启动前都运行 `ssh-keygen -A`，把删掉的镜像主机密钥又生成回来，07 第 6.5 节 B1）；`rc_need="networking"`（服务脚本看到 `ListenAddress` 写了具体地址时，没有 `rc_need` 会自己加 `need net` 并打警告） | `claudam-ap account put` |
| `/etc/claudam-ap/hostkeys/<编号>`（0600，属 root） | 这一组的 SSH 主机私钥，来自 `accounts[].hostKey`；只被这一组的 sshd 读。镜像自带的主机密钥全部删掉，不再有全局的那一把 | `claudam-ap account put` |
| `/etc/claudam-ap/applied.json`（0600） | `configDigest`、`filesDigest`、时间，以及 `claudam-ap account put` 要用的监听地址和端口段 | `claudam-ap apply` |
| `/etc/claudam-ap/keys/<编号>`（0644，属 root） | 这一组登记的租户公钥；sshd 的 `AuthorizedKeysFile` | `claudam-ap account put` |
| `/etc/claudam-ap/known/<编号>`（0644，属 root） | 一行 `claudam-work ssh-ed25519 …`：工作 VM 的主机公钥 | `claudam-ap account put` |
| `/etc/claudam-ap/relay/<编号>`（0644，属 root） | `<地址> <端口>` | `claudam-ap account put` |
| `/home/<编号>/`（0700）、`/home/<编号>/platform`（0400），都属这个账号 | 平台私钥 | `claudam-ap account put` |
| `/etc/claudam-ap/accounts/<编号>.json`（0600，属 root） | `accountDigest`、平台私钥和主机私钥的版本、端口、各文件的摘要 | `claudam-ap account put` |

每组的系统账号：用户名就是编号（Alpine 的 `adduser` 接受大写字母，sshd 按原样区分大小写匹配；07 第 6.5 节 A1），属组 `claudamtenant`，shell `/bin/sh`，密码字段是 `*`。`adduser -D` 建出来的密码字段是 `!`，没有 PAM 的 sshd 把它当作锁定、连公钥登录也拒绝（日志 `account is locked`，A2），所以 `claudam-ap account put` 建完账号要把它显式改成 `*`（沙箱里是直接改写 `/etc/shadow` 的这一行）。

**sshd 的配置**（全部由 `claudam-ap` 写，不保留镜像自带的内容）。公共部分 `common.conf`（`claudam-ap apply` 写）：`AuthenticationMethods publickey`，`PasswordAuthentication no`，`KbdInteractiveAuthentication no`，`PermitRootLogin no`；`AuthorizedKeysFile /etc/claudam-ap/keys/%u`；`AllowGroups claudamtenant`；`ForceCommand /usr/local/sbin/claudam-ap connect`；`DisableForwarding yes`，`PermitTunnel no`，`PermitUserRC no`，`PermitUserEnvironment no`，`X11Forwarding no`；不定义 `Subsystem`（没有 `sftp`）；`MaxAuthTries 3`，`LoginGraceTime 20`，`ClientAliveInterval 30`，`ClientAliveCountMax 4`；`UnusedConnectionTimeout 60`（认证后 60 秒内一个通道都没开的连接断开，比如 `ssh -N`；会话开着不算，07 第 6.5 节末尾）；`PrintMotd no`（镜像自带的欢迎词不出现在租户的终端里）；不含 `HostKey`、`ListenAddress`。每组 `<编号>.conf`（`claudam-ap account put` 写）：`Include /etc/claudam-ap/sshd/common.conf`；`ListenAddress 10.221.<机器号>.2:<basePort+号位>`；`HostKey /etc/claudam-ap/hostkeys/<编号>`；`AllowUsers <编号>`；`PidFile /run/sshd.<编号>.pid`；`MaxStartups 4:50:10`（一个租户同时登录的人很少）；`PerSourcePenalties`（OpenSSH 9.8 起有，按缺省值开着）。`MaxStartups` 的名额和按来源计的罚都在各自的 sshd 进程里，一个端口被扫描或被暴力尝试，别的组照常登录（07 第 6.5 节 B3）。这些端口直接对公网，会被扫描；只收公钥，扫描的代价只是日志。

**`claudam-ap apply`**：从标准输入读一份 JSON，校验，渲染，重启服务，写记录。

```json
{"schema":1,"configDigest":"sha256:…",
 "net":{"mac":"BC:24:11:AA:BB:03","address":"10.221.1.2/24","gateway":"10.221.1.1"},
 "listen":{"ports":"20001:20240"},
 "relay":{"subnet":"10.200.1.0/24","port":2222}}
```

`listen.ports` 由 agent 按 `exposure.basePort` 算出，只用来写 nftables；哪个端口归哪一组在账号里（第 14.7 节）。

规则同 `claudam-gw apply`（第 6.2 节）：按 MAC 认网卡；严格校验；先用 `sshd -t -f` 和 `nft -c -f` 验过再替换，留副本；按「网络 → nftables → 已有的各组 sshd」的顺序重启，每一项都是文件有变化才动（公共部分变了，各组的 sshd 逐个重启；重启 sshd 不断开已建立的会话，07 第 6.5 节 A7）；任一服务起不来就换回副本并重启，报告失败。「起来了」指最长 20 秒内 OpenRC 状态是 `started`；各组的 sshd 还要在听自己的端口（按 `/proc/net/tcp` 的 socket 编号对到 `/run/sshd.<编号>.pid` 那个进程）。`claudam-ap apply` 不起任何新的 sshd：那是账号的事。`common.conf` 不能单独 `sshd -t`（里面没有主机密钥和监听地址）：照一组的配置的样子临时写一份，`Include` 新文件，主机密钥用一把临时生成、验完就删的。输出、失败时的形状同 `claudam-gw apply`。

`configDigest` 是输入去掉 `configDigest` 之后的规范化 JSON 的 SHA-256；输入里没有任何私钥。退出码同 `claudam-gw apply`；30、31、32 分别是网络、nftables、sshd。

**`claudam-ap status`**：只读，秒级返回。

```json
{"schema":1,"configDigest":"sha256:…","filesIntact":true,
 "services":{"nftables":"started","chronyd":"started","sshd.aB3xQ9":"started"},
 "listeners":{"10.221.1.2:20007":true},
 "accounts":{"aB3xQ9":{"digest":"sha256:…","hostKeyFingerprint":"SHA256:…"}},
 "sessions":3,"memAvailableKB":1730000,"uptimeSeconds":86400,
 "versions":{"claudam-ap":"0.5.0","recipe":1,"openssh":"10.2_p1-r0","alpine":"3.24.1"}}
```

`accounts` 列出接入点上有任何痕迹的账号（记录、这一组的 sshd 配置或服务、`claudamtenant` 组里的系统账号，有一样就算）；有记录且文件完好的才填 `digest` 和 `hostKeyFingerprint`，否则两者都是空串，agent 当作摘要不对：该有的重写，不该有的撤掉。`services` 是 nftables、chronyd 和有记录的各组的 sshd；`listeners` 按有记录的各组列；`sessions` 是各账号名下的 `ssh` 客户端进程数（`claudam-ap connect` 第 4 步 exec 出来的，一个会话一个）；没应用过时 `configDigest` 为 `null`。240 个账号、各带摘要和指纹时约 40 KiB，`services`、`listeners` 各多 240 项、两者合计约 12 KiB，总共约 52 KiB，在 64 KiB 的上限之内。agent 拿每个账号的 `hostKeyFingerprint` 和从这一组主机私钥推出的指纹比，对不上就当作这个账号写得不对、重写它，不动别的组。

**`claudam-ap account put`**：

```json
{"schema":1,"tenant":"aB3xQ9","accountDigest":"sha256:…",
 "authorizedKeys":["ssh-ed25519 AAAA…"],
 "relay":{"address":"10.200.1.17","port":2222},
 "workHostKey":"ssh-ed25519 AAAA…",
 "port":20007,
 "platformKey":{"privateKey":"…","secretVersion":1},
 "hostKey":{"privateKey":"…","secretVersion":1}}
```

`accountDigest` 是输入去掉 `accountDigest`、`platformKey.privateKey` 和 `hostKey.privateKey` 之后的规范化 JSON 的 SHA-256（保留两个 `secretVersion` 和 `port`）。没有这个账号就建：写文件，先 `sshd -t -f` 验过这一组的配置，再加入开机启动、启动它的 sshd；有就按输入重写这几个文件。摘要等于已记录的、文件也完好、这一组的 sshd 在听：什么都不做。换了租户公钥时不重启 sshd（`AuthorizedKeysFile` 每次连接时才读），已经建立的会话不受影响，撤掉才断；换了主机私钥或端口时重启这一组的 sshd，已建立的会话不断开。

前提：`claudam-ap apply` 做过（监听地址取自它的记录），`port` 在它的端口段里，没有别的账号的记录占着这个端口（号位换了组时，agent 先撤旧的再写新的）；不满足退出 20。同名的系统账号已存在、但不属 `claudamtenant` 组，也退出 20，不碰它。这一组的 sshd 起不来（「起来了」同 `claudam-ap apply`）：原来就有这一组的，把它原来的文件换回去、重启，报告失败；新建的停掉服务、移出开机启动；两种情况都不写记录，退出 32。输出：

```json
{"schema":1,"ok":true,"tenant":"aB3xQ9","accountDigest":"sha256:…","changed":["keys","sshd"],
 "hostKeyFingerprint":"SHA256:…","durationMs":812}
```

`changed` 是重写了的部分（`account`、`keys`、`known`、`relay`、`platformKey`、`hostKey`、`sshd`），什么都没做时为空。失败时 `{"schema":1,"ok":false,"tenant":"aB3xQ9","stage":"precheck","error":"…"}`，`error` 里不出现私钥。退出码：0；2 用法；10 输入不合格；11 `schema` 不认识；20 前提不满足或 `sshd -t` 不过；32 这一组的 sshd 起不来（已还原）；40 内部错误。

**`claudam-ap account delete`**：输入 `{"schema":1,"tenant":"aB3xQ9"}`。先断访问、再删文件、记录最后删：先删这一组的公钥文件（`/etc/claudam-ap/keys/<编号>`；sshd 每次连接时才读它，删了新连接就认证不了），再停这一组的 sshd、移出开机启动，结束这个账号的全部进程（每 100 毫秒杀一轮、最多 10 轮，僵尸不算，见下）；然后删账号、家目录、服务和它在 `/etc/claudam-ap/` 下的文件（含主机私钥）；最后删记录。中途被杀，下一轮的 `claudam-ap status` 里它还在（摘要可能为空），agent 再删一次。没有这个账号也算成功。输出 `{"schema":1,"ok":true,"tenant":"aB3xQ9","existed":true,"durationMs":120}`；退出码 0、2、10、11、40。

**`claudam-ap check`**：输入 `{"schema":1,"tenant":"aB3xQ9"}`。连这个账号的中转地址和端口，只做 SSH 的密钥交换、只接受 `ssh-ed25519`，拿到主机公钥就断开，不认证、不登录。结论 `Pass`（和记录的一致）、`HostKeyMismatch`、`RelayUnreachable`（10 秒内连不上或没有 SSH 应答）。用 Go 的 SSH 库做，不调 `ssh-keyscan`。输出 `{"schema":1,"tenant":"aB3xQ9","result":"Pass","hostKeyFingerprint":"SHA256:…","durationMs":35}`，`hostKeyFingerprint` 是读到的那一把，连不上时为空，`error` 写原因。给出了结论就退出 0；没有这个账号退出 10。

**数进程**：`claudam-ap` 读 `/proc/<pid>/status` 的 `Uid` 和 `State`，僵尸（`State: Z`）一律不算：它已经结束，不占连接，只等父进程收。结束账号的进程时，父进程一起被杀的那些归给 1 号进程；接入点的 1 号进程是 busybox `init`，它每收完一轮要睡 1 秒，这些僵尸会留到那时（07 第 6.5 节末段）。数会话（`claudam-ap status` 的 `sessions`、`claudam-ap connect` 第 3 步）同样不算僵尸。

**`claudam-ap restart-services`**：输入 `{"schema":1,"tenants":["aB3xQ9"]}`，列出 agent 要它照看的组（第 14.6 节）。只重启状态不是 `started` 的服务：nftables、chronyd，和列出的组里有记录且文件完好的那些的 sshd；列出的组没有记录或文件不完好（例如撤到一半、公钥文件已删），跳过，不算失败，留给账号对齐。标准输入为空（旧版 agent 的调用）时照看有记录且文件完好的各组。`tenants` 至多 240 个、不重复、都是合法编号，否则退出 10。「起来了」同 `claudam-ap apply`。输出同 `claudam-gw restart-services`，`services` 只列 nftables、chronyd 和照看的组；退出码 0；10、11 输入不合格；31 nftables 起不来；32 有一组的 sshd 起不来；40 其他（chronyd）。

**`claudam-ap connect`**：不是给 agent 用的，是 sshd 的强制命令，以登录的那个账号的身份运行。

1. 账号名就是编号；读 `/etc/claudam-ap/relay/<编号>`。
2. 有 `SSH_ORIGINAL_COMMAND` 这个变量，哪怕是空的（带命令登录、`scp`、`sftp` 都是这种；客户端发了执行请求而命令为空也算。OpenSSH 的客户端对 `ssh 主机 ''` 不发执行请求，按交互登录处理，沙箱已核）：标准错误输出一句「this access point provides an interactive terminal only」，退出 1。文件传输这一期不做（08 第 5.13 条）。
3. 这个账号已有 4 个会话（建议值；数这个账号名下的 `ssh` 进程，exec 之后一个会话就是一个）：拒绝，退出 1。
4. `exec` OpenSSH 客户端：`ssh -F /dev/null -e none -i /home/<编号>/platform -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/etc/claudam-ap/known/<编号> -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=claudam-work -o HostKeyAlgorithms=ssh-ed25519 -o ClearAllForwardings=yes -o ForwardAgent=no -o ForwardX11=no -o PermitLocalCommand=no -o ConnectTimeout=10 -o ServerAliveInterval=30 -q -p <端口> <-tt 或 -T> root@<地址>`。登录时分配了终端用 `-tt`，否则 `-T`。`-F /dev/null` 不读任何配置文件，`-e none` 关掉转义字符（租户不能经 `~C` 在接入点上开转发）。`-q` 让这个客户端自己什么都不打：退出时的 `Connection to <地址> closed.`、连不上和主机公钥对不上时的报错里都带着中转地址，不给租户看（07 第 6.5 节末尾）。
5. 主机公钥对不上时 OpenSSH 自己拒绝并退出（255）。因为有 `-q`，租户只看到连接断开，看不到原因；原因由巡检的 `claudam-ap check` 报出来（`SSHReachable` 的 `HostKeyMismatch`，第 14.7 节）。

每次登录由 `claudam-ap` 记一行系统日志（`auth` 设施，标签 `claudam-ap`）：编号、来源地址和端口、中转地址、有没有终端。会话结束那一行由 sshd 自己记（`Disconnected from user …`，带编号、来源和时间）：第 4 步是 exec，之后 `claudam-ap` 已经不在，记不了退出码；不 exec 而留一个父进程等着，每个会话要多一个常驻进程，07 第 6.5 节量的每会话内存不含它。不记按键，不记密钥。

### 14.9 模板配方（`Access`）

和网关模板（第 8.4 节）一样从 Alpine 云镜像建，步骤的编号和失败的处理（第 8.6 节）都同网关，不同的地方：

| 步骤 | 和网关模板的不同 |
|---|---|
| 规格 | 1 核、512 MiB、4 GiB（`spec.sizes`，第 5.3 节；接入点自己的规格见第 14.1 节） |
| 扩盘 | 扩到 4 GiB |
| 装软件包 | `qemu-guest-agent`、`openssh-server`、`openssh-client`、`nftables`、`chrony`、`logrotate`；不装 sing-box。用 `apk add --upgrade`：这几个包和它们的依赖升到仓库里的版本；接着把镜像里已经装着的 `openssh*` 包（含不被这几个包依赖的 `openssh`、`openssh-sftp-server`）都 `apk upgrade` 到仓库里的版本（sshd 对公网，中转用的 ssh 客户端也在里面；2026-12-16 负责人定）；别的已装包不升。镜像里如果有 `openssh-server-pam`，先卸掉：只用不带 PAM 的 sshd，07 第 6.5 节 A2 是按它核的 |
| 写文件 | 光盘 `claudam/` 目录里的：`claudam-ap` 装到 `/usr/local/sbin`（镜像里没有这个目录，先建）；`/etc/chrony/chrony.conf`、`/etc/conf.d/chronyd`、`/etc/modules` 同网关；初始规则 `/etc/nftables.nft`（表 `inet claudam-ap`，入、出都只放回环和已建立的连接）；`/etc/logrotate.d/claudam-ap`、`/etc/conf.d/syslog`、`/etc/periodic/15min/logrotate`（同网关）。建组 `claudamtenant`、目录 `/etc/claudam-ap`。开机启动：Guest Agent、nftables、chronyd、定时任务（`default`），syslog（`boot`）；镜像自带的 `sshd` 服务移出所有运行级别，各组的 sshd 由 `claudam-ap account put` 建。不运行 `ssh-keygen -A` |
| 日志 | sshd 和 `claudam-ap connect` 都写 syslog，busybox 的 syslogd 写进 `/var/log/messages`。它缺省到 200 KiB 就自己轮转、只留 1 份，所以 `/etc/conf.d/syslog` 用 `-s 0` 关掉，改由 `/etc/logrotate.d/claudam-ap` 按天轮转、过了 20 MiB 也转（每 15 分钟查一次）、保留 30 份、压缩，新文件 0600；`nodateext` 同网关（第 6.8 节）。接入点的 sshd 对公网，被扫的时候日志涨得快。syslogd 每秒最多重开一次日志文件，改名轮转不丢行 |
| 自检 | `claudam-ap version`、`claudam-ap status` 能输出（`configDigest` 为 `null`）；用一把临时生成、验完就删的主机密钥写一份测试配置，`sshd -t -f` 能通过；`nft -c -f` 能通过初始规则；`/usr/bin/ssh` 在；没有 `openssh-server-pam`；组 `claudamtenant` 在；`sshd` 不在任何运行级别；`ptp_kvm` 能加载（同网关，加载不了不算失败） |
| 清理 | 不卸 sshd 和 ssh 客户端，但删掉镜像自带的 sshd 配置（`/etc/ssh/sshd_config`、`/etc/ssh/sshd_config.d`）和全部主机密钥，`sshd` 不在任何运行级别；其余同网关：卸 DHCP 客户端和镜像自带的初始化程序，网卡配置只留回环，清日志、包缓存、机器标识 |
| 制品清单 | 包版本列表（`openssh-client` 是虚包，记的是实际装上的 `openssh-client-default`），另加 `#claudam-ap <版本>` 一行，写进 `manifest.apVersion`。仓库里的包会更新，同一个配方版本在不同日子建出的模板，包版本可以不同，以清单为准 |

配方版本从 1 起，按角色各自编号。没有配过的接入点什么都不听：sshd 没启动，初始规则全拒绝。

### 14.10 租户拿到的

控制面在 `GET /api/v1/tenants/{id}` 的 `access` 里给（03 第 4.6 节）：

- 登录命令：`ssh -p <basePort+号位> <编号>@<宿主机公网地址>`（用户名区分大小写；这个端口只认这一个账号）；
- 一行 `known_hosts`：`[<宿主机公网地址>]:<basePort+号位> ssh-ed25519 AAAA…`（这一组自己的主机公钥），让租户第一次连就能核对。

多台宿主机时，每台用自己的公网地址，端口段可以相同。号位被新组复用时端口跟着号位走，主机密钥是新组自己的：旧租户再连过来会看到「主机密钥变了」并被拒绝。

---

## 15. 改名之前建的宿主机

08 第 3.5 条，方案 `proposals/rename-claudam.md`。改名之前接入的宿主机（`pve01`）上，目录、单元、PVE 对象、网关和接入点里的命令都是旧名字。结构修订号 4 的 agent 在这样的宿主机上照旧用旧名字，写出来的东西和以前一字不差；读的时候新旧都认。把宿主机迁到新名字是方案第 5.3（布局）、5.4（PVE 上的对象）节的两步，先布局后对象：第 5.3 节的做法在第 15.5 节，第 5.4 节的做法在第 15.4 节。迁之前，下面的规则一直有效。

### 15.1 宿主机上的布局

| 项 | 做法 |
|---|---|
| 认布局 | 按启动参数 `--config` 的路径：`/etc/cc-agent/agent.yaml` 是旧布局，别的是新布局。旧的单元带着这个参数，所以经升级通道（第 11 节）换上的新程序在旧单元下照常跑 |
| 旧布局的名字 | 第 1、2 节里的 `claudam-agent` 一律换成 `cc-agent`（四个目录、程序、`agent.yaml` 里不写时的缺省目录、`pve-token`、升级用的单元 `cc-agent-trial`、`cc-agent-rollback.service`）；其余 `claudam-` 开头的换成 `cc-`（`cc-fw-guard.service`、`cc-fw-rollback-<事务号>`、`cc-upgrade-<动作号>`、`cc-smt-off.service`、`00-cc-hardening.conf`、`90-cc.conf`、临时文件后缀 `.cc-tmp`、`.cc-new`、首行 `# managed by cc-agent`） |
| `claudam-agent init` | 宿主机上已有 `/etc/cc-agent/agent.yaml`，或按旧布局启动时，拒绝，不写任何东西：旧布局只经迁移换，不重装到新布局上 |
| `claudam-agent probe` | 按宿主机上现有的布局读 |
| 接入、重新接入（第 10.1 节） | 用控制面的钥匙登录之后、上传程序之前看 `/etc/cc-agent/` 在不在；在就失败，宿主机上不写任何东西。`init` 本来也会拒绝，提前拒是为了不在宿主机上留下半套新布局（程序、单元、`agent.yaml`）。布局迁走之前，这台宿主机不能重新接入 |
| 经 SSH 重装（第 10.4 节）、试写探测（第 10.3 节） | 登录之后按 `agent.yaml` 认布局，和 `probe` 一样：新布局的在就是新布局，只有旧布局的在就是旧布局。程序和签名的文件名、`current`、`last-confirmed`、`trial.json`、`agent.db`、录制用的临时目录、停和启的单元都按认出来的布局。重装带「重签证书」时要跑 `init`，在旧布局上登录之后、停服务之前就失败，不动宿主机 |
| 新布局上留下的旧文件 | 宿主机设置那一段（第 12 节）在新布局上写好 SSH 加固、sysctl、关超线程单元之后，删掉内容相同、首行是 `# managed by cc-agent` 的旧文件（关超线程的旧单元先停用再删）。先写新的再删旧的，任何时刻都有一份生效；不是旧标记的同名文件不碰。删除点 `host.ssh:legacyRemoved`、`host.kernel:legacySMTRemoved` 有故障注入测试 |

### 15.2 PVE 上的名字：家族

一台宿主机上 agent 写给 PVE 的名字同属一个家族，由这台宿主机的 `HostConfig` 定：`sdn.zone` 是 `cczone` 的是旧家族（02 第 2.1 节）。

| 对象 | 新家族 | 旧家族 |
|---|---|---|
| SDN 区域、平台 VNet | `claudam`、`plat` | `cczone`、`ccplat` |
| 资源池、标签 | `claudam-work`、`claudam-gw`、`claudam-tpl` | `cc-work`、`cc-gw`、`cc-tpl` |
| VM 名 | `claudam-work-<编号>`、`claudam-gw-<编号>`、`claudam-tpl-<模板名>`、`claudam-ap` | `cc-work-<编号>`、`cc-gw-<编号>`、`cc-tpl-<模板名>`、`cc-ap` |
| 建模板的配置光盘 | `claudam-tpl-<VMID>.iso` | `cc-tpl-<VMID>.iso` |
| 归属标记、VNet 别名、防火墙规则的注释 | `claudam:` 开头（第 5.4 节） | `cc:` 开头 |
| nat 表 | 链 `CLAUDAM-AP`，注释 `claudam:ap`、`claudam:ap-dnat` | `CC-AP`，`cc:ap`、`cc:ap-dnat` |

| 规则 | 说明 |
|---|---|
| 写 | 只写本家族的名字。没有 `HostConfig` 时不写（要写名字的步骤本来就等 `HostConfig`） |
| 读归属标记 | 两种前缀都认；比较时按标记自己的家族逐字比，所以旧家族写的标记在新家族的宿主机上仍是自己的 |
| 孤儿检查、宿主机清单 | 编号段外的 VM 名认 `cc-`、`claudam-` 两种前缀；平台 VNet 认 `ccplat`、`plat` |
| 底线 14（端口转发只在自己的链里） | 两种链都算 agent 自己的 |
| nat 表 | 接入点控制器只认本家族的链和挂钩为在位。另一个家族的链和挂钩在时，先写本家族的，再删另一个；删接入点时两种都删。别人的规则不碰 |
| 已交付的工作 VM | 名字和标签是哪个家族的都算对，不改：名字是 cloud-init 的主机名，改了实例号就变（07 第 2.28 节）。`description` 写回基线时按本家族写；还在旧家族写法的标记同样认作交付过 |
| 新建的 VM | 按本家族建 |

### 15.3 网关和接入点里的命令

| 模板的配方版本 | 网关 | 接入点 |
|---|---|---|
| 4（网关现在的，M13 起；接入点没有 4） | `/usr/local/sbin/claudam-gw`，认识 `services`，能开放服务端口（第 6.1、6.2 节）；连接跟踪表加大（第 6.1 节） | — |
| 3（网关的，2026-12-20 起，M13 起已退役；接入点没有 3） | `/usr/local/sbin/claudam-gw`，工作 VM 能 ping 外网（第 6.1 节） | — |
| 2（接入点现在的；网关的已退役） | `/usr/local/sbin/claudam-gw` | `/usr/local/sbin/claudam-ap` |
| 1（改名前，已退役） | `/usr/local/sbin/ccgw` | `/usr/local/sbin/ccap` |

agent 按这台 VM 克隆自的模板选路径：本地记录里的模板（克隆时记的）；没有记录时用声明里的模板；那个模板也不在本地库里时按配方 1。配方版本和名字的家族互不相干：旧家族的宿主机上可以建配方 2 的模板，反之亦然。配方 1 的模板、配方 2 和 3 的网关模板照常用、照常核对，但不再建（02 第 7.3 节 `RecipeRetired`）。两个命令 `status` 输出里报版本的键从 `ccgw`、`ccap` 换成了 `claudam-gw`、`claudam-ap`，agent 不读这个键。

工作 VM 里的安装（第 7.3a 节）：安装的壳看到 `/var/lib/cc-install` 已经存在（改名前的 agent 开始装的）就接着用它和 `/var/log/cc-install`；安装项的脚本里 `CLAUDAM_ITEM_NAME`、`CLAUDAM_ITEM_REVISION` 和旧的 `CC_ITEM_NAME`、`CC_ITEM_REVISION` 都有。

### 15.4 迁到新家族（PVE 上的对象）

方案第 5.4 节。负责人在控制面上调 `POST /api/v1/hosts/{h}/migrate-objects`（03 第 4.3 节，第三档，手动输入宿主机名），控制面给这台宿主机发下一代 `HostConfig`：`sdn.zone` 换成 `claudam`，`sdn.vnets.ccplat` 换成 `sdn.vnets.plat`（内容不变），`pools` 里旧家族的三个换成新家族的三个，其余一字不差（`HostConfigSpec.InFamily`）。agent 收下这一代时的可变性检查只放行这一种变化（02 第 2.1 节），反方向的、只换了一部分的、夹带别的不可变字段的一律拒收（底线 4）。没有新动作：家族一换，agent 照常收敛。`SDNReady`（输入 `sdn`）、`PoolsReady`（`pools`）、`ObjectsMigrated`（`sdn.zone`）三段的输入摘要变了，照常重做；组、接入点、模板的控制器从这一代起按新家族写名字（第 15.2 节）。

各段在一轮里按 `SDNReady`、`PoolsReady`、`ObjectsMigrated` 的顺序走，互不连带（第 4.3 节）；`ObjectsMigrated` 等 SDN 那一段做完再动 VM（接入点的网卡要接到 `plat`），接入点的网卡挪过去之后紧接着再应用一次 SDN，把留在内核里的 `ccplat` 删掉（第 15.4.3 节）。

| 段 | 谁做 | 小节 |
|---|---|---|
| 宿主机文件 | 不在这一步：SSH 加固、sysctl、关超线程单元的文件名跟着布局走，新布局下跑的 agent 才写新文件、删旧标记的旧文件（第 15.1 节最后一行），和 PVE 上的家族无关。这一段随布局迁移（方案第 5.3 节，第 15.5 节）做 | — |
| SDN | `SDNReady` | 第 15.4.1 节 |
| 资源池 | `PoolsReady` | 第 15.4.2 节 |
| 归属标记、VM 名和标签、接入点的网卡、VM 防火墙的注释 | `ObjectsMigrated` | 第 15.4.3 节 |
| nat 表 | 接入点控制器的健康纠正 | 第 15.4.4 节 |
| 宿主机防火墙的注释 | 负责人之后照常点一次「应用防火墙」 | 第 15.4.5 节 |

和方案第 5.4 节的出入：方案把宿主机文件列为这一步的第一段，实际上它们只和布局有关，放在布局迁移里；方案的顺序是资源池在 SDN 之前，实际按 HostConfig 已有的步骤顺序 SDN 在前，两段互不依赖。

#### 15.4.1 SDN

新家族的 `HostConfig` 下，`SDNReady` 先看有没有「平台的旧区域」：`cczone` 在，且里面有 `gwout` 或 `ccplat`。有就做下面这一次事务；没有就照第 4.3 节。

不迁、`SDNReady` 为假的情形（都不计失败，定时重看）：

| 情形 | 原因 | 为什么 |
|---|---|---|
| 旧区域除 `type` 外还设了 `ipam`、`dhcp`、`dedicated-vrf`、`ct-zone`、`route` 或不认识的选项 | `Blocked`，`LegacyZoneUnsupported`，消息写明是哪一项 | `ipam`：删子网时 IPAM 插件当场改它自己的库（PVE 自带的写 `priv/ipam.db`，netbox、phpipam 改外部系统），不进 SDN 的暂存，事务回滚撤不回来；子网里还有地址分配时 PVE 拒删（07 第 2.30 节）。`dhcp` 按区域名起 dnsmasq 的实例；`dedicated-vrf` 生成以区域名命名的 `vrf_<zone>`；`ct-zone`、`route` 只跟着 `dedicated-vrf`。换区域名都会改到这些，生成的配置不再只差平台网桥。agent 建的 `cczone` 只有 `zone`、`type` |
| 某个子网带 `dhcp-range`、`dnszoneprefix`、`dhcp-dns-server` | 同上 | 同上，这几项只和 IPAM、DHCP 一起用 |
| `ccplat` 除 `isolate-ports`、`vlanaware`、`alias` 外还设了别的键 | 同上 | `ccplat` 是删了重建成 `plat` 的，别的键带不过去 |
| 新区域 `claudam` 已经在，或者已经有叫 `plat` 的 VNet（哪个区域都算） | `Blocked`，`OwnershipConflict` | 不是 agent 建的，不碰 |
| 区域、VNet、子网里有未应用的改动 | `ForeignPendingSDNChanges`（第 4.2 节第 2 步取锁时挡住） | |

可以照抄的区域选项：`nodes`、`mtu`、`dns`、`reversedns`、`dnszone`。

事务的写，按顺序（第 4.2 节第 4 步，操作名 `sdn.write`）：

| # | 写 | 说明 |
|---|---|---|
| 1 | `POST /cluster/sdn/zones`：`zone=claudam`、`type=simple`，加上照抄的选项 | |
| 2 | 旧区域里除 `ccplat` 之外的每张 VNet（按名字排序，`gwout`、各组的 `tn…`，别人放进来的也算）：先删它的子网 `DELETE /cluster/sdn/vnets/{vnet}/subnets/{编号}`（完整编号 `cczone-<网段>-<掩码>`）；再 `PUT /cluster/sdn/vnets/{vnet}`：`zone=claudam`，别名是旧家族的归属标记时一并换前缀（`cc:tenant=<编号>` → `claudam:tenant=<编号>`）；最后按原样重建子网 `POST /cluster/sdn/vnets/{vnet}/subnets`：`subnet=<网段>`、`type=subnet`、`gateway`、`snat` | 换区域要求暂存里没有子网，子网的编号带区域名（07 第 2.28 节） |
| 3 | `ccplat`：删子网；`DELETE /cluster/sdn/vnets/ccplat`；`POST /cluster/sdn/vnets`：`vnet=plat`、`zone=claudam`，`isolate-ports`、`vlanaware` 同 `ccplat`，别名同上；`POST /cluster/sdn/vnets/plat/subnets`，同 `ccplat` 的子网 | 同一个网段不在两张网上并存（07 第 2.28 节） |
| 4 | `DELETE /cluster/sdn/zones/cczone` | 区域里还有 VNet 时 PVE 拒删，所以放最后 |

然后照第 4.2 节第 5 到 9 步：预看差异、一次应用、等本节点的重载任务、核对 `vmbr0`、核对网桥（挪了区域的 VNet 和 `plat` 在内核里）。`ccplat` 是「可以留下的」（第 4.2 节最后）：接入点的网卡还挂在它上面，ifupdown2 这一次不删它，第 9 步不核它，由第 15.4.3 节清理。第 5 步里「本次要动的 VNet」是挪的全部 VNet、`ccplat` 和 `plat`；`ccplat` 整段被删的行不查（第 4.2 节第 5 步的第二个例外）。预看能看到的改动只有三样：`ccplat` 整段删掉、`plat` 一段加上（还不带地址，地址行来自已应用的子网，07 第 2.20 节）、各组 VNet 的 `alias` 行换了前缀；`gwout` 那一段一字不变（07 第 2.28 节）。嵌套 PVE 上实测如此（07 第 2.31 节）。

断网（07 第 2.31 节，嵌套 PVE 实测）：应用之后内核里 `ccplat` 和 `plat` 都在、都带平台网段的网关地址，两条同网段的路由里 `ccplat` 的在前；接入点还在 `ccplat` 上，照常通。接入点的网卡换到 `plat` 的那一刻起，宿主机回接入点的包还走 `ccplat` 那条路由（上面没有端口了，路由标 `linkdown`，内核照样用），接入点不通；再一次重载删掉 `ccplat` 之后恢复。所以第 15.4.3 节把换网卡和清理 `ccplat` 紧挨着做，断开的时间是这一次应用加节点重载的时间（嵌套 PVE 软件模拟里一次应用连重载 15 到 23 秒，真机上没量过）。网关在 `gwout` 上，`gwout` 的网桥和地址不变、不重建，各组不断。

崩溃：事务里的崩溃按第 4.2 节的崩溃恢复回滚，下一轮从头再做；应用发出之后的崩溃，恢复时等完重载、核对 `vmbr0`，下一轮看到旧区域已经不在，按第 4.3 节照常核对。注入点：`sdn.lock`、`sdn.write`（第一个、中间一个、最后一个写）、`sdn.apply` 的 `:pre`、`:sent`、`:done`，`sdn.apply` 另有 `:tracked`（只有它返回任务号）。

#### 15.4.2 资源池

| # | 做什么 | 接口 | 操作名 |
|---|---|---|---|
| 1 | 建新家族的三个池 | `POST /pools` | `host.pools` |
| 2 | 旧家族的每个池（`cc-work`、`cc-gw`、`cc-tpl`）里的每台 VM，挪到对应的新池 | 先 `GET /pools?poolid=<旧池>` 读成员；`PUT /pools`：`poolid=<新池>`、`vms=<VMID>`、`allow-move=1`，一次一台 | `host.pools.move` |
| 3 | 旧池里没有 VM 了就删 | `DELETE /pools?poolid=<旧池>` | `host.pools.delete` |

挪之前先读：VM 已经在新池里就跳过（PVE 对已是成员的报错，07 第 2.30 节），所以第 2 步发出之后崩溃，重做时不会再挪一次。旧池里还有存储、网络资源或子池：不删，`PoolsReady` 为假，`Blocked`，原因 `LegacyPoolNotEmpty`，消息写明是什么；拿走之后自己继续。已销毁的 VM 留在池的记录里，PVE 删池时不算。各请求都是同步的，注入点是 `:pre`、`:sent`、`:done`。池只是归类，挪池不碰 VM 本身。

#### 15.4.3 VM（`ObjectsMigrated`）

`sdn.zone` 是旧家族时恒为真，不读不写。新家族时看每台带归属标记（哪个家族的都算）的 VM 还有没有要改的（下表），再看内核里还有没有 `ccplat` 网桥（本机 `ip -j link show`）；都没有就为真（从没用过旧家族的宿主机也是这样）。有要改的 VM 时，旧区域还在或 `plat` 网桥还没在内核里出现：为假，`InProgress`，消息写明在等 SDN；之后改：

| VM | 改什么 |
|---|---|
| 全部 | 标记是旧家族的：`description` 的前缀 `cc:` 换成 `claudam:`，后面一字不差（工作 VM 交付过的标记照样是交付过的，第 7.4 节） |
| 网关 | `name` 是 `cc-gw-<编号>` 时换成 `claudam-gw-<编号>`；`tags` 是 `cc-gw` 时换成 `claudam-gw` |
| 模板 | `cc-tpl-<模板名>`、`cc-tpl` 同样换 |
| 接入点 | `cc-ap`（名字、标签）同样换；接在 `ccplat` 上的网卡（`net0`）的 `bridge=ccplat` 换成 `bridge=plat`，其余（MAC、`firewall=1`）不变 |
| 工作 VM | 只改 `description`。名字和标签不改，交付了的、没交付的都不改：名字是 cloud-init 的主机名（07 第 2.28 节）。还没建的工作 VM 建的时候就是新家族的名字（第 15.2 节） |
| 网关、接入点的 VM 防火墙 | 规则的注释以 `cc:` 开头的换成 `claudam:`，规则本身不变；写法同第 4.5 节，先在上面按顺序加一遍，再自下而上删掉下面的旧规则（默认策略是丢弃，中间不放开）。地址集合和选项不动。这样写到一半崩溃，读到的是「上面几条新注释的 + 全部旧的」或「全部新的 + 下面几条旧的」；重做时认出这两种形状，按原来的那一份重写，不会多出重复的规则 |

名字和标签只在等于旧家族的那个值时才换，别的值（人改过的）不动。一台 VM 的 `description`、`name`、`tags`、`net0` 用一次 `PUT /nodes/{节点}/qemu/{vmid}/config` 写完，带上读配置时的 `digest`，其间配置被别人改过 PVE 就拒绝，下一轮重读（`host.migrate.vm`；`name`、`description`、`tags` 立即生效，`net0` 对运行中的接入点是热插，07 第 2.30 节）；防火墙规则走 `host.migrate.fw`，每个写之前核对这台 VM 还带着同一个标记。都是同步请求，注入点 `:pre`、`:sent`、`:done`。带锁或有活动任务的 VM 这一轮不碰，条件为假、`InProgress`，消息写明在等什么（第 4.1 节）。

先后：每台 VM 先改 VM 防火墙的注释、再写配置；接入点排在所有 VM 的最后。接入点的配置一写完（网卡已在 `plat`），紧接着清理 `ccplat`（第 4.2 节最后：内核里还有、上面没有网卡，就再做一次不带写的 SDN 事务），中间不做别的事，把断开的时间压到一次应用加节点重载（第 15.4.1 节「断网」）。别的 VM 带锁时照样先做接入点和清理，再报进行中；接入点自己带锁时这一轮不清理（它的网卡还在 `ccplat` 上）。没有要改的 VM、内核里还有 `ccplat` 时（例如换网卡之后、清理之前崩溃过），直接清理。

清理之后 `ccplat` 还在：上面挂着别的网卡（不是 agent 放上去的）时为假，`Blocked`，原因 `BridgeNotRemoved`，`details` 写网桥和网卡，不重载，网卡拿走之后下一轮自己清理；没有网卡却还在时暂时失败，同一个原因，按重试预算退避再试，用完为 `RetryBudgetExhausted`。清理那次事务自己的失败照第 4.2 节（`PendingNetworkChanges`、`ForeignPendingSDNChanges`、`ApplyFailed`、`UplinkChanged`）。注入点：清理那一次的 `sdn.lock`、`sdn.apply` 的 `:pre`、`:sent`、`:done`，`sdn.apply` 另有 `:tracked`；它是迁移里的第二次 SDN 事务。

宿主机在 SDN 应用之后、接入点换网卡之前重启过（没在嵌套 PVE 里试过）：开机时 `ccplat` 不再建（配置里没有了），接入点开机自启失败（网卡接的网桥不存在，VM 起不来，同第 4.2 节最后一段「未应用的 VNet 上 VM 起不来」），停着。它不带锁、没有活动任务，`ObjectsMigrated` 照常改它的配置：停着的 VM 换网卡不是热插，直接写进配置。内核里没有 `ccplat`，不用清理。接入点由接入点控制器的健康纠正启动（第 14.6 节，`health.ap.start`，事件 `ACCESS_POINT_RESTARTED`）：它看到接入点停着就启动；网卡换过去之前启动失败，失败不算一次纠正、不计抖动，换过去之后的下一次健康检查就起来了。`ObjectsMigrated` 不自己开机。

完成判据：没有带旧家族标记的 VM；网关、模板、接入点的名字和标签都不是旧家族的那个值；接入点的网卡不在 `ccplat`；网关、接入点的 VM 防火墙里没有 `cc:` 开头的注释；内核里没有 `ccplat` 网桥。做完之后这一步的输入不再变，以后不再看。

组和接入点自己的健康检查不比注释（VM 防火墙的摘要不含注释，第 5.5 节），标记两种前缀都认，所以迁移的这几步之间它们不会去「纠正」；以后它们因为别的原因重做某一步时按新家族写，和这里的结果一样。

#### 15.4.4 nat 表

不归 HostConfig。家族一换，接入点控制器只认 `CLAUDAM-AP` 为在位（第 15.2 节）；它的健康纠正（第 14.6 节，`health.ap.dnat`）先写新链和挂钩，再摘旧挂钩、删旧链，记一次 `ACCESS_FORWARD_RESTORED`。`plat` 的转发开关是 1 之前不写（第 14.4 节），所以这一段总在 SDN 那一段之后。转发的目标地址不变，旧链在的那一会儿照常把端口转给接入点。

#### 15.4.5 宿主机防火墙

规则的注释不进规则摘要（第 9.1 节），这一代 `HostConfig` 不改摘要，所以控制面不会自己发事务。迁移之后负责人照常点一次「应用防火墙」（`FirewallApply`，03 第 3.3 节）：第 9.3 节第 3 步比较规则时连注释一起比，注释不同的规则先在它的位置上加新的，最后删掉多出来的旧的；规则本身不变，事务照常有回退和确认。事务之前，新家族的宿主机上规则的注释还是 `cc:` 开头时，`status.firewall.pendingChange` 为真（02 第 2.2 节）。

#### 15.4.6 控制面的前提

见 03 第 4.3 节 `migrate-objects`：宿主机已接入、可写；`HostConfig` 是旧家族；agent 的结构修订号不低于 5、升级已确认；这台宿主机的 `HostConfig` 收敛在当前代（`observedGeneration` 等于 `generation`，步骤条件都为真）；这台宿主机上没有在路上的组、接入点、模板（阶段在开通、更新、删除、建模板的中间，或者声明还没下发、还没收敛）。不满足返回 409，不发声明。

#### 15.4.7 在嵌套 PVE 里演练 SDN 这一段

上真机之前，SDN 这一段先在沙箱的嵌套 PVE（`docs/reference/sdn-lab/`，快照 `old-family`）里演练（06 第 3 节 M11 验收表）。演练用的程序只在构建标签 `sdnrehearse` 下编进来，装到真机上的程序里没有它：

```sh
# 在开发机上交叉编译
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags sdnrehearse -o sdnrehearse ./test/sdnrehearse
# 拷到嵌套 PVE 的节点上，在那里以 root 运行（它要读本机的 /etc/network/interfaces.new、
# /etc/pve/sdn/.lock，跑 ip -j）。令牌是有 SDN.Allocate、SDN.Audit、Sys.Audit 的 API 令牌，
# 格式 USER@REALM!TOKENID=SECRET，放在只有 root 能读的文件里
./sdnrehearse -node <节点名> -token-file /root/rehearse-token -fingerprint <8006 证书的 SHA-256 指纹> \
  -public-address <vmbr0 的地址> -dry-run      # 只列出要做的写，不动 SDN
./sdnrehearse -node <节点名> -token-file /root/rehearse-token -fingerprint <…> -public-address <…>
# 接入点那一段：把 VM <vmid> 接在 ccplat 上的网卡换到 plat，紧接着清理 ccplat（第 15.4.3 节）
./sdnrehearse -node <节点名> -token-file /root/rehearse-token -fingerprint <…> -public-address <…> -ap-vmid <vmid>
```

另有 `-wan-bridge`（缺省 `vmbr0`）、`-endpoint`（缺省 `https://127.0.0.1:8006`）。它先打印现状（SDN 对象；内核里的平台网桥、各自的地址和挂着的网卡；平台网段的路由），再核对一次 `vmbr0`，再按第 15.4.1 节算出事务、逐条打印要做的写（不含令牌）；被拒的情形（上表）打印原因码后以 1 退出，什么都不写。带 `-ap-vmid` 时 `-dry-run` 还打印那台 VM 网卡要改成什么。

不带 `-dry-run` 时它按第 15.4.1 节做一次事务（含第 4.2 节的全部检查；SDN 已经迁过就跳过这一步），然后核对：区域、VNet 都是新家族的，`plat`、`gwout` 在内核里、有网关地址，`vmbr0` 不变。`ccplat` 这时还在内核里是对的（网卡还挂着，第 15.4.1 节），程序打印它上面挂着谁。带 `-ap-vmid` 时接着做接入点那一段，走 `ObjectsMigrated` 的同一份代码：读这台 VM 的配置，带锁或有活动任务就停下报进行中；把接在 `ccplat` 上的网卡换到 `plat`（一次 `PUT …/config`，带读到的 `digest`，操作名 `host.migrate.vm`），紧接着第 4.2 节最后的清理（再应用一次 SDN），最后要 `ccplat` 从内核里消失，并打印从改配置到清理做完的用时。`ccplat` 上还挂着别的网卡时清理不重载，打印 `BridgeNotRemoved` 和网卡名，以 1 退出；拿走之后再跑一次同样的命令就接着清理（网卡已换过的不再写）。退出码 0、最后一行 `== verified` 表示核对通过。内核的读法是 agent 的（`ip -j link show`），程序另外读 `/sys/class/net/<网桥>/brif` 对照，两边不一致就不算通过（07 第 2.31 节「待核」的那一条就在这里核）。它用自己的临时本地库，不碰 agent 的；不碰资源池，除了 `-ap-vmid` 那台 VM 的网卡不改任何 VM。令牌：带 `-ap-vmid` 时还要 `VM.Audit`、`VM.Config.Network`（agent 的令牌都有）。

在 `docs/reference/sdn-lab/` 的实验室里跑一遍（从快照 `old-family` 起，占位 VM 900 是接入点，命名空间 `apns` 的 `veth9001i0` 替它的系统收发，`NOTES.md`）：`sh rehearse.sh harness`（程序先在开发机上按上面交叉编译到实验室缓存目录的 `bin/sdnrehearse`，`NOTES.md`「怎么用」）。它依次：程序带 `-ap-vmid 900 -dry-run`；程序只做 SDN 这一段，之后探测（`ccplat` 留着、`apns` 照常通）；`apns` 挪到 `plat`（`lab probe move plat`，这时 `apns` 不通，和真机上接入点换网卡之后、清理之前一样），探测；程序带 `-ap-vmid 900`，之后探测（`ccplat` 已不在内核里、`apns` 恢复）；最后读 nat 表。`sh rehearse.sh harness --swap` 另走拒绝重载的那条路：挪 `apns` 之前先跑一次带 `-ap-vmid 900` 的程序，VM 900 的网卡换过去了，但 `veth9001i0` 还在 `ccplat` 上，程序报 `BridgeNotRemoved`、退出码 1、不应用；挪走之后再跑一次就过（网卡已换过，不再写）。

演练要看的：应用之后 `vmbr0` 不变、各组的网桥一直在、`gwout` 的地址和 SNAT 不变、`plat` 有地址；接入点换到 `plat`、清理之后能通，`ccplat` 不在内核里，平台网段只剩 `plat` 一条路由。nat 表里两个网段的 SNAT 和连接跟踪分区规则不会变成一份：每次应用都把各段的 `post-up` 再跑一次（07 第 2.16 节），清理那次另跑一次 `ccplat` 的 `post-down`，删掉一份；实测迁移前各 3 份，清理之后 `gwout` 的网段 5 份、`plat` 的网段 4 份（07 第 2.31 节）。这些规则一模一样，第一条命中就结束，不影响转发。

### 15.5 布局的迁移

方案第 5.3 节，03 第 4.3 节的 `POST /api/v1/hosts/{h}/migrate-layout`（第三档）。控制面用自己的 SSH 密钥以 root 登录（和重装一样，第 10.4 节），按下表的八步把旧布局换成第 1、2 节的新布局。每一步先看现状，做过的跳过，所以断在任何一处都可以整个重来，重来时从断的地方接着往前做。和接入、重装、试写探测共用一把锁（一台宿主机同时只跑其中一个）。进度在宿主机的 `enrollment.step`（`MigrateLayout/<步骤>`），结果是事件 `CP_HOST_LAYOUT_MIGRATED` 或 `CP_HOST_LAYOUT_MIGRATION_FAILED`（02 第 8 节）。

下表的 `旧`、`新` 指旧布局和新布局的名字（第 15.1 节）：`/etc/cc-agent` 和 `/etc/claudam-agent`，余类推。远端的命令是固定的字符串，放进去的只有常量路径、读回来校验过的版本号、角色名、ACL 路径；文件内容经标准输入。

| # | 步骤（`enrollment.step`） | 做什么 | 看现状、跳过 |
|---|---|---|---|
| 1 | `Preconditions` | 控制面先查（不满足时接口回 409，不动宿主机）：已接入；agent 最后一次 `/v1/info` 报的 `schemaRevision` 不低于 4；这台宿主机没有在跑的接入、重装、试写探测、布局迁移、agent 升级、防火墙确认流程。再经 SSH 在现有的目录里查（不满足就停，宿主机上什么都不动）：`current` 和 `last-confirmed` 指向同一个版本（不在试用期）；`fw-tx/pending` 不存在；没有在跑的 `cc-upgrade-*`、`claudam-upgrade-*` 单元（`systemctl list-units --state=active,activating,deactivating,reloading`）；`/etc/network/interfaces.new` 不存在；有 `pvesh`，`perl -MJSON::PP -e 1` 能跑（第 2 步要用，07 第 2.28 节） | 每次都查 |
| 2 | `Identity` | 建新的 PVE 身份，命令同第 3.1 节，名字是新的：角色 `ClaudamAgent`，权限取旧角色 `CCAgent` 现在的权限（`GET /access/roles` 读回）；用户 `claudam-agent@pve`；ACL 照抄旧用户 `cc-agent@pve` 的每一行（同样的路径、`propagate`，角色 `CCAgent` 换成 `ClaudamAgent`，别的角色照抄），旧用户一行都没有（包括第 8 步已经删了它）而新用户也一行都没有时，按第 3.1 节授 `/`；令牌 `agent`（`privsep 0`）。令牌的秘密不回控制面：`pvesh create /access/users/claudam-agent@pve/token/agent --privsep 0 --output-format json` 的输出在宿主机上直接经管道交给一段固定的 `perl -MJSON::PP` 脚本，它只往文件里写一行 `claudam-agent@pve!agent=<秘密>`，写进现有的 etc 目录（这时是旧的）里的 `pve-token.claudam-new`（0400）；出错只打印固定的一句，不带收到的内容 | 新角色在且权限等于旧角色的，跳过（旧角色已经没了的，新角色在就算）；新旧角色都没有，停。用户、每一行 ACL 在的跳过。令牌在且有文件存着它的（`pve-token.claudam-new`，或 `pve-token` 里 `=` 前面是 `claudam-agent@pve!agent`），跳过；令牌在而没有文件存着，删掉重建（同第 3.1 节）。认文件只读 `=` 前面的令牌名，不读秘密 |
| 3 | `StopAgent` | `systemctl disable cc-agent.service`、`systemctl stop cc-agent.service`。从这里到第 7 步 agent 不在跑，宿主机上的 VM 照常运行，防火墙不变。一并 `disable`：迁移途中宿主机重启的，旧 agent 不会对着搬走了一半的目录起来（它的 `ExecStartPre` 会重新建出 `/var/lib/cc-agent`，第 4 步重来时就成了「两个都在」）；退回时再 `enable` | 旧单元的文件不在（第 6 步做过）就跳过；文件在就照样 `stop`（对停着的单元不做事；在自动重启间隙里的也停住），已经不启用的不再 `disable` |
| 4 | `MoveDirs` | `mv` 三个目录：`/etc/cc-agent`、`/var/lib/cc-agent`、`/opt/cc-agent` 改成新名字（各在同一个父目录下改名，原子的）。每个版本目录里的 `cc-agent`、`cc-agent.sig` 改名为 `claudam-agent`、`claudam-agent.sig`。`current`、`last-confirmed` 是指向旧目录下版本目录的绝对路径，按同一个版本号重新指到新目录下。`/usr/local/lib/cc-agent` 不在这一步搬：旧单元要用它里面的脚本，留到第 6 步 | 每个目录：只有旧的就改名，只有新的就跳过，两个都在就停（要人看）。程序：两个名字都在而内容相同的删掉旧的，不同的停。链接已经指向新目录的跳过 |
| 5 | `InstallUnits` | 装新的回退脚本到 `/usr/local/lib/claudam-agent/`、新的三个单元（和接入时同一份，第 2 节）。重写 `agent.yaml`：原样留一份 `agent.yaml.cc-agent`；只改 `tokenFile`、`dataDir`、`releaseDir` 三行，旧目录下的路径换成新目录下同名的路径（`tokenFile` 成为 `/etc/claudam-agent/pve-token`），开头的注释换一行，别的字节不动；文件里还有别处写着旧目录的、`node` 不是这台宿主机的，停。换令牌文件：`pve-token`（旧令牌）改名为 `pve-token.cc-agent`，`pve-token.claudam-new` 改名为 `pve-token`。`systemctl daemon-reload`，`systemctl enable claudam-fw-guard.service` | 内容相同的文件不重写。`agent.yaml` 里已经没有旧路径的跳过。`pve-token.claudam-new` 不在就不换；在的话它总是第 2 步最新建的令牌：`pve-token` 里是旧令牌的先改名为 `pve-token.cc-agent`（已经有这个文件的停），再用 `pve-token.claudam-new` 替换 `pve-token`（上次断在两个改名之间、`pve-token` 已经不在的，也是这一步）。最后核 `pve-token` 的令牌名是新的 |
| 6 | `RemoveOldUnits` | `systemctl disable cc-fw-guard.service`（`cc-agent.service` 第 3 步已经停用；两个都只对文件在、还启用着的）；把旧的三个单元文件（`cc-agent.service`、`cc-agent-rollback.service`、`cc-fw-guard.service`）和 `/usr/local/lib/cc-agent` 挪进 `/var/lib/claudam-agent/layout-migration/`（不在 systemd 看的目录里，留着退回用，第 8 步删）；`systemctl daemon-reload`。`cc-smt-off.service`、`00-cc-hardening.conf`、`90-cc.conf` 不动：agent 在新布局上自己换（第 15.1 节最后一行） | 旧单元文件、旧脚本目录不在的跳过 |
| 7 | `Start` | 先在宿主机上跑 `claudam-agent probe --no-egress`（只读，按新的 `agent.yaml` 用新令牌），`node` 是这台宿主机、`token.permissions` 是 `Pass` 才往下（新令牌能用、权限齐，才能删旧身份）。再 `systemctl enable claudam-agent.service`、`systemctl start claudam-agent.service`，用钉住的证书连 9443 读 `/v1/info`（最多等 90 秒，同第 10.1 节第 10 步）：`node`、`hostNumber` 对得上，`schemaRevision` 不低于 4，`storeId` 等于控制面记的（同一个本地库，数据目录搬对了），`layout` 是 `claudam-agent`（03 第 2.1 节；这个字段之前的 agent 不报，不报时只核前几项）。连不上的等到 90 秒；连上了而对不上的立即算失败 | `start` 对在跑的单元不做事，所以重来时不会重启已经迁好的 agent |
| 8 | `RemoveOldIdentity` | 删掉为退回留的东西：`layout-migration/`、`agent.yaml.cc-agent`、`pve-token.cc-agent`。再删旧的 PVE 身份：令牌（`pvesh delete /access/users/cc-agent@pve/token/agent`，连 `token.cfg` 里的秘密一起删，07 第 2.28 节）、用户（连带删它的 ACL）、角色 `CCAgent` | 不在的跳过 |

**退回。** 第 3 到 7 步里哪一步失败，控制面另开一条 SSH 连接，倒着把做过的退回去；第 1、2 步失败时 agent 一直在跑，没什么要退；第 8 步失败不退（新 agent 已经核过），重来即可。退回之前先看能不能退：旧单元的文件（原处或 `layout-migration/` 里）、旧脚本、旧的 `agent.yaml`（`agent.yaml.cc-agent`，或者还没写进新目录名的 `agent.yaml`）、旧令牌（`pve-token.cc-agent`，或者令牌名不是新的 `pve-token`）都要在，缺一样就不退（退了也起不来），事件里写明。顺序：

| # | 退什么 | 做法 |
|---|---|---|
| 7 | 新单元 | 新单元的文件在就 `systemctl disable`、`stop claudam-agent.service` |
| 6 | 旧单元和旧脚本 | 从 `layout-migration/` 挪回原处（原处已有的不动，留在 `layout-migration/` 里）；`layout-migration/` 空了就删掉 |
| 5 | 新单元、新脚本、`agent.yaml`、令牌文件 | `systemctl disable claudam-fw-guard.service`，删掉新的三个单元文件和 `/usr/local/lib/claudam-agent`；`agent.yaml.cc-agent` 挪回 `agent.yaml`；有 `pve-token.cc-agent` 的：`pve-token`（新令牌，且没有 `pve-token.claudam-new`）改回 `pve-token.claudam-new`，`pve-token` 不在了就把 `pve-token.cc-agent` 改回 `pve-token`；`systemctl daemon-reload` |
| 4 | 目录、程序名、链接 | 三个目录改回旧名字（旧名字已经在的不动）；程序和签名改回 `cc-agent`；`current`、`last-confirmed` 按版本号指回旧目录 |
| 3 | 旧 agent | `systemctl daemon-reload`，`systemctl enable cc-agent.service cc-fw-guard.service`，`systemctl reset-failed cc-agent.service`，`systemctl start cc-agent.service`；再用钉住的证书读 `/v1/info`（最多等 90 秒），记下旧 agent 答没答 |

第 2 步建的新身份和 `pve-token.claudam-new` 留着，重来时直接用。第 7 步里新 agent 已经起来过的，它按新布局写的 SSH 加固、sysctl、关超线程文件可能已经在了，旧的被它删了（第 15.1 节）：内容和旧的一样，旧 agent 照常写回自己的那份，两份并存无害，迁过之后新 agent 再删旧的。退回本身也可能断在半路：这时宿主机停在新旧之间，agent 可能不在跑，重新调迁移接口，往前做完。

**事件。** 成功：`CP_HOST_LAYOUT_MIGRATED`（Info），`details` 带改了东西的步骤（全都做过的一次是空列表）和新 agent 的 `/v1/info`（版本、修订号、`layout`）。失败：`CP_HOST_LAYOUT_MIGRATION_FAILED`，`details` 带停在哪一步、错误、退没退（`rolledBack`）、退回的错误、退回后旧 agent 答没答（`agentAnswers`）；退回成功且旧 agent 答了的是 Warning，否则（宿主机上可能没有 agent 在跑）是 Critical。都不带令牌的秘密、`agent.yaml` 的内容。

**迁移途中 claudam-control 重启的**，宿主机可能停在半路、agent 不在跑，宿主机的阶段不变、`enrollment.step` 停在那一步：重新调这个接口，往前做完。

迁过之后，第 15.1 节里「旧布局」的那些规则对这台宿主机不再适用：重新接入、带「重签证书」的重装照常能做。

## 变更记录

2026-12-09：首版，随 v0.4 设计包。

2026-12-09：开工前补细节（10 第 7 节）。第 4.4 节给建模板的安装命令加硬超时；第 8.3 节写明配置光盘的生成方式待 M4 开头验证后定。

2026-12-09：实现 M1 时补：第 1 节加 `/etc/cc-agent/tls/agent-ca.crt`。续期接口要核对新证书「由 agent CA 签发」，宿主机上原先没有这个 CA 的证书。

2026-12-09：实现 M2 时改：第 3.1 节的四步改用 `pvesh` 直接调对应接口（与 `pveum` 同权，但输出是有文档的接口返回结构，见 07 第 2.1 节）。

2026-12-09：实现 M2 时改：第 9.2 节加 `host.fw.path`（回退脚本不解析 `agent.yaml`，也不靠主机名推断节点名）。第 9.4 节第 5 步由「让 pve-firewall 立即重读配置」改为「等它的 10 秒周期生效」。核对源码发现它没有重读命令，重启会先清规则（07 第 2.1 节）。

2026-12-09：实现 M2 时补：第 11 节写明 `trial.json`、`failed.json` 的格式（回滚脚本不带 JSON 解析器）和两个链接的形式。

2026-12-09：实现 M2 时补：第 10.1 节第 9 步写明录制的取回方式；第 10.3 节写明 `--record` 的文件内容和脱敏规则。

2026-12-09：实现 M3 时补：第 9.1 节写明规则摘要取哪些选项、别名和规则字段，以及缺省值。

2026-12-09：实现 M3 时改：第 9.3 节第 7 步改为先写 `result` 再停定时器，消除两步之间崩溃时的空档。

2026-12-08：实现 M3 时补：第 4.2 节写明崩溃恢复按 `sdn_tx` 的三种状态处理（不用 `force` 放锁）、`vmbr0` 不对时停止改动的范围与解除方式、第 5 步差异检查的做法。

2026-12-08：实现 M3 时补：第 12.1 节写明两个前提、「失败」一行按失败种类分开处理（只查授权密钥文件里有可解析的公钥；主配置要包含片段目录）、写入与检查的顺序（`sshd -t` 不通过就恢复原片段、不重新加载）和各失败的原因码；第 12.2 节补 `kernel.smt` 为 `On` 时的做法；第 1 节补受管文件覆盖前的原件备份。

2026-12-08：实现 M3 时补：第 9.6 节写明 `Drifted` 状态下规则又等于基线时回到 `Confirmed`，巡检不碰进行中的事务。

2026-12-08：实现 M3 时补：第 10.3 节写明试写的步骤、临时对象的名字、它自己的本地库和中断后的清理。

2026-12-08：实现 M4 时补：第 4.4 节把清理命令单列为 `tpl.seal.clean`，卸光盘时一并删 `net0`，临时 VM 用由 VMID 算出的固定 MAC；第 8.6 节写明直接进 `Failed` 的两种校验不符、安装命令的退出码、重启后半成品的处理和制品清单的来源。

2026-12-08：实现 M5 时补：第 4.5 节加「实现时定下的几处细节」（开通位等待时的阶段、网卡与 MAC、密码哈希的比较、VM 防火墙的改法与摘要、自检结论的保持与 `details`、出口 IP 查重的范围、删除的计数与失败）。

2026-12-08：实现 M6 时补：第 4.7 节加「实现时定下的几处细节」（何时评估、慢巡检单独循环、`ProxyHealthy` 的计数、网关不见了与停了的纠正、`ConfigInSync` 比的范围、工作 VM 电源的纠正顺序、带锁的 VM、暂停时只观察、孤儿的判定与消失事件、宿主机只报告项的读法和阈值）。原设计没给磨损、空间、证书的阈值。

2026-12-08：实现 M6 时补：第 4.8 节加 `Reboot`、`UpgradePackages` 的实现细节（「忙」的范围、最小间隔跨重启怎么算、维护状态、等待重启的上限、升级单元的命令与跟踪）。

2026-12-08：实现 M7 时补：第 11 节写明旧版本打开较新的本地库时照常使用、新加的列要可空或带缺省值（原实现遇到较新的库拒绝启动，回滚后起不来）。

2026-12-09：R1 后补：第 4.7 节加「磁盘健康的读法」：直接读块设备只到 RAID 卡的虚拟盘，要经任一块虚拟盘逐个试 `megaraid,N` 读出全部物理盘，按物理盘判断；SATA 盘的磨损取 `Media_Wearout_Indicator`（07 第 2.5 节）。`CertificateValid` 的 `ExpiringSoon` 改为不足 14 天（续期已改为不足 30 天）。

2026-12-09：负责人同意：第 10.3 节写明试写由控制面经 SSH 启动（《03》第 4.3 节 `probe-trial`），和接入、重装互斥，和运行中的 agent 经 SDN 锁互不覆盖。

2026-12-09：R2 后补：第 4.2 节第 5 步写明预看差异的格式；第 4.6 节删除流程第 6 步写明防火墙文件由 PVE 自己删；第 13 节第 2、8、9、10 项记结论（07 第 2.6 节）。

2026-12-09：第 13 节第 9 项补：应用 SDN 没有改写 `/etc/frr/frr.conf`（07 第 2.6 节）。

2026-12-09：负责人定（R3 前）：第 12.1 节加「声明允许密码登录」一行：`ssh.passwordAuthentication` 为 `true` 时 SSH 段不动 `sshd`，条件为假（`PasswordAuthAllowed`）。

2026-12-09：R3 后补：`SDNReady` 的观察改为用本机 `ip -j addr show dev <网桥>` 核对网关地址；第 4.2 节第 9 步写明 PVE 网络接口只用来看网桥在不在。原实现读 PVE 网络接口的 `cidr`，真机上核对一直不满足（接口返回内容待核），导致反复应用（07 第 2.7 节）。

2026-12-09：第 4.2 节第 9 步和 `SDNReady` 一行：PVE 网络列表对 VNet 只有 `type: vnet`、不带地址，由待核改为已核（07 第 2.7 节）。

2026-12-09：第 13 节第 4、6 项记 R3 的结果（07 第 2.7 节）。

2026-12-09：`Admitted` 一行的线程数改读本机 `/sys/devices/system/cpu/online`；第 13 节第 4、6 项已核（07 第 2.7 节）。

2026-12-09：第 2 节「连续启动失败」一行更正：systemd 257 每次崩溃都触发 `OnFailure`，试用期内崩溃一次就会回滚（07 第 2.8 节）；是否改为只在进入失败状态时回滚，待定。

2026-12-09：负责人定接受「试用期内崩溃一次即回滚」：第 2 节「连续启动失败」一行去掉待定，第 11 节回滚入口按实际行为改写（08 第 6.9 条）。

2026-12-09：R4 后补：第 9.3 节第 3 步写明新建规则落在第 0 位、用 `moveto` 移到目标位置；第 9.1 节别名读回时补回 `/32`；`GatewayFirewalled` 一行写明 VM 规则倒着新建（07 第 2.9 节）。

2026-12-09：第 9.6 节写明巡检先收尾定时器回退的事务（R4 不确认演练发现 agent 只在启动时读 `result`，07 第 2.9 节）。

2026-12-09：第 9.3 节第 4 步、第 13 节第 7 项按 R4 补上内核规则的字样和已核的部分。

2026-12-09：网关实验发现「服务起不来时还原」只看 OpenRC 状态不成立：第 6.2 节写明「起来了」的判断（端口由 sing-box 在听，最长等 20 秒），第 6.3、6.6 节同用这个判断，第 6.8 节加一行。

2026-12-09：第 4.4 节写明上传配置光盘时文件名只放在文件段里（R5 撞上，07 第 2.10 节）。

2026-12-09：第 13 节按 R5 的结果更新第 2、11 到 16 项；第 15 项改到开通第一组验证。

2026-12-09：第 5 节 `WorkBooted` 与第 7.2 节：cloud-init 退出码 2 而只有 `DEPRECATED` 一类时算通过（R6 撞上，07 第 2.11 节）。

2026-12-09：第 7.3 节 `privateBlocked` 改判据（连上后对方立刻关闭算到不了），`sshd` 改用 `sshd -G`（R6 撞上，07 第 2.11 节）。

2026-12-09：第 6 节补 `input-data` 只能放 ASCII，`ccgw apply` 的 JSON 转义非 ASCII 字符（07 第 2.1 节）。

2026-12-09：第 13 节按 R6 的结果更新第 10、14、15、17 到 20 项（07 第 2.11 节）。

2026-12-09：第 6.1 节加 `/etc/conf.d/chronyd`（`-F 2`），`ptp_kvm` 与 `chrony.conf` 两行记 R6 实测；第 13 节第 14 项更新（07 第 2.1、2.11 节）。

2026-12-09：第 13 节第 14 项已核（07 第 2.11 节）。

2026-12-10：第 4.2 节第 5 步改为只看差异里加的行和删的行。原来连上下文行也算，R7 里新组的 VNet 名排在已有的组前面，上下文带出了已有那一组的名字，被误判为改动了别人（07 第 2.12 节）。

2026-12-10：第 4.5 节「开通位」写明占着开通位的组什么时候让出：这一轮步骤还在跑也算占着。原来只看已发布的阶段，R7 里第一轮步骤跑到一半时开通位被另一组拿走（07 第 2.12 节）。

2026-12-10：第 4.5 节「开通位」写明让出时只叫醒在等的组；用完重试次数的组等开通位时仍是 `Failed`。原来叫醒全部组，停住的组会无间隔地空转（07 第 2.12 节）。

2026-12-10：第 13 节第 17 项记 R7 结果：网关之间不通，已核（07 第 2.12 节）。

2026-12-10：第 6.5 节 `ccgw selfcheck` 加两条限时规矩：握手失败或 `tcp` 两个目标都不通后不再测后面的项；总时限 `--budget 135`，到点给 `Inconclusive`（`deadline`）。原来代理不应答时自检跑不完 150 秒（07 第 2.12 节）。

2026-12-10：第 13 节第 20 项记 R7 结果：密码哈希不进宿主机日志，已核（07 第 2.12 节）。

2026-12-10：第 4.7 节加「巡检的读数属于读的那一刻的网关配置」：`GatewayConfigured` 执行过后 `ccgw status` 读数作废、立即重读；`ProxyVerified` 通过时自检的连续计数清零、出口 IP 换成新的；作废后才写回的巡检结果丢掉。R7 换代理后误判配置漂移（07 第 2.12 节）。

2026-12-11：第 4.6 节写明额度记录的单调时间只和同一个进程的比（R8 第 4 步发现重启后旧记录又被算上）。

2026-12-11：R8 后定（负责人）：第 4.7 节网关不见了时先发布一次 `Updating` 再重建；网关开机不到 2 分钟时读到服务没起来不纠正；第 4.8 节 `Retry` 的 `DeleteQuota` 放行的那一次也记进额度（原写「不计」，代码一直是计的）。

2026-12-11：第 4.7 节写明比、写网关的 VM 防火墙之前先确认 VM 还在（R8 后核对时发现删掉的网关被写回了防火墙）。

2026-12-11：第 5.2 节磁盘限流的突发时长改写为实际约 120 秒（R9，对照 QEMU 源码；负责人定保留取值）。

2026-12-11：第 13 节第 21 项和网关实验表里 2048 条连接一行记 R9 的真机结果。

2026-12-11：第 13 节第 22 项记 R9 的结论。

2026-12-11：第 4.7 节加「PVE 自己在批量启停 VM 时不纠正电源」（R10 后负责人定：等开机的批量启动做完，最多 10 分钟）。

2026-12-11：第 13 节第 23 项记 R10 的结果。

2026-12-11：第 5.2 节记负责人的决定：R9 后磁盘限流取值都不变（含顺序写 160 MiB/s）。

2026-12-13：第 10.4 节写明重装装哪个版本：默认 agent 现在的版本，选项 `bundledVersion` 装控制面带的版本；都不走试用期。原写「上传新版本」，和 03 的「重装当前版本」不一致，代码按前者做（R12 第 8 步；负责人定）。

2026-12-13：第 4.1 节加「在等什么要看得到」：进行中时记下锁或活动任务，体现在步骤条件、`status.waiting`、5 分钟后的事件里（R12 第 1 步删除等了 16 分钟、状态里什么都没有；负责人定）。

2026-12-13：上线门槛核对（06 第 6 节）：第 13 节第 1、3、5 项补上已有的真机结论（来源是 07 第 2.5、2.6、2.11 节和 R10 重启），第 25 项写明还差什么。

2026-12-14：第 5.4 节工作 VM 的归属标记加 `delivered=<代次>`，第 7.4 节写明交付记在 PVE 上、本地库丢了时按它认领（上线门槛核对时发现：本地库丢了以后会对交付过的工作 VM 调用 Guest Agent）。

2026-12-14：第 9.5 节「本地库被重建」一行写明要等 `HostConfig` 到了再认领基线；第 4.7 节孤儿检查在没有 `HostConfig` 时不做（R12 后的 09 第 3.2 节演练发现：新库启动时基线没认领，8 组卡在 `WaitingForHost`；孤儿检查把所有对象报了一遍）。

2026-12-14：第 13 节第 7 项记为上线前接受的例外（开机守卫以容器里的核对为准）；第 24 项记为本期不适用；第 4.2 节「停止一切改动」指向《09》第 2 节新加的处置（负责人定）。

2026-12-14：加第 14 节「平台接入点」（08 第 5.11 到 5.13 条：VM 基线、VM 防火墙、步骤、删除与重建、健康纠正、账号、`ccap`、模板配方、隧道和负责人服务器的约定）。第 5.4 节加接入点的归属标记和防火墙备注；第 7.3 节末尾的「中转核对」改由接入点的控制器做；第 4.7 节孤儿判定认 `AccessPoint` 的 VMID；第 13 节第 24 项恢复为在范围内，加第 26、27 项。

2026-12-14：负责人把「外面怎么连到接入点」改选甲（08 第 5.12 条）：第 14 节改写，去掉隧道；加第 14.4 节「宿主机上的端口转发」（agent 自己的 nat 链 `CC-AP`，不走防火墙事务，待负责人定）；接入点的 VM 防火墙改为入方向放行 22、出方向只到中转口，并写明连接跟踪分区待核；健康纠正加端口转发的写回和从宿主机到接入点 sshd 的探测；`ccap` 去掉 `selfcheck`；第 5.4 节、第 13 节第 26、27 项跟着改。

2026-12-14：第 14.4 节按负责人读回的结果补：`iptables` 是 legacy 后端；全局转发开关是 0，写规则前要求 `vmbr0`、`ccplat` 自己的转发开关为 1，否则 `ForwardingDisabled`，agent 不改它；不碰 PVE 重复加的 SNAT。

2026-12-14：每组一个对外端口、接入点上每组一个 sshd、每组一把主机密钥（08 第 5.14 条）：第 14 节总图和开头改写；第 14.1 节内存说明；第 14.2 节入方向放行整段端口、接入点里按端口限速；第 14.3 节主机私钥不再是步骤的输入，`basePort` 变了连带重做的步骤；第 14.4 节一条规则匹配整段、DNAT 不改端口；第 14.5、14.6 节按组；第 14.7 节加删账号启停这一组的 sshd；第 14.8 节 sshd 配置拆成公共部分和每组一份，`ccap apply` 不带私钥、加 `listen.ports`，`ccap status` 按账号报指纹，`ccap account put` 带端口和主机私钥；第 14.9、14.10 节跟着改。

2026-12-14：第 14 节开头改为 08 第 5.11 到 5.15 条；第 14.4 节「不走防火墙事务」记为已定（08 第 5.15 条）；第 14.8 节改正 `ccap status` 输出大小的算法（约 52 KiB）。

2026-12-14：M8-01 沙箱结果：第 14.1、14.2 节连接跟踪分区和入站转发能并用（07 第 6.5 节 A10），退路不再需要；第 14.4 节加「怎么读回」，比对用 `iptables -S` 的规范写法。

2026-12-14：M8-01 沙箱结果：第 14.8 节每组的 OpenRC 服务是指向自带 sshd 服务脚本的链接，加 `/etc/conf.d/sshd.<编号>` 一行（关掉自动生成主机密钥）；账号名可以带大写字母，密码字段要显式改成 `*`；第 14.9 节模板建 `/usr/local/sbin`、不运行 `ssh-keygen -A`。

2026-12-14：第 14.1 节内存按沙箱的量写明（缺省 2048 MiB 不变）；第 14.2 节端口段写法、按端口限速的写法记为已核。

2026-12-14：第 14.1 节记下负责人定接入点内存缺省保持 2048 MiB。

2026-12-14：第 3.3 节、第 4.7 节 `RootLoginProtected`、第 10.3 节预检的 root 账号一行改为按 `tfa.cfg` 的 JSON 结构判断；第 13 节第 25 项记为已核（负责人配上 TOTP 后贴回打码的结构，对照 `proxmox-tfa` 源码，07 第 2.18 节）。

2026-12-14：第 14.7、14.8 节按 M8-03 实现时发现的缺口补齐：`ccap status` 的 `accounts` 也列出有痕迹而不完好的账号（摘要为空），`account delete` 先断访问、记录最后删，删到一半的不会被漏掉；`account put`、`account delete`、`check`、`restart-services` 的输出和退出码；`account put` 的前提（含端口被别的账号占着、同名的系统账号不属 `cctenant`）和失败时的还原；`common.conf` 怎么 `sshd -t`、加 `PrintMotd no`；`applied.json` 记下监听地址和端口段；`ccap connect` 空命令也算带命令（OpenSSH 客户端的 `ssh 主机 ''` 不是，沙箱核过），会话数按 `ssh` 进程数，结束那一行由 sshd 记（exec 之后 `ccap` 记不了退出码，原文前后矛盾）。

2026-12-14：按 M8-04 补齐接入点模板：第 5.3 节写明它的名字、归属标记和规格，第 5.4 节模板的角色加 `ap`；第 8.3 节光盘内容、第 8.6 节制品清单的 `#ccap` 行；第 14.9 节写全（卸掉 `openssh-server-pam`、各文件、开机启动、自检、清理），日志由 busybox 的 syslogd 写、关掉它自己的轮转、交给 logrotate，第 14.8 节文件清单加 `/etc/conf.d/syslog`。`openssh-server-pam` 只提供 `/usr/sbin/sshd.pam`、和 `openssh-server` 不冲突，syslogd 改名后在下一个新秒的写入时重开文件，`openssh-client` 是虚包：都在本机 Docker 的 `alpine:3.24` 里核过。

2026-12-14：第 14.8 节加 `ccap` 自己定 umask 和目录权限（M8-04 的模板实验里，经 Guest Agent 调用时建出的 `/etc/ccap/keys` 租户读不到）。

2026-12-14：实现 M8-05 时补：第 14.7 节末尾加「实现时定下的几处细节」（何时评估与巡检记录、账号写入走引擎的串行锁、转发开关不计预算、nat 执行器自己调底线 14 和挂钩去重、`ap.dnat` 的意图对象与重启后的判定、克隆不带 `pool`、接入点归属标记的解析和删除时的取舍、账号状态的取法、先撤后写、`SSHReachable` 的探测法、防抖条目、`ConfigInSync` 比的范围、`ACCESS_POINT_READY` 按代次记一次、可达性事件、巡检的节奏、`waiting`、失败步骤的 `details` 暂写在 `message`）。

2026-12-15：按 R13 第 5 步的真机发现（07 第 6.5 节末段），负责人定：第 14.6 节「服务异常」只看要生效、摘要已对上的组，`ccap restart-services` 带上这些组的编号、只重启其中有记录且完好的；第 14.7、14.8 节 `ccap account delete` 先删这一组的公钥文件再停 sshd；第 14.8 节加「数进程」，僵尸不算。

2026-12-15：按 R13 第 5 步发现的第 2、3 条（负责人定「按推荐改」）：第 14.2、14.8 节接入点的 nftables 加按端口限并发连接数（每个端口 16 个）；`common.conf` 加 `UnusedConnectionTimeout 60`；`ccap connect` 的中转 `ssh` 加 `-q`，第 5 步随之改。

2026-12-15：R13 做完后补：第 13 节第 24、26、27 项写上真机结论（第 26 项「宿主机重启后一分钟内写回」仍待核）；第 14.2 节连接跟踪分区改为真机已核。

2026-12-15：第 13 节第 26 项「宿主机重启后一分钟内写回」写上真机结论（计划内升级加重启，agent 起来即写回）。第 13 节全部有结论。

2026-12-16：第 14.9 节接入点模板装软件包改用 `apk add --upgrade`，再把镜像里已装的 `openssh*` 包都升到仓库里的版本（负责人定；只用 `--upgrade` 时 `openssh`、`openssh-sftp-server` 留在镜像的版本，07 第 6.5 节）；制品清单说明同一配方版本的包版本可以不同。配方版本不变。网关模板清理时卸掉 openssh，不受影响，不改。

2026-12-16：第 4.2 节第 5 步加一条例外：钩子行改写后只差 shell 引号的成对改动不算改动（`libpve-network-perl` 1.6.16 去掉了 SNAT 行里网段的引号，删组时被挡，07 第 2.20 节）。

2026-12-16：第 4.6 节删除、第 14.5 节：删除用完重试次数时状态里报 `failed`（原因码、错误第一行），之后不再累加计数（02 第 4.2 节；删 `Kdcj93` 时原因控制面看不到，负责人定）。

2026-12-16：第 4.2 节第 5 步写明预看看不到子网的改动（PVE 按已应用的子网生成地址行和 SNAT 行，07 第 2.20 节），本期接受，靠第 9 步兜底。

2026-12-17：加开通时给工作 VM 装环境（08 第 5.16 条，M10）：第 4.5 节步骤表加 `WorkSoftwareInstalled`；第 7.1 节「不预装」改为模板不预装、开通时可选；加第 7.3a 节（三种短调用、VM 里的文件、壳的做法、状态的格式、一次调和做什么、失败和中断、开通位）；第 7.4 节写明交付过的组这一步直接算完成、本地库丢失和 agent 升级时怎么算；第 13 节加第 28 到 30 项。执行方式的依据在 07 第 2.21、2.25 节。还没实现。

2026-12-17：第 13 节第 29 项去掉「amd64 的云镜像里有没有 `libatomic1`」：负责人在 `ag3HVE` 上读到没有（07 第 2.24 节）。

2026-12-17：第 7.3a 节按 M10-04 的实现写准两处：锁由 `start` 先拿再交给后台进程（原写法是后台进程自己拿，两个 `start` 同时来会都写文件）；`status` 的示例换成真会出现的 `failed`（原示例给 `running` 带了 `tail`，和「`tail` 只在 `failed`、`timeout` 时有」矛盾），并写明各状态带哪些字段。

2026-12-17：第 7.3a 节 `timeout` 的判断加上用时：退出码 124、137 并且用时到了时限才算超时，没到时限的（比如被内核因内存不够杀掉，同样是 137）算 `failed`，免得把装崩了报成超时。M10-04 写测试时发现。

2026-12-17：M10-05 写代码前补：第 7.3a 节「失败和重试」写明每一项的失败计数记在哪、什么时候清零（`Retry` 和新版本的声明），一项装好时这一步的连续失败数清零，失败的 `details` 一直带着，验收探测超时不计数；第 13 节第 30 项有了结论：会出错（旧版本忽略安装项直接交付），控制面在升级确认之前不发带安装项的组。

2026-12-17：M10-05 按实现写准第 7.3a 节三处：`status.work.software` 不和每一步的结果在同一个事务里写，而是每次调和从 `work_install` 生成（原写法要把状态的写入塞进每一步，做不到也没必要）；装完后的验收读不懂探测的输出时，`details` 里的检查名是 `output`；壳只用 ASCII。最后一条是 M10-05 对着模拟的 PVE 第一次跑时发现的：M10-04 的壳在两处注释里有 `§`，经 PVE 的 `input-data` 发不进去，容器里的测试和沙箱都是直接连 Guest Agent 的套接字，没经过这一层；已改，并加了测试。

2026-12-17：第 13 节第 28、29 项记 R14 的结果（M10-08，07 第 2.26 节）：经 PVE 的接口装成、用时、`libatomic1`；第二次取同一个进程号只对照了源码；查进度的次数和流量按负责人贴回的只读输出，「几百次」没走到。

2026-12-18：第 4.5 节开通位一段改为一轮做完一步就发布（01 第 6.2 节，08 第 7.22 条）：「这一轮还在跑」那条判断留着，只管第一步做完之前。

2026-12-18：第 9.3 节第 4 步加一条：`pve-firewall status` 不报告未应用的改动才算生效（07 第 2.1 节）。原来只看「已启用且在运行」和内核里有 9443、8006 的放行，改规则时旧规则本来就满足，agent 会在新规则进内核之前就进 `PendingConfirm`，外部核对核到的是旧规则。「3、4 的时限」一行写明怎么守 60 秒：第 3 步每个写请求之前查时限和事务没了结，第 4 步生效时已超时仍回退，进 `PendingConfirm` 之前拿锁再核对一次事务没了结。都是审查里发现的：第 4 步的缺口是文档本身的，代码照文档写；时限原来的写法代码没守全（写规则途中不查时限，生效在先就不看超时）。

2026-12-18：第 11 节 `Staged` 一行加：`releases/<版本>/cc-agent` 已有而指纹不同时拒收，原因 `VersionReused`。审查发现 agent 原来直接覆盖：回滚的目标会被换掉，重启后 `Recover` 看到 `last-confirmed` 就是这个版本号，会把没经过确认的程序当成已确认的。控制面的程序库本来就拒绝同一版本号配不同指纹，这是 agent 这边的一道底（控制面的库重建过、版本号成了 `dev` 之类的情况）。

2026-12-18：第 10.1 节开头加：cc-control 在接入途中退出或重启，下次启动时仍是 `Enrolling` 的宿主机改成 `EnrollFailed`（01 第 5.1 节）。

2026-12-18：审查后补日志上限：网关 sing-box 的日志和接入点的 `/var/log/messages` 都改成按天轮转、过了 20 MiB 也转、保留 30 份，两个模板都加 `/etc/periodic/15min/logrotate`。原来网关写着「总量上限」（`maxsize 50M`），实际上 Alpine 只每天跑一次 logrotate，而且它的全局配置开了 `dateext`，同一天第二次轮转会因为文件名重复被跳过，所以一天里日志可以无限涨；接入点没有大小上限。配置加 `nodateext`。都在 `alpine:3.24` 容器里核过（07 第 4.3 节）。配方版本不变：新的 agent 建的模板带新文件，已有的网关、接入点要等模板重建、网关重建或接入点重建才换上。

2026-12-18：第 3 节建用户的命令里，`cc-agent@pve` 的注释随项目改名从 `cc-platform agent` 改成 `claudam agent`。只影响以后新接入的宿主机；已有的用户 agent 不去改（初始化见到用户已在就不动）。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（变更记录不改）；加第 15 节，改名之前建的宿主机上 agent 怎么认布局、按名字的家族写 PVE 对象、按模板的配方版本选网关和接入点里的命令路径；第 1、5.4、6、14.4、14.8 节加指向它的说明。

2026-12-18：改名的收尾：第 10.4 节、第 15.1 节补经 SSH 的接入、重装、试写探测在改名之前的布局上怎么做。重装和试写探测按宿主机上认出来的布局用路径和单元，重装带「重签证书」和接入、重新接入在旧布局上登录后就失败、不写东西。原来这三条路径写死了新布局：重装停的是不存在的 `claudam-agent.service`，重新接入会在 `init` 拒绝之前留下半套新布局。

2026-12-18：M11-07，迁到新家族（方案 `proposals/rename-claudam.md` 第 5.4 节）。加第 15.4 节：`migrate-objects` 发的那一代 `HostConfig` 怎么收敛，SDN 一次事务的写和不迁的情形（旧区域设了 IPAM 等就拒，07 第 2.30 节）、资源池的挪和删、新步骤 `ObjectsMigrated`、nat 表和宿主机防火墙注释由谁做、沙箱演练程序。第 4.2 节第 5 步加第二个例外：本次删掉的 VNet 整段被删的行不查（删带 SNAT 子网的 VNet 时旧段里有 `vmbr0`，07 第 2.30 节）。第 4.3 节 `SDNReady`、`PoolsReady` 两行补迁家族时的做法，加 `ObjectsMigrated` 一行。和方案的出入写在第 15.4 节开头：宿主机文件归布局迁移，SDN 在资源池之前。

2026-12-18：加第 15.5 节，布局的迁移（方案第 5.3 节，M11-06）：八步各自先看现状再做、令牌的秘密只在宿主机上写进文件、第 3 到 7 步失败时倒着退回和退回的前提、事件。和方案的不同：`/usr/local/lib/cc-agent` 不在第 4 步搬（旧单元要用它的脚本），旧单元和旧脚本在第 6 步挪到一边、第 8 步才删（失败时能退回）；删旧身份之前先用新令牌跑一次只读预检核权限；第 3 步一并停用旧单元（迁移途中重启时旧 agent 不起）；第 15 节开头指向它。和 M11-07 同时写成，那边先占了第 15.4 节，这一节排在它后面。

2026-12-18：M11-07 按嵌套 PVE 的演练改（07 第 2.31 节）。应用之后 `ccplat` 留在内核里（ifupdown2 不删还挂着 VM 网卡的网桥），接入点换到 `plat` 之后要再重载一次才通：第 4.2 节第 9 步核网桥改看内核（`ip -j link show`），加「留在内核里的网桥」（「可以留下的」VNet、清理、原因 `BridgeNotRemoved`）；第 4.3 节 `ObjectsMigrated` 一行、第 4.6 节第 8 步补清理；第 15.4.1 节 `ccplat` 不在第 9 步核、改写「断网」；第 15.4.3 节加先后（接入点最后、换网卡后紧接着清理 `ccplat`）、清理失败的原因、应用之后换网卡之前重启的情形、完成判据加内核里没有 `ccplat`；第 15.4.7 节演练程序加 `-ap-vmid`、实验室里怎么跑，改正「`plat` 网段的 SNAT 只有一条」。

2026-12-20：工作 VM 能 ping 外网（08 第 5.19 条，方案 `proposals/work-icmp.md`），网关模板配方 3：第 5.5 节加规则 4、规则摘要加 ICMP 类型（为空不进摘要）；第 6.1 节 `ip_forward=1`、规则表的 `prerouting`、`forward`、`postrouting` 和不能 ping 的目标、转发打开后少的一层；第 6.2 节输入加 `icmp`；第 7.3 节 `pingAllowed`。

2026-12-20：第 15.3 节加网关的配方 3，网关的配方 2 退役。

2026-12-21：从外面用工作 VM 里的服务（08 第 5.20 条，方案 `proposals/work-service-access.md`，M13）：第 5.5 节加规则 5；第 6.1 节 `input`、sing-box 的入站和路由规则；第 6.2 节输入加 `services`；第 6.3、6.5 节的端口；第 13 节加第 31 到 34 项；第 15.3 节加网关的配方 4。没开服务端口的组渲染出的文件和各个摘要都不变。还没实现。

2026-12-22：按 M13 的沙箱核对改（07 第 2.35 节）：第 6.1 节服务端口改成 nftables 重定向到 sing-box 的一个入站 7892（原来每个端口一个入站，高位端口会撞上自己用过的本地端口）；新建速率 50 改 500、超过的回 RST；配方 4 加大连接跟踪表、缩短 `TIME_WAIT`；第 6.2 节什么时候重启 sing-box；第 6.3、6.5 节 `listeners` 只加 7892；第 13 节第 33 项、第 15.3 节跟着改。

2026-12-22：M13 的 `claudam-gw`、配方 4 和 agent 写完，第 15.3 节跟着改；2026-12-21 那一条的「还没实现」作废。第 13 节第 31 到 34 项仍等真机（R15）。

2026-12-28：第 3.2 节 `VM.Audit` 加读 `rrddata`；第 7.4 节加「监控」：只读 PVE 的历史数据（M14-19，08 第 5.26 条）。

2026-12-29：交付前 agent 通过安装调用的标准输入单独写入受限凭据文件。内置 Meridian 仅监听特权回环端口，TLS 套接字仅监听工作 VM 组内地址，启动前安装专用 nftables 规则，缺少凭据或来源限制则不启动。

2026-12-29 · 工作 VM 使用 systemd 套接字和 TLS 入口，限制特权回环后端及网关来源，安装结束须通过认证探测。
