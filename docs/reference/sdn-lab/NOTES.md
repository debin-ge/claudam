# SDN 演练：嵌套的 PVE 9.3.1

2026-12-18。为改名方案（`docs/proposals/rename-claudam.md`）第 5.4 节的 SDN 段、第 6 节最后两行，和 04 第 15.4.7 节的演练程序做的：在这台开发电脑上用 QEMU 跑一台 amd64 的 PVE 9.3.1，照宿主机搭出旧家族的 SDN，先手工、再用 agent 的代码把它迁到新家族，看生成的网络配置、`vmbr0`、nat 表和接入点的连通。结论记在 07 第 2.31 节。第一遍发现 `ccplat` 留在内核里、接入点断开（「结果」第 3、4 条），agent 照此改过（`main` 的 `1b6d151`）之后又跑了三遍：完整的一遍、应用之后重启的一遍、拒绝清理的一遍（第 6 到 8 条），都过了。

## 环境

| 项 | 值 |
|---|---|
| 宿主 | 这台开发电脑（macOS，Apple M1 Pro，8 核 16 GiB），QEMU 11.1.4。客户机是 x86_64，**纯软件模拟**（`-accel tcg,thread=multi`，`-cpu max`），没有硬件加速 |
| 客户机 | 4 核、4 GiB、32 GiB 的 qcow2，q35，virtio 网卡和磁盘 |
| 安装 | 官方 `proxmox-ve_9.3-1.iso`，sha256 `cc4fc97b…bd36`，和 `download.proxmox.com/iso/SHA256SUMS` 核过。自动安装：应答文件（`answer.toml.in`）由 `proxmox-auto-install-assistant` 9.2.14 做进 ISO，这个工具在 amd64 的 `debian:trixie` 容器里跑（`aia.Dockerfile`；PVE 软件源的钥匙 sha256 `136673be…6e45`，和 PVE 维基上的核过）。装完 886 秒，自己关机 |
| 软件版本 | ISO 自带 `pve-manager` 9.3.1、`proxmox-ve` 9.3.0、`ifupdown2` 3.3.0-1+pmx14、`pve-firewall` 6.0.9、`qemu-server` 9.2.24、`pve-qemu-kvm` 11.1.3-4，和宿主机一样；`libpve-network-perl`、`libpve-network-api-perl` 是 1.6.15、内核 7.0.14-30，从免订阅源升到和宿主机一样的 1.6.16、7.0.14-32（`guest/post-install.sh`）。另有 `pve-cluster` 9.1.17、`libpve-common-perl` 9.2.15、`frr` 10.6.1-1+pve3、`iptables` 1.8.11（legacy）。`/etc/network/ifupdown2/ifupdown2.conf` 里 `ifreload_down_changed=0`，和宿主机一样（07 第 2.20 节）。完整清单在 `run-logs/01` |
| 网络 | `vmbr0` 桥接 `enp0s2`，静态 203.0.113.121/26，网关 203.0.113.126，和宿主机的占位地址一样。上联是 QEMU 的用户态网络，网段、网关、DNS（.125）都设成这几个占位地址 |
| 节点名 | `pve01`，域名 `pve01.claudam.example` |
| 用时 | 软件模拟很慢：开机到 `pveproxy` 能用 4 到 8 分钟；节点上一次 `pvesh` 10 到 16 秒；经 8006 的接口请求 0.1 到 0.2 秒；一次 SDN 应用连节点重载 15 到 23 秒 |

旧家族的 SDN 照 agent 在宿主机上建的写法搭（04 第 4.3、4.5 节，`internal/agent/controllers/hostconfig`、`tenant`；结构照 `testdata/pve-9.3.1/`）：区域 `cczone`（`simple`，没有别的选项）；`ccplat` 带子网 10.221.1.0/24（网关 .1、SNAT）；`gwout` 开隔离端口、带子网 10.200.1.0/24（网关 .1、SNAT）；三张租户 VNet `tnHqxNsP`、`tnUpt65v`、`tndJjB9n`，别名 `cc:tenant=<编号>`，不带子网。PVE 身份照旧家族：角色 `CCAgent`（权限照 `internal/agent/setup`）、用户 `cc-agent@pve`、`/` 上的授权、令牌 `agent`（`guest/identity.sh`）；SDN 的写都用这个令牌。宿主机上这些是分几次事务建的，这里一次建完，结果一样（区域的 `digest` 和真机录制的逐字相同，见「结果」第 1 条）。

接入点和网关用不带系统的占位 VM（`guest/standins.sh`：900 `cc-ap` 的 `net0` 在 `ccplat`，901 `cc-gw-HqxNsP` 的两块网卡在 `gwout`、`tnHqxNsP`，都 `firewall=1`、`kvm=0`）。它们开机后马上暂停，只为了让 PVE 照真机的样子接好网卡（`tap`、`fwbr`、`fwln`、`fwpr`）。连通用网络命名空间测（`guest/probe.sh`）：`apns`（10.221.1.2，接在平台网桥上，扮接入点）、`gwns`（10.200.1.17，接在 `gwout` 上，扮网关）、`tna`、`tnb`（接在 `tnHqxNsP` 上），各经一对 veth，宿主机这一头叫 `veth900Xi0`，名字在 ifupdown2 豁免的 `^(tap|veth|fwpr)` 之内，和 LXC 的网卡一样。「经 SNAT 出去」是从命名空间 ping QEMU 用户网络的网关 203.0.113.126。

## 和真机不一样的

读结论时要记着：

1. 软件模拟，慢；时间上的数（应用用时、断开多久）不能照搬。
2. 网卡名 `enp0s2`，没有第二块网卡；上联是 QEMU 的用户态网络。
3. 数据中心防火墙没开（`pve-firewall` 在跑，状态 `disabled`），所以没有 `PVEFW-…` 链，`net.bridge.bridge-nf-call-iptables` 是 0（宿主机是 1）。SDN 写的 nat 表和 raw 表规则不受影响。
4. 只有三张租户 VNet（真机录制时是八张）；网关、接入点是占位 VM，里面没有系统，连通是命名空间测的。
5. 宿主机上每条 SNAT、连接跟踪分区规则有很多份（07 第 2.16 节）。演练前先 `ifreload -a` 两次，做成各三份、分区规则六份。
6. 没有 agent 在跑；`vmbr0` 的核对、预看差异的检查只在 agent 的演练程序那一遍里有（`test/sdnrehearse`）。

## 文件

| 文件 | 内容 |
|---|---|
| `lab.sh` | 取 ISO 和钥匙并核对、做自动安装的 ISO、装、起停、快照和回退、经 SSH 进节点、在节点上建 API 令牌、从这台电脑调节点的接口 |
| `answer.toml.in`、`aia.Dockerfile` | 自动安装的应答文件模板；跑 `proxmox-auto-install-assistant` 的容器 |
| `sdn.py` | 从这台电脑经 8006 调 SDN 接口：建旧家族（`old-family`，`--ipam` 给区域加 `ipam=pve`）、手工迁移（`migrate`，`--rollback` 只写不应用）、再应用一次（`reapply`）、读出全部 SDN 对象（`dump`）、在子网里登记地址（`ip-add`） |
| `rehearse.sh` | 一遍完整的演练：`hand` 是手工迁移，`harness` 是 agent 的演练程序（`--swap` 先走拒绝清理的那条路）。迁移前到最后从各命名空间连续 ping，另按 agent 的读法（`ip -j link show` 的 `master`）列出网桥上挂的网卡 |
| `reboot.sh` | 应用之后、接入点换网卡之前节点重启（04 第 15.4.3 节）：程序只做 SDN 这一段，重启，再带 `-ap-vmid 900` |
| `ipam.sh` | 区域设了 IPAM 时迁移会怎样 |
| `guest/` | 在节点上跑的：装完后的软件包（`post-install.sh`）、旧家族的 PVE 身份（`identity.sh`）、占位 VM（`standins.sh`）、命名空间和连通（`probe.sh`，`watch-start`、`watch-stop` 是每 0.2 秒一次的连续 ping，停下时列出断开的时段）、只读的状态快照（`capture.sh`） |
| `run-logs/` | 各次的输出，按先后编号。`03` 是 `rehearse.sh` 早一版跑的（还没有 `hand`、`harness` 之分，也没有最后「再应用一次」那一步，那一步在 `04` 里手工做的）。`05-harness-captures/` 是 agent 演练程序那一遍前后的 `interfaces.d/sdn`、`ip addr`、`ip route`、nat 表、raw 表、各网卡的 `forwarding`。`07` 到 `09` 是改过的程序（`1b6d151`）跑的：`07` 完整的一遍、`08` 重启的一遍、`09` 拒绝清理的一遍；`07-harness-fixed-captures/`、`08-reboot-captures/` 另有 `bridge link` 和 `interfaces.new` 在不在 |

ISO、磁盘、密钥、令牌、快照都在 `~/Library/Caches/claudam-sdn-lab`，不在仓库里。

## 怎么用

装（一次，约 25 分钟）：

```sh
sh lab.sh fetch && sh lab.sh prepare && sh lab.sh install   # 装完 VM 自己关机
sh lab.sh start
sh lab.sh ssh 'sh -s' <guest/post-install.sh                   # 升 libpve-network-perl 和内核
# 节点上把 console=ttyS0,115200 加进 GRUB_CMDLINE_LINUX_DEFAULT 并 update-grub（串口控制台，见下）
sh lab.sh stop && sh lab.sh snapshot base
sh lab.sh start && sh lab.sh old-family && sh lab.sh stop && sh lab.sh snapshot old-family
```

磁盘上有两个快照：`base`（装好、升好软件包，没有 SDN）和 `old-family`（旧家族的 SDN、PVE 身份、两台占位 VM）。**实验室留在 `old-family`、关着机。**

起停和回退：

```sh
sh lab.sh start          # 后台起 QEMU，等到 SSH 通、systemd 起完（4 到 8 分钟）
sh lab.sh stop           # 关机（约 3 分钟），超时就退出 QEMU
sh lab.sh revert old-family   # 关着机时把磁盘退回快照；snapshots 列出快照
```

从这台电脑连节点：

| 用途 | 地址 | 凭据（都在缓存目录的 `secrets/`，只在本地） |
|---|---|---|
| PVE 接口 | `https://127.0.0.1:18006/api2/json`（QEMU 把 127.0.0.1:18006 转到节点的 8006）。证书是节点自签的；指纹：`sh lab.sh ssh 'openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256'` | `cc-agent-token`：旧家族的 agent 令牌 `cc-agent@pve!agent`，和 `old-family` 快照里的一致（回退之后照样能用）；`api-token`：`root@pam!lab`，`sh lab.sh token` 每次新建。请求头 `Authorization: PVEAPIToken=<文件内容>`。`sh lab.sh api GET /version` 是现成的 |
| SSH | `sh lab.sh ssh`（127.0.0.1:18022，root） | `id_ed25519`，装的时候生成、写进应答文件 |
| 网页 | `https://127.0.0.1:18006` | root 的密码在 `root-password`，`lab.sh prepare` 随机生成 |
| 串口控制台 | 节点网络坏了也能进：`nc -U ~/Library/Caches/claudam-sdn-lab/serial.sock`，输出另记在 `serial.log` | root 的密码 |
| 屏幕 | `sh lab.sh screen x.png`（安装时看进度） | — |

演练一遍（从 `old-family` 起）：

```sh
sh lab.sh revert old-family && sh lab.sh start
sh rehearse.sh hand >run-logs/NN-hand.log 2>&1         # 手工
# 或者 agent 的演练程序（04 第 15.4.7 节）：先在仓库根目录交叉编译
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags sdnrehearse -o ~/Library/Caches/claudam-sdn-lab/bin/sdnrehearse ./test/sdnrehearse
sh rehearse.sh harness >run-logs/NN-harness.log 2>&1
sh lab.sh stop && sh lab.sh revert old-family
```

`rehearse.sh harness` 把程序和 `cc-agent-token` 拷到节点上（令牌文件 0600，跑完删掉），先带 `-ap-vmid 900 -dry-run` 跑一次，再只做 SDN 这一段；然后把 `apns` 挪到 `plat`，再带 `-ap-vmid 900` 跑（VM 900 的网卡换到 `plat`、紧接着清理 `ccplat`，04 第 15.4.7 节）；参数是 `-node pve01 -fingerprint <8006 的指纹> -public-address 203.0.113.121`。`rehearse.sh harness --swap` 在挪 `apns` 之前多跑一次带 `-ap-vmid 900` 的，看它报 `BridgeNotRemoved`、不应用。程序要用 `1b6d151` 起的（`536eece` 那一版没有 `-ap-vmid`，见下面「要改的」）。应用之后、换网卡之前重启的情形另跑 `sh reboot.sh >run-logs/NN-reboot.log 2>&1`（同样从刚回退、刚开机的 `old-family` 起，程序先编好；它给 VM 900 设 `onboot 1`，和宿主机上的接入点一样）。前后各做一次 `capture`（节点上 `/root/sdnlab/<标签>/`，`sh lab.sh pull` 拷到缓存目录的 `captures/`）。agent 的别的代码要连这个 PVE，就从这台电脑连 127.0.0.1:18006，按上面的指纹钉证书。

## 结果

### 1. 宿主机的 `cczone` 没有设 IPAM

`GET /cluster/sdn/zones` 的 `digest` 是 `zones.cfg` 整个文件的 SHA-1。这里 `cczone` 只有 `type` 时文件是 `simple: cczone` 加一个空行，`digest` 是 `1a25e4c2954a9e739e7858db51d75d04a626dcab`，和 `testdata/pve-9.3.1/cluster_sdn_zones.json`（真机录制，12-13 提交）里的逐字相同；加了 `ipam pve` 是 `5a3fdac9…`（`run-logs/06`）。所以录制时宿主机的 `cczone` 只有 `type`，没有 `ipam`，也没有别的选项。R3 读回的网桥列表里 `gwout` 的 `ipam` 是 0（07 第 2.7 节），一致。agent 迁移前照样自己读（04 第 15.4.1 节）。

### 2. 手工迁移（`run-logs/03`）

照方案第 5.4 节一次事务：先看 `interfaces.new` 不在；取锁；建 `claudam`（选项照抄，这里只有 `type`）；`ccplat` 删子网、删 VNet、建 `plat`、按原样建子网；`gwout` 删子网、`PUT` 换区域、按原样建子网；三张租户 VNet `PUT` 换区域并把别名换成 `claudam:tenant=…`；删 `cczone`；预看；应用；等节点重载。每个写 0.1 到 0.2 秒，都成功。

- 预看差异（`interfaces-diff`）：`ccplat` 整段删掉，其中 SNAT 的两行带 `vmbr0`；`plat` 一段加上，只有 `auto`、`iface` 和网桥参数，没有地址和 SNAT 行（预看用已应用的子网，07 第 2.20 节）；三张租户 VNet 的 `alias` 行换了前缀；`gwout` 一行没变。和 07 第 2.30 节按源码推的一样。04 第 4.2 节第 5 步原来的检查会被 `ccplat` 那两行挡住，第 15.4.1 节为此加的「整段删掉的不查」是必要的。
- 应用：`reloadnetworkall`、`srvreload` 都是 OK，15.5 秒；之前之后 `interfaces.new` 都不在。
- 生成的 `/etc/network/interfaces.d/sdn`：`#version:1` 变 `#version:2`；`ccplat` 那段换成 `plat`，内容逐字相同，按名字排序挪到 `gwout` 后面；三行 `alias` 换前缀；`gwout` 和租户 VNet 的其余行不变。
- `vmbr0`：地址、默认路由、ifindex 都不变。`gwout` 和三张租户网桥没有重建（ifindex 不变），网关占位 VM 的两个 `fwpr` 端口、命名空间的 veth 一直接着；`gwns` 到 10.200.1.1、经 SNAT 出去一直通，`tna` 到 `tnb` 一直通。
- **`ccplat` 没有消失**，见下一节。

### 3. `ccplat` 留在内核里，接入点换到 `plat` 后断了（`run-logs/03`、`04`）

应用之后内核里 `ccplat` 还在，带着 10.221.1.1/24，接入点的 `fwpr900p0` 和 `apns` 的 veth 还接在上面；`plat` 也建好了，同样是 10.221.1.1/24。路由表里 10.221.1.0/24 有两条，`ccplat` 的在前：

```
10.221.1.0/24 dev ccplat proto kernel scope link src 10.221.1.1
10.221.1.0/24 dev plat proto kernel scope link src 10.221.1.1
```

原因在 ifupdown2（PVE 打过补丁的 3.3.0-1+pmx14，`ifupdown/ifupdownmain.py` 的 `_reload_default`）：配置里已经没有的网桥，如果还挂着名字匹配 `^(tap|veth|fwpr)` 的端口，只记一条警告，不停、不删、不执行它的 `post-down`。节点重载的调试日志里是：

```
_reload_default(): warning: cant remove bridge ccplat, port veth9001i0 is present
_reload_default(): warning: cant remove bridge ccplat, port fwpr900p0 is present
```

PVE 的网桥列表（`GET /nodes/{节点}/network?type=any_bridge`）读的是配置，应用之后里面已经没有 `ccplat`。

这时接入点还在 `ccplat` 上，照常通（`apns` 到 10.221.1.1、经 SNAT 出去都通）。然后照 `ObjectsMigrated` 的做法把接入点的网卡换到 `plat`：`PUT /nodes/pve01/qemu/900/config`，`net0` 只把 `bridge=ccplat` 换成 `bridge=plat`（MAC、`firewall=1` 不变），VM 在运行（暂停中）。请求同步返回 `null`，`fwpr900p0` 马上挂到了 `plat`，热插本身没问题。但宿主机回 10.221.1.0/24 的包还走 `ccplat` 那条路由（没有端口了，路由标 `linkdown`，内核照样用它）：`apns` 到 10.221.1.1、经 SNAT 出去都**不通**。真机上这就是全部租户的接入断了，而且一直断着，直到下一次节点重载或重启。

再做一次节点重载就好了：`ifreload -a`（`run-logs/04`），或者再应用一次 SDN、什么都不改（取锁、`PUT /cluster/sdn`，`run-logs/05` 末尾）。ifupdown2 的状态文件（`/run/network/ifstatenew`）里还记着 `ccplat`，这时它没有端口了，就被停掉、删掉，执行一次它的 `post-down`；路由只剩 `plat` 的，`apns` 恢复。

### 4. agent 的演练程序，改之前（`536eece`，`run-logs/05`）

`main` 合并到本分支之后（`536eece`），交叉编译 `test/sdnrehearse`，回退到 `old-family`，照第 2 节的准备做一遍，用旧家族的令牌跑：

- `-dry-run`：列出的 12 个写和 04 第 15.4.1 节一致（建 `claudam`；`gwout` 删子网、换区域、建子网；三张租户 VNet 换区域和别名；`ccplat` 删子网、删 VNet；建 `plat` 和子网；删 `cczone`），没有被拒（没出 `LegacyZoneUnsupported`）。
- 正式跑：预看差异的检查通过，应用、等重载、核 `vmbr0`、核网桥都过了，18 秒，打印 `== verified`，退出码 0。区域、VNet、子网都是新家族的，别名换好了。
- 生成的配置：和手工那一遍一样，逐字比只差版本行、`ccplat` 换成 `plat`（段落挪位）、三行别名（`05-harness-captures/before`、`after`）。`vmbr0` 的地址和路由在 `before`、`after`、`moved`、`final` 四个时刻都一样。
- **但它报「通过」时内核里 `ccplat` 还在**，和手工那一遍一样（第 3 节）：它核网桥用的是 PVE 的网桥列表（`pve.Client.Bridges`，`sdntx` 的 `checkBridges`），列表里已经没有 `ccplat`。接入点换到 `plat` 之后不通；再应用一次 SDN 后恢复。
- nat 表：迁移前两个网段的 SNAT 各三份、分区规则六份；迁移的应用之后各四份、八条（`gwout`、`plat` 的 `post-up` 各跑一次，`ccplat` 的 `post-down` 没跑）；删掉 `ccplat` 的那次重载之后，10.200.1.0/24 五份、10.221.1.0/24 四份、分区规则九条。04 第 15.4.7 节说的「`plat` 网段的 SNAT 只有一条」不成立：原来有几份，之后照样有几份。这些规则一模一样，第一条命中就结束，不影响转发（07 第 2.16 节）。

### 5. 区域设了 IPAM（`run-logs/06`）

从 `base` 起，`sdn.py old-family --ipam` 建一样的旧家族，只是 `cczone` 带 `ipam pve`；在 `gwout` 的子网里登记一个地址（`POST /cluster/sdn/vnets/gwout/ips`，10.200.1.50），就像有 VM 网卡在上面用 IPAM 拿了地址；然后手工迁移。

- PVE 9 自带的 IPAM 的库是 `/etc/pve/sdn/pve-ipam-state.json`（`Ipams/PVEPlugin.pm` 的 `$ipamdb_file`），不是旧版本的 `priv/ipam.db`。
- `ccplat` 的子网删得掉（里面只有网关），在 `claudam` 下重建也成功，两步都当场改了 IPAM 的库；删 `gwout` 的子网时 PVE 拒绝：HTTP 500，`delete sdn subnet object failed: cannot delete subnet '10.200.1.0/24', not empty`。
- 脚本随即回滚：SDN 的配置（区域、VNet、子网）回到迁移前，锁放了。IPAM 的库没有回去：`cczone` 下的 10.221.1.0/24 没了，配置里已经不存在的 `claudam` 下多了 10.221.1.0/24 和它的网关。之后在 `ccplat` 上登记地址报 `subnet '10.221.1.0/24' doesn't exist in IPAM DB`。

所以 04 第 15.4.1 节「旧区域设了 `ipam` 就不迁（`LegacyZoneUnsupported`）」是对的：PVE 的 IPAM 改动不进 SDN 事务，失败回滚以后 IPAM 和 SDN 的配置就对不上了，带 IPAM 的 VM 网卡在这张网上从此拿不到地址。

### 6. 改过的演练程序（`1b6d151`，`run-logs/07`）

`main` 的 `1b6d151`（`b01d29e`：`sdntx` 第 9 步看内核、接入点的网卡换到 `plat` 之后紧接着清理 `ccplat`、演练程序加 `-ap-vmid`）合并进来，重新交叉编译，回退到 `old-family`，`sh rehearse.sh harness`。这一遍另外从迁移前到最后，每 0.2 秒从三个命名空间各 ping 一次（`probe.sh watch-start`）。**过了**：

- `-ap-vmid 900 -dry-run`：12 个写和第 4 条一样，另多一行 `VM 900: net0 virtio=…,bridge=ccplat,firewall=1 -> virtio=…,bridge=plat,firewall=1`；退出码 0。
- 只做 SDN 这一段：应用 17 秒；程序打印 `ccplat is still in the kernel with fwpr900p0, veth9001i0 on it: expected …` 和 `== verified (SDN segment)`，退出码 0。这时 `apns` 还在 `ccplat` 上，照常通。
- `apns` 挪到 `plat`（02:45:18）之后带 `-ap-vmid 900` 跑（02:45:31 起）：`VM 900: wrote net0=virtio=…,bridge=plat,firewall=1 after 1.816s`，紧接着 agent 的日志 `sdn: one more apply to remove bridges left in the kernel bridges=[ccplat]`（02:45:35），`== NICs moved and ccplat swept in 17s`，`== verified`，退出码 0。
- 最后：内核里没有 `ccplat`（`ip -j link show ccplat` 报 `Device "ccplat" does not exist.`，退出码 1），10.221.1.0/24 只剩 `plat` 一条路由，`fwpr900p0`、`veth9001i0` 都在 `plat` 上；`apns` 到 10.221.1.1、经 SNAT 出去，`gwns` 到 10.200.1.1、经 SNAT 出去，`tna` 到 `tnb` 都通。
- 生成的配置：`#version` 1、2、3。迁移前和最后的逐字比：把 `ccplat` 换成 `plat`、`cc:` 换成 `claudam:`、段落按名字排好之后只差版本行；应用之后和清理之后只差版本行（清理那次什么都不改）。
- `vmbr0`：ifindex 3、203.0.113.121/26、默认路由经 203.0.113.126，`before`、`after`、`moved`、`final` 四个时刻都一样。`gwout`（ifindex 5）、三张租户网桥（6、7、8）一直没重建；`ccplat`（4）最后没了，`plat` 是 25。
- `interfaces.new`：四个时刻都不在。
- 连续 ping（79 秒，各 382 次）：`gwns` 到 10.200.1.1、`tna` 到 `tnb` 一次没丢，两次应用都不影响网关一侧和租户网。`apns` 到 10.221.1.1 丢了连续的 146 次，02:45:18.75 到 02:45:48.91（30.4 秒）。这一段从 `apns` 挪到 `plat` 算起，前面十几秒是实验室的做法多出来的（`apns` 先挪、程序后跑）；真机上接入点的系统跟着网卡一起换，断开从写 `net0` 起、到清理做完止，程序报的是 17 秒（软件模拟；清理那次应用 02:45:35 起，`apns` 02:45:49 恢复）。
- agent 读内核的法子：`ip -j link show` 每一项的 `master` 是它挂的网桥的名字，和 `/sys/class/net/<网桥>/brif` 一致（迁移前 `fwpr900p0 master=ccplat`、`veth9001i0 master=ccplat`，最后都是 `master=plat`；`tap900i0`、`fwln900i0` 的是 `fwbr900i0`；没挂在网桥上的、网桥自己没有这个键）；程序两种读法的对照没报不一致。
- nat 表：迁移前两个网段的 SNAT 各 3 份、分区规则 6 条；最后 10.200.1.0/24 5 份、10.221.1.0/24 4 份、分区规则 9 条，和第 4 条、04 第 15.4.7 节一样。

### 7. 应用之后、换网卡之前重启（`run-logs/08`）

`sh reboot.sh`，从 `old-family` 起，VM 900 设 `onboot 1`。**过了**：

- 程序只做 SDN 这一段：应用 17 秒，`ccplat` 留在内核里、挂着 `fwpr900p0`，退出码 0。
- 重启（02:52:22，回来 02:55:21）。开机时 `ccplat` 不再建：内核里的网桥是 `gwout`、`plat`、三张租户网桥、`vmbr0`，`ip -j link show ccplat` 退出码 1，10.221.1.0/24 只有 `plat` 一条路由；`interfaces.new` 不在。
- `pve-guests` 起 VM 900 失败，VM 停着，`net0` 仍是 `bridge=ccplat`：「全部启动」那个任务（`startall`）的日志是 `Starting VM 900`、`Starting VM 900 failed: bridge 'ccplat' does not exist`，最后一行却是 `TASK OK`；单独的 `qmstart` 任务的状态是 `bridge 'ccplat' does not exist`。
- 带 `-ap-vmid 900`：SDN 已迁过、跳过；`VM 900: wrote net0=virtio=…,bridge=plat,firewall=1 after 329ms`，`== NICs moved and ccplat swept in 0s`（内核里没有 `ccplat`，不用再应用），`== verified`，退出码 0。VM 停着，改动直接写进配置（`qm config 900 --current` 是 `bridge=plat`，`qm pending` 里没有待生效的）。
- 再起 VM 900：成功，`fwpr900p0` 挂在 `plat` 上；`apns` 接到 `plat` 上，到 10.221.1.1、经 SNAT 出去都通，`gwns`、`tna` 也通。`vmbr0` 的 ifindex、地址不变；重启后 `gwout`、`plat` 的 ifindex 是新的（4、5）。
- nat 表回到一份：两个网段的 SNAT 各 1 条、分区规则 2 条（开机只跑一次 `post-up`）。

接入点控制器在网卡换好之后起它（04 第 15.4.3 节），演练程序不起 VM，这里是脚本用 `qm start` 起的。

### 8. 拒绝清理的那条路（`run-logs/09`）

`sh rehearse.sh harness --swap`，从 `old-family` 起。**过了**：

- 只做 SDN 这一段，和第 6 条一样（应用 19 秒，退出码 0）。
- `apns` 还在 `ccplat` 上时带 `-ap-vmid 900`：`VM 900: wrote net0=virtio=…,bridge=plat,firewall=1 after 1.709s`，然后 `sweeping ccplat failed (BridgeNotRemoved): Blocked BridgeNotRemoved: bridge ccplat of a deleted VNet is still on the node with veth9001i0 on it; …`，退出码 1。没有应用：`after` 和 `moved` 两个时刻的 `interfaces.d/sdn` 都是 `#version:2`，`ccplat` 上只剩 `veth9001i0`，`fwpr900p0` 已在 `plat` 上。
- `apns` 挪走之后再跑同样的命令：`VM 900: no NIC on ccplat`，不再写网卡；`sdn: one more apply to remove bridges left in the kernel bridges=[ccplat]`，`== NICs moved and ccplat swept in 17s`，`== verified`，退出码 0。最后的状态、配置（和第 6 条最后的逐字相同）、`vmbr0`、各网桥的 ifindex、nat 表（5 份、4 份、9 条）、`ip -j` 的读法都和第 6 条一样；`interfaces.new` 一直不在。
- 连续 ping：`gwns`、`tna` 一次没丢（各 433 次）；`apns` 从 03:04:35.8 到 03:05:16.8 不通。开头那 2 秒多是因为 `ccplat` 的 MAC 变了：SDN 的网桥没设 MAC，用挂着的网卡里最小的那个；迁移前 `ccplat` 的 MAC 就是 `fwpr900p0` 的（`c2:b0:…`，比 `veth9001i0` 的 `ca:5c:…` 小），`fwpr900p0` 一走它就换了，`apns` 的 ARP 缓存里还是旧的。PVE 换网桥时 `fwpr900p0` 是重建的，MAC 也是新的，`plat` 随之用它的（`82:29:…`）。真机上 `ccplat` 上只有接入点的网卡，这一点不影响别人；但接入点自己的 ARP 缓存里是 `ccplat` 原来的 MAC，换过去之后要重新解析 10.221.1.1。热插时它的网卡断一次链，接入点的系统断链时清不清 ARP 缓存这里没核（`apns` 是命名空间，不断链）；不清的话要等缓存过期再解析（Linux 缺省几十秒），断开会比清理做完晚一些。第 6 条里 `apns` 挪到 `plat` 后等了 30 秒，清理做完时早已解析好，看不出这一段。
- 程序的输出有两处小毛病，不影响结果（没改代码）：网卡已经换过时打印 `ccplat is still in the kernel with  on it: expected while a VM's NIC is on it`（列表是空的）和 `VM 900: wrote  after 19ms`（什么都没写）。

## 要改的（给 agent 的迁移）

下面四条 12-18 已在 M11-07 的分支上改了（04 第 4.2 节「留在内核里的网桥」、第 15.4.3 节，07 第 2.31 节）：清理 `ccplat` 走第 1 条的做法，第 2 条改成看内核，第 3 条改了，第 4 条由接入点的控制器在网卡换好之后起它。改过的程序（`1b6d151`）在这里重跑过了，四条都过了（「结果」第 6 到 8 条）。

1. 接入点的网卡换到 `plat` 之后，要再有一次节点重载把 `ccplat` 删掉，否则接入点一直不通（第 3 节）。实测有效的做法：再应用一次 SDN、什么都不改（第 4.2 节的取锁、应用、等重载、核 `vmbr0`）。之后核对 `ccplat` 要看内核（`ip -j link show ccplat`），不能看 PVE 的网桥列表。
2. `sdntx` 第 9 步核「网桥已消失」用的是 PVE 的网桥列表，读的是配置；节点上的网桥因为还挂着 VM 的网卡没删掉时，它照样报通过。要么改成看内核，要么把「已消失」限定为「配置里没有」并另外核内核。
3. 04 第 15.4.7 节「`plat` 网段的 SNAT 只有一条」改成「份数和迁移前一样或多一份，规则相同」。
4. 没试的：应用之后、换网卡之前宿主机重启（开机时 `ccplat` 不再建，接入点的网卡接在不存在的网桥上，`pve-guests` 起它会失败）。

## 过程里撞上的

1. 第一次开机后 `pve-daily-update` 在跑 `apt-get update`，`post-install.sh` 拿不到 apt 的锁，等它跑完再跑（`run-logs/01`）。
2. `qm start` 缺省只等 QEMU 30 秒，软件模拟里第二台占位 VM 起超时，留下半套 `fwbr901i0`、`fwpr901p0`。`standins.sh` 改成 `--timeout 600`，回退快照重做。
3. 节点上 `pvesh` 很慢（每次 10 秒以上），`capture.sh` 里读 SDN 对象改成从这台电脑经 8006 读（`sdn.py dump`）。
4. ifupdown2 每跑一次（`ifreload`、`ifquery` 都算）在 `/var/log/ifupdown2/` 记一份调试日志，只留最近的一批；演练时这类调用很密，「cant remove bridge」那两行要在重载之后马上取，过一会儿就轮换掉了（`run-logs/04` 里写明了）。
5. macOS 的 `tar` 会带上扩展属性，Linux 的 `tar` 解包时报警告；`lab.sh push` 加了 `--no-xattrs --no-mac-metadata`。
