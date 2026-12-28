# 方案：管理界面看每组工作 VM 的监控

2026-12-28 起草。这是提给负责人的方案，不是设计文档。

**状态（2026-12-28）：负责人定了第 0 节：V2 暂时不显示磁盘使用；V3 照样显示；其余按推荐。结论记在 08 第 5.26 条，设计写进 01、03、04、07、10、11、06（M14-19），以那些文档为准；本文留作来龙去脉，之后不再跟着改。** 下面第 3.3 节、第 4.1 节的 `disk`、第 6 节第 2、3 项因 V2 不做了。

**需求**：管理界面里每一组可以看工作 VM 最近 30 分钟、1 小时、24 小时、3 天、7 天的 CPU、网络速率、内存、磁盘读写、磁盘使用。

**做法（推荐）**：不自己采样、不自己存。PVE 9 本来就给每台 VM 记了历史数据（RRD），分辨率够用。控制面要看时向 agent 要，agent 读本机 PVE 的 `rrddata` 原样整理后返回，控制面再交给管理界面画图。不进工作 VM，不写 PVE，不占执行队列，也不改 VM 配置。

---

## 0. 要你定的

不回复的按推荐做。

| # | 事项 | 推荐 | 另一个办法 |
|---|---|---|---|
| V1 | 数据从哪来 | PVE 自带的 RRD，现要现读（第 2 节） | agent 自己每 N 秒采一次存进本地库，控制面拉进 PostgreSQL。分辨率能更细、保留期能更长，但要多一套采集、存储、清理和同步，在 PVE 已经有的数据上重复一遍 |
| V2 | 「磁盘使用」看什么 | 看宿主机这边 qcow2 文件实际占了多少（第 3.3 节），图上写明「宿主机上的占用，不是 VM 里 `df` 的结果」。只有当前值，没有历史曲线 | 不显示这一项。VM 里面的真实使用率只能经 Guest Agent 拿，交付后不进工作 VM 是定了的（01 第 9 节、底线 12），不推荐为此破例 |
| V3 | 「内存」看什么 | 看 PVE 记的值，图上写明是「宿主机为这台 VM 实际占用的内存」（第 3.2 节）。它会随 VM 用过的内存涨上去，VM 里释放了也不怎么回落 | 给工作 VM 加气球设备（`balloon` 设成等于 `memory`，不超分），PVE 就能读到 VM 里报上来的已用内存。要改 04 第 7 节的 VM 配置，已有的组要重装才生效；而且这个数是 VM 里的驱动报的，租户有 root 能改它。先不做 |
| V4 | 看哪几台 VM | 只看工作 VM。接口按 VM 角色留参数，以后加网关只是放开一个取值 | 网关一起看 |
| V5 | 租户在用户端能不能看自己这组的 | 这次不做，只进管理界面 | 一起做，要改 12 和用户端的接口 |
| V6 | 额外显示 PSI（CPU、IO、内存的压力） | 显示。PVE 9 一起记了，读出来不多花什么；能看出是不是宿主机挤着这台 VM 了 | 不显示 |

---

## 1. 不做什么

- 不经 Guest Agent 读工作 VM 里的任何东西。
- 不做告警、阈值、通知（告警外发 01 第 16 节第 7 项定的不做）。
- 不做跨组的汇总排行、不做宿主机整机的监控图（宿主机的事实在 `GET /v1/facts` 里已有当前值）。
- 不存历史；超过 PVE 保留期的看不到（7 天以内都在，第 2 节）。

## 2. PVE 能给什么（对照源码，2026-12-28）

读的是 git.proxmox.com 上 `pve-cluster`、`pve-manager`、`qemu-server` 的主干。真机 9.3.1 上的行为待核（第 6 节）。结论补进 07 第 2 节。

| 事实 | 内容 | 出处 |
|---|---|---|
| 接口 | `GET /nodes/{node}/qemu/{vmid}/rrddata?timeframe=…&cf=AVERAGE|MAX`，要 `/vms/{vmid}` 上的 `VM.Audit`（agent 的令牌有） | qemu-server `API2/Qemu.pm` |
| 存储格式 | PVE 9 新建的 VM 记在 `pve-vm-9.0/<vmid>`：每分钟 1 点存 1 天、30 分钟 1 点存 30 天、6 小时存 360 天、1 周存 10 年；平均值和最大值各一份 | pve-cluster `pmxcfs/status.c` 的 `rrd_def_vm_pve9_0` |
| 各时间范围取回的点 | `hour`：60 秒 × 60；`day`：60 秒 × 1440；`week`：1800 秒 × 336；`month`：1800 秒 × 1440 | pve-cluster `PVE/RRD.pm` 的 `create_rrd_data` |
| 字段 | `maxcpu`、`cpu`（占分配核数的比例）、`maxmem`、`mem`、`maxdisk`、`disk`、`netin`、`netout`、`diskread`、`diskwrite`（这四个是 DERIVE，取回的是每秒字节数）、`memhost`、`pressure{cpu,io,memory}{some,full}`（各自的 `avg10`） | 同上；pve-manager `pvestatd.pm` |
| `disk` | 对 VM 一律是 0（源码注释「no info available」），`maxdisk` 是引导盘的大小 | qemu-server `QemuServer.pm` 的 `vmstatus` |
| `mem` | 先取 cgroup 的内存占用（`memhost`）；有气球设备并且 VM 里报了 `total_mem`、`free_mem` 才改成两者之差。工作 VM 是 `balloon=0`，所以 `mem` 就是 `memhost` | 同上 |
| `netin`、`netout` | 按 VM 的 tap 网卡统计：`netin` 是 tap 的发送（即 VM 收到的） | 同上 |
| 最后一个点 | 刚过整点时最后一桶可能是空的，PVE 自己会去掉只有时间的那一条；中间缺的点字段不出现 | `PVE/RRD.pm` |

所以五个范围对应：

| 管理界面的范围 | 向 PVE 要的 `timeframe` | 分辨率 | 点数 |
|---|---|---|---|
| 30 分钟 | `hour`，agent 截掉前一半 | 1 分钟 | 30 |
| 1 小时 | `hour` | 1 分钟 | 60 |
| 24 小时 | `day` | 1 分钟 | 1440 |
| 3 天 | `week`，agent 截掉前面 4 天 | 30 分钟 | 144 |
| 7 天 | `week` | 30 分钟 | 336 |

24 小时 1440 个点对浏览器画图不算多；如果嫌传得多，agent 可以按 5 分钟合并成 288 个点，但这样会抹掉尖峰，推荐不合并、原样给。

## 3. 每张图画什么

### 3.1 CPU、网络、磁盘读写、压力

| 图 | 数据 | 单位 | 参考线 |
|---|---|---|---|
| CPU | `cpu × 100`；平均值实线，最大值（`cf=MAX`）淡色 | % of 分配的核数 | 100% |
| 网络 | `netin`、`netout` | 字节/秒，显示为 Mbit/s | 无（带宽不在本组的声明里） |
| 磁盘读写 | `diskread`、`diskwrite` | 字节/秒 | 有限流值时画出（04 第 7 节 `scsi0` 的限流键） |
| 压力（V6） | 三种资源的 `some` | % | 无 |

### 3.2 内存

画 `mem`（等于 `memhost`）和 `maxmem`。图下一行说明：「宿主机为这台 VM 实际占用的内存。VM 里用过的内存会算进来，VM 里释放后通常不会回落，所以它偏高，不等于 VM 里 `free` 看到的已用。」见 V3。

### 3.3 磁盘使用

RRD 里没有（第 2 节）。推荐的办法：agent 读工作 VM 那块 qcow2 在存储上的实际占用，即 PVE 存储内容列表 `GET /nodes/{node}/storage/{storage}/content?vmid=` 里那块盘的 `used`，和 `size` 一起给出，界面上画成一条进度条加一行说明：「宿主机上这块盘已分配的空间。盘挂着 `discard=on`，VM 里删了文件、做过 `fstrim` 之后才会降下来。」只有当前值，没有曲线。

`used` 对 qcow2 是不是 `qemu-img info` 的实际占用、要不要 `Datastore.Audit`、读一次要多久，都待核（第 6 节）。核下来不对，就退到 V2 的另一个办法：不显示。

## 4. 接口

### 4.1 agent（9443，03 第 2 节加一条）

`GET /v1/metrics/tenants/{name}/work?range=30m|1h|24h|3d|7d`

- 只认本机上存在、阶段不是 `Deleted` 的 `Tenant`；工作 VM 的 VMID 按 agent 自己的记录取，不接受调用方给 VMID。没有工作 VM（还没建、已删）返回 404 `NotFound`。
- 对 PVE 只读：`rrddata` 两次（`AVERAGE`、`MAX`），存储内容列表一次。不进执行队列，带 10 秒超时，同一组同一范围 15 秒内重复的请求用上一次的结果。
- 返回：
  ```json
  {
    "vmid": 11002, "range": "1h", "stepSeconds": 60, "collectedAt": "…",
    "limits": {"cpus": 4, "memoryBytes": 4294967296, "diskReadBytesPerSec": null, "diskWriteBytesPerSec": null},
    "points": [{"t": 1767000000, "cpu": 0.12, "cpuMax": 0.30, "mem": 1.2e9, "netIn": 1024, "netOut": 2048, "diskRead": 0, "diskWrite": 4096, "psiCpu": 0.0, "psiIo": 0.1, "psiMem": 0.0}],
    "disk": {"usedBytes": 3221225472, "sizeBytes": 42949672960}
  }
  ```
  缺的点该字段为 `null`。`disk` 读不到时为 `null`，不让整个请求失败。
- PVE 返回的字段 agent 按白名单取，数值按有限的非负数校验，丢掉别的。

这是只读接口，不改状态序号，不记事件（01 第 7.4 节：每次都变的东西不进状态）。

### 4.2 控制面（`/api/v1`，`api/` 下的 OpenAPI 同步加）

`GET /api/v1/tenants/{name}/metrics/work?range=…`：找到这组所在的宿主机，转发到 agent，原样返回。agent 连不上返回 502 `AgentUnavailable`（用 02 里已有的错误码，没有合适的再加并写进 02）。只读会话可以看。不进审计（只读）。

## 5. 管理界面（11 第 5 节加）

组详情页加一个「监控」标签：顶部五个范围按钮（缺省 1 小时）和「自动刷新」开关（30 分钟、1 小时时每 60 秒刷新一次，其余不自动刷新）；下面依次是 CPU、内存、网络、磁盘读写、压力五张折线图，最后是磁盘使用的进度条。VM 不在运行时图上标出停机的那一段（PVE 不记，表现为空缺）。

图用一个现成的图表库。11 第 4.2 节要求前端依赖受控，加库要锁版本、过一遍许可证和体积；候选是 `uplot`（约 50 KB，无依赖）或 `recharts`（和 React 配合方便，体积大）。推荐 `uplot`，24 小时 1440 个点、五张图同时画也不卡。

自动化测试用 `web/admin/src/fixtures/` 里新加的固定数据（含缺点、VM 停过、`disk` 为 `null` 的情形）。

## 6. 待核（写代码之前或者第一次上真机时）

| # | 事项 | 怎么核 |
|---|---|---|
| 1 | 真机 9.3.1 上 VM 的 RRD 是不是 `pve-vm-9.0` 格式，`timeframe=day` 是不是 1440 个 1 分钟的点 | 给你一条只读命令：`pvesh get /nodes/<节点>/qemu/<一台工作 VM>/rrddata --timeframe day --output-format json \| python3 -c 'import json,sys;d=json.load(sys.stdin);print(len(d), d[1]["time"]-d[0]["time"], sorted(d[-1]))'`，贴回输出 |
| 2 | 存储内容列表里 qcow2 的 `used` 是什么、读一次多久 | 对照 pve-storage 源码；真机上同样给一条只读的 `pvesh get …/content --vmid …`，贴回 |
| 3 | agent 的令牌在存储上有没有列内容的权限 | 对照 04 第 3 节的权限表（`Datastore.Audit` 那一行现在标的是待核） |

## 7. 落到文档和代码

| 文档 | 改什么 |
|---|---|
| 07 第 2 节 | 第 2 节的源码事实，第 6 节核过的结果 |
| 01 | 第 9 节「交付后不进工作 VM」后加一句：监控只读 PVE 自己的数据；第 7.4 节说明监控不走状态回报 |
| 03 | agent 加第 4.1 节的接口；控制面加第 4.2 节的接口 |
| 04 | 读监控用的 PVE 接口和权限 |
| 11 | 组详情页的「监控」标签；新的前端依赖 |
| 10、06 | 新的工作包和验收表 |

代码：`internal/agent` 加只读处理（fakepve 补 `rrddata` 和存储内容列表），`internal/control` 加转发，`web/admin` 加页面和固定数据。不改资源、不改数据库、不改 VM 配置，所以没有迁移，也不影响摘要。

估计：agent 和控制面各一天以内，前端一到两天，加上 fakepve 和测试。
