# 10 开发计划

> 2026-12-30 · [购买与续费](14-commerce.md)更新　产品、订单、自动开组、原组续费和切换采用本地模拟支付。正式 Stripe 联调为第 6 阶段，依赖商户参数。

日期：2026-12-09（北京时间）
配套：《01-architecture.md》v0.4、《06-implementation-plan.md》。
读者：在 claudam 仓库里写代码的人（或 AI），以及安排真机时间的项目负责人。

本文把 06 的 8 个阶段拆成可以逐个提交、逐个验证的工作包，排出先后与并行关系，列出每次上真机要准备什么，并记下通读设计包时发现的、要在动手前补上的细节。

**和 06 的分工。** 06 管「每个阶段做什么、做到什么程度算完」，验收表以它为准；本文管「按什么顺序做、每一块落在哪个包、依赖谁」。两处有出入时以 06 和 01 为准，并应修正本文。本文里的「M0 到 M7」都指 06 的阶段，不是 00 里的审查条目编号。

---

## 0. 结论先看

**M14 进展（2026-12-30）。** 新建测试组已在真机交付，Meridian 受管实例的鉴权和端口保护通过验证。控制面和两端网页已升级。R18 仍需用真实账号核对订阅和公网模型调用，见 [07 第 2.44 节](07-facts-and-environment.md#meridian-delivery)。以下按日期保留各阶段的记录。

**现状（2026-12-27）。** M0 到 M8 做完（验收按 06 第 6 节的例外算通过），真机窗口 R1 到 R13 做过，上线门槛 1 到 7 在 2026-12-15 全部满足（核对记录在仓库根的 `TODO-owner.md`）。M9 管理界面的 M9-01 到 M9-10 做完。M10 做到 M10-07；控制面和 agent 都已升到带安装项的版本。M10-10（平台生成登录密钥）做完，控制面升到 `73c3fd1`，真机上开测试组 `mypUpK` 核过。M10-08 的真机窗口 R14 开过一组（`yw492X`），装成、交付，用时、流量、交付后不调 Guest Agent 都核过；测试组还在，什么时候销毁由负责人定。第 3 节里 M9、M10 的工作包逐个标了；M0 到 M8 的没有逐个标，以 06 各阶段的验收和 `TODO-owner.md` 为准。M11（改名）和 M12（控制面搬到宿主机）做完：真机上的迁移、重建在 M11-08，搬家在 M12-10（2026-12-19）；控制面现在跑在宿主机上，经 `https://admin.<域名>` 登录（2026-12-26 起）。M13 已有实现，R15 部分核过，余项见 M13-11、M13-12。M14 中文交互原型已确认，复审结论已进正式设计。M14-03～M14-12 都做完，R17 做过：控制面升到 `24dab15`，管理界面搬到 `admin.`。真机窗口 R18 开始了：用户端 2026-12-27 打开，公开注册关着，演练名单装上了；用测试邮箱注册、申请、批准、开通、连接都走过，Claude Code 里有没有正常问答还没确认，Meridian 还没试，也没有连过真的 Google。第一次开通停在 `meridian` 前面没装 `nodejs`，因此加了安装项的「要先装」（M14-16），控制面当天升到带它的 `49cb292`。下一步是负责人在测试组上试 Meridian（M14-15，09 第 16.6 节）；M14-13 里剩下的在公开注册之前补齐。

**工作量的形状。** 8 个阶段共 80 个工作包。最重的是 M1（框架与协议）和 M5（一组），按规模粗算两者合起来接近四成。M0、M1 完全不碰真机，可以一口气做完。

**关键路径。** M0 → M1 的调和框架、模拟的 PVE、同步器 → M2 接入 → M3 防火墙事务 → M4 模板 → M5 一组 → M6 → M7。其中真正卡进度的不是代码，是 12 次真机窗口：每次都要负责人发起或同意，而且前一次的结论会改后面的代码。

**可以提前并行的三条线。** `claudam-gw` 与网关实验环境、两个回退脚本与 systemd 单元、控制面的纯逻辑（代理池状态机、控制面视角的阶段推导）。前两条只依赖 M0，第三条只依赖 M1 里控制面的那几个工作包，都不必等真机。

**需要负责人做的事**（按时间排）：

| 什么时候 | 做什么 |
|---|---|
| 开工前 | 同意建仓库（第 2 节第 1 项）；01 第 16 节的 7 项不回复就按建议做 |
| M2 上真机前 | 在 PVE 网页的节点 Shell 里读两个指纹（09 第 1 节的两条只读命令）；接入时给一次 root 密码 |
| M3 第一次启用防火墙时 | 保持一个节点 Shell 开着 |
| M3 到 M6 的真机演练 | 在节点 Shell 里执行 06 第 9 节的注入命令（6 条，各带还原），一次一条 |
| M5 之前 | 一份代理清单的样例（隐去密码）。M5 真机验收起要真实清单：按当时的规则用过的代理不再分配（2026-12-29 改为按轮复用，08 第 5.6 条），R6 到 R9 粗算会消耗十几到二十个可用的，另要特意准备一个密码错的、一个不通的，以及一个你能自己停掉的（用来演练「断掉一组的代理」） |
| M7 | 抄走备份的恢复密钥；把备份同步到另一个地方 |
| 上线前 | 8006 的 root 改强密码并开二次验证；确认合规 |
| M13 上真机之前（你说以后接，时间由你定；写代码不用等） | 把域名的 DNS 搬到 Cloudflare、做好那边的设置（09 第 15.1、15.2 节）；签源站证书、上传回源客户端证书（09 第 15.3 节） |
| M14-02 | 中文原型已确认（2026-12-25），后续按 M14-10、11 补状态和联调 |
| M14 上真机之前（时间由你定；写代码不用等） | Google 的项目和审核、SMTP 账号、条款的内容、合规再确认（09 第 16.1 节）；定什么时候把管理界面搬到 `admin.` |

**动手前要补的 9 处细节已经全部定下**（第 7 节），并写进了对应的设计文档。其中三处影响行为：Guest Agent 的超时改成按调用种类列出；各种摘要在 agent 升级前后保持不变，成为一条明文约束；真机验收里「手动改坏再看它改回来」的那些项，由负责人在节点 Shell 里按 06 第 9 节的命令手动做，不写注入工具。

**不给日历日期。** 写代码的是 AI 助手，进度主要由真机窗口和负责人的可用时间决定。工作包标了相对规模，用来切分会话和安排先后。

---

## 1. 从设计到代码

### 1.1 八个支点

设计的方向是「控制面下发声明、数据面自己收敛」。实现时撑住这个方向的是下面八件事，每件都对应一块要先立起来的代码。后面的工作包顺序就是按它们排的。

| 支点 | 含义 | 落在哪 | 哪个阶段立起来 |
|---|---|---|---|
| 规范化字节 | `spec` 的摘要只对控制面发出的字节算；agent 原样保存，不重新序列化；默认值只在控制面填 | `internal/resources` | M0 |
| 版本语义 | `observedGeneration` 表示已采纳；采纳、标待重做在同一个事务里；控制面只按版本对得上的状态做决定 | `internal/agent/server` 的采纳事务；`internal/control/status` | M1、M5 |
| 两类条件 | 步骤条件做完锁定、输入变了才重做；健康条件持续观察；阶段由优先级表推出 | `internal/resources` 的推导函数；`internal/reconcile`；`internal/agent/observers` | M0、M1、M6 |
| 写操作的固定流程 | 意图落盘 → 发请求 → 任务号落盘 → 等任务 → 再观察；带锁或有活动任务一律算进行中 | `internal/reconcile`、`internal/agent/executors/pve`、`test/fakepve` | M1 |
| 外部确认的事务 | 防火墙改动和 agent 升级，外面确认过才算数，否则由独立的 systemd 单元回退 | `internal/agent/fwtx`、`internal/control/fwconfirm`、`internal/agent/upgrade`、`deploy/agent` | M2（脚本与最小通道）、M3、M7 |
| 底线 | 13 条写死的检查，违反即拒收 | `internal/agent/invariants` | M1 起，随功能逐条加 |
| 声明与命令分开 | 重建用代次号，是纯声明；其余一次性操作是带有效期和前置条件的 `Action`，只执行一次 | `internal/resources`、`internal/agent/actions` | M1、M5 |
| 身份与代际 | 库标识、实例标识、代际号、墓碑；库重建、数据库回滚、两个控制面都能被认出来并停下 | `internal/agent/server`、`internal/control/sync` | M1、M7 |

### 1.2 包的层次

下层不依赖上层。同一层内的包可以并行写。

| 层 | 包 | 说明 |
|---|---|---|
| 0 | `internal/resources`、`internal/core` | 没有外部依赖；两边共用的规则只在这里写一份 |
| 1 | `internal/store/sqlite`、`internal/store/pg`、`internal/pki` | 只依赖第 0 层 |
| 2 | `internal/reconcile`、`test/fakepve`、`internal/agent/executors/pve`、`internal/agent/vault` | 框架和它的试验台 |
| 3 | `internal/agent/server`、`internal/agent/invariants`、`internal/agent/actions` | agent 的对外面 |
| 4 | `internal/control/sync`、`internal/control/api`、`internal/control/status` | 控制面的骨架 |
| 5 | `internal/control/enroll`、`internal/agent/upgrade`、`internal/agent/executors/host`、`deploy/agent` | 真机通道 |
| 6 | `internal/agent/fwtx`、`internal/control/fwconfirm`、`internal/agent/controllers/hostconfig` | 宿主机配置 |
| 7 | `cmd/claudam-gw`、`internal/guest`、`internal/agent/executors/guest`、`internal/agent/controllers/template` | 网关与模板 |
| 8 | `internal/agent/controllers/tenant`、`internal/control/scheduler`、`internal/control/proxies` | 一组 |
| 9 | `internal/agent/observers`、`internal/control/backup`，以及 `sync` 里的接管与导入 | 健康、备份、恢复 |

---

## 2. 开工前

| # | 事项 | 说明 |
|---|---|---|
| 1 | 建仓库 | 在仓库目录执行 `git init`；把 `docs/CLAUDE.md` 移到仓库根目录（README 的「怎么交给开发」第 2 步）；加 `.gitignore`，排除密钥目录、备份目录、本地的 Compose 数据卷 |
| 2 | 模块名和托管位置 | 已定（08 第 2.10 条）：模块名 `claudam`（原为 `cc-platform`，2026-12-18 改），仓库先只在本机，CI 是一条 `make ci`。以后托管到远端，模块名是一次机械替换 |
| 3 | 01 第 16 节的 7 项 | 不回复按建议做。本计划已按建议排：22 保持对外、8006 的加固作为上线门槛、销毁保留 24 小时、两台 VM 随宿主机自启、完整克隆、推后项不做、告警外发不做 |
| 4 | 第 7 节的 9 处细节 | 已定，已写进对应的文档。其中两处留了要在实现时落实的验证：配置光盘的生成方式（M4 开头）、「断掉一组的代理」的做法（M5 开始前） |

---

## 3. 各阶段的工作包

规模：**小**是一两个文件、纯逻辑；**中**是一个包，带表驱动测试；**大**是跨包，或者带故障注入、要在模拟环境里跑通全路径。「依据」一栏写的是该读哪份文档的哪一节。每个阶段的出口都是 06 第 2 节里它的验收表。

### M0 仓库骨架与纯逻辑

不依赖任何外部系统。做完之后，02 里的每张表在代码里都有一份对应的数据和测试。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M0-01 | 仓库初始化：目录骨架、`go.mod`（模块名 `claudam`，锁 Go 版本、`go-proxmox` v0.12.0 和 08 第 2.11 条的依赖）、Makefile（测试、静态检查、交叉编译 `claudam-agent` 与 `claudam-gw` 的 linux/amd64 静态版、`claudam-control` 的 arm64 与 amd64 镜像）、`make ci` | 仓库根、`deploy/` | 01 第 14 节；06 M0；08 第 2.10、2.11 条 | — | 小 |
| M0-02 | 资源封套与三种资源、三种对象的类型；严格解析（未知字段、缺字段各报各的错误码） | `internal/resources` | 02 第 1 到 4、6 节 | 01 | 中 |
| M0-03 | 规范化序列化与 `specDigest`；与手写的期望字节逐字节比对 | `internal/resources` | 02 第 1.2 节 | 02 | 小 |
| M0-04 | 取值范围校验；可变性表写成数据；新旧 `spec` 比较得出 `ImmutableFieldChanged` | `internal/resources` | 02 第 1.3、2.1、3.1、4.1 节 | 02 | 中 |
| M0-05 | 步骤输入表写成数据；`inputsDigest`；连带重做 | `internal/resources` | 02 第 5 节 | 03 | 小 |
| M0-06 | 条件、原因码、事件代码、错误码的枚举；三种资源的阶段推导（纯函数） | `internal/resources` | 01 第 4.3 节；02 第 7、8 节 | 02 | 中 |
| M0-07 | 编号生成与查重；号位、VMID、地址、名称的推导；归属标记的编码与解析；代理地址的公网判断 | `internal/core` | 07 第 3.1 到 3.3 节；04 第 5.4 节；01 第 6.8 节第 6 条 | 01 | 中 |
| M0-08 | 容量准入函数，连同本机的算例 | `internal/core` | 01 第 6.7 节；07 第 3.5 节 | 01 | 小 |
| M0-09 | 内置默认值集中在一个文件 | `internal/resources` | 02 第 9 节 | 02 | 小 |

要点：

- 各种摘要的期望值作为测试数据提交进仓库（02 第 1.2 节「摘要在版本之间不变」）。以后谁改了序列化或输入表，测试会先红。`inputsDigest` 的在 M0-05；防火墙规则摘要的在 M3-05；`configDigest` 的在 M5-03。
- 02 第 5 节的表、可变性表、原因码表都写成数据，测试逐行遍历，不为每一行手写一个用例函数。

### M1 框架与协议

整个项目的地基，也是最重的一个阶段。出口是「两个容器经双向证书跑通假资源，任何注入点上杀掉 agent 都收敛到同一个结果」。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M1-01 | agent 本地库：迁移执行器、全部表、库标识、状态序号、「相同不写」 | `internal/store/sqlite` | 05 第 1、3 节 | M0 | 中 |
| M1-02 | 调和框架：队列、退避、错误三分类、步骤状态、意图记录、任务号跟踪、串行执行队列、暂停开关；可替换的单调时钟；故障注入的挂钩 | `internal/reconcile` | 01 第 6.1 到 6.4、6.6 节；04 第 4.1 节；06 第 4 节 | M1-01 | 大 |
| M1-03 | 模拟的 PVE：VM、克隆、任务、存储、SDN（含锁和未应用状态）、防火墙、资源池、Guest Agent；四个注入点；「收下请求后不返回」 | `test/fakepve` | 06 第 3、4 节；07 第 2.1 节逐条 | M0 | 大 |
| M1-04 | PVE 执行器：`go-proxmox` 的封装加几处直接发请求；证书指纹校验；空闲连接短于 5 秒；不重试；写操作固定流程的公共实现 | `internal/agent/executors/pve` | 04 第 4.1 节；07 第 2.3 节 | M1-02、M1-03 | 中 |
| M1-05 | 证书：两个 CA、只取请求里的公钥签发、公钥指纹固定、两端的 TLS 配置、续期用的基本操作 | `internal/pki` | 01 第 11.3 节；03 第 1.1、2.8 节 | M0 | 中 |
| M1-06 | 密钥箱：数据密钥、AES-256-GCM、密钥编号 | `internal/agent/vault` | 01 第 7.7 节；05 第 1、3.4、3.5 节 | M1-01 | 小 |
| M1-07 | agent 的接口：03 第 2 节的全部接口、请求头与响应头、错误模型、采纳事务、墓碑、长轮询、事件 | `internal/agent/server`、`api/agent/openapi.yaml` | 03 第 1、2 节；01 第 7.3、7.4 节 | M1-01、M1-05、M1-06 | 大 |
| M1-08 | 底线的框架，以及下发时就能判断的几条（2、3、4、5、6、10、13），每条一个「违反即拒收」的测试 | `internal/agent/invariants` | 01 第 6.8 节 | M1-07 | 中 |
| M1-09 | 动作：收下、有效期、前置条件、只执行一次、互斥、重启后的判定；`RunChecks`、`Pause`、`Resume`、`Retry` | `internal/agent/actions` | 01 第 4.4 节；02 第 6.2 节 | M1-02、M1-07 | 中 |
| M1-10 | 控制面的存储：全部表与迁移；05 第 2.6 节的事务边界写成函数 | `internal/store/pg` | 05 第 1、2 节 | M0 | 中 |
| M1-11 | claudam-control 的骨架：配置、密钥目录的首次生成与缺文件拒绝启动、代际号核对与只读模式、管理令牌、`Host` 头校验、审计；启动时登记并签名镜像里带的 agent 程序；`status`、`events` 两个接口 | `cmd/claudam-control`、`internal/control/api`、`deploy/compose.yaml` | 03 第 4.1、4.2、5 节；05 第 2.5 节 | M1-05、M1-10 | 中 |
| M1-12 | 同步器：建立连接后的四步、下发、长轮询、事件、全量对账、重新播种、代际号检查、对账冲突后停止写入 | `internal/control/sync` | 03 第 3.1、3.2、3.5 节；01 第 7.1、7.5 节 | M1-07、M1-10 | 大 |
| M1-13 | 假资源与端到端的试验台：三个步骤的假资源；两个容器的 Compose；「在某个注入点杀掉、重启、按四条判据检查」的测试运行器 | `test/` | 06 M1；06 第 4.1 节 | M1-04、M1-12 | 中 |
| M1-14 | 协议测试：断线、库重建、代际、证书、动作，以及 06 第 4.2 节里不经过 PVE 的注入点（采纳、写状态、动作、密钥、同步器） | `test/` | 06 M1 验收表；06 第 4.2 节 | M1-13 | 中 |

要点：

- M1-03 对照 07 第 2.1 节逐条实现行为，每条事实至少一个用例（06 第 8 节第 4 步）。它不是「每个接口都返回成功」，要模拟异步任务、克隆锁、SDN 的已写未应用、Guest Agent 的延迟就绪。
- 假资源用构建标签隔开，只存在于测试构建里。M2 装到真机上的 agent 里没有它。
- M1-07 里 03 第 2.7 节（程序与升级）和第 2.8 节（证书）的接口在这一阶段做到「收下、校验、落盘」；目录切换在 M2，试用与回滚的完整流程在 M7。
- 底线的其余 6 条随功能加：第 1 条在 M3（防火墙）、第 7 条在 M3（数据盘）、第 9 条在 M3（SDN）、第 8 条在 M5（删除）、第 12 条在 M4（Guest 执行器）、第 11 条在 M6（宿主机动作）。

### M2 接入与预检

第一次碰真机。这一阶段 agent 在真机上不改 PVE 的任何东西，除了建自己的用户、角色、令牌。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M2-01 | 本地的 Linux 测试环境（systemd 容器，第 6 节）：能跑 systemd、能重启；里面放假的 `/etc/pve` 目录和占位的 `pve-firewall` 单元 | `test/` | 本文第 6 节 | M0 | 中 |
| M2-02 | systemd 单元与两个回退脚本；脚本过静态检查；在测试虚拟机里验证文件锁、单元顺序、连续启动失败触发回滚 | `deploy/agent` | 04 第 2、9.4、11 节 | M2-01 | 中 |
| M2-03 | `claudam-agent init`：私钥与证书请求、数据密钥、本地库、PVE 用户与角色与令牌；每步先查再做 | `cmd/claudam-agent` | 04 第 3.1、10.2 节 | M1 | 中 |
| M2-04 | `claudam-agent probe` 的只读部分与 JSON 报告 | `cmd/claudam-agent` | 04 第 10.3 节 | M1-04 | 大 |
| M2-05 | 事实与清单两个接口的真实采集；宿主机执行器的只读部分 | `internal/agent/server`、`internal/agent/executors/host` | 03 第 2.1 节 | M1-07 | 中 |
| M2-06 | 接入器：指纹比对、一次性密码登录、装公钥、上传并校验程序、写配置、装单元和脚本、签证书、跑预检、启动；每步幂等 | `internal/control/enroll` | 04 第 10.1 节；01 第 10.1 节 | M1-05、M2-02、M2-03、M2-04 | 大 |
| M2-07 | 对外接口：登记、接入、查看宿主机、重装 agent | `internal/control/api`、`api/public/openapi.yaml` | 03 第 4.3 节 | M2-06 | 中 |
| M2-08 | 重装 agent（含重签证书、重置本地库两个选项） | `internal/control/enroll` | 04 第 10.4 节 | M2-06 | 小 |
| M2-09 | 最小升级通道：程序仓、验指纹与签名、切换 `current`、重启、失败回到上一个 | `internal/agent/upgrade` | 03 第 2.7 节；06 M2 | M1-07、M2-02 | 中 |
| M2-10 | 录制：预检时把各只读接口的响应存下来，脱敏后放进 `testdata/pve-9.3.1/` | `cmd/claudam-agent`、`testdata/` | 06 M2 | M2-04 | 小 |
| M2-11 | 一致性用例的只读部分，对着模拟的和真的 PVE 都能跑；真机部分靠环境变量开启 | `test/conformance` | 06 第 3 节 | M2-10 | 中 |

要点：

- root 密码只在一次请求的内存里。M2 验收有一项是在数据库、日志、审计里搜不到它，写接入器时就按这个标准设计调用路径，不要事后再擦。
- 录下来的响应提交前要脱敏：令牌、会话票据不能进仓库。
- 真机窗口 R1 之后，用录制的响应回头校准 M1-03，差异要反映到模拟的 PVE 里。

### M3 HostConfig 与防火墙

第一次改动宿主机。防火墙事务上真机之前，06 的 M3 验收表里标了「模拟」的项必须全部通过。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M3-01 | 宿主机执行器：sshd、sysctl、超线程、systemd、受管文件与原件备份；命令执行做成可替换的接口，测试里用假的 | `internal/agent/executors/host` | 04 第 3.3、12 节 | M2 | 中 |
| M3-02 | HostConfig 控制器与五个简单的段：`SSHHardened`、`KernelConfigured`、`ServicesConfigured`、`LocalStorageReady`、`PoolsReady` | `internal/agent/controllers/hostconfig` | 01 第 5.2 节；04 第 4.3、12.1 到 12.4 节 | M3-01 | 中 |
| M3-03 | `DataDiskReady` 与底线第 7 条：身份核对、空白核对、三种拒绝 | 同上、`internal/agent/invariants` | 04 第 12.5 节 | M3-02 | 中 |
| M3-04 | SDN 事务与底线第 9 条；锁令牌落盘与重启后的回滚；`SDNReady` | `internal/agent/controllers/hostconfig`、`internal/agent/executors/pve` | 04 第 4.2 节 | M3-02 | 大 |
| M3-05 | 防火墙事务的 agent 一侧：规则集与摘要、事务目录、挂回退、写规则、等生效、确认前的核对、探测端口；底线第 1 条；全部 `fw:*` 注入点 | `internal/agent/fwtx` | 01 第 5.3 节；04 第 9 节；06 第 4.2 节 | M2-02、M3-01 | 大 |
| M3-06 | 防火墙事务的控制面一侧：新建连接的外部验证、发起与确认、回退后自动再试一次 | `internal/control/fwconfirm` | 03 第 2.6、3.3 节 | M3-05 | 中 |
| M3-07 | 在测试环境（systemd 容器）里验证：等确认时重启整机，开机守卫在 agent 之前把规则恢复 | `test/` | 06 M3「中途重启」 | M3-05 | 中 |
| M3-08 | 宿主机的巡检与自动纠正：防火墙被关、pve-firewall 停了、超线程、SSH、rpcbind、sysctl；规则被改只报告 | `internal/agent/observers` | 01 第 6.5 节；04 第 4.7、9.6 节 | M3-02、M3-05 | 中 |
| M3-09 | 预检的试写模式：建临时 VNet 和最小 VM 再删掉，顺便录制写接口的响应 | `cmd/claudam-agent` | 04 第 10.3 节末段、第 13 节 | M3-04 | 中 |
| M3-10 | 对外接口：改宿主机配置、`firewall-apply`、`run-checks`、`retry`、`pause`、`resume` | `internal/control/api` | 03 第 4.3 节 | M3-06 | 小 |
| M3-11 | 演练注入命令的预演：06 第 9 节的每条命令和它的还原在测试虚拟机里跑一遍；加一个测试，守住这些命令依赖的写法（agent 写出的 sshd 片段里 `PasswordAuthentication no` 那一行、暂停文件的路径、单元名） | `test/` | 06 第 9 节 | M2-01、M3-01 | 小 |

要点：

- 安全相关的时长全部走 M1-02 里那个可替换的单调时钟。06 第 4.3 节要求「把时钟往回调一小时，任何超时都不受影响」，时钟不可替换就测不了。
- 回退脚本是独立的 shell，不调用 agent 程序。M3-05 的测试要覆盖「agent 确认」和「定时器到点」同时发生的情况：谁先拿到文件锁谁算数。

### M4 网关程序与模板

`claudam-gw` 先在网关实验环境里做完，再接进模板。M4-01 到 M4-04 和 M4-06 不依赖 agent 与控制面，可以和 M1 到 M3 并行。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M4-01 | 网关实验环境：把 `docs/reference/gateway-lab/` 的做法固化成可重复运行的脚本（软件模拟的 Alpine、一台扮演工作 VM 的测试机、一个本地的 SOCKS5） | `test/` | 07 第 4、7 节 | M0 | 中 |
| M4-02 | `claudam-gw apply`：严格校验、按 MAC 认网卡、渲染三个文件、先验后换、失败还原、幂等、退出码 | `cmd/claudam-gw` | 04 第 6.1、6.2、6.4 节 | M4-01 | 大 |
| M4-03 | `claudam-gw status`、`claudam-gw restart-services` | `cmd/claudam-gw` | 04 第 6.3、6.6 节 | M4-02 | 小 |
| M4-04 | `claudam-gw selfcheck`：八项检查、SOCKS5 握手的失败分类、UDP 中继探测、两轮一致才下结论 | `cmd/claudam-gw` | 04 第 6.5 节；01 第 8.3 节 | M4-02 | 大 |
| M4-05 | 嵌入的内容：`claudam-gw` 的 x86 程序、网关的各配置文件、两份配方、工作 VM 的验收脚本 | `internal/guest` | 04 第 6.1、7.3、8 节 | M4-03、M4-04 | 中 |
| M4-06 | 配置光盘的生成（先做技术验证：`go-diskfs` 生成的盘 Alpine 和 cloud-init 都认） | `internal/guest` | 04 第 8.3 节 | M4-01 | 中 |
| M4-07 | Guest 执行器：`agent/exec` 加标准输入、轮询结果、按调用种类的硬超时、输出上限；底线第 12 条 | `internal/agent/executors/guest` | 04 第 4.4 节；02 第 9 节；07 第 2.1 节 | M1-04 | 中 |
| M4-08 | Template 控制器：下载、建临时 VM、安装、封装；失败后删半成品从头建；退役；制品清单 | `internal/agent/controllers/template` | 01 第 5.4 节；04 第 4.4、5.3、8 节 | M3、M4-05、M4-06、M4-07 | 大 |
| M4-09 | 控制面：模板的接口、VMID 与临时地址的分配、Ubuntu 校验值的获取、默认模板 | `internal/control/api`、`internal/store/pg` | 03 第 4.4 节；05 第 2.3 节 | M1-11 | 中 |

要点：

- `claudam-gw` 要嵌进 agent，所以构建顺序是先编 `claudam-gw` 再编 `claudam-agent`，Makefile 里写成依赖。日常跑单元测试时不该被这个顺序卡住，嵌入的位置要允许一个占位文件。
- M4-02 的验收里有一项是 `apply` 之后在网关的全部日志里搜不到密码，秘密只走标准输入。

### M5 一组

第二重的阶段。故障注入的面最大：04 第 4.5、4.6 节每个操作四个注入点。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M5-01 | Tenant 控制器的骨架：开通位、按输入摘要找第一个要做的步骤、`Blocked` 的各种原因与出口；`Admitted`、`NetworkReady` | `internal/agent/controllers/tenant` | 01 第 5.5、6.1 节；04 第 4.5 节 | M4 | 大 |
| M5-02 | 网关的创建与 VM 防火墙：克隆、基线配置、目标 VMID 上已有 VM 时的判断顺序；规则摘要；换代理时先加后删 | 同上 | 04 第 4.5、5.1、5.5 节 | M5-01 | 中 |
| M5-03 | 网关的配置与验收：`configDigest`、下发、两轮自检、宿主机上的三角判断、出口 IP 查重 | 同上 | 04 第 6.4、6.5 节；01 第 8.3 节 | M5-02 | 中 |
| M5-04 | 工作 VM：克隆、扩盘、基线配置（含 cloud-init 和磁盘限流，显式发 0 的字段绕开库）、开机、验收探测、读主机公钥 | 同上 | 04 第 4.5、5.2、7 节；07 第 2.3 节 | M5-01 | 中 |
| M5-05 | 删除：八步、删除额度的计数与落盘、底线第 8 条、清除与墓碑 | 同上 | 01 第 4.5 节；04 第 4.6 节；05 第 3.3 节 | M5-02、M5-04 | 中 |
| M5-06 | 代次：重建网关、重装工作 VM；规格变大时对增量再做准入 | 同上 | 01 第 4.4、10.6 节；02 第 5 节 | M5-05 | 中 |
| M5-07 | 调度：一个事务里取号位、取代理、生成编号、生成工作 VM 密码及其哈希、生成本组的平台密钥、填满 `spec`；幂等键；不可调度时每分钟重试 | `internal/control/scheduler` | 01 第 8.2 节；05 第 2.3、2.6 节 | M1-10 | 大 |
| M5-08 | 代理池：导入、状态机、出口 IP 查重、开通时自动换的五个条件、熔断 | `internal/control/proxies` | 01 第 8.3 节；05 第 2.4 节；03 第 4.5 节 | M1-10 | 大 |
| M5-09 | 控制面视角的阶段：01 第 5.6 节的全部转换，每一条都以版本对上为前提；历史 | `internal/control/status` | 01 第 4.2、5.6 节 | M1-10、M1-12 | 中 |
| M5-10 | 控制面的销毁：保留期、撤销、到期下发 `Absent`、清除、释放号位、代理标为 `Used`；密钥的清理 | `internal/control/` | 01 第 4.5、7.7、10.7 节 | M5-09 | 中 |
| M5-11 | 对外接口：一组与代理的全部接口，含取密码的接口 | `internal/control/api` | 03 第 4.5、4.6 节 | M5-07 到 M5-10 | 中 |
| M5-12 | 故障注入的全面过一遍：04 第 4.5、4.6 节每个操作四个点，加 `tenant.gw.apply:sent`、`schedule:pre-commit`；「不误换」「熔断」「换代理恰好重做三步」 | `test/` | 06 M5 验收表；06 第 4 节 | M5-01 到 M5-11 | 大 |

要点：

- M5-07、M5-08、M5-09 是控制面的纯逻辑，只依赖 M1 里控制面的部分，可以在 M3、M4 期间提前做。
- 「不误换」是 00 里 S5 那个事故的回归测试：让状态回报延迟，控制面不能根据上一个代理的失败结果再换一次。它要在 M5-09 里作为第一批用例写。
- 开始真机验收前要拿到代理清单的样例，确认格式、有没有域名形式的、UDP 的支持情况（06 第 5 节）。

### M6 健康、保护与宿主机动作

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M6-01 | 一组的健康条件与自动纠正：网关停了、不见了、服务异常、配置不符、防火墙被改；工作 VM 的电源与限流 | `internal/agent/observers`、`internal/agent/controllers/tenant` | 01 第 6.5 节；04 第 4.7 节 | M5 | 中 |
| M6-02 | 防抖：进入、连续一小时无偏差后自动退出、`Retry` 立即退出 | `internal/reconcile` | 01 第 6.5 节；05 第 3.2 节 | M6-01 | 小 |
| M6-03 | 孤儿：发现、报告、消失，各记一次事件 | `internal/agent/observers` | 01 第 4.5 节；05 第 3.4 节 | M5 | 小 |
| M6-04 | 删除保护补齐：`AllowBulkDelete`、`Retry` 的 `DeleteQuota`、重启后按墙上时间保守重建窗口 | `internal/agent/actions` | 01 第 4.5 节；05 第 3.3 节 | M5-05 | 小 |
| M6-05 | 本机准入把手动建的 VM 算进去；容量不够时每 5 分钟重新评估 | `internal/agent/controllers/tenant` | 01 第 6.7 节 | M5-01 | 小 |
| M6-06 | `UpgradePackages` 与 `Reboot`：临时单元、开机标识、维护状态、底线第 11 条的排他与最小间隔 | `internal/agent/actions` | 01 第 10.8 节；04 第 4.8 节；02 第 6.2 节 | M3-01 | 中 |
| M6-07 | 宿主机其余的健康条件：时间同步、固态盘磨损、存储空间、证书有效期、root 二次验证、PVE 版本 | `internal/agent/observers` | 01 第 5.2、9.4 节 | M3-08 | 中 |
| M6-08 | 环境类故障的测试：PVE 接口长时间不通、`/etc/pve` 只读、存储离线、磁盘写满、Guest Agent 不响应、控制面全超时、时钟回调 | `test/` | 06 第 4.3 节 | M5-12 | 中 |

### M7 升级加固、续期、备份与演练

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M7-01 | 升级的完整流程：排空、试用期定时器、试用模式、外部确认、四个回滚入口、失败名单、看门狗；全部 `upgrade:*` 注入点 | `internal/agent/upgrade`、`internal/control/sync` | 01 第 5.7 节；04 第 11 节；03 第 3.4 节 | M2-09 | 大 |
| M7-02 | 证书续期，两个方向 | `internal/control/sync`、`internal/pki` | 03 第 2.8、3.6 节 | M1-05 | 中 |
| M7-03 | 备份：定时、加密（age）、保留份数；恢复后的只读启动 | `internal/control/backup` | 09 第 8 节；03 第 5 节 | M1-11 | 中 |
| M7-04 | 接管与从 agent 导入：代际号加一的顺序、导回 `spec` 字节、数据库有而 agent 没有的等负责人决定、墓碑导入、代理状态重新对一遍 | `internal/control/sync` | 01 第 7.1 节；03 第 3.7 节；05 第 2.6 节；09 第 3.1 节 | M1-12 | 大 |
| M7-05 | 重新接入（`reenroll`）：换控制面 CA、`controller.json`、发布签名公钥，重签证书，保留本地库 | `internal/control/enroll` | 03 第 4.3 节；09 第 3.3 节 | M2-06 | 中 |
| M7-06 | 把 09 的每个流程演练一遍，手册里和实际不符的地方先改手册 | `docs/09-operations.md` | 09 全文 | M7-01 到 M7-05 | 中 |
| M7-07 | 备份上传到兼容 S3 的存储：`backup_remote` 表和三个接口、上传与重试、状态和事件、假的 S3 和 `make s3lab`（2026-12-16 加，`docs/proposals/backup-s3.md`） | `internal/control/backup`、`internal/control/api`、`internal/store/pg` | 08 第 2.16 条；03 第 4.2 节；05 第 2.5 节；09 第 8 节 | M7-03 | 中 |

### M8 平台接入点

2026-12-14 加（08 第 5.11 到 5.14 条）。验收表在 06 的 M8。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M8-01 | 沙箱：照 PVE 的规则复现端口转发和连接跟踪分区（07 第 6.5 节 A10，先做，不行就带着两条退路的结果找负责人）；Alpine 接入点、每组一个 sshd 和按端口限速、端口段的写法（07 第 6.5 节 B1 到 B6）、经中转口进工作 VM；把 07 第 6.5 节各项的结论补进 07 | `reference/gateway-lab/` 同一套方法 | 07 第 6.5、7 节 | — | 中 |
| M8-02 | `AccessPoint` 的类型、校验、规范化、步骤输入；号位到对外端口的算法（`internal/core`，控制面和 agent 共用）；底线 14 及其「违反即拒收」的测试；`SSHPrivateKey`；模板角色 `Access` | `internal/resources`、`internal/core`、`internal/agent/invariants` | 02 第 3、6.1、10 节；01 第 6.8 节 | — | 中 |
| M8-03 | `claudam-ap` 七个子命令和 agent 一侧的输入输出、退出码、两种摘要（带固定输入对固定输出的测试数据）；每组一个 sshd 的建、启停、删，每组的主机私钥 | `cmd/claudam-ap`、`internal/guest/apapi` | 04 第 14.8 节 | M8-01 | 大 |
| M8-04 | 接入点模板的配方 | `internal/guest`、`controllers/template` | 04 第 14.9 节 | M8-03 | 小 |
| M8-05 | AccessPoint 控制器：四个步骤、删除与重建（全部注入点）、宿主机 nat 表的端口转发（`executors/host`，对着 `test/fakehost` 的注入测试）、健康纠正（按组重启 sshd、按端口探测）、账号的对齐与中转核对、慢巡检；收下声明一侧：去掉 M8-02 留下的对 `AccessPoint` 的拒收，收下时把本机其他没清除的接入点作为 `Peer` 传给底线 14，`/v1/info` 的 `counts` 加 `AccessPoint`，密钥被接入点的账号引用时不能删（02 第 6.1 节），`schemaRevision` 加一；端口转发、账号、VM 防火墙在写之前各过一遍底线 14 的检查函数（`Inv14Forward`、`Inv14NATHook`、`Inv14Account`、`Inv14APFirewall`） | `internal/agent/controllers/accesspoint`、`internal/agent` | 04 第 14.3 到 14.7 节 | M8-02 到 M8-04 | 大 |
| M8-06 | 控制面：`access-key`、接入点的接口、账号列表的重算、存工作 VM 的主机公钥、两种按组的私钥（平台私钥、接入点主机私钥）的生成与下发（生成后用 `resources.CheckSSHPrivateKey` 自查）、已有组登记公钥时补生成主机私钥、从外面按账号测各组的端口、`access` 视图、总览里的 `accessPoint`（03 第 4.2 节）、模板接口收角色 `Access`（03 第 4.4 节）、接管导回 `AccessPoint`（03 第 3.7 节）、迁移、OpenAPI；只有接入点的声明（和 `Access` 模板、`SSHPrivateKey` 密钥）要求 agent 的新修订号（`resources.min_schema_revision`），组的调度不因 agent 没升级而变成 `AgentTooOld`（现在 `scheduler` 拿 agent 的修订号和控制面自己的整体比） | `internal/control/…`、`api/public/openapi.yaml` | 03 第 3.2a、4.6、4.8 节；05 | M8-02 | 中 |
| M8-07 | 一致性用例补新接口（读回接入点，06 第 3 节）；模拟的 PVE 补克隆不带 `pool`：传空串按真的 PVE 拒收，资源池成员按 `GET /pools?poolid=` 读，防火墙端口列表按 pve-firewall 校验（07 第 2.19 节） | `test/conformance`、`test/fakepve` | 06 第 3 节；07 第 2.19 节 | M8-05 | 小 |

### M9 管理界面

2026-12-15 加（08 第 1.9、1.13 到 1.15、2.14、2.15、8.6 到 8.9 条）。验收表在 06 的 M9，设计在《11-web-admin.md》。全部在本机做，不碰真机，不改 agent。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M9-01 | **做过了**。真的控制面上在用。会话：`sessions` 表（含管理令牌指纹、范围、标签）和 `audit_log.actor` 的迁移；登录、退出；会话令牌的认证和放行表（各档先都不放开）；登录限速、错误码 `RateLimited`、事件 `CP_LOGIN_FAILED`；登录的固定审计摘要；先认证再读正文；接管时清空会话；两个配置项；备份不带会话数据（11 第 9 节第 5 项在这里核）；全部响应带 `no-store` 和 `nosniff`；OpenAPI | `internal/control/api`、`internal/store/pg`、`internal/control/app`、`internal/control/backup`、`internal/resources`、`api/public/openapi.yaml` | 11 第 3 节；03 第 4.9 节；05 第 2.5 节；02 第 7.4、8 节 | — | 大 |
| M9-02 | **做过了**。接口第一批（03 第 4.9 节）：`GET /api/v1/meta`（含各资源的阶段）；`status` 加字段、`attention` 含 `Unschedulable`、`status/brief`；宿主机的 `writeBlocked`、换代理熔断、防火墙确认流程和 agent 升级在不在跑，`facts` 按需取；`PATCH config` 收 `If-Match`、错误码 `PreconditionFailed`；事件按时间倒着翻页；组列表加五项；组历史分页；模板列表加 `usedBy`；`tenants.ap_host_pub` 的迁移；`CLAUDAM_ALLOWED_HOSTS` 去空白；界面用到的响应在 OpenAPI 里写全字段；生成前端用的 `meta.json` | `internal/control/api`、`internal/store/pg`、`internal/control/fwconfirm`、`internal/control/sync`、`api/public/openapi.yaml` | 03 第 4.9 节；05 第 2.3 节；08 第 7.20、7.21 条 | — | 大 |
| M9-03 | **做过了**。负责人在自己的浏览器里打开过（11 第 9 节第 1、7 项）。前端骨架：`web/admin` 的工程、锁版本（清单补进 08 第 2.14 条）、容器里的安装和构建、类型生成、请求的公共代码、会话令牌的存取、登录页、状态栏和只读横幅、导航；`web` 容器、Caddyfile、响应头；Compose 加 `web` 并分网络；Makefile 的几条命令；11 第 9 节的待核各项（第 5 项除外），结论补进 11；web 容器的实验 `make weblab` | `web/admin`、`deploy/compose.yaml`、`Makefile`、`test/weblab` | 11 第 2、4、7、9 节 | 登录页要 M9-01，其余不依赖 | 中 |
| M9-04 | **做过了**。负责人用过 `make web-dev`，包括 `WRITES=1`。开发环境和固定数据：`make web-dev`（登录只读的会话、开发服务器只转发读请求、换上会话令牌、`WRITES=1` 的开关、停掉时撤销会话）；`src/fixtures/` 摆出每一种要显示的情形；OpenAPI 补上各资源 `status` 的结构，Go 的测试核对和结构体一致；Playwright 的接口桩；`make weblab` 加开发服务器 | `web/admin`、`web/dev.sh`、`Makefile`、`api/public/openapi.yaml`、`test/weblab` | 11 第 8 节 | M9-01、M9-02、M9-03；连真的控制面要先重建它（由你同意） | 中 |
| M9-05 | **做过了**。负责人在真的控制面上看过一遍。只读页面：总览、组、宿主机、接入点、代理池、模板、事件、系统。做完由你在真的控制面上看一遍，改 09 第 6 节 | `web/admin/src` | 11 第 5 节 | M9-02 到 M9-04 | 大 |
| M9-06 | **做过了**。负责人在真的控制面上点过一部分：`run-checks`、停用和放回代理、`verify`、重启网关服务、关开工作 VM、开通、登记公钥、改限流、导入代理（审计里记成会话）。第一档操作；发出操作后按四种返回跟到结果。用固定数据全过后，放行表对会话放开第一档（重建控制面，由你同意）。做完改 09 第 9 节 | `web/admin/src`、`internal/control/api` | 11 第 5、6 节 | M9-05 | 中 |
| M9-07 | **做过了**。负责人在真的控制面上点过销毁、重建网关、重装工作 VM、换代理、删模板。第二档操作和确认框；放开第二档同上 | `web/admin/src`、`internal/control/api` | 11 第 6 节 | M9-06，且你用过第一档 | 中 |
| M9-08 | **做过了**（固定数据全过，已对会话放开）。真的控制面上还没点过，第一次真用是 M10-08 的升级 agent。第三档：改 `HostConfig`（带 `If-Match`）和防火墙事务的进度、升级和重启的前置检查、升级 agent；放开第三档同上 | `web/admin/src`、`internal/control/api` | 11 第 6 节；09 第 5 节 | M9-07，且你用过第二档；M9-09 里的 `artifacts` 接口 | 大 |
| M9-09 | **做过了**（固定数据全过）。真的控制面上撤销过会话；标为已看、改备注还没点。接口第二批和对应的页面 | `internal/control/api`、`web/admin/src` | 03 第 4.9 节 | M9-05 | 中 |
| M9-10 | **做过了**（固定数据全过；第二批的几条测试跟着新组件改，在后一个提交里）。已部署到真的控制面。样式和组件（2026-12-17 加，负责人定）：shadcn/ui 换成 Base UI 版本并补齐组件；侧边栏和顶栏；阶段、条件、原因码中文在前；操作写成中文的动作加一行后果，详情页集中到「操作」和「危险操作」两张卡片；确认框是对话框；整页检查改为「没有样式标签、没有报错」。只改界面，不改接口和 claudam-control | `web/admin` | 11 第 5、6、7 节；方案 `proposals/web-admin-style.md` | M10-07 已提交 | 大 |

M9-01、M9-02 互不依赖，可以并行；M9-03 的大部分也可以同时做。M9-05 做完就能替代 09 第 6 节的那条 curl。到 M9-06 为止都不涉及破坏性操作。

M9-01、M9-02、M9-06 到 M9-09 改的是 claudam-control，要重建控制面才用得上（不动 agent）；每次重建由负责人同意。开发环境只读地连真的控制面（08 第 1.15 条）；自动化测试只用固定数据，不连任何控制面。开发时要在真的控制面上试操作，由负责人打开开关、自己点。

### M10 开通时给工作 VM 装环境

2026-12-17 加（08 第 5.9、5.16 条）。验收表在 06 的 M10；方案和来龙去脉在 `docs/proposals/work-software.md`。要改 agent 和控制面。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M10-00 | 手动预检。**做过了**（2026-12-17）：负责人在 `ag3HVE` 的工作 VM 里经真的代理装成了 Node 和 Meridian | — | 07 第 2.24 节 | — | 小 |
| M10-01 | 沙箱核对。**做过了**（2026-12-17）：Guest Agent 跑长命令的行为、壳的原型、两个安装项的脚本 | `docs/reference/install-lab/` | 07 第 2.21、2.25 节 | — | 中 |
| M10-02 | 改设计文档。**做过了**（2026-12-17）：01 到 06、09 到 11 | `docs/` | 方案第 11 节 | M10-01 | 中 |
| M10-03 | **做过了**（2026-12-17）。共用的规则：`work.software` 的类型、校验、可变性；步骤表和连带重做；原因码；两种调用的超时；修订号 3 和 `MinSchemaRevision`。摘要的测试数据加一行、旧的不动。agent 按步骤表逐行找控制器里的步骤，表里多一行而控制器里没有，组就永远做不完，所以同时在 agent 里放这一步的观察部分：没有安装项、或这一代交付过，就算完成；有安装项而还没交付的，在 M10-05 之前一律当作失败（`InstallFailed`）。`version.SchemaRevision` 留在 2，到 M10-05 真会装了才升到 3：控制面不给修订号 2 的 agent 发带安装项的组，那条失败的路走不到 | `internal/resources`、`internal/version`、`internal/agent/controllers/tenant` | 02 第 4.3、5、7.2、9 节 | M10-02 | 小 |
| M10-04 | **做过了**（2026-12-17；沙箱那一轮在 07 第 2.25 节「正式的壳」）。壳：生成两种调用的内容、解析返回（当不可信数据）；对着真的 `sh` 跑的测试（Ubuntu 24.04 的容器，`make test-install-shell`，进 `make ci`）；用沙箱跑一遍 | `internal/guest` | 04 第 7.3a 节；06 第 3 节「安装的壳」 | M10-02 | 中 |
| M10-05 | **做过了**（2026-12-17）。agent：第十步、`work_install` 表、状态里的 `software`、3 次即停、装完再验、两个注入点、底线 12 的测试；`test/fakepve` 的 `exec-status` 改成取一次就删，加模拟安装过程的 Guest 处理函数；04 第 13 节第 30 项（回滚）有结论 | `internal/agent/controllers/tenant`、`internal/agent/store`、`test/fakepve` | 04 第 7.3a、7.4 节；05 第 3.2 节 | M10-03、M10-04 | 大 |
| M10-06 | **做过了**（2026-12-17）。控制面：迁移（两张表、一列、两个内置项）、四条接口、密钥写法的检查、调度时抄进声明、`PATCH` 和 `reset-work` 的 `software`、调度和下发看修订号（agent 升级确认之前不发带安装项的组，04 第 13 节第 30 项）、组详情里脚本换成摘要、审计、放行表、OpenAPI | `internal/control`、`api/` | 03 第 3.2、4.6、4.10 节；05 第 2.3、2.6 节 | M10-03 | 大 |
| M10-07 | **做过了**（2026-12-17，固定数据全过）。管理界面：开通表单、组详情、重装的确认框、安装项页；固定数据 | `web/admin` | 11 第 5、6 节 | M10-06；M9-07 | 中 |
| M10-08 | 真机（窗口 R14）：升级 agent 和控制面，开一组带两项的，核对；改 09 第 12 节里的用时和流量。**大部分做过了**（2026-12-17）：升级；开 `yw492X`，经代理 `nodejs` 20 秒、`meridian` 22 秒，在代理上下行约 511 MB，交付后没有再调 Guest Agent（07 第 2.26 节）。没做的：从接入点登进去看（这一组没登记公钥；四个命令在不在由两项的核对命令核过）；04 第 13 节第 28 项的「查进度几百次」没走到；测试组还没销毁 | — | 06 的 M10 验收「真机」一行；04 第 13 节第 28、29 项 | M10-05、M10-06，由负责人发起 | 小 |
| M10-09 | **做过了**（2026-12-18，模拟环境全过；agent 升到 `80a0ce9` 后在真机上开 `a4UGqS` 核过每一步的进度和条件时间，07 第 2.27 节）。一轮对账做完一步就发布状态（R14 发现，08 第 7.22 条，方案 `docs/proposals/step-progress.md`）：`reconcile.StepRunner.Run` 有一步新变成真就停下、下一步报 `InProgress`、立刻再入队；Tenant、Template、AccessPoint 跟着变，HostConfig 不变；改受影响的测试 | `internal/reconcile`；各控制器的测试 | 01 第 6.2 节；04 第 4.5 节；06 的 M10 验收「一轮做完一步就发布」 | —，agent 要升级才生效 | 小 |
| M10-10 | 开组时由平台生成租户的登录密钥（08 第 5.18 条，方案 `docs/proposals/generated-access-key.md`）。设计文档**改过了**（2026-12-18：01、03、05、06、08、09、11）；**做过了**（2026-12-18，`73c3fd1`）：06 M10 验收「登录密钥」各项过了；真机一项在控制面升级后开 `mypUpK` 经接口核过（OpenSSH 认生成的私钥、`ssh -i` 登进、重新生成后旧的被拒、删掉存着的私钥后已存下的仍能进），界面上的看私钥、复制没在真机上点。控制面：一次只加列的迁移；调度事务里生成（已登记租户公钥的跳过）；`credentials/access-key` 的 `GET`、`DELETE`，`generate-access-key`；`PUT`、`DELETE access-key` 删掉存着的私钥；清除时置空；`access.key` 的 `source`、`privateKeyStored`；取用的固定审计摘要；放行表三行；OpenAPI。界面：组详情「接入」的看私钥（复制、60 秒隐藏）、重新生成、删掉存着的私钥、「生成登录密钥…」；发给租户的文字两种版本；开通结果的提示；固定数据和开发服务器的转发测试。不改 agent、`claudam-ap`，不升修订号，不碰宿主机；真机一项由负责人发起（06 M10 验收「登录密钥：真机」） | `internal/control/tenants`、`internal/control/api`、`internal/store/pg`、`api/public/openapi.yaml`、`web/admin` | 03 第 4.6 节；05 第 2.3、2.6 节；11 第 5、6 节 | M10-09 | 中 |

M10-03 到 M10-06 不依赖 M9，M10-04 和 M10-03 可以并行，M10-05 和 M10-06 可以并行（分别在 agent 和控制面）。M10-07 要等 M9 的第二档（M9-07）做完：改、删安装项在第二档。没有界面时用接口也能用全部功能。

升级的先后：先升 agent（修订号 3），再升控制面；反过来也不会出错，只是带安装项的组在 agent 升级之前是 `Unschedulable`（`AgentTooOld`）。两次升级都由负责人同意。

---

### M11 全部改名为 claudam

2026-12-18 加（08 第 3.5 条）。验收表在 06 的 M11；方案在 `docs/proposals/rename-claudam.md`，它的第 7 节是阶段的划分。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M11-01 | 改设计文档。**做过了**（2026-12-18）：01 到 11 和 README 的名字换新，07 加第 2.28 节，08 加第 3.5 条，04 加第 15 节 | `docs/` | 方案第 8 节 | — | 中 |
| M11-02 | 控制面的名字。**做过了**（2026-12-18） | `cmd/claudam-control`、`internal/control`、`deploy/`、`web/admin` | 方案第 2 节 | — | 中 |
| M11-03 | 切换脚本 `deploy/rename-claudam.sh` 和 `make test-rename`。**做过了**（2026-12-18，一次性容器里全过；经旧控制面备份那一步没测，它要一个在跑的旧控制面） | `deploy/` | 09 第 10.1 节 | M11-02 | 小 |
| M11-04 | 修订号 4 的兼容层：协议、布局、名字的家族、配方 2 和退役的配方 1；控制面经 SSH 的重装、试写探测按宿主机的布局做，接入在旧布局上拒绝（04 第 15.1 节）。**做过了**（2026-12-18，单元和模拟） | `internal/resources`、`internal/core`、`internal/agent`、`internal/guest`、`internal/control/agentclient` | 01 第 7.6 节，04 第 15 节 | — | 大 |
| M11-05 | 新配方的网关、接入点程序重新编进 agent（`make agent`）。**做过了**（2026-12-18）：`internal/guest/assets` 里是 `claudam-gw`、`claudam-ap`；真机上按配方 2 建的模板和重建后的网关、接入点里跑的就是它们（M11-08） | `internal/guest/assets` | 04 第 15.3 节 | M11-04 | 小 |
| M11-06 | 布局迁移：`migrate-layout` 接口，控制面经 SSH 做，带每一步的故障注入测试。**做过了**（2026-12-18）：对着 `test/fakessh`（带状态的 `systemctl`、假 `pvesh`）每条远端命令连同退回各断一次再重跑、退回后一字不差、前置检查逐条拒绝、令牌的秘密不出宿主机、迁过之后带「重签证书」的重装、重新接入和接入的重跑照常做完且本地库还在；接口、放行表、界面的按钮对着固定数据；一次性容器里真的 systemd、sshd 和 dash 跑通迁移、两种退回和之后的重启（06 M11「布局迁移：真的 systemd」）。真机还没做（M11-08），PVE 上的 `pvesh` 和令牌的行为只对照了源码（07 第 2.28 节） | `internal/control/enroll`、`internal/control/api`、`web/admin`、`test/systemd` | 方案第 5.3 节，04 第 15.5 节 | M11-04 | 大 |
| M11-07 | 对象迁移：`migrate-objects` 接口；agent 按新家族收敛（资源池、SDN 换 zone、nat 表、防火墙注释、标记和名字），对着 `test/fakepve` 的故障注入测试；SDN 一段沙箱演练。**代码做过了**（2026-12-18，04 第 15.4 节）：单元测试（可变性只放行这一种换法、底线 4、`sdntx` 预看差异的第二个例外、VM 防火墙注释重写到一半的两种形状）；对着 `test/fakepve` 的整套迁移（旧家族的宿主机：一组已交付、一组只有网关、一个模板、接入点、别人的 VM；交付过的工作 VM 不改名，之后 `FirewallApply` 换掉宿主机规则的注释）、每段每个写操作的 `:pre`、`:sent`、`:done`（`sdn.apply` 另有 `:tracked`）崩溃后重启收敛、拒迁的各种情形、旧池里有别的东西、VM 带锁、读写之间配置被改；组在迁移前后照常、迁后重装的工作 VM 用新名字；控制面的接口和放行表对着 PostgreSQL；界面用固定数据。旧家族的行为不变（原有测试照过），各步骤的输入摘要不变（测试数据只加 `ObjectsMigrated` 一行）。**嵌套 PVE 里的 SDN 演练做了，没通过**（2026-12-18，`reference/sdn-lab/`，07 第 2.31 节）：演练程序（`536eece`）在快照 `old-family` 上跑完、报「通过」，生成的配置只差版本行、平台网桥名和别名，`vmbr0` 不变，各组网桥不动；但内核里的 `ccplat` 网桥挂着接入点的网卡，节点重载不删它，接入点的 `net0` 热插到 `plat` 成功之后，回接入点的路由仍走 `ccplat`，接入点不通，再应用一次 SDN 才恢复。要改：`ObjectsMigrated` 换网卡之后再重载一次、按内核核 `ccplat` 已删（`sdntx` 第 9 步现在看的是 PVE 的网桥列表）；04 第 15.4.7 节「`plat` 网段的 SNAT 只有一条」不成立。**按演练改了**（2026-12-18，04 第 4.2 节「留在内核里的网桥」、第 15.4.3 节）：`sdntx` 第 9 步看内核（`ip -j link show`），删掉的网桥还挂着网卡就 `BridgeNotRemoved`（Blocked，不重载），`ccplat` 在 SDN 事务里是「可以留下的」；接入点排在最后，换网卡之后紧接着清理（再应用一次 SDN）；租户删除时 VNet 已删、网桥还在的也清理；应用之后换网卡之前重启，`ObjectsMigrated` 冷改网卡、接入点由它的控制器起（07 第 2.30 节）；演练程序加 `-ap-vmid`，实验室加 `rehearse.sh harness [--swap]`。验证：单元测试（`sdntx` 的内核网桥、清理、`BridgeNotRemoved` 两类）；对着 `test/fakepve` 和 `test/fakehost`（模拟里加了内核网桥和 ifupdown2 留网桥的行为、热插到不存在的网桥失败、开机）：整套迁移恰好两次应用、清理那次的 `sdn.lock`、`sdn.apply`（含 `:tracked`）和接入点那次写的崩溃后重启收敛、`ccplat` 上有别的网卡时 Blocked 不重载、拿走后收敛、重启的情形、接入点控制器在网桥回来之前不算纠正也不算反复、租户删除挂着网卡时 Blocked。没跑的：要 PostgreSQL 的控制面测试、界面的测试（这台电脑的 Docker 停着）。**沙箱重跑演练，通过**（2026-12-18，`1b6d151`，`reference/sdn-lab/` 的 `run-logs/07` 到 `09`，07 第 2.31 节）：`rehearse.sh harness` 只做 SDN 这一段时 `ccplat` 留着、报通过，带 `-ap-vmid 900` 时网卡换到 `plat`、紧接着再应用一次，`ccplat` 从内核里没了，平台网段只剩 `plat` 的路由，接入点、网关、租户网都通；生成的配置只差版本行、平台网桥名和别名，`vmbr0` 不变，各组网桥不重建，`interfaces.new` 前后都不在；连续 ping 里网关一侧和租户网一次没丢，接入点从换网卡到清理做完断开 17 秒（软件模拟）；`ip -j link show` 的 `master` 和 `/sys/class/net/<网桥>/brif` 一致（07 第 2.31 节那条待核的核过了）。`reboot.sh`（应用之后、换网卡之前重启）：开机不建 `ccplat`，接入点起不来（`startall` 任务却是 `TASK OK`），冷改网卡、不用清理，之后起在 `plat` 上。`rehearse.sh harness --swap`：`ccplat` 上还挂着别的网卡时 `BridgeNotRemoved`、退出码 1、不应用，拿走后再跑就过、网卡不再写。**没核的**：接入点的系统在热插断链时清不清 ARP 缓存（`plat` 的 MAC 取自重建的 `fwpr`，和原来 `ccplat` 的不同；不清就要等缓存过期，多断几十秒，07 第 2.31 节）。**没做的**：真机（M11-08） | `internal/agent/controllers`、`internal/agent/sdntx`、`test/fakepve` | 方案第 5.4、6 节 | M11-04 | 大 |
| M11-08 | 真机：控制面切换、升级 agent、两步迁移、新模板和重建，每一步由你发起。**做了前四步**（2026-12-18、19）：控制面切换；agent 从修订号 3 直接升到 5（`7b5d762`，用发布包里的 agent，试用期过、外部确认）；布局迁移（`CP_HOST_LAYOUT_MIGRATED`，agent 离线约 20 秒，库标识不变，旧的 PVE 用户和角色删掉了）；对象迁移（第 4 代，8 秒内收敛，接入点断开不到 3 秒，07 第 2.31 节）和一次防火墙事务（规则摘要不变，备注换新，外部确认）。每一步前先备份。新模板和重建（方案第 5.5 节，2026-12-19）也做了：配方 2 的网关、接入点模板各建一个（同样的镜像和 sing-box，约 1.5 分钟 `Ready`），新组的缺省网关模板换成新的；四组的网关逐个重建，每组约 100 秒回到 `Ready`，代理核对通过；接入点重建约 30 秒，其间从外面连一个账号端口断了约 30 秒；之后旧的两个模板没人用了，删掉。核对：网关里是 `claudam-gw`、接入点里是 `claudam-ap`，没有 `ccgw`、`ccap`；宿主机全部条件为真。**M11 的真机部分做完了**；工作模板（配方 1）照常用，不在这一步换 | — | 方案第 5 节 | 各自的前一步 | — |

M11-06、M11-07 都要先改文档（03 的两个接口，11 第三档的两个操作）再写代码。上真机的先后照方案第 5 节：控制面切换、升级 agent 可以先做，宿主机上的名字一直是旧的，照常运行。

### M12 控制面搬到宿主机，界面对公网

2026-12-18 加（08 第 1.16 到 1.18、2.17、2.18、8.11、9.7 条）。验收表在 06 的 M12；方案在 `docs/proposals/control-plane-on-host.md`、`docs/proposals/web-admin-public.md`，前者的第 7 节是先后。不改 agent。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M12-01 | 改设计文档。**做过了**（2026-12-18）：01、02、03、05、06、07、08、09、10、11 | `docs/` | 两份方案 | — | 中 |
| M12-02 | 仓库不带真机的身份：占位符、`make check-public`。**做过了**（2026-12-18） | `deploy/public/`、`Makefile` | 08 第 2.18 条 | — | 小 |
| M12-03 | 登录：迁移 13、`credential`、新的会话接口、两类主机名、按来源和全局的限速、来源地址、重新验证、OpenAPI。**做过了**（2026-12-18）：06 M12 验收「一次性码」「密码」「设密码和验证器」「两类主机名」「来源地址」（单元的部分）「限速」「有效期」（服务端）「重新验证」（单元的部分）「换管理令牌」「密钥不落地」都在单元测试里验证（`internal/control/credential`、`internal/control/api`、`internal/control/app`、`internal/control/backup`，竞态检测下）；还没上真的控制面 | `internal/control/credential`、`internal/control/api`、`internal/control/app`、`internal/store/pg`、`api/` | 03 第 4.1、4.9、5 节，05 迁移 13 | — | 大 |
| M12-04 | 外部确认的开关 `CLAUDAM_EXTERNAL_CHECKS`。**做过了**（2026-12-18）：06 M12 验收「外部确认的开关」在单元测试（`accesspoint`、`sync` 的升级、`api` 的宿主机视图）和模拟（`internal/agent/controllers/hostconfig` 里对着进程内 agent 和模拟防火墙走完整个事务，`on`、`off` 各一遍）里验证；还没上真机 | `internal/control/fwconfirm`、`internal/control/sync`、`internal/control/accesspoint` | 03 第 3.2a、3.3、3.4 节 | — | 小 |
| M12-05 | 界面：登录页、重新验证的框、固定数据、开发环境。**做过了**（2026-12-18）：06 M12 验收「登录页」「有效期」的 cookie 一项、「重新验证」的页面一项在固定数据（vitest）和浏览器（Playwright，`make web-e2e`）里验证；`web/dev.sh` 过了 shellcheck，`make web-dev` 本身（连真的控制面）没跑，`test/weblab` 里对它的用例归 M12-06 改 | `web/admin`、`web/dev.sh` | 11 第 3、8.1 节 | M12-03 的接口定了 | 中 |
| M12-06 | Caddy 的配置拆分、宿主机的 `Caddyfile`、`test/weblab`。**做过了**（2026-12-18）：06 M12 验收「Caddy」在 weblab 里对着 Pebble 验证（证书经 TLS-ALPN 申请下来、不是主域名的请求和没有 SNI 的握手不转给 claudam-control、HSTS 不带 `includeSubDomains`、不听 UDP 443 和 TCP 80、响应头和 11 第 4.3 节相同），`make web-e2e` 证明 Compose 的界面镜像行为不变；这两样是在并入 M12-03 之前跑的。并入之后 weblab 去掉了旧登录的分支，只走 03 第 4.9 节的登录，**还没再跑**（这台电脑的磁盘满了，Docker Desktop 自己停了）。宿主机上真的 systemd 里的 Caddy 只在 hostlab 里起过（申请证书那一步在 hostlab 里故意连不上）；真的 Let's Encrypt 没试 | `web/admin/`、`deploy/host/`、`test/weblab` | 11 第 2.1 节 | — | 小 |
| M12-07 | 宿主机的部署件、部署器、`test/hostlab`。**做过了**（2026-12-18；hostlab 确认的那一轮 2026-12-19 跑完，全过）：部署器的纯逻辑（配置、主机密钥钉死、解析结果和端口的判断、密钥目录的清单和打包、导入只走标准输入、单元状态）在单元测试里验证（竞态检测下）。hostlab 里整轮跑通过的：预检的每一项和让它不过的用例、「装一次」「重复执行」「中途失败」（装包、建用户、下载、改数据库配置、导入、起界面各断一次再跑做完）「密钥不外泄」「数据库重启」「搬家」（从 Compose 里的控制面做的真备份 `restore`，接管后代际号变大，数据在）「应急入口」，以及 `fetch-backup`、`rotate-admin-token`、`credential`（并入 M12-03 之后，含公网名字上的登录）、`restart`、`stop`。这一轮里没过的三项已经改了代码，确认的那一轮被 Docker Desktop 停掉打断（磁盘满）：「升级与退回」里退回被拒之后改回新版本时 `systemctl start` 失败（改成 `restart`，07 第 2.29 节）、随之「下载出错」那一项没跑成、「沙箱」里 claudam-web 连库被拒但报错只有一行（用例放宽，另加只留 `RestrictAddressFamilies` 的用例）。Docker 恢复后整轮重跑（2026-12-19，公开前的那个提交）：`TestHostLab` 全过，这三项都过了。`systemd-analyze security` 的结果记在 07 第 2.29 节。真机上跑过 `check`、`restore`（M12-10）、`upgrade`、`fetch-backup`（M12-11）；`rollback` 等别的命令真机上还没跑 | `deploy/host/`、`cmd/claudam-deploy`、`internal/deploy`、`test/hostlab` | 09 第 13 节 | M12-06 | 大 |
| M12-08 | 发布工作流。**做过了**（2026-12-18）：`make release-package` 和工作流用同一个脚本，在钉住摘要的镜像里编，Caddy 按钉住的 sha256 核对；在这台电脑上编两次 amd64 的包，`SHA256SUMS` 逐字相同；包里的文件和 09 第 13.1 节对过（`tar -tzvf`）；hostlab 用同一个脚本编的 arm64 包装、升级、退回。工作流本身（推到 `main`、发 Release）**没跑过**：要等公开仓库（M12-09）；GitHub 的机器是 amd64、这台是 arm64，两边编出的包是否逐字相同也要到那时才知道 | `.github/workflows/`、`deploy/release/` | 08 第 2.17 条 | M12-06 | 小 |
| M12-09 | 公开仓库、第一个 Release。**做过了**（2026-12-18）：推之前 `make check-public` 带本地的屏蔽表通过，树里像私钥、令牌的字符串都是测试里的假值；公开仓库的 `main` 从一个没有父提交的提交开始，文件和本地原来的 `main` 一字不差，作者是 GitHub 的代收地址，旧的历史只留在本地；`main` 的分支保护：不许强推、不许删，对管理员也生效；Actions 只许 GitHub 自己的动作，并且必须按提交号钉住。推送触发的工作流跑出第一个 Release，附件的 `SHA256SUMS` 核对通过。**没验证的**：这台电脑（arm64）上按同一提交、同一时间戳编的包和工作流（amd64）编的不一样：页面、Caddy、单元相同，claudam-control 和 claudam-agent 不同（链接出来差一页），所以现在不能在这台电脑上重编来核对工作流的产物；只在同一架构上编两次是逐字相同的（M12-08）。核构建来源本来就推后（08 第 2.17 条，H5） | — | 08 第 2.18 条 | 以上全部 | 小 |
| M12-10 | 真机：控制面换版本和设密码、开 443、预检、搬家，每一步由你发起（你已同意由我直接做，2026-12-18）。**控制面换版本和设密码做了**（2026-12-19）：你电脑上的控制面是 `7b5d762`；经本机名字和管理令牌设了密码（24 个字符的随机数）和验证器，按验证器的码确认；经界面的名字用密码和码登录成功（`operate`、`password`），管理令牌在界面的名字上被拒、本机名字上的登录被拒（`PublicHostOnly`），退出后会话失效；审计、事件、两个容器的日志里都找不到密码和验证器的密钥。密码、链接和二维码只存在你电脑上不进版本库的地方。**开 443 做了**（2026-12-19）：`firewall.extraRules` 加 `vmbr0` 进来的 tcp 443（第 5 代），一次防火墙事务，外部确认；宿主机上 `host.fw` 和 iptables 里有这一条，443 上还没有服务在听；22（主机公钥和登记的一样）、8006（证书和登记的一样）、9443（agent 照常连着）照旧通。**预检做了**（2026-12-19）：`claudam-deploy check` 14 项全过，宿主机上什么都没改（07 第 2.29 节）。**搬家做了**（2026-12-19）：你电脑上的控制面最后备一份、停掉 Compose（不再起来）；`claudam-deploy restore --version 7b5d762` 一次跑完，接管到代际号 `6-…`，0 个暂不下发、0 个冲突；Caddy 约 4 秒拿到证书。06 M12 验收「真机：搬家」各项都对：`https://<域名>` 用密码和码登得进，退出后会话失效；公网上只带管理令牌被拒（401），经 SSH 转发用管理令牌能访问；宿主机 `Online`、防火墙 `Confirmed`（`confirmedBy` 变成 `local`，08 第 1.17 条）；各组、接入点、模板、代理和搬之前一样（逐项比过接口的返回，只差最近联系时间、`confirmedBy` 和清掉的接入点外部探测结果）；从外面握手 8006、9443 和接入点端口都对（07 第 2.29 节） | — | 09 第 13 节 | M11-08、M12-09 | — |
| M12-11 | 备份上传在界面里配置（负责人定，2026-12-19，方案 `docs/proposals/backup-remote-ui.md`）：放行表里 `PUT`、`DELETE /api/v1/system/backup-remote` 改为第二档、要重新验证；加 `POST /api/v1/system/backup-remote/test`；系统页的表单、测试连接、关掉上传；OpenAPI；发布后经 `make host-deploy` 升级宿主机上的控制面，你在界面上配一次。**代码做过了**（2026-12-19）：放行表和重新验证在单元测试里验证；测试连接对着假的 S3（TLS）验证了成功、被拒、超时、同时只跑一个、不保存、不记事件、密钥不外泄，`make s3lab` 里对真的兼容 S3 的服务（versitygw）验证了存着的密钥和错的密钥两种；界面的表单、测试连接、关掉上传、重新验证在固定数据的单元测试（222 个）和浏览器测试（82 个过、18 个截图用例跳过）里验证；竞态检测下 Go 的全部测试通过。**升级做了**（2026-12-20）：`claudam-deploy upgrade --version 3096272` 一次跑完（先在宿主机上备份、下载并核过发布包、重启两个服务，报出新版本），之后经 `https://<域名>` 用密码和码登录，会话能调这三个接口（`test` 对不合规的正文答 400，没往外连），再用 `fetch-backup` 把宿主机上的两份备份拷回你电脑、核过 sha256。**追加**（负责人定，2026-12-20，方案第 9 节）：地址也收 `http://`，界面写明风险。验证：对着不带 TLS 的假 S3，上传和测试连接都走流式签名、解开后内容对得上；`make s3lab` 经一个把明文原样转成 TLS 的中转对 versitygw 传了整份备份，下载后能用恢复密钥解开；界面单元测试 225 个、浏览器测试 82 个过。**还没做**：你在界面上配一次（06 M12「真机：备份上传」） | `internal/control/api`、`internal/control/backup`、`api/public/openapi.yaml`、`web/admin` | 03 第 4.2 节；11 第 5、6 节；09 第 8 节 | M12-10 | 中 |
| M12-12 | 登录的一次性码做成开关、界面上看验证器的二维码（负责人定，2026-12-20，方案 `docs/proposals/login-otp-optional.md`）；审计日志、备份记录从系统页拆成两页（负责人定，2026-12-20）；状态栏的版本不一致提示改成说清楚怎么办（搬家以后两边出自同一个发布包，不一致只会是页面停在旧版本，刷新即可）。迁移 14；登录、重新验证、`login-options`、`admin-credential/otp`、`admin-credential/otpauth`；放行表；部署器 `credential --otp`；OpenAPI；登录页、系统页、二维码、两个新页面。发布后经 `make host-deploy` 升级宿主机上的控制面。**代码做过了**（2026-12-20）：开和关两种下的登录、重新验证、`login-options`、开关的档和确认、改了作废别的会话、`CP_LOGIN_OTP_CHANGED`、看链接要重新验证和关着时 409、链接不进库和日志，在单元测试里验证（竞态检测下 Go 的全部测试通过）；登录页、系统页的开关和二维码、两个新页面、侧边栏在固定数据的单元测试（237 个）和浏览器测试（82 个过、18 个截图用例跳过）里验证；画出的二维码另用 jsQR 解码，和链接一字不差。没验证的：读不出开关时按开着算（没有让库出错的测试）；部署器 `credential --otp` 没有单元测试，也没在 hostlab 里跑。**升级做了**（2026-12-21）：`make host-deploy VERSION=5d07a13` 一次跑完（先备份，迁移 14 随启动做完），控制面报 `5d07a13`、可写；宿主机 `Online`、`Ready`，防火墙 `Confirmed`，没有要关注的组；经 SSH 转发用管理令牌看 `admin-credential`：`otpRequired` 为真（缺省开，和升级前一样）；公网名字上 `login-options` 答 `{"otpRequired":true}`，不带会话取 `otpauth` 答 401；`/audit`、`/backups`、`/system` 都答页面。**还没做**：你在界面上点一次（看二维码、开关一次性码） | `internal/store/pg`、`internal/control/api`、`internal/deploy`、`cmd/claudam-deploy`、`api/public/openapi.yaml`、`web/admin` | 03 第 4.9 节；11 第 3.8、5、6 节；09 第 13.2 节 | M12-11 | 中 |
| M12-13 | 工作 VM 能 ping 外网（负责人定，2026-12-20，方案 `docs/proposals/work-icmp.md`）：网关模板配方 3（`ip_forward=1`、`claudam-gw` 的 `icmp` 输入和规则），网关的配方 2 退役；agent 修订号 6：对配方 3 的网关发 `icmp`、VM 防火墙规则 4、验收探测 `pingAllowed`；VM 防火墙规则加 ICMP 类型（为空不进摘要）。**代码做过了**（2026-12-20）：在单元测试里验证的有，没有 `icmp` 时渲染出的规则和改之前逐字节相同（测试数据随代码提交）、`icmp` 的校验和摘要、配方 2 退役而照常用、修订号 6、探测按 `PING_ALLOWED` 要 `pingBlocked` 或 `pingAllowed`、规则 4 的摘要固定；对着模拟的 PVE 验证的有，配方 2 的模板上开组和以前一样（三条规则、没有 `icmp`），配方 3 的模板上开组有规则 4、`icmp` 带宿主机地址、探测要 `pingAllowed`、收敛后不再写；容器里验证的有，转发和规则的效果（07 第 2.33 节）。竞态检测下 Go 的全部测试通过。**升级做了**（2026-12-21）：发布包出来后 `make host-deploy VERSION=a043f65` 一次跑完（先备份），控制面报 `a043f65`、可写，最近一次备份成功；宿主机 `Ready`，两组都 `Ready`；随后升级 agent 到 `a043f65`（修订号 6，2 秒内确认，两组没受影响），建配方 3 的网关模板 `gw-2026.12.6` 并设为默认，两组先后重建网关（出口 IP 不变，没有 Warning），`verify` 带工作 VM：两组 `pingAllowed` 都为真；07 第 2.33 节待核的三项在真机上核过（抓包）。重建后 11 秒的第一次核对 `pingAllowed` 不过、过几分钟再核通过，原因没查明（07 第 2.33 节）。旧网关模板 `gw-2026.12.5` 随后删了。**还没做**：网关 VM 防火墙规则的底线没加（方案第 2 节「底线」一行，选了没有开关之后没做） | `cmd/claudam-gw`、`internal/guest`、`internal/agent`、`internal/resources`、`internal/control/api` | 04 第 5.5、6.1、6.2、7.3、15.3 节；09 第 14 节 | M12-12 | 中 |

M12-03 到 M12-08 不碰真机，可以并行，各自改不同的包。M12-10 排在 M11 的真机各步之后（方案第 7 节）。

### M13 从外面用工作 VM 里的服务

2026-12-21 加（08 第 5.20 条）。验收表在 06 的 M13；方案在 `docs/proposals/work-service-access.md`，它的第 12 节是要先核的事（V、C 编号）。要改网关模板、agent、控制面、Caddy、部署器和界面。

| 编号 | 工作包 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M13-01 | 改设计文档。**做过了**（2026-12-21）：01 到 11 和 README | `docs/` | 方案第 13 节 | — | 中 |
| M13-02 | 沙箱核对：V1、V3 到 V6、V8、V10、V12、V14、V16。结论补进 07，和文档不符的先改文档。**做过了**（2026-12-22，07 第 2.35 节，实验在 `docs/reference/service-lab/`） | `docs/reference/` | 方案第 12 节 | M13-01 | 中 |
| M13-03 | 共用的规则：名字的拼和拆；`gateway.services` 的类型、校验、可变性、步骤输入；`MinSchemaRevision`；配方版本 4；底线 15。旧的摘要测试数据一个不动。**做过了**（2026-12-22）：都在单元测试里验证，名字拼拆互逆、拆不开的逐条、端口列表的每一种错误、底线 15「违反即拒收」、修订号；旧的摘要固定数据一个没变，带服务端口的另加一份 | `internal/core`、`internal/resources`、`internal/agent/invariants` | 02 第 4.4、5 节；01 第 6.8 节 | M13-02 | 小 |
| M13-04 | 网关：`claudam-gw` 的 `services`（一个入站 7892，加端口不重启 sing-box）；配方 4（带加大的连接跟踪表），配方 3 退役；沙箱里跑一遍。**做过了**（2026-12-22）：没有 `services` 时渲染出的三个文件和配方 3 的逐字节相同（单元测试，测试数据随代码提交）；开、加、关端口，7892 被占时还原，什么时候重启 sing-box，在单元测试和 真的 Alpine 虚拟机（`make gwlab`）里都核过 | `cmd/claudam-gw`、`internal/guest` | 04 第 6.1 到 6.3、15.3 节 | M13-02 | 中 |
| M13-05 | agent：规则 5、`apply` 的输入、配方不够的报法、修订号 7；`test/fakepve` 的注入测试。**做过了**（2026-12-22）：都对着模拟的 PVE 验证，开、改、关端口各走一遍，工作 VM 没有一条 PVE 写请求；配方 3 的网关报 `ApplyRejected`、不重试、不调 `claudam-gw`；写防火墙规则、`apply`、核对代理三个操作的每个注入点各崩一次后收敛。顺带改正一处原有的错：重建网关、改限额之后 `ProxyVerified` 没有真的重做，沿用了旧的结果；现在按它前面各步的输入判断，前面的变了就重做 | `internal/agent/controllers/tenant`、`internal/version`、`test/fakepve` | 04 第 5.5、6.2 节 | M13-03、M13-04 | 中 |
| M13-06 | 控制面：迁移 15、`PUT …/services`、组详情、五种 409、路由表和内部接口、接管、`rebuild-gateway` 的限制、OpenAPI。**做过了**（2026-12-22）：都在单元测试里验证（真的 PostgreSQL）：五种 409 和次序、只改协议不加版本、关端口不受阻挡、`live`、路由的 200、308、404、503、待删除当即 404、接管后恢复 | `internal/control`、`internal/store/pg`、`api/` | 03 第 3.2、3.7、4.6、4.11、5 节；05 第 2.3、2.6 节 | M13-03 | 大 |
| M13-07 | Caddy 的服务站点（照方案第 8.1 节的原文）、主 `Caddyfile` 的日志过滤、Cloudflare 的地址段、`check-public` 的例外、`claudam-web` 的内存上限改成 1G；`test/weblab` 的用例。**做过了**（2026-12-22）：在容器里（`make weblab`）对着真的 Caddy、claudam-control、PostgreSQL 和自动签证书的测试 CA 验证，工作 VM 里的服务是测试程序；M12 原有的用例照样全过 | `deploy/host`、`deploy/public`、`test/weblab` | 方案第 8.1 节；03 第 4.11 节 | M13-02；用例要 M13-06 的内部接口（先用假的） | 中 |
| M13-08 | 部署器：两种证书的生成、装和关、只读核对；`test/hostlab` 的用例。**做过了**（2026-12-22）：证书的生成和拒绝、只读核对的每一种结果在单元测试里验证；打开、重跑不改、`caddy validate` 不过时一个文件不动、只换证书、重启途中断开后重跑、升级和退回、关掉，在容器里的宿主机上验证（`make hostlab`）。只读核对没有对着真的 Cloudflare 跑过 | `cmd/claudam-deploy`、`internal/deploy`、`test/hostlab` | 09 第 13.1、15 节 | M13-07 | 中 |
| M13-09 | 界面：组详情的「服务」、确认框、发给租户的内容；固定数据；整页检查。**做过了**（2026-12-22）：单元测试和整页检查（`make web-check`、`make web-e2e`）对着固定数据验证，没有对着真的控制面点过 | `web/admin` | 11 第 4、5、6 节；09 第 9.3 节 | M13-06 | 中 |
| M13-10 | 搬 DNS、Cloudflare 上的设置。**你做**，每一步记进本地的 `TODO-owner.md`。**做过了**（2026-12-22）：从外面核过域名本身解析到宿主机、不经代理，管理界面的证书仍是 Let's Encrypt 签的，`*` 还没加；缓存规则等测试组开了端口再核 | — | 09 第 15.1、15.2 节 | — | 小 |
| M13-11 | 真机：装证书、打开功能、升级 agent、建配方 4 的模板、测试组开端口，只用 443；C1 到 C12 能测的逐条核。由你发起。**做了一部分**（2026-12-23，07 第 2.36 节）：控制面和 agent 升到 `bfc26e5`，打开功能，建配方 4 的模板，测试组重建网关、开 3456，从外面不带密钥被拒。还没核：WebSocket、流式响应、gRPC、上传上限、来源地址、登录了账号的 Meridian、关端口 | — | 09 第 15.3、15.4 节 | M13-03 到 M13-10 | 中 |
| M13-12 | 真机：收明文。80 已经经平台放行（2026-12-22 做过），核一遍还在，再关「始终使用 HTTPS」。由你发起 | — | 09 第 15.5 节 | M13-11 | 小 |

M13-04、M13-06、M13-07 各自改不同的包，可以并行。M13-10 不依赖代码，也不挡 M13-02 到 M13-09；它不碰宿主机，但影响管理界面的域名。M13-11、M13-12 要等它。

<a id="m14-plan"></a>

### M14 用户端

**范围**　[12 用户端](12-user-portal.md)、[13 Meridian 接入](13-meridian-integration.md)。验收按 [06 的 M14 表](06-implementation-plan.md#m14-acceptance)。除明确标为完成的项目外，下表均为计划。M14-01～12 在本地做，不以域名搬迁或真机作为开发前提。

| 编号 | 交付物与完成条件 | 代码位置 | 依据 | 依赖 | 规模 |
|---|---|---|---|---|---|
| M14-01 | **设计已更新**（2026-12-25）。12 项复审结论已写入正式规格，真实版本与连通性仍待核 | `docs/` | 复审报告、12、13 | — | 中 |
| M14-02 | **原型已确认**（2026-12-25）。中文 shadcn/ui 六项导航、当前订阅、API 密钥。用 `make tenant-preview` 浏览离线样例，复审补充项计划在 M14-10、11 完成 | `web/tenant` | 12 第 8 节 | M14-01 | 中 |
| M14-03 | **做完**（2026-12-25，单元测试；2026-12-26 随 R17 上了真机）。管理端密码计算并发限制，单独测试和发布 | `internal/control/credential`、`api` | 03 第 4.9 节「密码计算的并发」 | — | 小 |
| M14-04 | **做完**（2026-12-25，单元测试和 PostgreSQL 容器）。迁移 16、归属版本、用户端 OpenAPI 骨架、Host 隔离、会话、Origin、条款例外、归属和功能开关检查顺序、重新验证及限速 | `internal/control/portal`、`api/user` | 12 第 2、3、5 节，03 第 4.12 节 | M14-03 | 大 |
| M14-05 | **做完**（2026-12-25，单元测试、PostgreSQL 容器和假 SMTP；没有连过真的 SMTP 服务器）。SMTP、内存投递和通知队列、邮箱注册、找回、受限演练和注册开关，连同管理端的 `system/mail`、`system/registration`。核最终建号时的开放范围 | `portal`、`test/fakesmtp` | 12 第 3、4 节，05 第 2.7 节 | M14-04 | 大 |
| M14-06 | **做完**（2026-12-25，单元测试、PostgreSQL 容器和假 Google；没有连过真的 Google）。Google 授权、PKCE 原值、限时待办、已有用户证明、绑定和解绑，连同管理端的 `system/google-login`。覆盖取消与并发完成 | `portal`、`test/fakegoogle` | 12 第 3.2～3.6 节 | M14-05 | 中 |
| M14-07 | **做完**（2026-12-25，单元测试和 PostgreSQL 容器，含并发）。申请、审批实时复核、归属和交接、停用、注销、通知和公告，连同管理端的 `users`、`environment-requests`、`owner`、`announcements`。模拟并发与清理 | `portal`、`tenants` | 05 第 2.7、2.8 节，12 第 6 节 | M14-05 | 大 |
| M14-08 | **做完**（2026-12-25，单元测试和 PostgreSQL 容器；06 的「整条路」用模拟的 agent 状态走通）。SSH 连接、登录密钥、实际安装目录、环境字段和两张换算表、canManage 和 ViewOnly。其余环境自助写操作继续关闭 | `portal`、`portalenv`、`tenants` | 03 第 4.12 节，12 第 7 节 | M14-07 | 中 |
| M14-08A | **做完**（2026-12-26，单元测试、PostgreSQL 容器、`make weblab`；真机上是 M14-15）。入口核对。`service_ports` 的三个标记，路由表带密钥摘要和路径清单，Caddy 问第二次、去掉密钥头，恢复和接管之后端口先停着，停掉和恢复入口 | `tenants`、`api`、`backup`、`deploy/host` | 13 第 2、3、5 节，03 第 4.6、4.11 节 | M13、M14-07 | 中 |
| M14-08B | **做完**（2026-12-26，单元测试对着假的 Meridian；登录了账号的真 Meridian 是 M14-15）。当前订阅。经内网读三个固定路径，整理、遮邮箱、去掉过期的数，限制大小、用时和次数 | `internal/control/meridian`、`portalenv`、`portal` | 13 第 6 节 | M14-08A | 小 |
| M14-08C | **做完**（2026-12-26，单元测试、PostgreSQL 容器、`make portallab`）。用户密钥。迁移 17，创建、查看、轮换、删除，各处的作废，最近使用时间，不进备份 | `tenants`、`portalenv`、`portal`、`store/pg` | 13 第 4、5 节，05 第 2.8 节 | M14-08A | 中 |
| M14-09 | **做完**（2026-12-25，`make tenant-check`、`make tenant-e2e`、`make weblab`、`make hostlab`、`make portallab` 通过；真机上打开是 M14-15）。用户端一。首页、法律页、注册登录、账号和条款更新接接口。生成类型、检查进 CI、用户端的 Caddy 站点、Compose 7089 和发布包；部署器打开和关掉用户端、装和撤演练名单 | `web/tenant`、`deploy/`、`internal/deploy` | 12 第 2、8、10 节，09 第 16.3、16.5 节 | M14-02、M14-06；部署器那部分另依 M14-12 | 大 |
| M14-10 | **做完**（基础门户 2026-12-25，订阅和 API 密钥两页 2026-12-26；`make tenant-check`、`make tenant-e2e`；申请、环境、登录密钥、注销另经 `make portallab` 对着装配好的控制面走通，密钥那条路也在内）。用户端二。申请、环境、公告、注销、订阅、密钥联调。更新预览和测试，移除假安装项依赖 | `web/tenant` | 12 第 6～8 节 | M14-08、09；接入项依下表 | 大 |
| M14-11 | **做完**（基础门户 2026-12-25，Meridian 端口 2026-12-26；`make web-check`、`make web-e2e`；配置 SMTP 和 Google、开放注册、批准、销毁另经 `make portallab` 走通）。管理端用户、申请、公告、注册模式、归属交接、Meridian 端口的标记和停掉入口。核日志与权限，无查看用户密钥入口 | `web/admin`、`api/public` | 11 第 5、6 节 | M14-02、06、07；接入项依下表 | 大 |
| M14-12 | **做完**（2026-12-25，`make weblab`、`make hostlab` 通过；真机上搬是 M14-14）。搬管理界面的代码：域名拆分、证书、旧会话作废、主域名先回「还没开放」的页面、出错退回 | `deploy/host`、`internal/deploy`、`web/admin` | 11 第 2.4 节，09 第 16 节 | — | 中 |
| M14-13 | **做了一部分**（2026-12-25）：DNS 好了（主域名、`admin.` 都直连宿主机），联系邮箱定了，条款和隐私政策有了草稿，先只开邮箱注册（08 第 1.27、1.28 条）。还差条款定稿、公开注册前的确认；SMTP 先用的普通邮箱，发得出去但进垃圾箱（07 第 2.41 节），公开注册之前要换；联系邮箱还收不到信。负责人准备 Google、SMTP 和 DNS，确认条款、隐私、联系方式及公开注册前提，选定本次开放能力 | 发布准备 | 09 第 16.1 节 | — | 小 |
| M14-14 | **做过了**（2026-12-26，07 第 2.40 节）；新地址能登录，`services-check` 全过；旧会话在新地址被拒、出错退回只在 `make hostlab` 里核过。R17：管理界面搬到 admin 子域名，核旧会话失效及独立回退 | 真机 | 09 第 16.2 节 | M14-12 | 小 |
| M14-15 | **开始了**（2026-12-27）：用户端打开了，公开注册关着，受限演练的名单装上了（2 个地址，07 第 2.41 节），注册信收得到；第一次开通停在装环境，`meridian` 前面没装 `nodejs`，补上之后装好了；负责人连上了测试组，Meridian 还没试。R18：受限演练、核实可用能力、移除名单，最后才公开注册 | 真机 | 09 第 16.3、16.6 节 | M14-10、11 本次范围，M14-13、14 | 中 |
| M14-16 | **做完**（2026-12-27，单元测试和 PostgreSQL 容器、`make web-check`、`make web-e2e`、`make tenant-check`、`make tenant-e2e`、`make portallab`；真机的控制面当天升到 `49cb292`，07 第 2.41 节，只勾 `meridian` 的申请还没在真机上走过）。安装项的「要先装」：`meridian` 选上时一起带上 `nodejs`、排在前面，缺了或次序反了控制面拒收。迁移 18，两份 OpenAPI，管理端选安装项的五处和安装项页，用户端的申请页。agent 不用升级 | `internal/control/software`、`store/pg`、`api`、`portal`、`web/admin`、`web/tenant` | 02 第 4.3 节，03 第 4.10 节，08 第 5.23 条 | M14-07、10、11 | 小 |
| M14-17 | **做完**（2026-12-28，单元测试和 PostgreSQL 容器、`web-check`、`tenant-check` 的各项、两边的浏览器测试、`make portallab`；真机的控制面当天升到 `3f97f55`，07 第 2.41 节，负责人按新方式开了一个测试组，两项都装上并交付）。安装项每一组全部自动装、不按组选，在安装项页上排次序。迁移 19，两份 OpenAPI，管理端的安装项页、开通、重装、批准，用户端的申请页。agent 不用升级 | `internal/control/software`、`scheduler`、`tenants`、`store/pg`、`api`、`portal`、`web/admin`、`web/tenant` | 03 第 4.10 节，08 第 5.24 条 | M14-16 | 中 |
| M14-18 | **代码做完，没上真机**（2026-12-28，单元测试和 PostgreSQL 容器、`web-check`、`tenant-check` 的各项、两边的浏览器测试、`make portallab`）。开组时自动启动 Meridian，端口随机、自动开放，用户端写「AI服务」（08 第 5.25、1.29 条，方案在 `proposals/meridian-autostart.md`）。迁移 20，调度、重装，两边的页面。agent、网关、宿主机不改 |
| M14-19 | **做完，真机复验通过**（2026-12-28，单元测试、fakepve、PostgreSQL 容器、`web-check`、`web-e2e` 和 `make metricslab` 真机数据回放通过。真机控制面和 agent 升到 `fc3c462` 后核过五个范围，见 06 M14-19。2026-12-29，控制面升到 `0ae286a`，agent 保持 `fc3c462`。复用号位的新组只显示建组后的历史，已有组五个范围都完整，见 07 第 2.43 节）。管理界面看每组工作 VM 最近 30 分钟到 7 天的 CPU、内存、网络、磁盘读写和压力。agent 通过只读接口现读 PVE 的 RRD，控制面按建组时间过滤（08 第 5.26 条，方案在 `proposals/work-vm-metrics.md`）。组详情的「工作 VM 监控」用 SVG 画图，不加前端依赖。不改声明、数据库、VM 配置 | `internal/agent`、`agent/executors/pve`、`agent/server`、`test/fakepve`、`internal/control/api`、`agentclient`、`web/admin` | 03 第 2.1、4.6 节，07 第 2.43 节，11 第 5 节 | 无 | 小 |

**M14-18 后续（2026-12-29 至 30，方案 C）。** 在自动启动的基础上，`9e0fa3d` 加入迁移 21、agent 协议修订号 8 和受管安装项。真机新组完成从等待代理到 Ready 的交付，关闭端口后仍保留同代保护。`d17b66f` 补齐浏览器演练，完整回归通过后升级控制面和网页。已交付的工作 VM 未改动。验收范围见 06 第 2 节，机制见 [13 第 7 节](13-meridian-integration.md#managed-meridian)。

**并行与发布范围**。M14-03 和 12 可同时开始。M14-04、05 依次做，05 完成后 06、07 并行。基础门户的最长一条是 03 → 04 → 05 → 07 → 08 → 10。Meridian 的三包依次做：08A → 08C，08B 在 08A 之后随时能做。

| 本次发布能力 | M14-10、11 共同前提 | 未满足时 |
|---|---|---|
| 基础门户 | 两包各自的基础依赖 | 不开用户端 |
| 当前订阅 | 08A、08B；R18 在测试组上读到真的回答 | 页面写「读不到」 |
| API 密钥和从外面调用 | 08A、08C；R18 在测试组上真的调用一次 | 不给用户的组标 Meridian 端口，页面写「还没有开」 |

未开放能力的工作包和前端联调项保持未完成，单独记录补验范围。仅基础门户上线不能标记整个 M14 完成。真实用户端与管理端的契约、服务替身均须与发布范围一致。

---

## 4. 并行与先后

**主线必须串行。** M1 的框架 → M2 接入 → M3 → M4 的模板控制器 → M5 的 Tenant 控制器 → M6 → M7。每一段都依赖前一段在真机上得到的结论。

**不依赖真机结论、可以提前的三条线：**

| 线 | 工作包 | 为什么可以提前 |
|---|---|---|
| 网关 | M4-01 到 M4-04、M4-06 | 只依赖 M0。`claudam-gw` 的输入输出由 04 第 6 节定死，和 agent、控制面没有代码依赖 |
| 脚本与单元 | M2-01、M2-02 | 只依赖 M0。两个回退脚本不依赖 agent 程序，只需要一台能跑 systemd 的测试虚拟机 |
| 控制面的纯逻辑 | M5-07、M5-08、M5-09、M4-09 | 只依赖 M1 里控制面的部分（M1-10 到 M1-12）。用 PostgreSQL 和构造出来的状态回报就能测，不需要真的控制器 |

**等真机窗口的时候做什么。** 一个阶段的模拟部分做完、等负责人安排真机时，接着做下一阶段里不依赖真机结论的工作包。例如等 R1 时做 M3-01、M3-02 和 M3-05 的模拟部分；等 R4 时做 M4-08；等 R6 时做 M6-02、M6-03。

**两个人（或两个会话）同时写时**，按第 1.2 节的层划分，不要同时改同一个包。`internal/resources` 在 M0 之后应当很少变；要变先改 02。

---

## 5. 真机窗口

CLAUDE.md 规定不自行对真机发起任何操作。下面每个窗口都由负责人发起或明确同意，开始前先对照「前提」。「待核」一栏是 04 第 13 节的编号，前 25 项都在表里，之后的在表下面的几段。

| 窗口 | 阶段 | 做什么 | 会改动宿主机的什么 | 前提 | 负责人提供 | 待核 |
|---|---|---|---|---|---|---|
| R1 | M2 | 登记、接入、只读预检、录制 | 加一行 SSH 公钥；装 agent、单元、脚本；建 PVE 用户、角色、令牌 | M1 验收全过；M2 的代码对着模拟环境通过 | 两个指纹；一次 root 密码 | 1、3、4（是否可写）、5、25 |
| R2 | M3 | 试写预检（控制面的 `probe-trial` 动作，经 SSH） | 建一张临时 VNet 和一台最小的 VM，试完即删；建和删各应用一次 SDN | M3-04 对着模拟的 PVE 通过四个注入点；`/etc/network/interfaces.new` 不存在 | 同意 | 2、8、9、10 |
| R3 | M3 | HostConfig 各段，防火墙除外 | 关 SSH 密码登录；关超线程；停 rpcbind；改 `local` 的内容类型；格式化第二块盘并建 `data2`；建 SDN 区域与两张 VNet；建资源池 | 密钥登录已从外面验证过；数据盘的三种拒绝在模拟环境通过 | 同意；下发之前放好 `interfaces.new`，看到被挡住后删掉（06 第 9 节） | 4、6 |
| R4 | M3 | 第一次启用防火墙；不确认时的回退；被关掉后重新启用；`Confirmed` 之后做三项漂移 | 宿主机防火墙；演练时短暂改动超线程、sshd 片段、rpcbind | 06 的 M3 验收表里标了「模拟」的项全部通过；M3-07、M3-11 通过 | 保持一个节点 Shell 开着；执行三条漂移注入（06 第 9 节） | 7 |
| R5 | M4 | 建两个模板；中途杀掉 agent | 下载镜像；建并封装两台模板 VM | `claudam-gw` 在实验环境里的验收全过；R3 通过（模板要 `SDNReady`、`LocalStorageReady`、`PoolsReady`） | 同意；建模板中途杀一次 agent（06 第 9 节） | 11 到 16 |
| R6 | M5 | 开通第一组 | 一张 VNet、两台 VM | M5-12 全过；两个模板 `Ready` | 真实的代理清单 | 17 到 20 |
| R7 | M5 | 开通 3 组；坏代理；在用的组换代理；重建与重装；销毁 | 多组的增删 | R6 通过 | 清单里特意放一个密码错的、一个不通的；一个你能自己停掉的 | 17 里「网关之间互不相通」那一半（要有两组才测得了） |
| R8 | M6 | 网关被停、被删；工作 VM 被删；孤儿；删除保护；暂停 | 测试组；一台手动建的 VM | M6-01 到 M6-05 在模拟环境通过 | 同意；在网页里停、删 VM 和手动建 VM；建、删暂停文件（06 第 9 节） | — |
| R9 | M6 | 满载 8 组 | 8 组 | R8 通过 | 空闲的可用代理够开满 8 组 | 21、22 |
| R10 | M6 | 软件包升级；重启 | 宿主机的软件包；整机重启 | 此时宿主机上只有测试组，没有组在变动 | 同意；升级执行中杀一次 agent（06 第 9 节） | 23 |
| R11 | M7 | 好的升级；启动即崩的版本；接口坏掉的版本；试用期内重启；续期 | agent 的版本；证书 | M7-01 的注入点在模拟环境全过；22 的重装通道可用 | 同意 | — |
| R12 | M7 | 备份恢复、接管、清空密钥目录后重新接入；09 的其余流程 | 控制面的身份；宿主机上的控制面 CA 与公钥 | R11 通过；恢复密钥已另存 | 重新接入时在节点 Shell 里手动加一行公钥（09 第 3.3 节，设计里明确的例外） | — |

第 24 项（平台一侧到各网关的中转端口）和第 26、27 项在 M8 的真机窗口 R13 里做：你先贴回一段只读命令的输出核对宿主机的 nat、raw 表，再建接入点、加端口转发、用两组测试组从外面各自走通（两组读到的主机公钥不同；对一组的端口打满新连接时另一组照常登录）。宿主机已放满 8 组，两组测试组的来历、第 26 项里各项怎么看，按 06 的 M8 验收表「真机」一项（负责人定，2026-12-14）。前提是 M8-01 到 M8-07 在沙箱和模拟环境全过（2026-12-14 自查过，结果在 `TODO-owner.md`）；每一步由负责人发起或同意。

M10 的真机窗口 R14（第 28、29 项）：前提是 M10-05、M10-06 在模拟环境全过，agent 和控制面都已升级；做的是开一组带 `nodejs`、`meridian` 的测试组，装完核对，用完销毁。只动这一组的两台 VM 和一张 VNet，占一个空闲的代理；宿主机已放满时先由你腾一个号位。第 30 项只在模拟环境里做。

M13 的真机窗口有两轮。R15（第 31 到 34 项，只用 443）：前提是 06 的 M13 验收表里真机以外的全部项目通过，域名已经接入 Cloudflare、管理界面照常；做的是装证书、升级控制面和 agent、建新的网关模板、重建一组测试组的网关并开端口、从外面核。不动防火墙，不动别的组。R16（收明文）：前提是 R15 通过；80 已经在 `HostConfig` 里时只改 Cloudflare 的设置和测试组的端口，不在时先做一次防火墙事务，加一条附加规则（`pve01` 2026-12-22 已经做过，09 第 15.5 节）。`pve01` 的 80 你说已经放行，所以 R15 装好服务站点的那一刻，80 上的 Caddy 就从外面连得到：沙箱里 80 的几项（V 编号，方案第 12 节）和 443 的一样，是 R15 的前提。

M14 的真机窗口由负责人发起。R17 在管理界面搬迁的本地验收通过且 admin 子域名已配置后进行。核新地址、旧会话、原服务及回退，不改 agent、防火墙和租户。R18 要求 R17、M14-13 和本次发布范围的本地验收完成。按 09 第 16.3 节先用两个测试地址受限注册，一个账号申请一组，占一个号位和一个代理。自助重装仍关闭。按 16.6 节在测试组上试 Meridian，移除测试名单后再开放注册。没试到的以后仍由负责人发起补验。

R3 里有两件做了就回不去的事：关掉 SSH 密码登录（之后只能用密钥，或经 8006），和格式化第二块盘。前者有「控制面的公钥已在授权密钥文件里才动」的前提检查，后者有「完全空白才建」的保护；两处的测试要在 R3 之前先看过一遍。

R10 之后宿主机就满足上线门槛第 3 项。R12 之后对照 06 第 6 节逐项打勾。

---

## 6. 开发与测试环境

| 环境 | 用来测什么 | 怎么来 | 哪个工作包建 |
|---|---|---|---|
| 本机（macOS，ARM） | 单元测试；控制器对着模拟的 PVE；协议测试 | Go 不低于 `go.mod` 的 `go` 行（现在是 1.27.5；本机的 `go` 旧一些时按 `GOTOOLCHAIN=auto` 自动取这一版），`deploy/Dockerfile` 的构建镜像同一版本；Docker；PostgreSQL 起在容器里 | M0-01、M1-13 |
| Linux 测试环境（systemd 容器） | 两个回退脚本、各 systemd 单元的顺序、开机守卫、连续启动失败、试用期内重启；演练注入命令的预演 | Docker 里以 systemd 为一号进程的 Debian 13 容器（`test/systemd`，`make test-systemd`），ARM 即可（脚本和单元与架构无关）；里面没有 PVE，用假的 `/etc/pve` 目录和占位单元。「重启整机」用重启容器代替：systemd 从头按单元依赖启动，但没有内核启动，也没有真的 pmxcfs。原计划是一台虚拟机，开发电脑上没有虚拟机工具，负责人定改用容器 | M2-01 |
| 网关实验环境 | `claudam-gw` 的四个子命令在真的 Alpine 里；网关模板的配方（配置光盘、`tiny-cloud`、扩容、sing-box 包的结构） | 在开发电脑（macOS，ARM）上用 Homebrew 装的 QEMU 纯软件模拟 x86，做法照 07 第 7 节（负责人定，2026-12-09；原计划是 Linux 测试虚拟机里的 QEMU）。`test/gwlab`，`make gwlab`，手动运行，不进 `make ci`。按配方建网关模板，再从模板起一台网关和一台扮演工作 VM 的 Alpine；代理是本机的 `test/socks5`。出口网用 QEMU 的用户态网络，网段 `203.0.113.0/24`（`claudam-gw` 只收公网的代理地址，这个测试网段过得了校验），本机在里面是 `203.0.113.1`，代理和出口网关都指向它 | M4-01 |
| 管理界面的开发环境 | 管理界面的开发、整页检查 | 开发服务器在容器里，只读地连这台电脑上真的 claudam-control（`make web-dev`，11 第 8.1 节）；整页检查用 Playwright 对着构建好的 `web` 镜像、接口由 `web/admin/src/fixtures/` 的固定数据回答（`make web-e2e`）。前端的安装、构建、测试都在容器里。`make web-check` 和 `make web-e2e` 都进 `make ci`，没有 Docker 时跳过；`make web-dev` 手动 | M9-03、M9-04 |
| 用户端及 Meridian | 固定数据离线预览、容器内浏览器检查、假 Google、SMTP 和 Meridian，不使用真实用户数据 | `make tenant-check`、`make tenant-e2e`，端到端 `make portallab`（12 第 10 节），本地网关及服务沙箱 | M14-02、05、06、09～11、08A～C |
| 真机 `pve01` | 每个阶段的真机验收；一致性用例 | 第 5 节的窗口 | — |

三点说明。

模拟的 PVE 建议做成可以在测试进程里直接起的 HTTP 服务，控制器的测试不需要容器。端到端的测试才用 Compose 把 claudam-control、PostgreSQL、claudam-agent、模拟的 PVE 分开跑。

网关实验环境在 ARM 的电脑上是软件模拟 x86，很慢。它只在改了 `claudam-gw` 或配方之后手动跑（06 第 3 节），不进每次提交的检查。`claudam-gw` 里不依赖真系统的部分（校验、渲染、结论的判定顺序）要能在本机用单元测试覆盖。

沙箱或本机的网络出口可能到不了 `1.1.1.1` 的加密 DNS（07 第 4.1、7 节记过这件事）。自检的探测目标要可配置，实验结论要注明当时的网络环境。

---

## 7. 动手前要补的细节（已定）

通读设计包时发现的 9 处。前三项影响行为，其余是设计没有写到、实现时必须选一个的地方。2026-12-09 已全部定下，并按「文档先于代码」写进了对应的文档；下表是索引。来源一栏：「你定的」是负责人选的，「按建议」是负责人同意按本文首版的建议做。

| # | 问题 | 定下的做法 | 写进了哪 | 来源 |
|---|---|---|---|---|
| 1 | Guest Agent 的超时互相对不上：02 第 9 节只有一个 300 秒的就绪等待和 120 秒的硬超时，04 里网关等 180 秒、cloud-init 等 300 秒，建模板的安装命令也可能超过 120 秒 | 按调用种类列：就绪等待网关 180 秒，工作 VM 和临时 VM 300 秒；硬超时 `status` 15、`restart-services` 60、`apply` 与验收探测 120、`selfcheck` 150、cloud-init 等待 300、建模板的每条安装命令 300（建议值）；没列出的 120 | 02 第 9 节；04 第 4.4 节 | 按建议 |
| 2 | 摘要在 agent 升级前后必须不变，设计里没有这条约束。新版本算出的 `inputsDigest`、`configDigest`、防火墙规则摘要一旦和落盘的不同，在用的组会被重做，防火墙会变成 `Drifted` | 成为明文约束：三种摘要各有固定输入对固定输出的测试数据，随代码提交；新增的输入字段缺省时不参与摘要；确实要改算法时新版本同时认旧值，不让升级本身触发重做 | 02 第 1.2 节；06 的 M0、M3、M5 验收表；08 第 7.18 条；CLAUDE.md | 按建议 |
| 3 | 真机验收里「手动改坏再看它改回来」的项（开超线程、允许 SSH 密码、启动 rpcbind、放 `interfaces.new`、建暂停文件、中途杀掉 agent），和「负责人不在宿主机上敲命令」冲突 | 负责人在节点 Shell 里手动做。命令和还原逐条写在文档里，只限那 6 条，只在演练时用；作为 08 第 1.4 条的例外记下。不写注入工具。M3-11 改为在测试虚拟机里预演这些命令 | 06 第 9 节；08 第 1.4 条；CLAUDE.md 第 3 条 | 你定的 |
| 4 | 发布签名在什么时候做、`artifacts` 表怎么来。签名私钥首次启动时才在负责人的电脑上生成，构建镜像时签不了 | claudam-control 每次启动时扫描镜像里带的 agent 程序：没登记的算 sha256、签名、写入 `artifacts`；已登记的不重签；同版本号而指纹不同的拒绝登记 | 03 第 5 节；05 第 2.5 节；08 第 2.13 条 | 按建议 |
| 5 | 备份「用一把公钥加密、恢复密钥只显示一次」，没写用什么方案 | age 的 X25519 接收方：`backup.pub` 是接收方公钥，恢复密钥是对应的身份串，用标准的 `age` 工具就能解开 | 03 第 5 节；09 第 8 节；08 第 2.12 条 | 按建议 |
| 6 | 工作 VM 的 root 密码和平台密钥由谁生成、何时生成 | 在调度的事务里生成：20 位随机密码（建议值），`$6$` 哈希作为 `workpw-<编号>` 下发，明文加密存 `tenants`；每组一对 ed25519，公钥进 `spec`，私钥加密存 `tenants`。SHA-512 crypt 标准库里没有，用库或自己实现，用公开的测试向量核对 | 01 第 8.2 节；05 第 2.6 节；08 第 2.11、7.19 条 | 按建议 |
| 7 | 假资源不应存在于真机上的程序里 | 用构建标签隔开，只存在于测试构建里；M2 装到真机上的 agent 还没有任何控制器 | 06 的 M1、M2；CLAUDE.md | 按建议 |
| 8 | 配置光盘（卷标 `cidata`，带 Rock Ridge 和 Joliet）用什么生成 | 首选纯 Go 的库，候选 `go-diskfs`；M4 开头在网关实验环境里验证 Alpine 的初始化程序和 Ubuntu 的 cloud-init 都认，不行再换做法并更新 04 | 04 第 8.3 节 | 按建议 |
| 9 | 模块路径、托管位置、第三方依赖没有定 | 模块名 `claudam`（原为 `cc-platform`），仓库先只在本机，CI 是一条 `make ci`。依赖尽量少：HTTP 用标准库，PostgreSQL 用 `pgx`，SQLite 用 `modernc.org/sqlite`，SSH 用 `golang.org/x/crypto/ssh`，一个 ULID 库，一个 YAML 解析库，自己写的只向前的迁移执行器；版本在 M0-01 锁定 | 08 第 2.6、2.10、2.11 条；06 的 M0 | 模块名与托管是你定的；依赖按建议 |

还留着两处要在实现时落实的：

| 事 | 什么时候 | 谁 |
|---|---|---|
| 配置光盘的技术验证（第 8 项） | M4 开头，M4-06 | 开发 |
| 「断掉一组的代理」怎么做。在网页里改网关的防火墙规则会被 agent 当作漂移写回去。建议用一个负责人能自己停掉的代理，不碰宿主机 | M5 开始前 | 负责人定 |

另有一处不是缺口、但实现时容易踩：控制面下发的永远是库里存的 `spec_bytes`，不能从 `jsonb` 那一列重新生成。05 第 1 节已经写了「两者不能互相替代」，M1-10 要有一个测试守住它。

---

## 8. 一个工作包怎样算做完

| 项 | 标准 |
|---|---|
| 测试 | 全部在竞态检测下通过 |
| 表 | 状态机、原因码、可变性、步骤输入写成数据加表驱动测试，和 02 里的表一一对应；拼写用 02 的 |
| 故障注入 | 会改动 PVE 或宿主机的代码，合并前有对着模拟环境的注入测试，按 06 第 4.1 节的四条判据检查 |
| 底线 | 新加的每条底线都有「违反即拒收」的测试 |
| 秘密 | 代理密码、root 密码、私钥不进日志、事件、状态、审计、错误信息、命令行参数、测试夹具 |
| 接口 | 对外行为有变化时同步更新 `api/` 下的 OpenAPI 文件 |
| 文档 | 发现设计和实际不符，先改文档并在它的变更记录里写一行 |
| 提交说明 | 英文；分清哪些在单元测试里验证了、哪些对着模拟的 PVE 验证了、哪些在真机上验证了、哪些还没验证 |

一个阶段做完：对着 06 里它的验收表逐项检查，没通过的如实写出来；04 第 13 节里归这个阶段的项都有结论，并且已经把结论补进 07 第 2 节。

---

## 9. 过程上的风险

设计本身的风险在 01 第 15 节。这里只列开发过程里的。

| 风险 | 应对 |
|---|---|
| M1 太大，迟迟看不到端到端的结果 | 先打通最薄的一条：M1-01、M1-07 里的资源接口、M1-10、M1-12 里的下发和长轮询，用一个什么都不做的假资源跑通「声明 → 采纳 → `Ready`」，再往里加调和框架和注入点 |
| 模拟的 PVE 和真的不一样，M3 之后才暴露 | R1 录制只读响应，R2 录制写接口的响应，每次窗口之后回头校准；一致性用例两边都跑 |
| 真机窗口排不上，开发空转 | 第 4 节的并行线；每个窗口之前把前提做完，窗口本身尽量短 |
| 真机上的结论推翻了设计里标「待核」的假设 | 04 第 13 节每项都写了在哪个窗口回答；06 第 5 节列了「回答之后可能要改什么」。代码不把待核的事实当既定事实依赖（CLAUDE.md 第 5 条） |
| 为了赶进度简化掉审查后定下的要点 | CLAUDE.md 的「实现时必须守住的设计要点」每条都落到某个工作包的测试里：摘要与严格解析在 M0，版本前提在 M5-09，四个注入点在 M1-13 与 M5-12，带锁即进行中在 M1-03 与 M5-02，底线在 M1-08 起 |
| 范围蔓延 | 01 第 16 节第 6 项和 08 第 9 节的推后项、作废项不做；数据模型留位置，代码不写 |
| 演练注入由人手动做，敲错命令 | 命令逐条写在 06 第 9 节，各带还原；M3-11 先在测试虚拟机里跑过；一次只注入一项；不在那张表之外临时加命令 |

---

## 变更记录

2026-12-09：首版。

2026-12-09：第 7 节的 9 处细节全部定下并写进 01 到 06、08、09 和 CLAUDE.md，本节改为索引。演练注入改为负责人在节点 Shell 里手动做（06 第 9 节），M3-11 从注入工具改为命令的预演，R3、R4、R5、R8、R10 的「负责人提供」相应更新。模块名定为 `cc-platform`。

2026-12-08：实现 M6 时补：M6-08 的环境类故障测试放在被测代码旁边（`internal/agent/controllers/tenant` 的 `TestEnv*`、`internal/reconcile`、`internal/agent`），只有需要 cc-control 和 agent 进程的「控制面每个请求都超时」放在 `test/m6`。

2026-12-09：第 5 节 R2 写明经控制面的 `probe-trial` 动作启动（负责人同意，03 第 4.3 节），SDN 应用两次（建、删各一次）。

2026-12-09：负责人定：第 6 节的 Linux 测试虚拟机改为 Docker 里的 systemd 容器（开发电脑上没有虚拟机工具），「重启」用重启容器代替；M2-01、M3-07 的说明随之改。

2026-12-09：负责人定：网关实验环境改在开发电脑上用 Homebrew 的 QEMU（第 6 节），不再要求 Linux 测试虚拟机。

2026-12-14：加 M8「平台接入点」的七个工作包；第 5 节第 24 项改为在 R13 里做（08 第 5.11 条）。

2026-12-14：负责人把外面怎么连到接入点改选甲（08 第 5.12 条）：M8-01、M8-05 和 R13 去掉隧道、加宿主机端口转发。

2026-12-14：每组一个对外端口、接入点上每组一个 sshd、每组一把主机密钥（08 第 5.14 条）：M8-01 加沙箱核对项 B1 到 B6；M8-02 加端口算法；M8-03、M8-05、M8-06 跟着改；R13 改为两组新开的测试组。

2026-12-14：M8-02 做完后补 M8-05、M8-06 的交接项：agent 收下 `AccessPoint` 的那一侧（M8-02 先拒收）、底线 14 的四个检查函数在写之前调用、密钥被接入点引用时不能删、`schemaRevision` 加一而不让没升级的宿主机整体变成 `AgentTooOld`。

2026-12-14：开始 M8-06 时补：M8-06 加总览里的 `accessPoint`、模板接口收角色 `Access`、接管导回 `AccessPoint` 三项。这三项在 03 里早就写了，原表漏列；不加的话接入点建不出模板，接管会丢掉备份之后登记的账号。

2026-12-14：开始 M8-07 时补：M8-07 写明模拟的 PVE 要补的三处（传空串的 `pool`、按 `poolid` 读资源池成员、端口列表校验），依据是 07 第 2.19 节对照的源码。

2026-12-14：M8 自查后负责人定 R13 的做法：第 5 节 R13 一段改为「两组测试组」，来历和第 26 项各项的看法指向 06 的 M8「真机」一项。

2026-12-15：加 M9 管理界面的 9 个工作包（06 的 M9，《11-web-admin.md》）；第 6 节加界面环境 `uilab`。

2026-12-16：M7 加 M7-07：备份上传到兼容 S3 的存储（08 第 2.16 条）。

2026-12-16：M9-02 去掉 `criticalSince` 取最近的：已在 M9 之前单独修了（方案 `docs/proposals/web-admin.md` 第 12 节第 1 条）。

2026-12-16：M9 按设计审查之后的决定改（08 第 1.15、8.6、8.8、8.9 条）：取消 `uilab`，M9-04 改为开发环境和固定数据；M9-01 去掉 cookie 认证和同源检查，加放行表、管理令牌指纹、接管清空；M9-02 按 03 第 4.9 节补全；M9-06 到 M9-08 各自放开一档（要重建控制面）；M9-08 依赖 M9-09 的 `artifacts` 接口；第 5 节环境一行随之改。

2026-12-16：M9-02 加模板列表的 `usedBy`。

2026-12-16：M9-03 加 web 容器的实验 `test/weblab`（`make weblab`）：另起一套 Compose 核对响应头、`Host` 头、网络和镜像内容，11 第 9 节第 2、3 项靠它核。

2026-12-16：M9-04 加：OpenAPI 补上 `status` 的结构（固定数据的类型取自它），`make weblab` 加开发服务器的检查。

2026-12-17：M9-05 做完，负责人已在真的控制面上看过：各页取哪些接口按 11 第 5 节；09 第 6 节改为看总览页；第二批接口才有的几项（备份记录、会话列表、审计、控制面带的 agent 版本）在系统页上写明等 M9-09。

2026-12-17：M9-06 做完（固定数据全过）：第一档的操作在各页上；放行表对会话放开第一档的代码已改，要重建控制面才生效（由负责人同意）；09 第 9 节写明界面上怎么做。

2026-12-17：M9-07 做完（固定数据全过）：第二档的操作和确认框在各页上；放行表对会话放开第二档的代码已改，要重建控制面才生效（由负责人同意）；09 第 9 节补上第二档在界面上怎么做。M10 的安装项 `PUT`、`DELETE` 归第二档，接口加进来时就随第二档对会话开放，界面在 M10-07。

2026-12-17：加 M10（开通时给工作 VM 装环境，08 第 5.16 条）的工作包和真机窗口 R14。M10-00 到 M10-02 做过了，其余还没开始。

2026-12-17：M10-03 写明 agent 里同时加这一步的观察部分、`version.SchemaRevision` 到 M10-05 才升到 3（步骤表多一行而控制器里没有，组就做不完）。

2026-12-17：M10-04 写明对着真的 `sh` 的测试在 Ubuntu 24.04 的容器里跑（`make test-install-shell`，进 `make ci`），和 06 第 3 节新加的一层对应。

2026-12-17：M10-03、M10-04 标为做过了。

2026-12-17：M10-06 加「agent 升级确认之前不发带安装项的组」（04 第 13 节第 30 项的结论）。

2026-12-17：M10-05 标为做过了（对着模拟的 PVE；真机在 M10-08）。

2026-12-17：M9-08 做完，放开第三档。依赖里「M9-09 里的 `artifacts` 接口」在 M9-08 里先做了（03 第 4.9 节，M9-09 剩下的不受影响）。

2026-12-17：M10-06 标为做过了（单元测试和对着测试数据库；真机在 M10-08）。

2026-12-17：M10-07 标为做过了（单元测试和浏览器两层，都用固定数据；没连真的控制面）。放行表里改安装项的两条在 M10-06 就归了第二档；真的控制面要升到 M10-06 之后的版本才有安装项的接口，升级由负责人同意。

2026-12-17：M9-09 做完（固定数据全过）：第二批的七条接口和对应的页面；放行表加五条读接口和两条第一档的改动（标为已看、撤销会话），改备注走已有的 `PATCH`。要重建控制面才生效（由负责人同意）。

2026-12-17：加 M9-10（管理界面的样式和组件，负责人定）。

2026-12-17：M10 审查（M10-07 之后）。补了三个测试，补齐 06 M10 验收表里只做了一部分的三行：不带安装项时不发安装调用、只探测一次（agent，模拟 PVE）；从 `Failed` 把 09 第 12.4 节的四种救法各走一遍（agent，模拟 PVE；控制面一侧原有测试）；控制面收下比它新的 agent 的状态（同一个测试在 M10 之前的 `1663dad` 上也跑过）。改成全 ASCII 的壳在沙箱里重跑过（`run-logs/14`）。09 第 12 节按实现改。M10-08（真机）还没做。

2026-12-18：更新过时的状态：第 0 节「现状」改为现在的进度（原来写的是开工前「没有任何产品代码」）；M9-01 到 M9-10 标为做过了，各自写明在真的控制面上核到哪一步。另：看 root 密码那一条审计原来不记 `actor`（06 M9 验收「审计」一行），2026-12-18 修了，控制面已重建。

2026-12-18：第 6 节管理界面的开发环境一行：整页检查（`make web-e2e`）进 `make ci`（06 第 3 节同改）。

2026-12-17：控制面和 agent 都升到 `e47a76d`（负责人说升到最新）：agent 从 `82e76f5`（修订号 2）升到修订号 3，试用期内确认；已有的一组补记了第十步，阶段没变。M10-08 的前提「agent 和控制面都已升级」满足了，带安装项的组还没开过。

2026-12-17：M10-08 在真机窗口 R14 开了第一组带安装项的（`yw492X`）：到 `Ready`，用时记进 07 第 2.26 节和 09 第 12.2 节，04 第 13 节第 28、29 项记了结果；流量和交付后不调 Guest Agent 按负责人贴回的只读输出。

2026-12-18：加 M10-09（一轮对账做完一步就发布状态，08 第 7.22 条），负责人说尽快做。

2026-12-18：M10-09 做过了：控制面和 agent 升到 `80a0ce9`，真机上开测试组 `a4UGqS` 核过（07 第 2.27 节）。

2026-12-18：加 M10-10（开组时由平台生成租户的登录密钥，08 第 5.18 条；负责人定挂在 M10 之后作一个工作包）。设计文档已改，代码没写。

2026-12-18：M10-10 代码写完；06 M10 验收「登录密钥」的真机一项没做。

2026-12-18：M10-10 做过了：控制面升到 `73c3fd1`，真机上开测试组 `mypUpK` 核过（记录在 `TODO-owner.md`）。

2026-12-18：第 6 节写明 Go 的版本跟 `go.mod` 的 `go` 行走，升到 1.27.5（govulncheck 报 1.27.1 的标准库有 18 个代码走得到的漏洞，HTTP/2 服务端、crypto/tls、crypto/x509 等，1.27.2 到 1.27.5 修了）；间接依赖 `golang.org/x/net` 升到 v0.64.0、`github.com/klauspost/compress` 升到 v1.20.2；`deploy/Dockerfile` 的构建镜像固定为 `golang:1.27.5-alpine`（官方镜像设了 `GOTOOLCHAIN=local`，不会自己取新版本）。已在真机上的 agent 和控制面要重新编译、由负责人发起升级才用得上。

2026-12-18：项目名和 Go 模块名从 `cc-platform` 改成 `claudam`（08 第 2.7、2.10 条）：读者一行，第 2 节的建仓库和模块名两行，M0-01，第 7 节第 9 项。2026-12-09 那一行记的是当时的名字，不改。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（变更记录不改）；第 3 节加 M11 的工作包。

2026-12-18：M11-04 加上控制面经 SSH 的重装、试写探测按宿主机的布局做，接入在旧布局上拒绝（04 第 15.1 节）。

2026-12-18：加 M12 的工作包（控制面搬到宿主机，界面对公网）。

2026-12-18：M12-03、M12-04、M12-05 做完，写明各在哪里验证过。

2026-12-18：M11-07 的代码做完（对象迁移），写明在哪里验证过、嵌套 PVE 的演练还没做。

2026-12-18：M11-06 做完（布局迁移，04 第 15.5 节），写明在哪里验证过、真机还没做。

2026-12-18：M11-07 记上嵌套 PVE 的 SDN 演练结果（没通过，接入点换到 `plat` 之后要再重载一次网络）和要改的两处。

2026-12-18：M11-07 按演练改完（`sdntx` 看内核、清理 `ccplat`、`BridgeNotRemoved`、重启的情形、演练程序的 `-ap-vmid`），写明在哪里验证过；沙箱的演练还要重跑。

2026-12-18：M11-07 记上改过之后在嵌套 PVE 里重跑的演练（`1b6d151`）：通过，含重启的情形和 `--swap`。

2026-12-18：M12-06、M12-07、M12-08 做完，写明各在哪里验证过、哪些没验证（hostlab 最后一轮被这台电脑磁盘满、Docker Desktop 自己停掉打断）。

2026-12-18：M11-06 补记迁过之后重签证书、重新接入、接入的重跑对着 `test/fakessh` 验证过（06 M11「布局迁移」）。

2026-12-18：M12-09 做完：公开仓库、分支保护、第一个 Release；记上这台电脑（arm64）和工作流（amd64）编出的 Go 程序不一样。

2026-12-19：M11-08 记上真机上做完的前四步和各自的核对，新模板和重建还没做。

2026-12-19：M11-08 记上新模板、四组网关和接入点的重建、删掉旧模板，M11 的真机部分做完。

2026-12-19：M12-10 记上你电脑上的控制面换版本、设好密码和验证器、登录核对过。

2026-12-19：M12-10 记上开 443 和核对。

2026-12-19：M12-10 记上真机上的只读预检。

2026-12-19：M12-10 记上搬家和核对。

2026-12-19：现状一段补上 M11、M12 做完；M11-05 标做过了；M12-07 记上 hostlab 确认的那一轮跑完、真机上跑过的命令。

2026-12-19：加 M12-11，备份上传在界面里配置。

2026-12-20：M12-11 记上真机上的升级和 `fetch-backup`；M12-07 写明真机上跑过的命令。

2026-12-20：M12-11 追加地址收 `http://`。

2026-12-20：加 M12-12，一次性码的开关、看二维码、审计页面拆分。

2026-12-21：M12-12 记上真机上的升级和核对。

2026-12-20：加 M12-13，工作 VM 能 ping 外网。

2026-12-21：M12-13 记上控制面的升级。

2026-12-21：M12-13 记上真机：agent 升级、新网关模板、两组重建、ping 核过。

2026-12-21：加 M13「从外面用工作 VM 里的服务」（08 第 5.20 条）：第 3 节的工作包，第 5 节的 R15、R16。文档做过了，代码还没写。

2026-12-21：M13 按负责人说的两件事改：`pve01` 的 80 已经放行（80 的核对成了 R15 的前提；2026-12-22 核过是在 PVE 网页手加的，当天补进了声明）；域名以后才接入 Cloudflare（M13-11、M13-12 等它，M13-02 到 M13-09 不等）。

2026-12-22：M13-02 做过了；M13-04、M13-07 按沙箱核对的结论补了要做的几样。

2026-12-22：M13-03 到 M13-09 的代码做完，各行写明在哪里验证过。`make gwlab` 从 2026-12-18 改名起编译不过（少一个 import），修好，并加「服务端口」一步。

2026-12-22：M13-10 做过了；M13-11 记上证书和控制面升级。

2026-12-23：M13-11 记上真机第一轮做到哪一步。

2026-12-24：加 M14 用户端的工作包，第 5 节加真机窗口 R17、R18，第 0 节加要负责人做的两行。

2026-12-24：M14-02 第一稿没有采用，第二稿改用管理界面的组件、中文；页面的工程因此提前到 M14-02 建。

2026-12-24：用户端前期只开放连接方式和登录密钥（08 第 1.20、1.22 条），M14-08、M14-10 缩小。

2026-12-25：M14-08、M14-10 加订阅摘要的数据接入和页面联调。

2026-12-25：M14-08、M14-10 加 Meridian 访问密钥与指定订阅。

2026-12-25：M14-02 已确认，拆出 08A、B、C，更新工作包依赖、分项发布、演练和回退条件。

2026-12-25：第二轮审查。M14-08A～C 等负责人定两件事；注销挪到 M14-07，部署器开关用户端挪到 M14-09，各包写明管哪些管理接口，M14-11 补依赖 M14-06。

2026-12-25：M14-03、M14-04 做完，第 1 节现状和工作包表跟着改。

2026-12-25：M14-05～M14-08 做完，第 1 节现状和工作包表跟着改。

2026-12-25：M14-12 做完，第 1 节现状和工作包表跟着改。

2026-12-25：M14-09 做完，M14-10、M14-11 的基础门户部分做完；第 6 节加 `make portallab`；第 1 节现状跟着改。

2026-12-25：M14-08A 的前提只剩兼容版由谁做；Meridian 密钥那件负责人已定（08 第 1.24 条）。

2026-12-25：M14-08A～C 改为等 `proposals/meridian-keys.md` 确认后重写。

2026-12-25：M14-13 写明做到哪里。

2026-12-26：M14-08A～C 按 13 的新做法重写，不再等确认。

2026-12-26：M14-08A～C、M14-10、M14-11 做完，工作包表跟着改。

2026-12-26：R17 做过，M14-14 和现状跟着改。

2026-12-27：M14-15 写明 R18 做到哪里。

2026-12-27：现状和 M14-15 改成受限演练的名单已装上。

2026-12-27：M14-13 写明 SMTP 和联系邮箱还差什么。

2026-12-27：M14-15 写明注册信收得到。

2026-12-27：M14-15 写明第一次开通停在哪里。

2026-12-27：M14-15 写明测试组装好了。

2026-12-27：加 M14-16，安装项的「要先装」。

2026-12-27：现状和 M14-16 写明控制面升到了 `49cb292`；M14-03 更正，它 2026-12-26 就随 R17 上了真机。

2026-12-27：现状和 M14-15 写明测试组连上了，下一步是试 Meridian。

2026-12-28：加 M14-17，安装项每一组全部自动装、排次序。

2026-12-28：M14-17 写明控制面升到了 `3f97f55`。

2026-12-28：M14-17 写明真机上的测试组装成并交付。

2026-12-28：加 M14-18，开组时自动启动 Meridian、用户端写「AI服务」。

2026-12-28：加 M14-19，管理界面看工作 VM 的监控。

2026-12-28：M14-19 写明真机数据回放过（`make metricslab`）。

2026-12-28：M14-19 上过真机：控制面和 agent 升到 `fc3c462`，监控取得到。

2026-12-28：M14-19：控制面按组的建立时刻截掉上一台同编号 VM 的历史。

2026-12-29：M14-19 的号位复用修复已部署到真机并通过复验。

2026-12-29：注明 M5 演练的代理数量估算基于当时的分配规则。

2026-12-30 · 补记 M14-18 后续的受管实例交付和升级，保留 R18 真机待验项。
