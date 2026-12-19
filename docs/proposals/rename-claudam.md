# 方案：全部改名为 claudam

2026-12-18 起草。第一稿列出带 `cc` 的名字、分三档、推荐只改一部分；负责人同日定「档 A 到 C，所有全部都要修改」。本稿按这个决定写怎么改、按什么顺序上真机。结论写进 08 第 3.5 条和各文档，再改代码（CLAUDE.md 硬性规则 1、4）。

负责人的原话：「将项目名称修改为claudam，详细检查项目中的内容，并进行修改」；之后「档A-C，所有全部都要修改」。

---

## 0. 结论

所有带 `cc` 的名字都换成 `claudam` 的写法（第 2 节的对照表）。分两部分：

- **代码和文档**：一次改完。新写出去的名字一律用新的；agent 和控制面另外**永远认旧名字**，因为宿主机上、已交付的工作 VM 里、租户手里都有改不掉的旧名字（第 3 节），而且 01 第 7.6 节要求稳定通道在任何版本组合下都能用。
- **真机上的东西**：按第 5 节的五步迁过去。每一步都由你发起，第一步在你电脑上，后四步改宿主机。第 3、4 步是整台宿主机的第三档操作；SDN 那一步之前要先在沙箱里演练（第 6 节）。

有三样改不了，只能等它们自然换掉（第 3 节）：已交付的工作 VM 的名字和里面的东西、已经发给租户的登录密钥文件名、备份和变更记录里的历史。

---

## 1. 已经做了的（第一稿之后）

项目名 `cc-platform` 改成 `claudam`：Go 模块名、文档、界面标题、Compose 项目名、新建 CA 和新密钥的注释、备份上传的缺省前缀。08 第 2.7、2.10 条，09 第 10.1 节。测试全过，没碰宿主机。

---

## 2. 新名字

| 类 | 旧 | 新 |
|---|---|---|
| 控制服务 | `cc-control`（程序、`cmd/`、Compose 服务、镜像） | `claudam-control` |
| 数据面 | `cc-agent`（程序、`cmd/`） | `claudam-agent` |
| 网关里的命令 | `ccgw`，Go 包 `ccgwapi` | `claudam-gw`，Go 包 `gwapi` |
| 接入点里的命令 | `ccap`，Go 包 `ccapapi` | `claudam-ap`，Go 包 `apapi` |
| 界面容器 | `cc-web`、`cc-web-tools`、`cc-web-dev` | `claudam-web`、`claudam-web-tools`、`claudam-web-dev` |
| 控制面的环境变量 | `CC_*` | `CLAUDAM_*` |
| 界面地址 | `cc.localhost:7088` | `claudam.localhost:7088` |
| 会话 | cookie `cc_session`，令牌前缀 `ccs_`，令牌指纹的输入 `cc-session-v1` | `claudam_session`，`cls_`，`claudam-session-v1` |
| 控制面数据库 | 角色和库名 `cc`；镜像里的用户 `cc` | `claudam` |
| 备份文件 | `cc-backup-*` | `claudam-backup-*` |
| 镜像里的 agent | `/opt/cc/agents/<版本>/cc-agent` | `/opt/claudam/agents/<版本>/claudam-agent` |
| 证书和 SSH 公钥的名字 | `cc-control` | `claudam-control` |
| 两边之间的协议 | 信封 `cc/v1`；发布清单 `cc.agent-release/1`；请求头 `CC-Controller`、`CC-Spec-Digest`、`CC-Store`、`CC-Request-Id` | `claudam/v1`；`claudam.agent-release/1`；`Claudam-Controller` 等 |
| 宿主机上的目录 | `/etc/cc-agent`、`/var/lib/cc-agent`、`/opt/cc-agent`、`/usr/local/lib/cc-agent` | `/etc/claudam-agent` 等，一一对应 |
| systemd 单元 | `cc-agent`、`cc-agent-rollback`、`cc-fw-guard`、`cc-smt-off`；临时的 `cc-agent-trial`、`cc-fw-rollback-<事务号>`、`cc-upgrade-<动作号>` | `claudam-` 开头，其余不变 |
| agent 写的宿主机文件 | `00-cc-hardening.conf`、`90-cc.conf`，首行 `# managed by cc-agent`，临时文件后缀 `.cc-tmp` | `00-claudam-hardening.conf`、`90-claudam.conf`，`# managed by claudam-agent`，`.claudam-tmp` |
| PVE 身份 | 用户 `cc-agent@pve`，角色 `CCAgent` | `claudam-agent@pve`，`ClaudamAgent`；令牌名仍是 `agent` |
| 资源池 | `cc-work`、`cc-gw`、`cc-tpl` | `claudam-work`、`claudam-gw`、`claudam-tpl` |
| SDN | zone `cczone`，平台 VNet `ccplat`（声明里的键 `sdn.vnets.ccplat`） | zone `claudam`，VNet `plat`（键 `sdn.vnets.plat`）。名字限 2 到 8 个字符、不能带 `-`（07 第 2.28 节），所以 VNet 用不带品牌的名字，和 `gwout` 一样 |
| 预检试写的对象 | zone `cctrial`、VNet `cctriala`、VM `cc-probe-trial` | `cltrial`、`cltriala`、`claudam-probe-trial` |
| nat 表 | 链 `CC-AP`，注释 `cc:ap`、`cc:ap-dnat` | `CLAUDAM-AP`，`claudam:ap`、`claudam:ap-dnat` |
| 归属标记、规则注释 | `cc:tenant=…`、`cc:template=…`、`cc:platform…`、`cc:base …`、`cc:proxy-tcp` 等（04 第 5.4 节） | 前缀换成 `claudam:`，其余不变 |
| VM 名和标签 | `cc-work-<编号>`、`cc-gw-<编号>`、`cc-tpl-<模板名>`、`cc-ap`；标签 `cc-work` 等 | `claudam-work-<编号>`、`claudam-gw-<编号>`、`claudam-tpl-<模板名>`、`claudam-ap`；标签同样 |
| 建模板 | 光盘 `cc-tpl-<VMID>.iso`、光盘里的目录 `cc/`、主机名 `cc-tpl-<VMID>` | `claudam-tpl-…`、`claudam/` |
| 网关里 | `/usr/local/sbin/ccgw`、`/etc/ccgw/`、`90-ccgw.conf`、`91-ccgw-conntrack.conf` | `/usr/local/sbin/claudam-gw`、`/etc/claudam-gw/`、`90-claudam-gw.conf`、`91-claudam-gw-conntrack.conf` |
| 接入点里 | `/usr/local/sbin/ccap`、`/etc/ccap/`、组 `cctenant`、探测用户 `cc-probe`、检查用户 `ccap-check`、`known` 文件里的别名 `cc-work` | `/usr/local/sbin/claudam-ap`、`/etc/claudam-ap/`、`claudamtenant`、`claudam-probe`、`claudam-ap-check`、`claudam-work` |
| 工作 VM 里安装的 | `/var/lib/cc-install`、`/var/log/cc-install`，日志行 `=== cc-install`，变量 `CC_ITEM_NAME`、`CC_ITEM_REVISION` | `/var/lib/claudam-install`、`/var/log/claudam-install`，`=== claudam-install`，`CLAUDAM_ITEM_NAME`、`CLAUDAM_ITEM_REVISION`；旧的两个变量照样导出，你写过的安装项不用改 |
| 登录密钥 | 文件名和注释 `cc-<编号>` | `claudam-<编号>` |
| 平台密钥、接入点主机密钥的注释 | `cc-platform:<编号>`、`cc-ap:<编号>` | `claudam:<编号>`、`claudam-ap:<编号>` |
| 测试和开发用的变量 | `CC_TEST_*`、`CC_DEV_*`、`CC_FAULT_*`、`CC_ROOT`、`CC_TEST_BIN` 等 | `CLAUDAM_` 开头 |

---

## 3. 改不了的

| 东西 | 为什么改不了 | 什么时候变 |
|---|---|---|
| **已交付的工作 VM 的名字**（也是它的主机名），里面的 `/var/lib/cc-install`、日志、平台公钥的注释 | PVE 每次开 VM 都重新生成 cloud-init 盘，实例号是 user-data 加网络配置的 SHA-1，user-data 里有 `hostname: <VM 名>`（07 第 2.28 节，对照源码）。改了名，下次开机 cloud-init 就当成一台新机器，按「每个实例一次」重跑：Ubuntu 缺省会删掉重新生成 SSH 主机密钥（接入点钉住的主机密钥对不上，租户进不去），还会按声明重设 root 密码、重写 `authorized_keys`，把租户自己改过的覆盖掉。交付后也不再进工作 VM（04 第 7.4 节） | 重装（代次加一）时按新名字建 |
| 已经发给租户的登录密钥文件名 `~/.ssh/cc-<编号>` | 在租户手里 | 换登录密钥时 |
| 备份文件、变更记录、`TODO-owner.md` 里的历史 | 是历史 | 不变；清理旧备份时两种文件名都认 |

所以 agent 永远认旧的归属标记前缀 `cc:` 和旧的工作 VM 名，只是不再写。

---

## 4. 过渡：结构修订号 4

agent 的 `schemaRevision` 从 3 升到 4（01 第 7.6 节）。修订号 4 的 agent：

| 项 | 做法 |
|---|---|
| 协议 | 两种信封版本、两种发布清单、两套请求头都收；`/v1/info` 的 `apiVersions` 报两个 |
| 布局 | 按启动参数里配置文件的路径认布局：`/etc/cc-agent/agent.yaml` 是旧布局，`/etc/claudam-agent/agent.yaml` 是新布局。所以经升级通道换上的新程序在旧单元下照常跑，迁过布局后在新单元下照常跑 |
| 名字的家族 | 一台宿主机上 PVE 对象的名字属于同一个家族，旧的 `cc` 或新的 `claudam`：资源池、SDN 区域、平台 VNet、VM 名和标签、归属标记、nat 表的链和注释、防火墙规则的注释。家族由这台宿主机的 `HostConfig` 定，`sdn.zone` 是 `cczone` 就是旧家族。agent 写出去的名字一律按家族；读的时候两种都认（归属标记两种前缀都认，宿主机清单和孤儿检查对编号段外的 VM 认 `cc-` 和 `claudam-` 两种）。所以修订号 4 的 agent 装到还没迁移的宿主机上，写出来的东西和以前一字不差 |
| `HostConfig` | `sdn.vnets` 收 `ccplat` 或 `plat`，只能有一个；`sdn.zone`、平台 VNet 的键、`pools` 必须同属一个家族。家族只经第 5.4 节的接口切换，`PATCH` 改不了。本地库里存的旧声明照常读，摘要不变（输入是整个 `sdn`、`pools` 子树，字节没变） |
| 已交付的工作 VM | 名字和标签按第 3 节不动：比对基线时，已交付的工作 VM 的名字、标签是哪个家族的都算对；描述（归属标记）按家族写 |
| 模板配方 | 网关、接入点的配方版本加一（2），里面是 `claudam-gw`、`claudam-ap`。版本 1 的模板仍然收、照常用，但不再建（要建就终态失败，原因 `RecipeRetired`，02 第 7.3 节；换版本 2）。agent 按每台 VM 克隆自的模板的配方版本决定调哪个路径的命令，记录里没有模板的按版本 1。配方版本和名字的家族互不相干 |
| 客体命令的输出 | `status` 里版本字段的键 `ccgw`、`ccap` 换成 `claudam-gw`、`claudam-ap`；agent 不读这个键，不受影响 |

控制面按 agent 在 `/v1/info` 里报的 `apiVersions` 决定发哪种信封版本和发布清单：没看到 `claudam/v1` 之前发旧的；请求头始终两套名字一起发。所以旧 agent 也能被升级（稳定通道不变）。修订号只用来挡需要它的声明（01 第 7.6 节）。

---

## 5. 上真机：五步

每一步都由你发起，做完核对了再做下一步。第 1 步之外，都要在 `06` 里补的验收项对着模拟的 PVE 全过之后才上真机。

### 5.1 控制面换名字（你的电脑，一次）

一个脚本 `deploy/rename-claudam.sh`，你在仓库根目录跑：先备一份；按旧项目名 `cc-platform` 停掉；只起数据库，临时建一个超级用户，把角色和库从 `cc` 改名为 `claudam`，删掉临时用户；核对密码登录（登不上才重设）；改写 `deploy/data/db_url`；然后按 09 第 10 节第 2 步构建、起全部（脚本只起数据库）。数据目录、密钥、备份都不动。写好了（09 第 10.1 节；`make test-rename` 对着一次性的 Compose 项目测过干净的一遍和断在半路的一遍）。界面地址变成 `http://claudam.localhost:7088`，要重新登录一次（令牌前缀和指纹变了，库里的旧会话全部作废）。

宿主机上的 agent 这时还是修订号 3，控制面对它照旧说旧协议。

### 5.2 升级 agent（升级通道，和平常一样）

经管理界面或接口把 agent 升到修订号 4 的版本（03 第 3.4 节，试用期照旧）。它还在旧目录、旧单元下跑，宿主机上什么名字都没变。

### 5.3 迁移宿主机上的布局（控制面经 SSH，第三档）

新接口 `POST /api/v1/hosts/{h}/migrate-layout`，确认时手动输入宿主机名。控制面用 root 的 SSH 密钥（和接入时一样）按下面的顺序做，每一步先查现状、做过的跳过，断在任何一步都可以重来：

1. 前置检查：agent 的修订号不低于 4；`current` 和 `last-confirmed` 指向同一个版本（不在试用期）；没有未完的防火墙事务（`fw-tx/pending` 不存在）；没有在跑的升级单元；`/etc/network/interfaces.new` 不存在。
2. 建 PVE 身份：用户 `claudam-agent@pve`、角色 `ClaudamAgent`（权限和旧角色一样）、同样的 ACL、令牌 `agent`；新令牌的秘密直接写进新目录里的 `pve-token`，不经网络回传。
3. 停 agent（`systemctl stop cc-agent.service`）。
4. 搬目录：`/etc/cc-agent` → `/etc/claudam-agent`，其余三个同理；每个版本目录里的 `cc-agent`、`cc-agent.sig` 改名为 `claudam-agent`、`claudam-agent.sig`。都在同一个文件系统上，是原子的改名。
5. 装新的回退脚本和单元（`claudam-agent`、`claudam-agent-rollback`、`claudam-fw-guard`），重写 `agent.yaml`（新路径、新令牌文件），启用新的开机守卫。
6. 停用并删掉旧单元和旧脚本。
7. 起新单元，用钉住的证书连 9443 读 `/v1/info`，核布局和修订号。
8. 核过之后删掉旧的 PVE 用户和角色。

第 3 到 7 步之间 agent 不在跑，宿主机上的 VM 照常运行，防火墙不变。哪一步失败，控制面把能退的退回去（目录搬回、旧单元恢复、起旧单元），报告停在哪一步。

迁之前，控制面经 SSH 的重装和试写探测按旧布局做；重新接入和带「重签证书」的重装在旧布局上登录后就失败，不动宿主机（04 第 15.1 节）。所以这一步不宜拖太久：密钥目录丢了或 agent 证书过期，都要等迁完才能救。

实现了（M11-06，2026-12-18），确切的命令、跳过的判断和退回写在 04 第 15.5 节。和上面的差别四处：`/usr/local/lib/cc-agent` 不在第 4 步搬，旧单元还要用它的脚本；第 6 步把旧单元和旧脚本挪到一边，第 8 步才删，第 7 步失败时能放回去；第 7 步起新单元之前先用新令牌跑一次只读预检，核新令牌的权限，因为第 8 步删了旧身份就退不回去了；第 3 步停旧 agent 时一并停用它的单元，迁移途中宿主机重启时旧 agent 不会对着搬了一半的目录起来。

### 5.4 迁移 PVE 上的对象（agent 做，第三档）

新接口 `POST /api/v1/hosts/{h}/migrate-objects`，确认时手动输入宿主机名。控制面给这台宿主机发新一代的 `HostConfig`：`pools` 换成新的三个，`sdn.zone` 换成 `claudam`，`sdn.vnets.ccplat` 换成 `sdn.vnets.plat`，其余不变。这就是家族的切换（第 4 节），之后 agent 按新家族收敛，不另加动作：`SDNReady`、`PoolsReady` 的输入变了，照常重做；组、接入点、模板的基线按新家族比对，不符的照常改回。agent 按顺序：

| 段 | 做什么 | 风险和兜底 |
|---|---|---|
| 宿主机文件 | 写新的 SSH 加固、sysctl、关超线程单元，核过之后删掉首行是旧标记的旧文件 | 新旧内容一样，先写新的再删旧的，任何时刻都有一份生效 |
| 资源池 | 建新池，把成员逐个挪过去（`allow-move`），旧池空了删掉 | 只是归类，不影响运行 |
| SDN | 一次 SDN 事务：建 zone `claudam`（选项和旧的一样）；每个 VNet 删子网、改 zone、按同样的网段重建子网；平台 VNet 删掉 `ccplat`、建 `plat`（同样的网段）；删 zone `cczone`；一次应用；照 04 第 4.2 节先查 `interfaces.new`、后核 `vmbr0` | 生成的网络配置除了版本行和平台网桥的名字之外一字不差（07 第 2.28 节，对照源码）。接入点的网卡要换到 `plat`，中间接入会断几秒。**上真机之前先在沙箱的嵌套 PVE 里演练（第 6 节）** |
| nat 表 | 先挂新链和新规则，再摘旧挂钩、删旧链 | 新旧并存的一瞬间同一个端口有两条一样的转发，先匹配的生效，结果一样 |
| 防火墙 | 规则注释换成 `claudam:`，走一次防火墙事务 | 规则本身不变；事务照常有回退 |
| 归属标记 | 每台 VM 的描述、每个 VNet 的别名换成 `claudam:` 前缀；VNet 的别名在上面的 SDN 事务里一起改 | 只改描述，不碰 cloud-init（描述不在 cloud-init 的数据里，07 第 2.28 节） |
| VM 名和标签 | 网关、模板、接入点按新名字改；**已交付的工作 VM 不改名**（第 3 节）；还没交付的工作 VM 在创建那一步按新名字建 | 网关没有 cloud-init 盘，改名不影响它 |

### 5.5 新模板，重建网关和接入点（逐组，第二档）

建新配方的网关模板和接入点模板（里面是 `claudam-gw`、`claudam-ap`），然后逐组重建网关（代次加一，这一组的出口断一两分钟），最后重建接入点（全部租户的接入断一两分钟，租户的主机密钥由平台下发，`known_hosts` 不用改）。旧模板没有组在用了再删。这一步用现有的功能，不加新接口。

---

## 6. 上真机之前要核的

| 事 | 怎么核 | 状态 |
|---|---|---|
| VM 改名会改 cloud-init 的实例号 | 对照 qemu-server 源码 | 已核（07 第 2.28 节）。cloud-init 拿到新实例号后会不会重新生成主机密钥，是 cloud-init 的行为，没核；方案已经绕开（不改已交付工作 VM 的名字） |
| zone、VNet、资源池、PVE 用户和角色都不能就地改名 | 对照源码 | 已核 |
| VNet 换 zone 要先删子网；删 VNet 不查有没有 VM 在用；生成的网络配置里不出现 zone 名 | 对照源码 | 已核 |
| 换 zone 时 PVE 把 VNet 的 ACL 和资源池里的网络成员一起挪；目标路径已有 ACL 时报错 | 对照源码 | 已核；agent 的 ACL 只挂在 zone 一级，不挂在 VNet 上 |
| 宿主机上 `cczone` 有没有设 IPAM | agent 迁的时候自己读旧区域的选项；嵌套 PVE 里比对区域的 `digest` | 已核（2026-12-18，沙箱，07 第 2.31 节）：没设。`GET /cluster/sdn/zones` 的 `digest` 是 `zones.cfg` 的 SHA-1，真机录制的值（`testdata/pve-9.3.1`）正是只有 `type` 的那一份；设了 `ipam` 时沙箱里迁移在删 `gwout` 的子网时失败，回滚撤不回 IPAM 的改动，拒迁是对的。处理已定（M11-07）：设了 `ipam`（或 `dhcp`、`dedicated-vrf` 等）就不迁、停下报 `LegacyZoneUnsupported`，不去清分配记录：IPAM 的删改当场生效、不进 SDN 事务，回滚撤不回来（07 第 2.30 节，04 第 15.4.1 节）。agent 建的 `cczone` 只有 `zone`、`type` |
| 整个 SDN 迁移的一次应用 | 沙箱里的嵌套 PVE 9.3.1：照宿主机的 SDN 搭一套，跑第 5.4 节的 SDN 段，核生成的配置、`vmbr0`、接入点的连通 | 做了（2026-12-18，`reference/sdn-lab/`，07 第 2.31 节），手工一遍、agent 的演练程序一遍，**没通过**：生成的配置只差版本行、平台网桥名和各组 VNet 的别名，`vmbr0` 不变，各组的网桥不动、网关一侧一直通，这几项过了；但 `ccplat` 网桥挂着接入点的网卡，节点重载不删它，接入点的网卡换到 `plat` 之后，回接入点的路由仍走 `ccplat`，接入点不通，要再重载一次网络才恢复。agent 的迁移要补这一步（换网卡之后再应用一次、按内核核 `ccplat` 已删），改完再演练一次才上真机。改完（M11-07，04 第 15.4.3 节）重跑，**通过**（2026-12-18，`1b6d151`）：换网卡之后紧接着清理，`ccplat` 从内核里没了，接入点、网关、租户网都通，网关一侧和租户网一次没断，接入点断开到清理做完（软件模拟里 17 秒）；应用之后、换网卡之前重启的情形也过了 |

---

## 7. 实施顺序

| 阶段 | 内容 | 碰不碰宿主机 |
|---|---|---|
| 一 | 控制面一侧的名字和第 5.1 节的脚本 | 不碰 |
| 二 | 修订号 4 的兼容层（第 4 节），控制面按修订号选写法 | 不碰；上真机是第 5.2 节 |
| 三 | 代码里新写出去的名字全部换新；摘要的固定数据按 02 第 1.2 节处理 | 不碰 |
| 四 | 第 5.3 节的布局迁移，带故障注入测试 | 写代码不碰；上真机是第 5.3 节 |
| 五 | 第 5.4 节的对象迁移，带对着 `test/fakepve` 的故障注入测试 | 同上 |
| 六 | 新配方的两个模板 | 同上 |

每个阶段先改文档，阶段做完对着 06 补的验收项自查。

---

## 8. 要改的文档

全部文档里的名字按第 2 节换新（变更记录里的历史不改）。另外：08 加第 3.5 条（本方案的决定）并改第 2.1、2.7、2.15、3.3 条；01 第 7.6 节加修订号 4；03 加两个接口、第 5 节的配置项；04 第 1、2、3、5.4 节和新加的迁移一节；05 不加表；06、10 加工作包和验收项；07 加第 2.28 节；09 加迁移的操作步骤；11 改地址、cookie、第三档的两个操作。

---

## 变更记录

2026-12-18：第 6 节最后两行按嵌套 PVE 的演练（`reference/sdn-lab/`，07 第 2.31 节）填上结果：宿主机的 `cczone` 没设 IPAM；整个 SDN 迁移演练没通过，接入点换到 `plat` 之后要再重载一次网络。

2026-12-18：第 6 节最后一行补上 agent 改过之后的重跑：通过。
