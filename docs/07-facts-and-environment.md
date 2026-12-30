# 07 事实与环境

日期：2026-12-09（北京时间）
本文收集设计所依据的事实：这台宿主机的实况、对照源码核对过的 PVE 行为、客户端库的情况、沙箱里实测的数据，以及编号、地址、容量的规则和算例。内容来自《多用户批量自动化分析 v0.6》里仍然有效的部分，加上审查期间新核对的。实现时凡是涉及「PVE 会怎么做」，先来这里查；这里没有的，当作未验证的假设。

核对的方法：PVE 的事实对照各组件仓库的源码，核对时 master 分支对应的就是 9.3.1。标了「沙箱实测」的是在软件模拟的虚拟机里跑出来的。

---

## 1. 宿主机实况

2026-12-08 重装后做的只读体检（V0）的结果。

仓库公开以后（2026-12-18），本文和全部文档里这台宿主机的公网地址、网关、节点名、8006 的证书指纹、服务商和机房，以及真机记录里代理和出口的地址，都换成了占位符：节点名 `pve01`，地址 `203.0.113.121/26`（网关 `203.0.113.126`），代理和出口 `1.2.3.x` 这类。真值只在本地（`TODO-owner.md`、控制面的库）。

| 项目 | 结果 | 说明 |
|---|---|---|
| 主机名与节点名 | 都是 `pve01`，解析到本机地址 | 两者一致 |
| 版本 | PVE 9.3.1，内核 7.0.14-32，qemu-server 9.2.24，pve-firewall 6.0.9 | 与核对源码时所用的版本一致 |
| CPU、内存 | 2 × E5-2630 v4，20 核 40 线程；62.77 GiB | 关超线程后是 20 线程 |
| 磁盘 | 两块 Intel D3-S4510 480 GB 企业级 SATA 固态盘，挂在硬件 RAID 卡后面，系统各看到一块 446.6 GiB 的盘；系统只在第一块上，第二块空白 | 见附录 A |
| 存储 | 只有 `local`，433.6 GiB | |
| 网络 | `vmbr0` 203.0.113.121/26；第二块网卡配成 DHCP 但没拿到地址 | |
| SDN、防火墙规则、VM | 全空；防火墙关闭 | |
| 对公网开着的端口 | 22（root 可用密码登录）、111、3128、8006 | 配置完成后只剩 22（只收密钥）、8006 和 9443 |
| 登录记录 | 网页以 root 登录过的两个地址都是你；另有 5 个陌生地址访问过 8006 | 8006 已经被扫描到 |
| 服务商留下的东西 | 没有 cloud-init，没有外来的 SSH 公钥 | |
| 带外管理 | 硬件上有 BMC，服务商没有开通，暂时也联系不上服务商 | 配错网络或防火墙时没有补救通道 |
| 超线程 | 开着；内核提示这颗 CPU 有 L1TF 问题 | 由 agent 关闭 |

补充：

| 项 | 值 |
|---|---|
| 位置 | 独立服务器，服务商和机房记在本地（不进仓库） |
| 软件版本 | Debian 13.8；`libpve-network-perl` 1.6.16（2026-12-15 由 1.6.15 升上来，第 2.20 节）；软件源只有服务商的 Debian 镜像和 PVE 的免订阅源 |
| 内存与交换 | 62.77 GiB；4 GiB 交换 |
| RAID 卡 | 型号 SMC3108；两块盘各自呈现为一块虚拟盘（`megaraid,0` 和 `megaraid,1`）；系统报告的「是否旋转盘」不可信 |
| 网络 | `vmbr0` 桥接 `enp3s0f0`，网关 203.0.113.126；第二块网卡 `enp3s0f1` 配成 DHCP、MTU 9000、没拿到地址，保留不动 |
| 账号 | 只有 root@pam；没有令牌；没有二次验证 |
| root 的授权密钥文件 | 是指向 `/etc/pve/priv/authorized_keys` 的链接 |
| 8006 的证书指纹（SHA-256） | `3A:91:5C:E2:07:B4:18:D6:6F:20:C9:85:4E:73:A1:0B:D2:58:E6:39:14:7C:AF:02:9B:C5:61:3E:D8:47:A0:9F` |
| 上联 | 带宽 1G，月流量上限 100T |
| 管理来源 | 你的公网 IP 不固定，所以对外的管理端口不能按来源地址限制 |
| 80 端口 | 经平台放行（2026-12-22）：`HostConfig` 第 6 代的附加规则，`vmbr0` 进来、tcp 80、不限来源。80 上没有程序在听。之前是在 PVE 网页里手加的，防火墙状态因此是 `Drifted`、宿主机是 `Converging`、新组放不进来；补进声明、走一次防火墙事务后回到 `Confirmed`、`Ready`。手加的那条备注和平台的写法一样，事务没有重建它，只把它挪到了最后（PVE 网页写上的 `-log nolog` 留着，不进摘要） |

---

## 2. 已核对的事实

### 2.1 PVE 9.3.1

| 领域 | 事实 | 出处 |
|---|---|---|
| SDN | VNet 名 2 到 8 个字符，字母开头，字母数字，允许大写 | pve-network |
| SDN | `PUT /cluster/sdn`（应用）返回的任务结束，不代表各节点已经重载完成。它对每个节点执行 `pvesh set /nodes/<节点>/network`，各自是一个 `srvreload networking` 任务 | pve-network `API2/Network/SDN.pm` |
| SDN | `PUT /cluster/sdn` 在返回任务号之前就同步完成了两件事：把未应用的配置提交为运行中的配置，带了令牌且 `release-lock` 为真（缺省）时删掉锁文件。任务（类型 `reloadnetworkall`）里只做各节点的重载。`POST /cluster/sdn/rollback` 全程同步，不起任务 | 同上 |
| SDN | 节点网络重载的第一步：如果 `/etc/network/interfaces.new` 存在，把它改名为 `/etc/network/interfaces`；然后生成 SDN 的配置，执行 `ifreload -a` | pve-manager `API2/Network.pm` |
| SDN | `POST /cluster/sdn/lock` 返回锁令牌；已有未应用的改动而没带 `allow-pending` 时失败。`DELETE /cluster/sdn/lock` 带令牌或 `force`。`POST /cluster/sdn/rollback` 把未应用的改动恢复成运行中的配置。应用和回滚都可以带令牌并默认顺手释放锁 | 同上 |
| SDN | 有 `GET /cluster/sdn/dry-run?node=` 预看差异 | 同上 |
| SDN | 锁令牌是一个 UUIDv7 字符串，取锁时明文写进 `/etc/pve/sdn/.lock`，释放锁就是删掉这个文件；带锁的写操作比对这个文件的内容。没有读锁状态的接口，只能在节点上读这个文件 | pve-network `SDN.pm`（`create_global_lock`、`delete_global_lock`、`lock_sdn_config`） |
| SDN | 删 VNet 不检查是否还有网卡接着；未应用的 VNet 上 VM 起不来 | pve-network |
| SDN | 简单区域的子网开 SNAT 时，只对从默认路由网卡（这里是 `vmbr0`）出去的流量做地址转换；两张 VNet 之间的流量不转换。带网关的子网会在网桥上打开转发 | pve-network `Zones/SimplePlugin.pm` |
| SDN | 隔离端口只能整张 VNet 开；标记在网卡接入时逐端口设置，没有按网卡豁免。网卡开了防火墙时，标记打在防火墙网桥接到 VNet 的那一端，两者可以并用 | pve-network、pve-common `Network.pm` |
| SDN | VNet 的 `alias` 字段允许字母数字和 `:;=` 等符号，最长 256 | pve-network |
| 防火墙 | 数据中心、VM、网卡三处都开才对 VM 生效 | pve-firewall |
| 防火墙 | 没有定义 `local_network` 别名时，PVE 取节点地址所在的路由网段（这里是 /26）作为本地网络，放进管理地址集合；管理地址集合里的来源被自动放行 8006、22、控制台和迁移端口 | pve-firewall `Firewall.pm` |
| 防火墙 | 宿主机入站链里，已建立和相关的连接直接放行 | 同上 |
| 防火墙 | `ipfilter-net*` 地址集合要自己写；默认后端是 iptables；改 VM 的规则需要 `VM.Config.Network` | 同上 |
| 防火墙 | pve-firewall 守护进程每 10 秒重读一次配置并应用，没有单独的「重读」命令；`restart` 和 HUP 信号都是重启守护进程；`stop` 会删掉 PVE 生成的全部规则链，宿主机随之不受保护；`status` 只报告状态和是否有未应用的改动，不应用。`status` 的做法：守护进程在跑时，把当前的配置文件编译一遍，和内核里现有的 iptables、ip6tables（filter 表和 raw 表）、ipset、ebtables 逐一比较，有一处不同就算有未应用的改动；输出一行 `Status: <enabled 或 disabled>/<running 或 stopped>`，有未应用的改动时在后面加 ` (pending changes)`，例如 `Status: enabled/running (pending changes)`。所以写完配置文件到下一次守护进程应用之前（最长约 10 秒），`status` 报告有未应用的改动；应用之后不再报告 | pve-firewall `Service/pve_firewall.pm`（`status` 一段和命令行的输出；2026-12-18 对照 `2afc316`） |
| VM | 克隆接口的参数：`newid`、`name`、`description`、`pool`、`snapname`、`storage`、`format`、`full`、`target`、`bwlimit` | qemu-server `API2/Qemu.pm` |
| VM | 删除接口的参数：`purge`、`destroy-unreferenced-disks`、`skiplock` | 同上 |
| VM | 配置项 `allow-ksm`，默认 1；设为 0 时 QEMU 关闭内存合并 | qemu-server |
| VM | `hookscript` 只有真正的 root@pam 能设；克隆会带上 | qemu-server |
| VM | VM 名允许大写；标签默认会被转成小写并去重（所以标签里不放编号） | qemu-server |
| VM | VMID 的范围 100 到 999999999；`GET /cluster/nextid?vmid=` 可以检查某个号是否可用；资源池没有配额；`startup` 配置项需要根上的 `Sys.Modify` | pve-manager、qemu-server |
| VM | 网卡的 `rate` 单位是 MB/s，运行中修改立即生效（本期不用）。磁盘限流的键：`iops_rd`、`iops_wr`、`mbps_rd`、`mbps_wr`，各自的 `_max`，以及 `iops_*_max_length`、`bps_*_max_length` | qemu-server |
| cloud-init | 用户是 root 时写 `disable_root: False`；密码以哈希下发；不写「允许密码登录 SSH」；`ciupgrade` 默认 1；Linux 默认用 NoCloud | qemu-server `Cloudinit.pm` |
| cloud-init | 设置 `cipassword` 时，值已经是 `$1$`、`$5$`、`$6$`、`$2a$`、`$2y$` 形式的哈希就原样保存，否则 PVE 自己做哈希 | qemu-server `API2/Qemu.pm` |
| Alpine 的 chronyd 与 PHC | Alpine 3.24 的 `/etc/init.d/chronyd` 把 `-F 1`（chrony 一级系统调用过滤）写死在 `command_args` 里，`/etc/conf.d/chronyd` 关不掉它。chrony 4.8 在这一级、内核 6.18.35-0-virt 上读 `refclock PHC /dev/ptp0` 时被内核以 seccomp 杀掉：`audit: type=1326 … comm="chronyd" sig=31 arch=c000003e syscall=16`（x86-64 的 16 是 `ioctl`），`chronyd -Q -F 1` 退出码 159（128+31），日志只到「Loaded seccomp filter (level 1)」。同样的命令用 `-F 0` 正常测出偏差（「System clock wrong by 0.671098 seconds」）。按启动脚本拼出的顺序 `-F 1 -F 2` 运行，日志是「Loaded seccomp filter (level 2)」、退出码 0、测出偏差：chrony 按最后一个 `-F` 生效，二级过滤放行读 PHC。已核（R6 真机，网关 12001） | Alpine aports、chrony 文档 `-F` |
| Guest Agent 的 `input-data` 的字符 | pveproxy 把每个参数值按 UTF-8 解成字符（`PVE::APIServer::AnyEvent` 的 `decode_urlencoded` 里 `Encode::decode('utf8', …)`；JSON 请求体同样解码），`qemu_exec` 随后直接 `encode_base64`，不再编码回 UTF-8。所以 U+0080 到 U+00FF 的字符到 guest 里各成了一个字节（`§` 成了 0xA7，不是合法的 UTF-8），更大的字符让 `encode_base64` 出错、请求失败；ASCII 原样到达。只能放 ASCII。已核（源码；R6 的现象与之吻合：探测脚本的 Python 部分加了带 `§` 的注释后，python3 不编译，输出为空，见第 2.11 节） | pve-http-server、qemu-server |
| Guest Agent | `agent/exec`：命令是数组；`input-data` 最多 64 KiB。`exec-status` 取结果。`file-write` 最多 60 KiB。`exec` 需要 `VM.GuestAgent.Unrestricted`，`ping` 需要 `VM.GuestAgent.Audit` | qemu-server |
| Guest Agent 起的进程的 umask | Alpine 3.24 的 qemu-guest-agent 11.0.5（OpenRC 起）经 `guest-exec` 起的进程 umask 是 0077，按缺省权限建的目录成了 0700。已核（M8-04 的模板实验，第 6.5 节末尾）。Ubuntu 工作 VM 上没核（交付后不再对它调 Guest Agent） | 实验 |
| 存储 | 上传和「从网址下载」只收 `iso`、`vztmpl`、`import` 三类内容；导入类的文件名必须以 `.qcow2`、`.raw`、`.vmdk`、`.ova` 等结尾 | pve-storage |
| 存储 | 「从网址下载」的权限：存储上的 `Datastore.AllocateTemplate`，加上根上的 `Sys.Audit` 与 `Sys.Modify`（或节点上的 `Sys.AccessNetwork`） | pve-storage `API2/Storage/Status.pm` |
| cloud-init | PVE 生成的 user-data 把 `ciuser` 写成字符串形式的 `user: <名字>`。Ubuntu 24.04（`release-20261017`）的 cloud-init 认为这是 22.2 起弃用的写法，`recoverable_errors` 里 `init` 和 `modules-final` 各记一条 `DEPRECATED`，`cloud-init status` 因此退出码 2、`extended_status` 为 `degraded done`；`errors` 都为空，配置照常执行。已核（R6 实测，第 2.11 节） | cloud-init `status --long --format json` |
| Ubuntu 24.04 的 sshd | 由 `ssh.socket` 按需拉起，平时没有 `/run/sshd`。此时 `sshd -T` 报「Missing privilege separation directory: /run/sshd」、退出码 255；`sshd -G` 照常打印生效值、退出码 0，也不建这个目录。已核（R6 真机上见到前一半；本机 Docker 的 `ubuntu:24.04`、openssh-server `1:9.6p1-3ubuntu13.20` 上两者都核过） | OpenSSH |
| sing-box 的 `reject` | 不是 tun 的入站（我们的 redirect）和已建立的连接，`reject` 就是关闭连接；`method`、「30 秒 50 次后改为丢弃」只对 tun 有效。路由里嗅探在前，所以关闭发生在嗅探超时之后。网关因此总会先替工作 VM 完成 TCP 握手，再关掉去私网的连接 | sing-box 文档 `route/rule_action`；R6 实测 |
| 存储 | 建 VM 时磁盘可以写成 `<存储>:0,import-from=<存储>:import/<文件>`，从导入类的卷导入 | qemu-server |
| 存储 | 上传（`POST …/storage/{存储}/upload`）的表单由 pveproxy 自己解析：文件段之前只认 `content`、`checksum-algorithm`、`checksum` 三个字段，按这个顺序，各自可省；接着必须是字段名为 `filename`、带 `filename="…"` 的文件段，存下来的文件名就取这里。多出别的字段（例如再发一个普通字段 `filename`）时，它匹配文件段的正则会跨到下一段，报 `wrong field name '…'`，出错信息里带回车符；`response()` 把只剩一行后仍含回车符的出错信息一律改成不带说明、回应体为空的 400（访问日志里大小记 `-`）。已核，R5 撞上（第 2.10 节） | pve-http-server `APIServer/AnyEvent.pm`（`file_upload_multipart`、`response`） |
| 存储 | `download-url` 带 `checksum` 和 `checksum-algorithm` 时，下载完算校验值，不符则任务以 `checksum mismatch: got '…' != expect '…'` 结束（目标文件已存在且不符时多一个 `, aborting`） | pve-common `Tools.pm`（`download_file_from_url`） |
| 存储 | 删卷（`DELETE …/storage/{存储}/content/{卷}`）的任务类型是 `imgdel`，任务 id 是 `<vmid>@<存储>`（卷有属主 VM 时）或存储名，不是卷名；带 `delay` 时在延时内做完就返回空 | pve-storage `API2/Storage/Content.pm` |
| 存储 | `POST /nodes/{节点}/disks/directory`：参数 `device`、`name`、`filesystem`（ext4 或 xfs）、`add_storage`；在未使用的盘上分区、格式化、挂到 `/mnt/pve/<名称>`。需要根上的 `Sys.Modify`；登记为存储还要 `/storage` 上的 `Datastore.Allocate`。另有 LVM-thin 的同类接口 | pve-storage `API2/Disks/Directory.pm` |
| 存储 | 改存储配置需要 `/storage` 上的 `Datastore.Allocate` | pve-storage `API2/Storage/Config.pm` |
| 节点 | `POST /nodes/{节点}/status`（`reboot`、`shutdown`）需要 `Sys.PowerMgmt`；节点状态里有 CPU 信息 | pve-manager `API2/Nodes.pm` |
| 节点 | `pve-guests.service` 负责开机时启动 VM，自己的单元可以排在它前面 | pve-manager |
| 接口服务 | pveproxy 的长连接空闲 5 秒关闭，一条连接最多 100 个请求 | pve-http-server、pve-manager |
| 命令行 | `pvesh`、`pveum` 在本机运行时身份是 root@pam，且要求以 root 运行；不需要网页会话和二次验证 | pve-common `RESTEnvironment.pm` |
| 权限 | `GET /access/roles` 返回数组，每项 `roleid`、`privs`（逗号连接、按字母排序的字符串）、`special`。`POST /access/roles` 参数 `roleid`、`privs`，已存在时报错；`PUT /access/roles/{roleid}` 不带 `append` 时用给出的 `privs` 整体替换；`PVE` 开头的角色名不能用 | pve-access-control `API2/Role.pm` |
| 权限 | `GET /access/acl` 返回数组，每项 `path`、`type`（`user`、`group`、`token`）、`ugid`、`roleid`、`propagate`；`PUT /access/acl` 参数 `path`、`roles`（必填）、`users`、`tokens`、`propagate`（默认 1）、`delete` | pve-access-control `API2/ACL.pm` |
| 权限 | `POST /access/users/{userid}/token/{tokenid}`：参数 `privsep`（默认 1）、`expire`、`comment`；返回 `{full-tokenid, info, value}`，`value` 是令牌密钥，只在这一次返回。`GET /access/users/{userid}/token` 返回数组，每项有 `tokenid`。`DELETE` 同路径删除令牌 | pve-access-control `API2/User.pm` |
| 权限 | `GET /access/permissions` 不带 `userid` 时返回调用者（令牌）自己的有效权限：`{路径: {权限名: 是否向下传播}}` | pve-access-control `API2/AccessControl.pm` |
| 权限 | 内置角色 `PVEAuditor` 由各类的 audit 权限拼成：`VM.Audit`、`VM.GuestAgent.Audit`、`Sys.Audit`、`Datastore.Audit`、`SDN.Audit`、`Pool.Audit`、`Mapping.Audit`。其中 `VM.GuestAgent.Audit` 能经 Guest Agent 读 VM 里的信息 | pve-access-control `AccessControl.pm`（`create_roles`） |
| 权限 | 读单个存储的配置 `GET /storage/{storage}` 要那个存储上的 `Datastore.Allocate`（能改、删存储配置的权限），只读的角色读不了；列存储 `GET /storage` 只列出有 `Datastore.Audit` 或 `Datastore.AllocateSpace` 的 | pve-storage `API2/Storage/Config.pm` |
| VM | 网卡值里没有 MAC（如 `net0=virtio,bridge=gwout`）时，解析时按数据中心配置的 `mac_prefix` 随机生成一个（默认前缀 `BC:24:11`）；写回配置的是带 MAC 的完整值 | qemu-server `PVE/QemuServer/Network.pm` `parse_net` |

### 2.2 沙箱实测

网关系统的功能与内存数据见第 4 节，网页 SSH 中转的验证见第 6 节。另有一项和实现直接相关：用 Go 写的 agent 骨架（双向证书、纯 Go 的 SQLite、go-proxmox）静态编译成 linux/amd64 后 12.2 MB，空闲时占内存约 10 MB，处理几百个请求后约 19 MB。骨架在 `reference/agent-skeleton/`。

### 2.3 go-proxmox v0.12.0

许可证 Apache-2.0，要求 Go 1.25 以上。

| 能直接用的 | 说明 |
|---|---|
| 认证与连接 | `WithAPIToken`；`WithHTTPClient`（用来做证书指纹校验） |
| 通用请求 | `client.Get`、`Post`、`Put`、`Delete`、`Req`，请求体是 JSON |
| 任务 | `Task.Wait`；`NewTask(upid, client)` 可以从保存的任务号恢复 |
| VM | `Clone`、`ConfigSync`、`ResizeDisk`、`ConvertToTemplate`、`Delete`、`NewVirtualMachine`（`import-from` 写在磁盘的值里） |
| Guest Agent | `AgentExec`（带标准输入）、`AgentExecStatus`、`WaitForAgentExecExit`、`AgentFileWrite`、`WaitForAgent` |
| 其他 | 防火墙规则与地址集合、`NewPool`、`DownloadURLWithHash`、`CheckID`、SDN 的 `SDNLock`、`ReleaseLock`、`Rollback` |

| 要绕开库、直接发请求的 | 原因 |
|---|---|
| 带 `lock-token` 的 VNet、子网增删和 `PUT /cluster/sdn` | 库的对应方法不带这个参数 |
| 读 VM 的防火墙选项 | `VirtualMachine.FirewallOptionGet` 有空指针的问题 |
| 带参数的停止与关机 | 库的方法不带参数 |
| 需要显式发 0 的字段（`balloon=0`、`onboot=0`、`allow-ksm=0`、`ciupgrade=0`） | 库的结构体把 0 当作没填而省略 |
| 克隆时带 `description` 和 `pool` | 核对库的克隆选项是否有这两个字段；没有就直接发请求 |
| 生成配置光盘 | 库的 `CloudInit` 会给 VM 打一个它自己的标签，删除时还会顺手删 ISO。我们自己生成光盘、自己上传 |
| 上传时指定文件名 | 库的 `UploadWithName`、`UploadWithHash` 把文件名另作一个表单字段 `filename` 发出，真机的 pveproxy 拒收（第 2.1 节「存储」）。直接调 `UploadReader`，表单字段只放 `content`，文件名作为它的参数 |

注意：不要开 `WithRetry`，它会重试 POST；`Client.Node` 和 `Client.Cluster` 会吞掉 401 和 403，要自己检查。

### 2.4 还没验证的假设

汇总在《04-dataplane.md》第 13 节，共 27 项，每项标了在哪个阶段验证。平台接入点在沙箱里要先核的事在第 6.5 节。

### 2.5 R1 真机核对（2026-12-09）

接入 `pve01` 时预检读到的结果（agent 版本 `17c24ad`）。录下的接口响应在负责人电脑的 `deploy/recordings/pve01/20261209T054929Z/`。

| 04 第 13 节 | 结论 |
|---|---|
| 1 权限 | 角色按第 3.2 节建成，`Sys.AccessNetwork` 写进去了；用令牌读 `GET /access/permissions`，第 3.2 节的权限一项不缺。每项写操作是否够用，要到 R2、R3 真正写的时候才算核完 |
| 3 sshd 片段 | 主配置第一条有效指令就是 `Include /etc/ssh/sshd_config.d/*.conf`；没有排在 `00-` 前面的片段。`00-` 片段写进去后是否生效，R3 关密码登录时看 `sshd -T` |
| 4 超线程开关 | `/sys/devices/system/cpu/smt/control` 当前是 `on`，能以写方式打开（没有写入） |
| 5 磁盘 | 两块虚拟盘在 `by-id` 下都有名字：`scsi-3600304801cb77700328ce71b09aab4b5`（`sda`，系统盘）、`scsi-3600304801cb77700328ce71c09b3a58e`（`sdb`，空白），另各有一个 `wwn-0x…` 的同值名字；跨重启是否稳定，R10 重启后再看。**直接 `smartctl -j -a /dev/sdX` 只读到 RAID 卡虚拟盘（型号 `AVAGO SMC3108`），没有 `smart_status`，退出码 4**。经 `-d megaraid,0`、`-d megaraid,1` 读到两块 `INTEL SSDSC2KB480G8`（序列号 `BTYF0025032G480BGN`、`PHYF928304E5480BGN`），退出码 0，`smart_status.passed` 为真，属性表里 `Media_Wearout_Indicator` 归一值 100（新盘）；设备统计里没有「Percentage Used Endurance Indicator」。`megaraid,2` 退出码 2（打不开）。经 `sdb` 读 `megaraid,1` 和经 `sda` 读到的是同一块盘：经任一块虚拟盘都能读到全部物理盘 |
| — systemd 单元 | `cc-fw-guard.service`、`cc-agent.service` 都已启用；守卫 `After=pve-cluster.service`，`Before=cc-agent.service pve-firewall.service` |
| 25 root 二次验证 | 没配二次验证时 `/etc/pve/priv/tfa.cfg` 不存在。配了之后的文件格式：2026-12-14 已核，见第 2.18 节 |

其余读到的值：软件包 `pve-manager` 9.3.1、`proxmox-ve` 9.3.0、内核 7.0.14-32、`qemu-server` 9.2.24、`pve-qemu-kvm` 11.1.3-4、`pve-firewall` 6.0.9、`libpve-network-perl` 1.6.15、`ifupdown2` 3.3.0-1+pmx14；防火墙后端是 iptables，`pve-firewall` 在跑，数据中心防火墙选项为空；公网上在听 tcp 22、111、3128、8006 和 udp 68、111；宿主机能连到 Alpine 下载站、Ubuntu 云镜像站、GitHub。

### 2.6 R2 真机核对（2026-12-09）

控制面经 `probe-trial` 在 `pve01` 上跑了一次试写（agent 版本 `f949cf1`）：建区域 `cctrial`、VNet `ccTrialA`，在其上建 VM 19099，再全部删掉；SDN 应用了两次，没有残留，`vmbr0` 的地址和默认路由前后不变，agent 一直在线。令牌的权限够这次用到的写操作：SDN 取锁、建删区域和 VNet、应用、回滚检查，建 VM、改 VM 防火墙选项、销毁 VM（04 第 13 节第 1 项的一部分；HostConfig 各段的写操作在 R3 核）。录下的接口响应在负责人电脑的 `deploy/recordings/pve01/20261209T062326Z-trial/`（同一路径只留最后一次的响应，所以 `dry-run` 只录到删除时的那次）。

| 04 第 13 节 | 结论 |
|---|---|
| 2 令牌能设的字段 | 令牌建 VM 时 `allow-ksm=0` 被接受。`import-from` 要有镜像卷，仍待核，第一次建模板（R5）时看 |
| 8 防火墙文件 | 打开 VM 防火墙后 `/etc/pve/firewall/19099.fw` 存在；带 `purge` 销毁后不在了：PVE 自己删。04 第 4.6 节删除流程第 6 步保留为核对 |
| 9 SDN 预看与任务 | `GET /cluster/sdn/dry-run?node=` 返回 `{data: {"interfaces-diff": …, "frr-diff": …}}`，两项都是统一差异格式的字符串：前者是 `/etc/network/interfaces.d/sdn` 的差异（里面是 `auto <VNet>`、`iface <VNet>` 一段），后者是 `/etc/frr/frr.conf` 的差异。应用后的任务：`reloadnetworkall` 记在令牌名下（`user` 为 `cc-agent@pve`），它起的 `srvreload`（`id` 为 `networking`）记在 `root@pam` 名下；用 `typefilter` 加 `since` 都能找到，两次都是 `OK` |
| 10 大写 VNet 名 | `ccTrialA` 建成、应用后网桥出现，删除后消失；VM 的网卡能接在它上面（`firewall=1`）。VM 没有启动，防火墙那一环（启动时生成的防火墙网桥、VNet 级防火墙）没有走到，留到开通第一组（R6） |

新发现：`frr-diff` 说明 SDN 的预看会把默认的 `/etc/frr/frr.conf`（frr 包自带的注释版）换成生成的最小配置（`frr defaults datacenter`、`hostname pve01`、`log syslog informational`）。负责人在 R2 之后读到（只读命令）：`/etc/frr/frr.conf` 的修改时间仍是 2023-06-06，内容仍是自带的注释版，frr 服务 `disabled`、`inactive`。所以两次应用都没有改写它，`frr-diff` 只是预看；我们只用简单区域，不依赖 frr。`agent` 对差异的检查只看其中不出现别人的 VNet 名和 `vmbr0`，`frr-diff` 不触发它。

### 2.7 R3 真机核对（2026-12-09）

第 1 版 `HostConfig`（SSH 暂不关密码登录，不含数据盘）在 07:56 下发。下发前负责人放好了 `/etc/network/interfaces.new`（原样复制）：SDN 被挡住，原因 `PendingNetworkChanges`，有 `HOST_PENDING_NETWORK_CHANGES` 事件；内核、服务、`local`、资源池各段收敛。06 M3「SDN 保护」的前一半在真机上通过。

**事故：SDN 反复应用。** 删掉 `interfaces.new` 后，SDN 的事务应用成功（区域 `cczone`、VNet `ccplat` 和 `gwout` 都在，本机 `ip` 显示 `ccplat` 10.221.1.1/24、`gwout` 10.200.1.1/24，`vmbr0` 不变），但 `SDNReady` 的核对一直不满足，agent 大约每 2 秒重新应用一次（每次一个 `reloadnetworkall` 和一个 `srvreload networking` 任务），从约 07:58 到 08:33 控制面下发暂停为止。宿主机一直在线，`vmbr0` 的地址和默认路由没有变。两个原因：

- 核对网桥时读的是 `GET /nodes/{节点}/network?type=any_bridge` 里的 `cidr`，要求以网关地址开头；真机上这个判断一直不成立。R2 的试写 VNet 没有子网，没走到这一步。
- 步骤框架把「执行成功、观察不满足」当作进行中立即重来，不退避、不计预算（01 第 7 节已改）。

处理：控制面下发暂停（`pause`，24 小时）止住；改为用本机 `ip -j addr show dev <网桥>` 核对网关地址；框架把「执行成功、观察不满足」计为一次失败。agent d2795e6 在 09:09 升级、恢复下发：`SDNReady` 由核对直接满足，没有再应用。负责人读回（只读命令）本节点的 `srvreload` 任务，最后一个开始于 08:33:20（暂停生效的时刻），恢复之后没有新的。

**已核（负责人读回，`pvesh get /nodes/pve01/network --type any_bridge`）：** 应用过的 VNet 在这个列表里的样子是 `{"iface":"gwout","type":"vnet","active":"1","comments":null,"ipam":0,"vlanaware":0}`：`type` 是 `vnet` 不是 `bridge`，`active` 是字符串，**没有** `address`、`cidr`、`netmask` 这些字段，即使子网带网关、本机网桥上有地址。所以这个列表只能用来看 VNet 网桥在不在，网关地址只能看本机。`vmbr0` 一项照常带 `address`、`netmask`（`"26"`）、`cidr`、`gateway`（203.0.113.126）、`bridge_ports`（`enp3s0f0`）等，`active` 是数字。同时读回的 `GET /cluster/sdn/vnets/gwout/subnets?pending=1`：子网 `cczone-10.200.1.0-24`，`gateway` 10.200.1.1，`snat` 1，`mask` `"24"`，没有 `state`（无未应用改动）。`test/fakepve` 已按此校准。

**第 2 版（加数据盘 `data2`）。** 负责人同意后在 09:2x 下发第 2 版：`storage.dataDisks` 加 `data2`（`wwn-0x600304801cb77700328ce71c09b3a58e`，ext4，内容 `images`），`capacity.diskReserveGiB.data2` 为 5。`observedGeneration` 到 2，`DataDiskReady` 为真，其余各段不变（SSH 仍是 `PasswordAuthAllowed`，防火墙仍是 `NotApplied`，留给 R4）。

- 04 第 13 节第 6 项：容量视图里 `data2` 的上限是 433 GiB，加上预留 5 GiB，格式化后的总容量取整为 438 GiB（`local` 同一型号的盘是 465597493248 字节）。精确字节数见下。
- 同一份补丁再下发一次：控制面返回的 `generation` 仍是 2，agent 上没有新事件，`specDigest` 不变。「重复声明不产生改动」通过。
- 发现：`GET /v1/facts` 的 `storage` 只列了写死的几个名字，漏了数据盘。已改为列 `local`、`local-lvm` 和声明的数据盘（03 第 2.1 节），尚未部署到真机。

**超线程（04 第 13 节第 4 项，已核）。** 写 `off` 可用：`KernelConfigured` 为真，事实里 `smt` 为 `false`。但事实里 `threads` 仍是 40，容量视图的 CPU 上限因此是 60（40 × 1.5），不是应有的 30。负责人读回（只读命令）：`smt/control` 为 `off`，`smt/active` 为 0，`/sys/devices/system/cpu/online` 为 `0-19`，`nproc` 和 `/proc/cpuinfo` 都是 20；新起的 `pvesh get /nodes/pve01/status` 里 `cpuinfo.cpus` 是 20、`cores` 20、`sockets` 2。而 `pveproxy`、`pvedaemon`、`pvestatd` 都是 2026-12-08 05:32 起的，早于关超线程。对照 pve-common `PVE/ProcFSTools.pm`：`read_cpuinfo` 把 `/proc/cpuinfo` 的结果存在模块变量里，同一个进程只读一次。所以经 API 读到的 `cpuinfo.cpus` 是这些服务启动那一刻的在线线程数，关掉超线程后不会变，要等服务重启。agent 改为读本机 `/sys/devices/system/cpu/online` 数在线线程（04 第 4.5 节 `Admitted` 一行），不为此重启 PVE 的服务。另：`cpuinfo.cores` 是各插槽核数之和（20），不是每插槽核数。

**数据盘容量（04 第 13 节第 6 项，已核）。** 负责人读回 `GET /nodes/pve01/storage/data2/status`：`total` 470883037184 字节（约 438.5 GiB），`avail` 446886162432，`used` 2154496，`type` `dir`，`content` `images`。


### 2.8 systemd 容器里的核对（2026-12-09）

环境：Docker 里以 systemd 为一号进程的 Debian 13 容器（`test/systemd`，10 第 6 节），systemd 257（257.13-1~deb13u1，和 PVE 9 同一个 Debian 版本）。装的是接入时装到宿主机上的同一批单元和脚本；`pve-cluster`、`pve-firewall`、agent 程序是占位的。占位的 `pve-cluster` 启动时把一个目录绑定挂载到 `/etc/pve` 上，模拟 pmxcfs：在它之前写进 `/etc/pve` 的东西，挂载后看不到。「重启」是重启容器（硬重启用先杀掉一号进程），没有内核启动。

| 事 | 结论 |
|---|---|
| 等确认时断电重启（06 M3「中途重启」） | 开机守卫在 `pve-cluster` 起来之后、`pve-firewall` 和 `cc-agent` 启动之前执行回退；两者启动时看到的是事务之前的文件，`pending` 已删，`result` 为 `Reverted boot`。下一次开机没有未决事务时，守卫因条件不满足跳过，文件不动 |
| 已写 `Confirmed`、还没删 `pending` 时重启 | 守卫只删链接，确认过的规则保留，`result` 不变 |
| 不确认（定时器到点） | `systemd-run` 建的临时定时器到点执行 `fw-rollback.sh … timer`，文件恢复，`pending` 删除 |
| 06 第 9 节的注入命令（超线程除外，容器里没有） | 允许 SSH 密码、启动 rpcbind、留一份 `interfaces.new`、建暂停文件、杀掉 agent：按表里原文执行和还原，结果都符合预期 |
| `OnFailure=` 什么时候触发 | **每次崩溃都触发**，不是只在「300 秒内启动满 5 次」之后：`Restart=always` 的服务被杀后，在它被自动重启之前，`OnFailure=` 指向的单元就会启动一次。传给它的 `MONITOR_SERVICE_RESULT` 都是 `signal`，分不出两种情况；能分的是那一刻 `cc-agent` 的状态：前四次是 `activating`/`auto-restart`，第五次之后是 `failed`。所以 04 第 2 节原来的说法不对，见那里的更正 |
| 布局迁移（04 第 15.5 节；2026-12-18 加，`test/systemd/layout_test.go`） | 另一个镜像：按改名之前的布局装好旧的三个单元和两个脚本（`testdata/legacy-layout`），一个会报就绪、喂看门狗的假 agent，假的 `pvesh`。控制面的迁移经 SSH 跑，远端的 `/bin/sh` 是 dash。旧单元 `disable`、文件挪走、`daemon-reload` 之后 `LoadState` 是 `not-found`；新单元是 `Type=notify`，假 agent 在 `READY=1` 之前退出时 `systemctl start` 失败，第 7 步当场失败。两种失败（起不来、起来了 9443 不答）都退回成功：旧单元重新启用、在跑，新单元 `not-found`，旧的版本回滚单元没被触发。迁完、退回后各重启一次容器：起来的分别是新单元、旧单元，另一套一个都不在。迁完再跑一次不重启新 agent（`InvocationID` 不变） |


### 2.9 R4 真机核对（2026-12-09）

**第一次启用没有成功，agent 自己回退了。** 11:06 调 `firewall-apply`：agent 挂好回退定时器、写完别名、规则和选项后读回，摘要和目标不一致，按 04 第 9.3 节在一秒内自己执行了回退（原因 `agent`，严重事件 `HOST_FIREWALL_REVERTED`）；控制面按 03 第 3.3 节自动再试一次，结果相同，记 `CP_FIREWALL_GAVE_UP`。防火墙回到关闭，宿主机一直可达。把可能的差异逐个代入摘要计算，正好对上读回摘要的是两处，都已对照 PVE 源码核实：

| 事 | 结论 | 出处 |
|---|---|---|
| 新建规则放在哪 | `POST …/firewall/rules` **总是插到第 0 位**：`create_rule` 用 `unshift`，参数里的 `pos` 被接受但不起作用。要放到别处，建好后用 `PUT …/rules/0` 带 `moveto` 移动。往下移时规则落在 `moveto − 1`（先删掉原位置再在原来第 `moveto` 条之前插入）；`moveto` 不小于规则条数时放到最后 | pve-firewall `API2/Firewall/Rules.pm`（`create_rule`、`update_rule`） |
| 别名读回的地址 | 按接口写进去的原样存进文件，但读配置时经 `parse_ip_or_cidr` **去掉满长度的前缀**：`203.0.113.121/32` 读回是 `203.0.113.121`（IPv6 去掉 `/128`），其他前缀保留 | pve-firewall `Firewall.pm`（`parse_alias`、`parse_ip_or_cidr`） |
| ipset 成员、规则的源和目标 | ipset 里的字面地址读配置时同样经 `parse_ip_or_cidr`，去掉 `/32`、`/128`（网关的 ipset 本来就写裸地址，不受影响）。规则的 `source`、`dest` 只校验，不改写，读回是原文 | pve-firewall `Firewall.pm`（`generic_fw_config_parser`、`verify_rule`、`parse_address_list`） |

agent 原来按「`pos` 有效」逐条插入，结果规则顺序整个倒过来；模拟的 PVE 当初按猜测实现了 `pos`，所以模拟里没暴露。改法见 04 第 9.1、9.3 节。

**不确认演练（agent `ace7ba7`）。** 11:32:34 调 `firewall-apply`，11:32:44 到 `PendingConfirm`（读回摘要一致），随即停掉本机 cc-control。待确认期间从外面测：22、8006、9443 通，9444、3128、111 不通。定时器按时把防火墙回退了（11:41 再测 9444 又能连上，说明规则已撤），但 agent 的状态一直停在 `PendingConfirm`：读回退结果的代码只在 agent 启动时跑，运行中没有调用者，测试里是手动调的，所以没暴露。改为每分钟巡检先收尾（04 第 9.6 节）。这次的事务在 11:47:54 升级到 `7a29f12`、agent 重启时才收尾，记 `HOST_FIREWALL_REVERTED`（原因 `timer`），状态回到 `Disabled`。

**正常首次启用（agent `7a29f12`）。** 11:48:12 挂好回退，11:48:21 到 `PendingConfirm`（写规则加等生效约 9 秒），控制面外部核对后 11:48:58 确认。从外面测：22、8006、9443 通，ping 通；9444、3128、111、3389、8080 不通。

| 事 | 结论 |
|---|---|
| 内核里宿主机入站链的字样 | `iptables -S PVEFW-HOST-IN`：声明的规则写成 `-A PVEFW-HOST-IN -i vmbr0 -p tcp -m tcp --dport 9443 -j RETURN`（8006、22 同样），放行在这条链里是 `RETURN`，由上层链接受。前面有 `-i lo`、conntrack、`PVEFW-smurfs`、`-p 2`（IGMP）几条，最后是 `PVEFW-Drop` 和 `DROP`，末尾一行 `PVESIG` 注释 |
| PVE 自动加的管理放行 | 链里另有来源为 ipset `PVEFW-0-management-v4` 的放行：8006、5900:5999、3128、22、60000:60050。这个 ipset 由 `local_network` 别名决定，声明里是本机的 `/32`，所以这些放行只对本机自己有效，从外面测 3128 不通 |
| 停用的规则 | 停用的规则不进内核：ping 规则停用期间链里没有它 |
| 网页里改一条规则 | 停用 `cc:extra ping` 后，11:52:02 巡检报 `Drifted`（`FirewallConfirmed` 为 `False/Drifted`，`FirewallEnforced` 仍为真），agent 不动规则；改回后 11:52:32 回到 `Confirmed` |
| 网页里关掉防火墙 | 两次都在下一轮巡检（每分钟一次）被重新启用：11:50:57 和 11:53:57 各记一次 `HOST_FIREWALL_REENABLED` 和 `HOST_DRIFT_CORRECTED`（`firewall.enable`）；状态保持 `Confirmed`，`FirewallEnforced` 在同一轮里纠正完，没有变成假。从外面测 22、8006、9443 一直通。关掉的确切时刻没有记，所以只能说「不超过一个巡检周期」 |
| 漂移：打开超线程 | 06 第 9 节原文命令 `echo on > /sys/devices/system/cpu/smt/control`，约 11:55:05 执行；11:55:27 巡检改回 `off`，记 `HOST_DRIFT_CORRECTED`（`kernel`）。之后 `KernelConfigured`、`HostSettingsInSync` 为真，事实里线程数 20、`smt` 为假，CPU 上限仍是 30 |
| 漂移：启动 rpcbind | 原文命令 `systemctl start rpcbind.socket rpcbind.service`，约 11:56:20 执行；11:56:28 巡检停掉，记 `HOST_DRIFT_CORRECTED`（`services`）。期间从外面测 111 一直不通（宿主机防火墙已 `Confirmed`） |

**R4 的结论。** 宿主机防火墙已 `Confirmed`，基线摘要 `sha256:7194ff4f…`。没做的：SSH 密码的漂移演练（密码登录还开着，留到关掉之后）；回退脚本写回后多久失效没有掐准时间；真机重启时开机守卫的顺序（只在容器里核过，第 2.8 节）。

---

### 2.10 R5 真机核对（2026-12-09）

**第一次建网关模板卡在上传配置光盘。** agent 升到 `b449c6d`（带 `ccgw` 的修复）后建 `gw-2026.12.1`：镜像下载、校验都过了；上传配置光盘被回了不带说明的 400，agent 按暂时性错误重试，没有建出 VM，也没有留下光盘。pveproxy 的访问日志里是 `POST …/storage/local/upload … 400 -`。原因见第 2.1 节「存储」的最后一行：我们照库的写法把文件名另作一个表单字段发了。改成文件名只放在文件段里；模拟 PVE 也改为照 pveproxy 的规矩解析上传，再多发字段就回同样的空 400。

升到 `4cdb80b` 时这个模板已经用完重试次数进了 `Failed`，发 `Retry` 后从头重建，52 秒到 `Ready`。之后建工作模板，从创建到 `Ready` 约 100 秒。两个模板的制品清单：

| 模板 | VMID | 清单 |
|---|---|---|
| `gw-2026.12.1` | 19000 | sing-box 1.14.8；ca-certificates-20261020-r0、chrony-4.8-r7、logrotate-3.22.0-r0、nftables-1.1.6-r1、qemu-guest-agent-11.0.5-r0；`ccgw` `4cdb80b` |
| `work-2026.12.1` | 19001 | qemu-guest-agent-1:8.2.2+ds-0ubuntu1.20；镜像 `release-20261017` |

由此核实的（04 第 13 节）：

| # | 结论 |
|---|---|
| 2 | 磁盘 `import-from` 用令牌能设置 |
| 11 | Ubuntu 的 `.img` 用 `.qcow2` 文件名下载、导入都正常 |
| 12 | Ubuntu 的 cloud-init 认我们生成的配置光盘：`user-data` 装上了 Guest Agent，`network-config` 的静态地址生效（装包要经 `gwout` 出网）；Alpine 的 tiny-cloud 在真机上执行了光盘里的脚本 |
| 13 | Alpine 从 `virtio-scsi-single` 启动；扩到 2 GiB 后配方的检查通过（根文件系统不小于 2 GiB 的九成） |
| 16 | 经 PVE 接口的 `agent/exec`（带 `input-data`）和 `exec-status` 跑完了两个配方的全部命令 |

第 14 项只核了一半：网关在硬件虚拟化下能启动；`ptp_kvm` 与 chrony 要看从模板克隆出的网关，留到开通第一组。第 15 项同样留到开通第一组：临时构建 VM 不设 `cpu`，`x86-64-v3` 只在克隆出的工作 VM 上设。

「中途崩溃」的演练第一次没做成：两个模板都在两分钟内建完，人工杀 agent 赶不上。改用 06 第 9 节的等待式写法补做，演练用的网关模板 `gw-2026.12.2`（VMID 19002）。PVE 的任务记录：

| 时间 | 任务 |
|---|---|
| 13:55:30–34 | `qmcreate`、`resize`、`qmstart`（第一次） |
| 13:55:51 | agent 被杀；回滚单元同一秒被触发，日志是「current is the last confirmed version (4cdb80b); not an upgrade failure」，没有回滚 |
| 13:55:54 | 新进程起来（约 3 秒），认出临时 VM 不是本进程建的：`qmstop` |
| 13:55:56 | `qmdestroy` |
| 13:55:59–56:03 | `qmcreate`、`resize`、`qmstart`（重建） |
| 13:56:41–44 | `qmshutdown`、`qmtemplate`；13:56:48 `Ready` |

之后 `qm list` 只有 19000、19001、19002 三个模板，`local` 里只有三个模板的盘和工作模板的 cloud-init 盘，没有留下配置光盘和下载的镜像。工作模板的盘是 3.5 GiB（镜像自带大小，与 04 第 5.3 节一致）。最后删掉 `gw-2026.12.2`：`DELETE` 后 5 秒内退役、从列表里消失；宿主机上没有再看。

### 2.11 R6 真机核对（2026-12-09）

**关 SSH 密码登录。** `PATCH …/config` 把 `ssh.passwordAuthentication` 改为 `false` 后几秒内 `SSHHardened` 为真，宿主机阶段 `Ready`、可调度。随后补做 M3 的 SSH 密码漂移演练：负责人在节点 Shell 里执行 06 第 9 节「允许 SSH 密码」的注入，14:08:27 agent 改回，事件 `HOST_DRIFT_CORRECTED`（`corrected: ssh`），`SSHHardened` 仍为真。注入的准确时刻没记，改回在负责人回报之后一分钟以内。

**第一组 `igamNE` 卡在 `WorkBooted`。** 14:11:33 开通，分到号位 1 和 1 号代理；网关 12001、工作 VM 11001。前七步两分钟内全过，`ProxyVerified` 是经真实代理的自检。第八步 `cloud-init status --wait` 退出码 2，agent 按暂时性失败重试到用完次数，14:24:14 进 `Failed`。负责人在节点 Shell 里读了 `cloud-init status --long --format json`：`status` 为 `done`、所有 `errors` 为空，只有一类 `DEPRECATED`（第 2.1 节「cloud-init」）。退出码 2 在 cloud-init 的文档里是「做完了，但有可恢复的错误，要人看一下」，所以不能一概放行；判据改为只放过 `DEPRECATED` 一类（04 第 7.2 节）。

升到 `61cdc2d`、对这一组发 `Retry` 后，`WorkBooted` 通过，`WorkVerified` 的验收探测有两项不过：`privateBlocked`、`sshd`。负责人在工作 VM 里读到：`sshd -T` 报缺 `/run/sshd`，而 `60-cloudimg-settings.conf` 里是 `PasswordAuthentication no`；六个私网目标全都「连得上」，连不存在的 `192.168.0.1:80`、`172.16.0.1:80` 也是。两项都是探测的判据错了，网关和工作 VM 都按设计工作：握手是网关完成的（第 2.1 节「sing-box 的 `reject`」），`sshd -T` 在 socket 拉起的 sshd 上用不了（第 2.1 节「Ubuntu 24.04 的 sshd」）。04 第 7.3 节已改。

升到 `2d9d1d7` 再 `Retry`，探测几秒内就结束，输出为空（「probe output is not JSON」）。原因是新加的 Python 注释里有 `§`：经 `input-data` 到 guest 里成了字节 0xA7（第 2.1 节「Guest Agent 的 `input-data` 的字符」），python3 拒绝编译。脚本开头 shell 注释里原来就有 `§`，shell 不在乎，所以之前没暴露；网关模板里装的 `nftables.nft`、`chrony.conf`、`logrotate-sing-box` 的注释里也各带一个这样的字节，不影响解析。修正：发往 guest 的脚本只用 ASCII，`ccgw apply` 的 JSON 把非 ASCII 写成 `\uXXXX`，agent 发请求前检查（04 第 6 节）。

**`igamNE` 到 `Ready`。** 升到 `4342292` 再 `Retry`，15:14:30 `TENANT_READY`。验收探测全过，出口 IP `1.2.3.162` 等于 1 号代理的地址。随后按 04 第 13 节核对（只读命令由负责人在节点 Shell 执行）：

| 04 第 13 节 | 结果 |
|---|---|
| 10 防火墙一半 | 不涉及：组内网卡按设计 `firewall=0`（网关 `net1`、工作 VM `net0` 都接 `tnigamNE`），带大写字母的 VNet 名不进 PVE 防火墙；两台 VM 经这张 VNet 互通（探测和自检都过）。只有网关 `net0`（`gwout`）`firewall=1`，生成了 `fwbr12001i0`、`fwpr12001p0`、`fwln12001i0`，`iptables-save` 里有 18 行涉及两台 VM 的 tap |
| 14 `ptp_kvm` 与 chrony | 一半：`ptp_kvm` 已加载（`/etc/modules` 里有），`/dev/ptp0` 在，时钟源 `kvm-clock`。chronyd 起不来：日志里每次都是「Loaded seccomp filter (level 1)」后约 1 秒「status: crashed」，没有别的报错。健康检查每 30 秒拉起一次，15:17:30 第 6 次后 `DRIFT_FLAPPING`、`GatewayHealthy=Flapping`、阶段 `Degraded`，防抖按设计生效。原因已查明：Alpine 的启动脚本写死了 `-F 1`，这一级系统调用过滤不放行读 PHC 的 `ioctl`，内核把 chronyd 杀掉（第 2.1 节「Alpine 的 chronyd 与 PHC」）；用 `-F 0` 能正常测出偏差（网关时钟差 0.67 秒）。负责人定用二级过滤：网关配方加 `/etc/conf.d/chronyd`（`command_args="-F 2"`，`13045a2`）。15:36 建 `gw-2026.12.3`（镜像已缓存，约 1 分钟 `Ready`，VMID 19003），设为默认网关模板；15:37 对这一组 `rebuild-gateway` 换到它，网关代次 2，15:39 回到 `Ready`（约 1.5 分钟），出口 IP 不变；`Flapping` 随新代次清掉，不用 `Retry`。之后两分钟没有 chronyd 被拉起的事件（之前每 30 秒一次）。15:42 负责人读到：chronyd `started`，命令行 `-f /etc/chrony/chrony.conf -F 1 -F 2`；`chronyc tracking` 参考源 `PHC0`、层级 1、RMS 偏差 45 纳秒、频率慢 10.915 ppm、更新间隔 4 秒；`sources` 里 PHC0 可达 377；开机以来 seccomp 拦截 0 次。通过。旧模板 `gw-2026.12.1` 已删 |
| 15 `x86-64-v3` | 通过：工作 VM 11001 `cpu: x86-64-v3`，启动、cloud-init、探测都过。网关不设 `cpu`，PVE 给的是 `x86-64-v2-AES` |
| 17 TCP/UDP 部分 | 通过：VM 防火墙与网关规则叠加下，工作 VM 经代理的 HTTPS 与 NTP（UDP）都通。「网关之间不通」要两组，留到 R7 |
| 18 真实代理 | 通过：`ccgw selfcheck --rounds 1` 判 `Pass`，四项都过；UDP 中继地址 `1.2.3.162:51533`，就在代理自己的 IP 上；`AAAA` 回空 |
| 19 磁盘限流 | 通过：运行中 `PATCH …/tenants/igamNE` 把 `iopsRead` 改为 25000、`mbpsRead` 改为 150，代次 2 几秒内被观察到，`ConfigInSync` 为真；`qm config` 里是新值，`qm pending` 只有 `cur`、没有待生效的改动；带突发与 `*_max_length` 的组合被接受 |
| 20 日志里的密码 | 通过：`/var/log` 下没有文件含代理密码，今天的 journal 里 0 行 |

### 2.12 R7 真机核对（2026-12-10）

**`ProxyVerified` 的 `details`。** R6 之后控制面库里 1 号代理的出口 IP 和最后检查时间一直是空的：agent 在 `ProxyVerified` 为真时没有带 `details`（01 第 4.2 节、02 第 7.2 节），控制面就从没记下「第一次通过」，熔断的连败计数不会因通过清零，全局的出口 IP 查重也没生效。agent 改为在条件为真时附上最近一次通过的 `details`（`a61c2fe`）。08:25:27 发升级、08:26:10 确认后，`igamNE` 补报了 `details`，1 号代理补记出口 IP `1.2.3.162`。

**SDN 预看差异里的上下文行。** 08:29:42 一次开通 3 组（`dJjB9n`、`yCC8cC`、`C8Jn8F`）。`C8Jn8F` 先拿到开通位，`NetworkReady` 被 agent 自己挡下：「SDN dry-run diff touches "tnigamNE", which this change does not」。PVE 按 VNet 名的字节序写 `/etc/network/interfaces.d/sdn`（`tnC8Jn8F` 排在 `tnigamNE` 前面），新段落插在 `tnigamNE` 那一段前面，统一差异格式带的 3 行上下文就是 `auto tnigamNE`、`iface tnigamNE` 和下一行。原来的检查把整段差异文本都算进去，上下文里出现了别的 VNet 名就拒绝。R6 只有一组、排在最后，R3 建 `ccplat`、`gwout` 时文件里没有别的段落，所以都没碰上；模拟 PVE 的预看只给改动行、不带文件头和上下文，测试也没碰上。每次重试都是取锁、写入、预看、回滚，没有应用过，宿主机网络没有变。修正：只看差异里加的行和删的行（04 第 4.2 节）；模拟 PVE 改为按 R2 录到的格式生成整个文件，再给出带文件头和 3 行上下文的统一差异。

**开通位被抢。** `C8Jn8F` 用完重试次数（08:40:20 进 `Failed`）后让出开通位。`yCC8cC` 拿到开通位，从 08:40:20 起一轮跑完九步，08:42:25 `TENANT_READY`，出口 IP 等于 3 号代理的（它的 VNet 名排在 `tnigamNE` 后面，没碰上上面那个问题）。同在 08:40:20，`dJjB9n` 也拿到了开通位，做了 `Admitted` 又在 `NetworkReady` 失败；08:42:18 开通位记在 `dJjB9n` 名下，此时 `yCC8cC` 还没跑完。原因：Tenant 有 4 个并行的工作协程；一组要不要让出开通位，是看它已发布的阶段，而状态在一轮步骤跑完后才发布，`yCC8cC` 第一轮的两分钟里发布的还是等开通位时的 `Pending`。这次 `dJjB9n` 很快就在 SDN 一步失败（SDN 的写操作本来就排队），没有同时建 VM；但「一次只有一组做步骤」（04 第 4.5 节）在真机上没守住，06 M5「开通 3 组：串行」这一项不通过。模拟环境里的测试是一组一组顺序调用的，碰不到。修正：这一轮步骤还在跑的组算占着开通位（04 第 4.5 节）。

**停住的组空转。** 升级到 `24d16f0`（08:56:40 启动）后，两组都是 `Failed`（用完重试次数），agent 每秒记约 40 条 `TENANT_STEP_FAILED`，两组交替，到 08:57:07 发 `Retry` 为止共约 1000 条。原因：一轮步骤结束时阶段不是 `Provisioning`、`Updating` 就让出开通位，让出时叫醒全部组、包括自己（工作队列对正在处理的键会标记重跑）；停住的组拿到开通位、马上失败、让出、又叫醒别人，没有间隔。每轮会调一次失败那一步的观察（读 PVE），也叫醒已就绪的组。这个空转在 `24d16f0` 之前就有，只是两组都是 `Failed` 时阶段不变、没有事件，看不出来，估计从 08:50:58（第二组也用完次数）到 08:56:40 一直在转；`24d16f0` 让等开通位的组先发布 `Pending`、再回到 `Failed`，每次交替都记一条事件，才显出来。只读，没有写 PVE。同一处还有一个误报：`Failed` 的组等开通位时发布 `Pending`，控制面因此把它显示成 `Converging`（`C8Jn8F` 08:40 到 08:50 就是这样）。修正见 04 第 4.5 节。

**关控制面。** 两组 `Retry` 后由 `24d16f0` 串行完成：`C8Jn8F` 一轮步骤 08:57:07 到 08:59:11，`dJjB9n` 08:59:11 到 09:01:15。控制面 09:00:16 停、09:10:17 起，`dJjB9n` 在这段时间里完成；控制面回来后同步到 agent 记的 `TENANT_READY`（09:01:15），没有重做步骤，2 号代理的出口 IP 在同步时记下。只有一组是在控制面停着时完成的。

**关控制面，补做（2026-12-11）。** agent 先升级到 `0b91101`（带步骤事件，代码同 `c2b7352`），00:11:19 确认；升级重启后没有记任何步骤事件（步骤都已做完，只在状态变化时记）。00:11:27 导入 3 个新代理（11 到 13 号，`1.2.5.114` 到 `.116:17842`）；00:11:41 开通 3 组：`ueNjDv`（号位 4，11 号）、`t2FJmK`（号位 6，12 号）、`gc6EvD`（号位 7，13 号）。控制面 00:14:42 停（数据库没停），00:29:43 起。原定三组都被 agent 采纳后马上停，但我的等待脚本在 zsh 下没有把三个编号拆开（`for id in $ids` 不分词），一直等到 3 分钟超时才停。agent 记的步骤事件：

- `gc6EvD` 00:11:43 到 00:13:44，九步做完、`Ready`，在停之前。
- `ueNjDv` 00:13:45 开始，前五步在停之前做完（到 00:14:12 `GatewayConfigured`），`ProxyVerified`（00:15:18）到 `WorkVerified` 和 `TENANT_READY`（00:15:47）在停着时。
- `t2FJmK` 00:15:47 到 00:17:50，九步和 `TENANT_READY` 都在停着时。

三组一组接一组，没有重叠（后一组的 `Admitted` 都在前一组 `TENANT_READY` 之后）。开通位先给了号位 7，不按号位顺序，不影响串行。控制面回来后 00:29:45 同步到两组 `Ready`，两个代理同时记下出口 IP；之后没有新的步骤事件，没有重做。三组验收探测全过，出口 IP 各等于自己的代理。宿主机现在 7 组，都 `Ready`。

判定：在控制面停着时完成的是两组（`t2FJmK` 从头到尾，`ueNjDv` 后四步），加上第 2 步的 `dJjB9n`，共三组在控制面停着时完成、回来后不重做；按「一次三组都在停着时完成」算，这次差一组。

**网关之间不通（04 第 13 节第 17 项后一半）。** 四组的网关都开着时，`/sys/class/net/gwout/brif/` 下 `fwpr12001p0` 到 `fwpr12004p0` 四个端口都是 `isolated=1`（防火墙网桥接到 `gwout` 的那一端）。在网关 12001 里（出口网卡是 `eth0`；镜像里没有 iproute2，`ip` 是 busybox 的；`arping` 在 `/usr/sbin/arping`）用 `arping -c 3 -w 5 -I eth0`：对宿主机网桥地址 `10.200.1.1` 收到 3 个单播回应（0.13 到 0.20 毫秒），对网关 12002 的 `10.200.1.12` 收到 0 个。12002 本身应答 ARP：宿主机要解析它才能转发 `dJjB9n` 的出口流量，而这一组探测全过。所以挡住的是端口隔离，不是 12002 不回。通过。arping 输出里的「0 broadcast(s)」两次都是 0，对照那次也是，不能拿来判断请求是不是广播发出的；不依赖它。

**空闲的宿主机被当成离线。** 09:44:34 开通 1 组，控制面答 `Unschedulable`（`NoSchedulableHost`），宿主机的 `unschedulableReasons` 是「agent is offline」，而连接显示 `Connected`、事实 09:45:02 刚采过。控制面记的联系时间（`agents.last_contact_at`）停在 09:22:42（agent 升级后重连那次）。原因：同步器只在连上时（`GET /v1/info`）和状态长轮询带回变化时记联系时间；长轮询空着返回（30 秒里没有变化）不记。四组都 `Ready` 之后宿主机上没有任何状态变化，10 分钟后调度就按离线算。之前每次开通都碰巧在控制面重启或 agent 升级后 10 分钟内，没撞上。控制面另有一个记联系时间的函数，从来没被调用。没有改动宿主机。修正见 03 第 3.1 节。

**不通的代理，自检超时。** `HqxNsP`（号位 5）09:53:37 调度到 7 号代理（第 4 步里「不通」的那个，`1.2.3.164:17843`），前五步一轮做完，`ProxyVerified` 一直是 `LocalFault`：「selfcheck did not finish: guest command /usr/local/sbin/ccgw timed out after 2m30s」。预期是 `ccgw` 给 `ProxyUnreachable`（`ConnectFailed`），agent 再做三角判断。按代码算：代理的端口不应答（不是拒绝）时，一轮里每个经代理的探测都要等满 15 秒——握手 1 次、`tcp` 2 次、`egressIP` 2 次、`udpRelay` 1 次、`dns` 3 次（每次两回各 7.5 秒）——约 135 秒，加上 `directBlocked` 最多 15 秒；两轮加 30 秒间隔约 300 秒，超过 agent 的 150 秒（04 第 6.5 节）。04 第 6.5 节的参数本身就装不下这种情况。握手失败后结论已经定了（结论表按顺序取，握手在前），后面的探测不影响结论。`LocalFault` 不计入熔断，组按退避重试，只读。你在节点 Shell 里跑了一轮（`ccgw selfcheck --rounds 1 --interval 0`）：117 秒，结论 `ProxyUnreachable`（`ConnectFailed`）；握手是「dial tcp 1.2.3.164:17843: i/o timeout」，`tcp`、`udpRelay` 同样是连代理超时，`egressIP` 两个目标是 `EOF`（本机 sing-box 连不上出口），`dns` 两个名字都是读本机 5353 超时；`directBlocked` 照常通过。两轮加 30 秒间隔约 264 秒。你定改 `ccgw`（04 第 6.5 节）：结论定了就不再测，加总时限；`ccgw` 嵌在 agent 里、建模板时带进网关，要新的网关模板。

**换代理后卡在 `Blocked`。** 15:18 agent 升级到 `cbc79ee`，15:19:19 新网关模板 `gw-2026.12.4` 建好（`ccgwVersion` 是 `cbc79ee`，软件包与 `gw-2026.12.3` 相同），设为默认；15:19:30 `HqxNsP` 用它重建网关（代次 2）。15:21:42 自检给出 `ProxyUnreachable`，控制面把 7 号标 `Bad`（连败计数 1），换到 9 号（版本 3）。同一刻 agent 采纳版本 3 时发布的状态里，三步都标「inputs changed in generation 3」，阶段却还是 `Blocked`、`blocked` 还是上一个代理的；控制面核对版本对上，跟着进 `Blocked`（`ProxyCheckFailed`）。15:22:52 agent 对 9 号给出 `ProxyAuthFailed`（新 `ccgw` 下约 70 秒），但控制面只在 `Converging` 时处理代理一侧的失败，9 号没有标 `Bad`，也没有再换，组卡住。两处：agent 采纳新版本时只把 `Failed` 改为 `Pending`、`Ready` 改为 `Updating`，`Blocked` 原样保留，和 01 第 5.5 节「`Blocked` 是当前要做的那一步在等外部决定」不符；控制面的换代理只从 `Converging` 出发。修正见 01 第 4.2、5.6 节。模拟测试里换代理后 agent 立刻跑完一轮，碰不到中间这次发布。

**坏代理（第 4 步）的结果。** 控制面重建为 `962a0fb`（15:31:46 起）后，`HqxNsP` 在重新评估时接着走：9 号标 `Bad`（`ProxyAuthFailed`），连败计数 2；池里没有 `Free` 的代理，组进 `Blocked`（`NoFreeProxy`）。15:32:06 把 5 号放回 `Free`，15:32:45 自动换上（版本 4）。agent 还是 `cbc79ee`，采纳版本 4 时又发布了一次留着上一个代理的 `Blocked`，控制面显示 `Blocked`（`ProxyCheckFailed`）而 agent 实际在做三步，没有误换。15:34:32 `Ready`：`proxySwaps` 2，出口 IP `1.2.3.166` 等于 5 号的，`ProxyVerified` 两轮通过，步骤条件和健康条件全真，网关是 `gw-2026.12.4`（代次 2）。7 号 `Bad`（`ProxyUnreachable`）、9 号 `Bad`（`ProxyAuthFailed`），各一条 `CP_PROXY_MARKED_BAD`。通过后这台宿主机的连败计数回到 0、没有暂停：第 1 步修的「通过就清零」在真机上生效。新 `ccgw` 下，不通的代理从重建网关到得出结论约 2 分钟（含网关开机与前面几步），密码错的约 70 秒。

**重建网关（第 6 步）。** agent 15:38:50 升级到 `962a0fb` 后，15:42:00 对 `dJjB9n`（号位 2）发 `rebuild-gateway`，模板 `gw-2026.12.4`。15:43:37 回到 `Ready`（1 分 37 秒）：网关代次 2、模板 `gw-2026.12.4`，工作 VM 代次仍是 1，`ProxyVerified` 两轮通过，出口 IP 仍是 `1.2.3.163`。工作 VM 11002 的运行时间 15:41:38 是 24046 秒，15:49:46 是 24535 秒（连续应是 24534），没有重启。网关 12002 的描述从 `inc=1` 变成 `inc=2`。只记了一条 `TENANT_READY`：`TENANT_GATEWAY_RECREATED` 是网关不见了时自动纠正用的（02 第 8 节、04 第 4.7 节），按代次重建不记它。

**克隆出的 VM 的 `meta`（观察到的，没有对照源码）。** `qm config` 的 `meta` 行形如 `creation-qemu=11.1.3,ctime=…,rtime=…,uid=…`。全量克隆后，`ctime` 和 `creation-qemu` 是模板 VM 的：12002 重建前 `ctime` 是 2026-12-09 15:36:35，`gw-2026.12.3` 在 15:37:24 `Ready`；重建后是 2026-12-10 15:18:30，`gw-2026.12.4` 在 15:19:18 `Ready`。每次克隆会变的是 `uid`（重建前后不同）和 `rtime`（毫秒，重建前是 08:59:13，即这一组第一次开通时克隆网关的时刻；重建后是 15:42:06）。所以 `ctime` 不能用来判断 VM 是不是重新建过，用同一个模板重建时它不变；要看 `uid`、`rtime` 和描述里的代次。程序没有读 `meta`。

**重装工作 VM（第 7 步）。** 15:57:58 对 `yCC8cC`（号位 3）发 `reset-work`，16:07:36 回到 `Ready`：工作 VM 代次 2，root 密码版本 2，三把 SSH 主机密钥都换了；网关代次仍是 1，出口 IP 仍是 `1.2.3.164`。11003 的描述变成 `inc=2`，`uid` 和 `rtime` 是新的（`rtime` 16:07:08），`ctime` 没变（`work-2026.12.1` 的，和上一段的观察一致）；16:09:32 运行时间 137 秒。网关 12003 的 `uid`、`rtime` 没变，运行时间 15:53:44 是 26002 秒、16:09:32 是 26950 秒，正好连续。你核过：旧密码登不进，新密码能登进；重装前在 11003 里建的 `/root/r7-marker` 没了。

**控制台开着，重装就等着。** 这次用了 9 分 39 秒，而这一组第一次开通九步一共 2 分 5 秒。PVE 的任务列表（`pvesh get /nodes/pve01/tasks --vmid 11003 --source all`）说明了原因：15:56:13 你在网页里打开 11003 的控制台建文件，这个会话是一条 `vncproxy` 任务（`root@pam`），一直到 16:07:04 才结束；agent 把有活动任务的 VM 当作进行中（04 第 4.1 节），一直等。控制台关掉后 1 秒，agent 接着做完：16:07:05 关机（2 秒）、16:07:07 删除、16:07:08 克隆、16:07:10 改磁盘大小、16:07:14 开机，16:07:36 `Ready`，实际约 30 秒。这是设计要的行为：没有去关控制台，也没有当成失败。运维上要知道（09 第 6 节）。另外，条件的 `lastTransitionTime` 取的是这一轮步骤开始的时刻（`WorkCreated` 显示 16:07:05，早于克隆），只用于显示（02 第 1.4 节），没有改。

**销毁、撤销、删除（第 8 步）。** 对 `C8Jn8F`（号位 4）：

- 16:18:32 `DELETE`（`grace=3600`），6 秒内进 `PendingDeletion`，工作 VM 关机，网关照常开着。
- 16:18:45 `undelete`，3 秒回到 `Ready`，电源恢复为 `Unmanaged`，40 秒后工作 VM 仍是关着的（03 第 4.6 节的行为）。
- `PATCH` 电源 `Running`，3 秒开机；改回 `Unmanaged`，没有被关掉。
- 16:19:58 `DELETE`（`grace=0`），PVE 的任务：
  - 16:19:58 工作 VM 关机，2 秒；16:20:01 网关关机，3 秒。
  - 16:20:05、16:20:06 各删一台。
  - 16:20:08 到 16:20:10 应用 SDN（`reloadnetworkall`，PVE 随之以 `root@pam` 记一条 `srvreload networking`）。
- 16:20:10 `TENANT_DELETED`，控制面同一秒清除（`Purged`），4 号代理标 `Used`（`TenantPurged`）。

从发删除到清除 12 秒。你核的残留（只读）：

- `qm list`、`pvesm list data2`、`pvesm list local` 里都没有 11004、12004。
- 两个 `.fw` 文件都不存在（第 2.6 节的结论在删整组时也成立）。
- VNet 列表和 `/etc/network/interfaces.d/sdn` 里都没有 `tnC8Jn8F`，网桥不存在。
- `gwout` 上剩 `fwpr12001p0`、`fwpr12002p0`、`fwpr12003p0`、`fwpr12005p0`。
- `/etc/network/interfaces.new` 不存在。

这次走的是 `grace=0`；保留期到点自动删除那条路只在模拟里测过（`TestExpireAndPurge`），agent 一侧的删除是同一个流程。

**密码哈希不进宿主机日志（04 第 13 节第 20 项后一半）。** 工作 VM 的 root 密码哈希是 SHA512-crypt（`$6$` 开头，`internal/control/secrets/shacrypt.go`）。到 23:29 为止下发过 7 个：R6 的 `igamNE`，R7 开通的 4 组，`yCC8cC` 重装 1 次，已删的 `C8Jn8F` 的也算在里面。你在节点 Shell 里搜（只读）：`grep -rlF '$6$' /var/log` 没有文件；12-09 以来轮转压缩的 `.gz` 用 `zgrep -lF` 也没有；`journalctl --since 2026-12-09 | grep -cF '$6$'` 是 0。通过。哈希按设计存在 VM 配置里（`cipassword`，`/etc/pve/qemu-server/`），不算日志，没有搜。

**在用的组换到坏代理再换回（第 5 步）。** 第 4 步后池里没有能用的 `Free` 代理，你另备了一个，导入为 10 号（`1.2.6.160:17842`）。对 `HqxNsP`（号位 5，交付过，在用 5 号）：

- 23:43:23 把 7 号（不通的）放回 `Free`，`PATCH` 换到 7 号（版本 5）。只重做 `GatewayFirewalled`、`GatewayConfigured`、`ProxyVerified` 三步；23:45:08 自检 `ProxyUnreachable`（`ConnectFailed`），组进 `Blocked`（`ProxyCheckFailed`），记 `TENANT_PROXY_CHECK_FAILED`、`TENANT_BLOCKED`。这次没有第 4 步那样的旧 `Blocked`（agent 已是 `962a0fb`）。又等了 60 秒以上：`proxySwaps` 仍是 2，没有 `CP_PROXY_MARKED_BAD`，7 号仍是 `Assigned`，10 号仍是 `Free`，控制面没有自动换（01 第 5.6 节：交付过的组不自动换）。
- 23:46:24 `PATCH` `{"proxy":"auto"}`（版本 6），拿到 10 号，同样只重做三步，23:47:36 `Ready`：自检两轮通过，出口 IP `1.2.6.160` 等于 10 号的；网关代次仍是 2（`uid` 没变）；5 号、7 号都标 `Used`（`Operator`）；熔断连败计数 0。
- 工作 VM 11005 的运行时间 23:43:01 是 29333 秒、23:49:02 是 29694 秒，正好连续，没有重启。

「不自动换、手动换后恢复、工作 VM 不重启」通过。巡检判假进 `Degraded` 那一半没测（没有能单独停的代理）。

**换代理后巡检的旧读数（agent 的缺陷）。** 回到 `Ready` 的同一秒多了一条 `TENANT_GATEWAY_RECONFIGURED`（`details`：`what` 为 `config`，`reason` 为 `ConfigDrifted`）：健康检查判定网关配置不符，走了一次「重新配置」的纠正。原因：巡检循环把最近一次 `ccgw status` 的配置摘要落在本地库，健康检查拿它和期望的摘要比；只在网关代次变了（重建）时才不拿旧读数比。换代理时 `GatewayConfigured` 这一步已经按新配置 apply 过、代次不变，巡检里却还是换之前读到的旧摘要，于是被当成「配置被改了」。健康纠正那几条路改完都会作废旧读数，步骤这条路没有。同一原因还有一处：巡检记的代理自检历史（连续失败次数、出口 IP）也只在重建时清掉，换代理后沿用旧代理的；23:49 `ProxyHealthy` 的 `details` 写着代理 `1.2.6.160:17842`，出口 IP 却是 5 号的 `1.2.3.166`。第 4 步的两次换代理没有碰上，是因为那组网关刚重建、还没被巡检读过；模拟测试里也没有「交付后、巡检读过、再改网关配置」这个顺序。纠正的做法和 `GatewayConfigured` 一样，先读一次 `ccgw status`，摘要已经对上，所以没有真的再 `ccgw apply`（模拟测试里也是这样）。影响：一条误导的 Warning；这次纠正计入防抖（一小时内第 6 次进 `Flapping`）；旧代理的连续失败次数会算到新代理头上。凡是不重建网关而改它配置的声明变化（换代理、改限额、改 DNS）之后都会这样。没有改动宿主机网络，没有影响租户流量。修正见 04 第 4.7 节「巡检的读数属于读的那一刻的网关配置」：`GatewayConfigured` 执行过后作废 `ccgw status` 读数；`ProxyVerified` 通过时把这次通过记成巡检的最近结论；作废后才写回的巡检结果丢掉。模拟测试 `TestHealthAfterProxySwap` 按真机的顺序做（交付、巡检读过、旧代理失败两次、换代理），在旧代码上失败。真机上要升级 agent 才生效。

**巡检修复的真机核对（2026-12-11，agent `0b91101`，含 `65602b4` 的修复）。** 你同意后对 `HqxNsP` 改两次限额，不重建网关：00:36:21 `maxConnections` 2048 改 2047（代次 7），00:44:06 改回 2048（代次 8）。两次都只重做 `GatewayConfigured` 和 `ProxyVerified`（各两条 `TENANT_STEP_DONE`，接着 `TENANT_READY`；第一次 00:37:32、第二次 00:44:11 回到 `Ready`），之后分别看了 6 分钟和 2 分钟：没有 `TENANT_GATEWAY_RECONFIGURED`，`GatewayHealthy` 为真，`ProxyHealthy` 的出口 IP 是 `1.2.6.160`、连续失败 0。第一次看的 6 分钟里巡检至少重读过一次 `ccgw status`（每 5 分钟），读到的是新配置的摘要。修复在真机上通过。这组的限额已改回原值（2048、200、100）。

### 2.13 R8 真机核对与源码核对（2026-12-11）

**VM 的 `uptime`。** `GET /nodes/{节点}/qemu/{vmid}/status/current` 的结果来自 `PVE::QemuServer::vmstatus($vmid, 1)`（qemu-server `src/PVE/API2/Qemu.pm` 的 `vm_status`）。`vmstatus` 里先给每台 VM 置 `uptime = 0`，有 QEMU 进程的再算 `int((宿主机 uptime - 进程 starttime) / user_hz)`。所以它是 QEMU 进程活了多少秒，停着的 VM 是 0；虚拟机里重启（不换进程）不归零。`qm status <vmid> --verbose` 打印的是同一个值，R7、R8 里拿它判断工作 VM 有没有重启过，就是读的这个。agent 用它判断网关是不是刚开机（04 第 4.7 节）。

**VM 的防火墙接口不查 VM 在不在（真机观察，2026-12-11，agent `adc4802`）。** 你在网页里删 `ueNjDv` 的网关 12004：`qmshutdown` 04:04:42 到 04:04:45，`qmdestroy` 04:04:53 开始、同一秒结束。agent 的一轮在这之间开始：读配置时 VM 还在、没有锁、没有活动任务，状态是停着，于是发 `start`（04:04:53，任务失败：`Configuration file 'nodes/pve01/qemu-server/12004.conf' does not exist`）；接着比 VM 防火墙：配置已经读不到，agent 把这当成「不符」，走写回，写回没有报错，记了 `TENANT_GATEWAY_RECONFIGURED`（04:04:54，`what` 为 `firewall`）。写回先读现有规则，只写不同的部分；那一刻规则还在（`qmdestroy` 没删 `.fw`）就什么也没写，不在就写了好几条。这次是哪一种看不出来。能确定的是 `/nodes/{节点}/qemu/{vmid}/firewall/...` 的读接口在 VM 配置不存在时不报错。源码：pve-firewall `src/PVE/API2/Firewall/VM.pm` 的处理函数只锁防火墙文件（`lock_vmfw_conf`），读写 `<vmid>.fw`（`load_vmfw_conf`、`save_vmfw_conf`），不检查 VM 的配置在不在；所以写接口也不会因为 VM 不在而报错。模拟 PVE 原来对不存在的 VM 返回「配置文件不存在」，已改成和真机一致。这次下一轮（04:05:23）就按原 VMID 重建了网关，`GatewayFirewalled` 重写了规则，没有留下后果。没核对的：`qmdestroy` 是否删除 `/etc/pve/firewall/<vmid>.fw`，以及 VM 不存在时写入的 `.fw` 是否会被之后建在同一 VMID 上的 VM 继承（待核）。

**R8 后定的两处的真机核对（2026-12-11，agent `adc4802`）。** 停网关：你停 `igamNE` 的 12001，03:52:55 被启动（一条 `TENANT_GATEWAY_RESTARTED`，`what` 为 `vm`），之后 5 分钟没有重启服务，两个网关条件一直为真、一直 `Ready`；只停了一次，不能说明宽限确实挡下过一次过早的读数（R8 里 7 次只出现过 1 次）。删网关：见上一段，04:05:23 记 `TENANT_GATEWAY_RECREATED`，同一时刻状态为 `Updating`（`GatewayCreated` 为假、`Rebuilding`，后三步 `NotEvaluated`，没有健康条件），04:06:54 回到 `Ready`，出口 IP 不变；工作 VM 11004 的 `uptime` 13942 秒，没有重启。

### 2.14 R9 满载（2026-12-11，8 组在跑）

**内存（空载与一台吃满）。** 宿主机 64274 MiB。空载时（04:27:44）每台 VM 的 QEMU 进程在客户机内存那段映射以外的 RSS：工作 VM 35 MiB，网关 37 到 42 MiB，16 台合计 583 MiB；宿主机自身（已用、不含缓存，减去全部 VM 的 RSS）约 2936 MiB；内存、IO 压力为 0，没用 swap，KSM 没在合并，CPU 10 秒内忙 2%。工作 VM 空载时客户机内存约占 2.4 GiB，网关约 225 MiB。在 11008 里写满 3200 MiB 随机数据后（05:23:06）：客户机那段 RSS 4084 MiB，QEMU 其余 35 MiB 不变，宿主机可用内存少 1824 MiB，压力仍为 0。按此推算 16 台客户机内存全部用满、再加上没建的平台接入点（8448 MiB）合计约 48.8 GiB，物理内存余约 15 GiB。准入公式的每台开销 256 MiB 和宿主机预留 4 GiB 加 10%（10523 MiB）都偏保守，空载时合计多算约 11 GiB。读法是只读命令（`test/r9/host-snapshot.sh`）：客户机内存那段映射按 `smaps` 里大小等于配置内存的那一段认。

**QEMU 磁盘限流的突发时长（对照 QEMU `util/throttle.c`）。** `throttle_compute_wait` 里设了突发上限时，主桶容量是 `max × burst_length`，`throttle_leak_bucket` 按 `avg` 漏。以突发速率持续写时桶每秒净增 `max − avg`，所以突发实际能持续 `max × burst_length / (max − avg)` 秒。我们的取值（突发是持续的 2 倍、`*_max_length` 60）算出来是 120 秒，不是 04 第 5.2 节写的「突发最长 60 秒」。

**磁盘（两组同时，都在 `data2`）。** 11002 和 11003 同时跑 `test/r9/fio.sh`（每项 120 秒，队列深度 32，`direct`）。两台结果几乎一样：

| 项目 | 11002 | 11003 | 两台合计 | 解读 |
|---|---|---|---|---|
| 4K 随机写 | 12006 IOPS，p99 3.92 ms | 12008 IOPS，p99 3.98 ms | 约 24000 IOPS | 两台都顶在突发上限 12000，盘没成瓶颈；整个 120 秒都在突发期（见上一段），没测到 6000 的持续值 |
| 4K 随机读 | 42000 到 43600 IOPS，p99 1.16 ms | 41500 到 45100 IOPS，p99 1.17 ms | 约 83000 到 89000 IOPS | 低于突发上限 60000，限流没起作用，瓶颈在盘或 QEMU 一侧 |
| 1M 顺序写 | 210 到 220 MiB/s，p99 363 ms | 236 到 244 MiB/s，p99 325 ms | 约 455 MiB/s | 低于两台突发上限之和 640，盘写满了；排队造成 p99 三百多毫秒 |

所以 `data2` 这块盘顺序写合计约 455 MiB/s：持续上限 160 MiB/s 下，三组同时顺序写就会把盘占满。随机写 24000 IOPS 时延迟仍低，盘的随机写上限没摸到。施压期间的宿主机快照没取到。

**网关并发连接（04 第 13 节第 21 项）。** `HqxNsP` 的工作 VM 11005 经网关 12005、代理 `1.2.6.160`，对你的服务器开 2000 条 TCP 长连接（每秒 100 条，网关上限 2048、每秒新建 200），服务器每 2 秒给每条发 1 KB，保持 300 秒（05:51:31 起，`test/r9/conns.py`、`holder.py`）。结果：

- 约 25 秒开满 2000 条，失败 0；5 分钟里一直是 2000 条，每 10 秒收约 10.2 MB（每条 1 KB / 2 秒，没有停顿），共收 315.6 MB。
- 网关 `ccgw status`（两次都在施压中）：`memAvailableKB` 286208 和 295012；`conntrack` 4015 和 4001（每条连接两条记录），上限 16384；服务、监听都正常。施压前的基线没取到。
- 宿主机看 12005：客户机内存那段 RSS 从空载的 234 MiB 涨到 362 MiB（每条约 65 KB，和沙箱的 60 到 75 KB 一致），QEMU 其余 37 MiB 不变；宿主机 CPU 10 秒内忙 3%，内存压力 0。

结论：512 MiB 的网关在接近上限的并发下还剩约 290 MB 可用内存，够用。

**突发时长的真机复测。** 11003 单独跑 4K 随机写 240 秒（`test/r9/fio-long.sh`，开始前空闲 150 秒让桶漏空）：每 30 秒的平均 IOPS 依次是 12044、12005、12008、11959，然后是 6004、6004、6002、6004。突发正好持续 120 秒，然后落到持续值，和上面对源码的推算一致。施压中（06:08:37）的快照：11003 的 QEMU 其余 RSS 37 MiB（空载 35），宿主机 CPU 10 秒内忙 7%，IO 压力 `some` 10 秒均值 2.76%，内存压力 0。三种施压下 QEMU 的额外开销都没超过 42 MiB。

### 2.15 R10 软件包升级与重启（2026-12-11，agent `83a7dda`）

**升级。** 可升级的是 15 个 samba 相关库（安全更新）和内核 `proxmox-kernel-7.0` `7.0.14-32` 到 `-33`；PVE 仍 9.3.1。`HqxNsP` 在 `Updating` 时发 `upgrade-packages` 被拒（`InvariantViolation`），宿主机没进维护。空闲时发出后：升级单元 06:21:07 起，`apt` 06:21:11 到 06:21:29；06:21:17 杀 agent（06 第 9 节等待式写法），回滚脚本照常触发一次、什么都没做，06:21:21 agent 被拉起，接着跟踪同一个单元；06:21:32 `HOST_PACKAGES_UPGRADED`，结果里前后版本、需要重启、在测过的范围都对。升级后 `proxmox-boot-tool` 自动保留的内核是 `-32`、`-33`。

**重启。** 06:24:28 发 `reboot`。PVE 的 `stopall` 06:24:34 到 06:24:45：先并行关 8 台工作 VM（各 5 秒），再并行关 8 台网关（各 5 秒）。机器自检加引导约 7 分钟，内核 06:31:58 起来，用的是 `-33`，超线程仍关。这次开机的顺序：`cc-smt-off` 06:32:09 到 06:32:10；`pve-firewall` 06:33:20；`cc-agent` 06:33:22；`pve-guests` 06:33:23，它的 `startall` 06:33:25 到 06:34:03，按启动顺序逐台启动，先网关后工作 VM（工作 VM 06:33:38 到 06:34:03）。`cc-fw-guard` 没有执行：没有未决的防火墙事务，条件不满足，所以开机守卫在真机上仍没走过一次（04 第 13 节第 7 项）。agent 06:33:22 看到开机标识变了，记 `HOST_REBOOTED`、动作 `Succeeded`；防火墙 `Confirmed`；8 组 06:34:05 全部 `Ready`（从发重启起 9 分 37 秒，从内核起来 2 分 7 秒）。

**agent 和 PVE 的开机批量启动撞车。** `pve-guests.service`（pve-manager `services/pve-guests.service`）是 `Type=oneshot`、`RemainAfterExit=yes`、`TimeoutSec=infinity`，`ExecStart` 是 `pvesh create /nodes/localhost/startall`，排在 `pve-firewall` 等之后；`cc-agent.service` 和它之间没有先后。agent 比 `startall` 早 3 秒起来，看到网关停着，当作「网关被停」去启动：12002（06:33:22，早于 `startall`）、12005、12008、12007 由 agent 启动成功，各记一条 `TENANT_GATEWAY_RESTARTED`，并计入防抖；12006、12004 两次和 `startall` 撞上，任务以 `VM … already running` 失败，`t2FJmK`、`ueNjDv` 因此短暂 `Degraded`（06:33:40 到 06:33:59）。`startall` 跳过已经在跑的那几台，网关仍全部先于工作 VM 起来。agent 只按单台 VM 的锁和活动任务判断「进行中」，看不出节点级的 `startall`。负责人定 agent 等 PVE 的批量启动做完，最多 10 分钟（04 第 4.7 节）。

**列任务接口（对照 pve-manager `PVE/API2/Tasks.pm`）。** `GET /nodes/{节点}/tasks` 的 `source` 取 `archive`（默认）、`active`、`all`；`typefilter` 是按任务类型精确比较；`since` 按任务的 `starttime`（墙上时间的秒）过滤；带 `vmid` 时没有 id 的任务（`startall`、`stopall`）被滤掉。活动任务里还没有结果的，`status` 填的是大写的 `RUNNING`。没有节点上 `Sys.Audit` 的只看得到自己的任务；agent 的角色有 `Sys.Audit`，看得到 root@pam 发起的 `startall`。

**活动任务的字段、控制台任务、VM 锁（对照源码，2026-12-13）。** ①pve-manager `PVE/API2/Tasks.pm`：列任务接口每一项有 `upid`、`node`、`pid`、`pstart`、`starttime`、`type`、`id`、`user`，结束的另有 `endtime`、`status`；`source=active` 的项来自活动任务文件，同样是这些字段。用 API 令牌发起的任务，`user` 拆成两半：`user` 是 `cc-agent@pve`，另有 `tokenid` 是 `agent`。②qemu-server `PVE/API2/Qemu.pm`：VM 的网页控制台两种都起一个类型为 `vncproxy`、`id` 为 VMID 的任务——`{vmid}/vncproxy`（noVNC）和 `{vmid}/termproxy`（xterm.js，worker 名也是 `vncproxy`）；`{vmid}/spiceproxy` 不起任务。节点的 Shell 是节点级任务，不带 VMID。③qemu-server `PVE/QemuServer.pm` 的 `lock` 取值：`backup`、`clone`、`create`、`import`、`migrate`、`rollback`、`snapshot`、`snapshot-delete`、`suspending`、`suspended`。用在 04 第 4.1 节「在等什么」。

### 2.16 宿主机 nat 表与 PVE 的关系（对照源码，2026-12-14）

为平台接入点的端口转发（04 第 14.4 节）核的。对照的是 git.proxmox.com 上 `pve-firewall`、`pve-network` 的最新源码；宿主机装的是 `pve-firewall` 6.0.9、`libpve-network-perl` 1.6.15，版本不完全相同，下面每一条在 M8 的预检里用 `iptables-save` 读回再核一次。

| 事实 | 出处 |
|---|---|
| pve-firewall 只写 `filter` 和 `raw` 两张表，用 `iptables-restore -T <表> -n`（`-n` 不清别的链）；只管理名字是 `PVEFW-…`、`tap…i…-IN/OUT`、`veth…`、`fwbr…`、`GROUP-…` 的链，另在 `INPUT`、`OUTPUT`、`FORWARD`、`PREROUTING` 里挂 `-j PVEFW-…`。从不碰 `nat` 表 | `src/PVE/Firewall.pm`：`iptables_restore_cmdlist`、`iptables_get_chains`、`get_ruleset_cmdlist`、`apply_ruleset` |
| `PVEFW-FORWARD`：先按连接跟踪丢 `INVALID`（除非开了 `nf_conntrack_allow_invalid`）、放行已建立的；经防火墙网桥的包（`physdev` 进出 `fwln+`）交给 `PVEFW-FWBR-IN`、`PVEFW-FWBR-OUT`，也就是各 VM 的规则；其余经宿主机路由的包不在这里处理，落到 `FORWARD` 链的缺省策略。宿主机防火墙选项里有 `policy_forward`（`ACCEPT`、`DROP`），我们不设 | 同上，`generate_std_chains` 前后；选项表 |
| 简单区域子网开 SNAT 时，SDN 生成的网络配置里是 `post-up iptables -t nat -A POSTROUTING -s <网段> -o <出口网卡> -j SNAT --to-source <地址>` 和 `post-up iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1`，`post-down` 各删自己那一条。应用 SDN、重载网络不会清 nat 表 | `src/PVE/Network/SDN/Zones/SimplePlugin.pm` |
| 所以：agent 在 nat 表里自己的链 `CC-AP` 和 `PREROUTING` 里的一条挂钩，不会被 pve-firewall 或 SDN 冲掉；转发后的包走 `FORWARD`，不经宿主机的入站规则；进接入点之前经 `PVEFW-FWBR-OUT`，受接入点的 VM 防火墙管 | 由上面三条推出 |

推不出来、要实测的：`-j CT --zone 1` 这条和「外面主动连进来、先在 0 号分区做了目的地址转换」的连接能否并用（04 第 14.2 节末尾，第 6.5 节 A10）。2026-12-14 沙箱已复现：能并用，同一条入站连接在 0 号分区（带目的地址转换）和 1 号分区各有一条记录；真机上仍要核。

**`iptables -S` 读回的写法（沙箱，iptables 1.8.11 legacy，2026-12-14）。** 按 04 第 14.4 节写入后读回是：

```
$ iptables -t nat -S CC-AP
-N CC-AP
-A CC-AP -d 203.0.113.121/32 -i vmbr0 -p tcp -m tcp --dport 20001:20240 -m comment --comment "cc:ap-dnat" -j DNAT --to-destination 10.221.1.2
$ iptables -t nat -S PREROUTING
-P PREROUTING ACCEPT
-A PREROUTING -m comment --comment "cc:ap" -j CC-AP
```

参数顺序和写入时不同（`-d` 排在 `-i` 前面），注释带引号。agent 比对时按这个写法生成期望值。`iptables-restore -T nat -n` 带 `-F CC-AP` 写同一份内容，重复执行结果不变。

**真机读回（R13 第 3 步之后，2026-12-15，负责人执行，只读）。** 接入点 `ap-1` 建好后，宿主机上 `iptables -t nat -S CC-AP; iptables -t nat -S PREROUTING` 的输出是：

```
-N CC-AP
-A CC-AP -d 203.0.113.121/32 -i vmbr0 -p tcp -m tcp --dport 20001:20240 -m comment --comment "cc:ap-dnat" -j DNAT --to-destination 10.221.1.2
-P PREROUTING ACCEPT
-A PREROUTING -m comment --comment "cc:ap" -j CC-AP
```

和沙箱里的写法逐字相同（只有公网地址不同）：链里只有一条 DNAT，`PREROUTING` 里只有 agent 的这一条挂钩，没有别人的规则。

**真机核对（R13 第 6 步，2026-12-15）。** 负责人在网页里重启 pve-firewall（节点 → 系统，09:55:30 到 09:57:48 之间）。到 10:01:36，agent 没有记 `ACCESS_FORWARD_RESTORED`。它每分钟读一次 `CC-AP` 链和挂钩，不对就写回并记这个事件。同一段时间里，从外面读 20007 的主机公钥（每分钟一次）和登录都正常。这和上面按源码核的「pve-firewall 不碰 `nat`」一致。重启那一两秒里连不连得上没有测到。

**负责人读回（2026-12-14 07:37 UTC，只读）。** `iptables -V`、`iptables-save -t nat`、`iptables-save -t raw`、两个 sysctl：

| 读到的 | 结论 |
|---|---|
| `iptables v1.8.11 (legacy)` | 宿主机的 `iptables` 是 legacy 后端。SDN 的 `post-up` 用的也是它；agent 写 `CC-AP` 用 `PATH` 里的 `iptables`、`iptables-restore`，和 SDN 一致。不另用 `nft` 写 |
| nat 表只有 `POSTROUTING` 里的 SNAT，`PREROUTING` 是空的 | 和源码推的一致：pve-firewall 没有碰 nat 表。agent 的挂钩会是 `PREROUTING` 里唯一的一条 |
| 两条 SNAT（`10.221.1.0/24`、`10.200.1.0/24`）各重复 3 次；raw 表 `-i fwbr+ -j CT --zone 1` 重复 6 次 | SDN 的 `post-up` 被执行了不止一次，而没有先执行对应的 `post-down`；什么时候会再执行一次没有核（R10 重启以来有过几次 SDN 应用）。按规则的写法推断重复无害：SNAT 第一条命中就结束；`CT` 遇到已经有连接跟踪的包直接跳过（推断，没有核内核源码）。这些规则是 PVE 的，agent 不清理、不比较。会不会一直涨下去，M8 期间再读一次比数量 |
| `net.ipv4.ip_forward = 0` | 全局的转发开关是关的。网关出网正常，说明转发靠的是各网卡自己的 `forwarding`：带网关的子网在网桥上开（第 2.1 节）。入站转发要求**进来的那块网卡**（`vmbr0`）的 `forwarding` 为 1。agent 不改任何转发开关：读到 `vmbr0` 或 `ccplat` 的 `forwarding` 不是 1，`AccessPointForwarded` 不做，原因 `ForwardingDisabled`（04 第 14.4 节） |
| `net.bridge.bridge-nf-call-iptables = 1` | 和源码一致（pve-firewall 打开它）。经网桥的包会过 iptables，第 6.5 节 A10 的复现要照此设置 |

**负责人第二次读回（2026-12-14，只读）。** 各网卡的 `forwarding`、`rp_filter`，和 SDN 生成的 `/etc/network/interfaces.d/sdn` 里的 `ip-forward`、`post-up` 行：

| 读到的 | 结论 |
|---|---|
| `forwarding`：`all` 0、`default` 0、`vmbr0` 1、`ccplat` 1、`gwout` 1 | 入站转发的前提成立：从 `vmbr0` 进来、转到 `ccplat`，回包从 `ccplat` 进来、转到 `vmbr0`，两头的开关都是 1。`vmbr0` 的 1 不是 SDN 设的（SDN 的文件里只有两张 VNet 的 `ip-forward on`），是 ifupdown2 给带地址的网桥设的（第 2.31 节，沙箱）；R10 重启后网关照常出网，说明它重启后仍是 1。agent 只读不改（04 第 14.4 节） |
| `rp_filter` 全部是 2（宽松） | 宽松模式只要求源地址经任何一块网卡可达；有默认路由，外面任意地址进来都过。不影响转发 |
| SDN 文件里两张 VNet 各一行 `ip-forward on`、一行 SNAT 的 `post-up`、一行连接跟踪分区的 `post-up` | 和源码一致（`SimplePlugin.pm`）。文件里各只有一行，内核里却各有 3 份：是 `post-up` 被重复执行，不是文件里写重了 |

**负责人第三次读回（R13 第 0 步，2026-12-15 03:45 UTC，只读）。** 同第一次的命令，加三块网卡的 `forwarding`、`rp_filter`。和前两次逐项相同：`iptables v1.8.11 (legacy)`；nat 表 `PREROUTING` 是空的，`POSTROUTING` 里两条 SNAT（`10.221.1.0/24`、`10.200.1.0/24`，`-o vmbr0`，`--to-source 203.0.113.121`）仍各 3 份；raw 表 `-i fwbr+ -j CT --zone 1` 仍是 6 份；`net.ipv4.ip_forward = 0`，`net.bridge.bridge-nf-call-iptables = 1`；`vmbr0`、`ccplat`、`gwout` 的 `forwarding` 都是 1，`rp_filter` 都是 2。结论：从第一次读回到现在，PVE 重复加的规则没有变多；接入点的前提（`PREROUTING` 里没有别人的规则、两头的转发开关是 1）不变。

**重复从哪来（对照源码，负责人第四次读回，2026-12-16）。** 每应用一次 SDN，两条 SNAT 各多一份，连接跟踪分区规则多两份；宿主机重启后回到各一份（分区规则两份：每个开了 SNAT 的子网各写一行同样的规则）。三处源码合起来就是这个结果：

- `pve-network` 的 `Zones/SimplePlugin.pm`：SNAT 是 `post-up iptables -t nat -A POSTROUTING …`，分区是 `post-up iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1`，都不先查规则在不在（没有 `-C`、不先 `-D`）。分区那行在每个开了 SNAT 的子网里各写一次，注释说「只加一次」，实际不是。
- `pve-manager` 的 `API2/Network.pm`：应用 SDN 后的节点重载（任务类型 `srvreload`）执行不带别的参数的 `ifreload -a`。
- `ifupdown2` 的 `_reload_default`：不带 `--diff` 时，`up` 排给新配置里所有自动启动的网卡，不只是改动过的；`ifreload_down_changed=0`（第 2.20 节，宿主机读回）时改动过的网桥也不先停，`post-down` 不执行。所以没改过的 `ccplat`、`gwout` 每次也重跑 `post-up`。

开一组、删一组、HostConfig 改 SDN，各是一次应用。核对：R10 重启（12-11）后到第一次读回之间有 2 次应用（12-13 删一组、开一组），读到 SNAT 各 3 份、分区 6 份；12-15 15:28 重启后有 9 次应用（删 8 组、开 `ag3HVE`），推算 SNAT 各 10 份、分区 20 份。负责人 12-16 读回（只读，`iptables-save -t nat | grep -- '-j SNAT' | sort | uniq -c`、`iptables-save -t raw | grep -c -- '--zone 1'`）：`10.200.1.0/24`、`10.221.1.0/24` 两条各 10 份（`-o vmbr0`，`--to-source` 是宿主机公网地址），分区规则 20 份，和推算一致。

影响：转发结果不变。SNAT 是终结动作，第一条命中就结束；`CT` 遇到已经带连接跟踪的包直接 `XT_CONTINUE`（内核 `net/netfilter/xt_CT.c`，`skb->_nfct != 0` 时跳过），它本身也不终结。代价是每个包多比几条规则、legacy 后端每加一条要重写整张表，几十份可以忽略。真正的隐患是：宿主机公网地址、出口网卡或某个 SNAT 网段一旦改了，新规则追加在后面，旧规则排在前面先命中，各组按旧地址出网，直到重启（09 第 5 节）。agent 照旧不碰、不比较这些规则（04 第 14.4 节）。

### 2.17 VM 防火墙规则里的端口段（对照源码，2026-12-14）

为接入点 VM 防火墙的入方向放行一段端口（04 第 14.2 节，第 6.5 节 B5）核的。对照的是 git.proxmox.com 上 `pve-firewall` 的最新源码（提交 `8381d96`，2026-11-20）；宿主机装的是 6.0.9，M8 上真机时读回接入点的 `GET …/firewall/rules` 再核一次。

| 源码 | 结论 |
|---|---|
| `parse_port_name_number_or_range`：逗号隔开的每一项是「数字:数字」（端口段，计 2）、单个数字（计 1）或 `/etc/services` 里的服务名；合计超过 15 报错；端口段前大后小报错 | 端口段只能写成冒号的 `20001:20240`。写成 `20001-20240` 会被当作服务名去查，校验报错 |
| 接口存规则时 `copy_rule_data` 原样保存 `dport`；`verify_rule` 只检查不改写；写进 `<vmid>.fw` 是 `-dport <原样>`，读回时按 `-dport (\S+)` 原样取出 | 读回的 `dport` 就是写进去的那个字符串，规则摘要不会因为 PVE 改写而变 |
| 生成 iptables 规则时，`dport` 只有一项就写 `--dport 20001:20240`；有多项才用 `-m multiport --dports` | 接入点的入方向规则在 iptables 里是一条 `-p tcp -m tcp --dport 20001:20240 -j ACCEPT`，第 6.5 节 A10 的复现照此写 |

### 2.18 root 的二次验证：`tfa.cfg`（负责人读回，对照源码，2026-12-14）

为 04 第 13 节第 25 项核的。负责人在 8006 上给 root@pam 加了一个 TOTP，然后在节点 Shell 里只读贴回：文件属性、`pvesh get /access/tfa/root@pam`，以及把所有字符串换成长度、只留键名和数字的文件结构。对照的是 git.proxmox.com 上 `proxmox` 仓库里 `proxmox-tfa` 的最新源码（`proxmox-tfa/src/api/mod.rs` 最近一次改动是提交 `5fd9b07`）。

| 来源 | 结论 |
|---|---|
| 读回：`-rw------- root www-data`，316 字节，05:48 UTC 写入；结构是 `{"users": {"root@pam": {"totp": [{"created", "description", "entry", "id"}]}}}`；`pvesh` 只列出一条 `type` 为 `totp` 的条目 | 配上以后文件是一个 JSON 对象 |
| `TfaConfig`：顶层是 `users`（以用户名为键）、`webauthn`、`u2f`，空的不写出来 | 按 `users["root@pam"]` 取。在全文里搜 `root@pam` 不准：`xroot@pam` 这样的别的用户也会命中 |
| `TfaUserData`：`totp`、`u2f`、`webauthn`、`yubico` 四个数组，可选的 `recovery`，另有 `totp-locked`、`tfa-locked-until` 两个锁定标记；空的都不写出来 | |
| `TfaEntry` 把 `TfaInfo`（`id`、`description`、`created`、`enable`）摊平到和 `entry` 同一层；`enable` 缺省为真，只有为假时才写出来 | 读回里没有 `enable`，就是启用的 |
| `TotpEntry` 没用来登录成功过时序列化成一个 `otpauth://` 字符串，成功过之后是 `{"totp": …, "last-count": …}` | `entry` 的形状会变，agent 不读它。读回时是字符串：加上以后还没有用 TOTP 登录成功过 |
| `methods.rs` 的 `delete_tfa`：删掉最后一个条目时，把这个用户从 `users` 里整个去掉 | 经网页或接口删，不会留下空的 `"root@pam": {}` |
| `challenge`：用户没有条目，或者条目全部停用而且没有恢复码，登录不要求第二步；有一个启用的 TOTP、U2F、WebAuthn、Yubico 条目，或者有恢复码，就要求 | `RootLoginProtected` 照此判断（04 第 4.7 节） |
| 恢复码是单独的一种条目（网页上「添加 → 恢复密钥」），只能有一组；加 TOTP 时不会顺带生成 | 读回里没有 `recovery`：这时 root@pam 没有 PVE 恢复码 |

### 2.19 克隆不带资源池、资源池成员、端口列表的报错（对照源码，2026-12-14）

为 M8-07（模拟的 PVE 补克隆不带 `pool`、一致性用例读回接入点）核的。对照的是 git.proxmox.com 上 2026-12-14 取的最新源码：qemu-server `2f13e34`、pve-access-control `7c6d0f0`、pve-common `54925b0`、pve-http-server `c6685e4`、pve-manager `3df84da`、pve-firewall `2afc316`。

| 源码 | 结论 |
|---|---|
| qemu-server `API2/Qemu.pm` 的 `clone_vm`：`pool` 可选，格式 `pve-poolid`；`my $pool = extract_param($param, 'pool')`；`check_pool_exist($pool) if defined($pool)`；最后 `add_vm_to_pool($newid, $pool) if $pool`。权限是 `/vms/{newid}` 上的 `VM.Allocate`，或带了 `pool` 时 `/pool/{pool}` 上的 `VM.Allocate` | 不带 `pool`：不查池、不进任何池，权限看 `/vms/<新 VMID>` |
| pve-access-control `verify_poolname`（`pve-poolid` 的校验）：`^[A-Za-z0-9\.\-_]+(?:/[A-Za-z0-9\.\-_]+){0,2}\z`，不合格 `die "pool name '…' contains invalid characters"`；超过三层 `nested too deeply` | 空串不合格 |
| pve-common `JSONSchema.pm` 的 `check_prop`：只对未定义的值放过可选参数，空串照常过格式校验，出错记为 `invalid format - <校验的报错>` | 显式传 `pool: ""` 在参数校验就失败：400 `Parameter verification failed.`，`errors.pool` 是 `invalid format - pool name '' contains invalid characters`，克隆不会开始 |
| pve-http-server `AnyEvent.pm` 的 `extract_params`：`application/json` 的请求体用 `decode_json`，其余按表单解析；`decode_urlencoded` 对 `key=` 因 `split` 丢掉末尾空段而得到未定义的值 | JSON 里的 `""` 是空串（会被拒），`null` 是未定义（等于没传）；表单里的 `pool=` 等于没传。agent 发的是 JSON，所以「不带」和「传空串」结果不同（04 第 14.7 节末尾「克隆请求」一行） |
| pve-manager `API2/Pool.pm`：`GET /pools` 不带 `poolid` 时每项只有 `poolid`（和可选的 `comment`）；带 `poolid` 时才有 `members`，可再用 `type=qemu` 只列 VM；`GET /pools/{poolid}` 还在，但已标为过时（不支持嵌套池），内部转调前者。权限都是 `/pool/<池>` 上的 `Pool.Audit` | 查一台 VM 在不在某个池，用 `GET /pools?poolid=<池>&type=qemu` 的 `members[].vmid`。R1 的录制（`testdata/pve-9.3.1/pools.json`）里池里有 VM，`GET /pools` 照样只有 `poolid`，一致；VM 列表里也没有 `pool` |
| pve-firewall `Firewall.pm` 的 `parse_port_name_number_or_range`：逗号多余报 `extraneous commas in list`；`数字:数字` 任一大于 65535 报 `invalid port '…'`，前大后小报 `backwards range 'a:b' not allowed, did you mean 'b:a'?`；单个数字大于 65535 报 `invalid port '…'`；其余当服务名查 `/etc/services`，查不到报 `invalid port '…'`；合计超过 15 报 `too many entries in port list (> 15 numbers)` | `20001-20240` 报 `invalid port '20001-20240'`（第 2.17 节说的「当作服务名」） |
| pve-firewall `API2/Firewall/Rules.pm` 的 `create_rule`：`verify_rule` 不带 `noerr`，第一处错误就以参数错误抛出；没给 `enable` 时记 `enable = 0`；`unshift` 到最前（第 2.9 节） | 端口写错是 400，`errors.dport` 是上一行的报错；读回的规则总带 `enable` |

模拟的 PVE 照此实现（`test/fakepve`）；服务名不模拟，模拟里一律当作查不到（agent 只发数字）。真机上读回接入点的用例在 `test/conformance` 的 `TestAccessPointReadBack`，接入点建好以后才跑得出结果。

### 2.20 `libpve-network-perl` 1.6.16 改了 SNAT 行的写法（真机，2026-12-16）

**现象。** 12-15 的计划内升级把 `libpve-network-perl` 从 1.6.15 升到 1.6.16。12-16 06:00 删 `Kdcj93`：两台 VM 删掉后，删 VNet 的 SDN 事务在 04 第 4.2 节第 5 步被 agent 自己挡下（「SDN dry-run diff changes a line naming "vmbr0", which this change does not touch」），连续 8 次后进 `Failed`。每次都是取锁、写入、预看、回滚，没有应用，宿主机网络没有变。

**负责人读回（只读）。** `dpkg -l` 是 1.6.16（包里没有 `changelog.Debian.gz`）。预看差异只有两处：`ccplat`、`gwout` 两段各把 SNAT 的 `post-up`、`post-down` 两行换掉，旧行是 `-s '10.221.1.0/24'`（`gwout` 是 10.200.1.0/24），新行去掉了单引号，其余字符相同；连接跟踪分区那两行没变。磁盘上的 `interfaces.d/sdn` 仍是 1.6.15 写的带引号的版本（修改时间 2026-12-15 04:35）。

**出处。** pve-network 提交 `3a2c5263`（2026-12-13，「tree-wide: escape any params in post-up/down/up commands」）把 `Zones/SimplePlugin.pm` 里写死的 `'$cidr'` 换成 `shell_quote($cidr)`，出口网卡和地址也过 `shell_quote`；普通网段里没有要引的字符，所以不再带引号。1.6.16 是否就是含这个提交的版本没有从包里核（包里没有更新记录），但读回的差异和这个提交的写法一致。

**影响。** 两种写法交给 shell 后是同一条 `iptables` 命令（ifupdown2 用 `shell=True` 执行钩子行，见下）。但升级后任何一次 SDN 应用的预看都带这两处改动，第 5 步都会拒绝：删组、开通新组、HostConfig 的 SDN 都卡住，直到有一次应用把文件重写成新写法。处理见 04 第 4.2 节第 5 步：钩子行改写后只差 shell 引号的成对改动不算改动。

**应用之后 `ifreload -a` 会怎样（容器实测，2026-12-16）。** 文件重写后 `ccplat`、`gwout` 两段的文本变了，要知道节点重载时 ifupdown2 会不会把这两张网桥停掉、删掉再建（那样接在上面的 VM 网卡会掉）。在 Docker 里装了 PVE 免订阅源的 `ifupdown2` 3.3.0-1+pmx14（和宿主机同一版本，校验了包的 sha256），照这两段写一张网桥，挂上 `tap`、`fwpr`、`veth` 开头的端口，只改引号后执行 `ifreload -a`：

- 只对它做 `up`：新写法的 `post-up` 各执行一次，没有执行任何 `post-down`；网桥没有被停或删（ifindex 不变），地址一直在，`tap…`、`fwpr…`、`veth…` 端口一直接着。什么都不改的对照组结果相同。
- 决定这一点的是 `ifupdown/ifupdownmain.py` 的 `_reload_default`：配置项 `ifreload_down_changed` 为 0 时，内容变了的网桥（不是 VXLAN、VLAN）不进 down 列表。包里带的 `ifupdown2.conf` 设的是 0，代码缺省是 1。设成 1 再试：旧的 `post-down` 执行一次，网桥被删掉重建，外加的端口全部掉了。
- `addons/bridge.py` 的 `_add_ports` 在 `up` 时摘掉不在 `bridge_ports` 里的端口，名字匹配 `bridge-ports-condone-regex`（缺省 `^(tap|veth|fwpr)`）的除外。PVE 给 VM 接的是 `tap…i…`、`fwpr…p…`，在豁免之内。
- 每次重载都重跑 `post-up`、不先跑 `post-down`，所以每应用一次 SDN，nat 表的 SNAT、raw 表的分区规则就多一份。第 2.16 节读到的重复由此而来。
- 负责人读回（2026-12-16，只读）：宿主机 `/etc/network/ifupdown2/ifupdown2.conf` 第 81 行是 `ifreload_down_changed=0`；`dpkg --verify ifupdown2` 没有输出、退出码 0（配置文件没改过）；`policy.d` 是空目录。所以宿主机上的重载照上面「只做 `up`」的结果走。

**R3 为什么没被挡（对照源码，2026-12-16）。** R3 建 `ccplat`、`gwout` 时，新加的 SNAT 行同样带 `vmbr0`，当时的检查（agent `e69fbd4`，连上下文行都查）却放过了。原因在 PVE 的预看，不在 agent：

- 预看接口（`API2/Network/SDN.pm` 的 `dry-run`）用 `compile_running_cfg(1)` 拼出待应用的整份配置，交给各区域插件生成 `interfaces.d/sdn`，再用 `diff -b -N -u` 和磁盘上的文件比。
- 简单区域的 `Zones/SimplePlugin.pm` 里，`generate_sdn_config` 收到的 `$subnet_cfg` 参数没有用，子网是自己用 `PVE::Network::SDN::Vnets::get_subnets($vnetid, 1)` 取的；第二个参数 1 表示读**已应用**的配置（`sdn/.running-config`）。网关地址、`ip-forward`、SNAT 和连接跟踪分区的 `post-up` 都在这个子网循环里生成。2026-07 的版本（`304989c`）和当前最新版都是这样；宿主机装过的 1.6.15、1.6.16 按此推断相同，没有从包里核。
- 应用时 `commit_config` 先写 `.running-config`，节点重载再按它生成文件，这时新子网的行才出现。

所以预看里看不到待应用的子网带来的行：R3 时两个子网是新建的，预看里这两段只有 `auto`、`iface` 和网桥参数，差异里没有 `vmbr0`；应用后的文件才有 SNAT 行。反过来，已应用的子网每次预看都按当前版本的写法重新生成，12-16 删 `Kdcj93` 时 1.6.16 的新写法和磁盘上 1.6.15 写的文件一比，就成了改动（上面「现象」）。影响和处理见 04 第 4.2 节第 5 步；`test/fakepve` 的预看已照此校正。

### 2.21 经 Guest Agent 跑长命令（对照源码，2026-12-17）

为「开通时给工作 VM 装环境」（`docs/proposals/work-software.md`）核的。对照的是两个仓库的主干，不是真机上装的那一版 qemu-server，也不是 Ubuntu 24.04 镜像里那一版 qemu-ga；下面每一条在沙箱里按实际版本再核一遍之前，都只算「源码已核，实验待核」。

| 事实 | 依据 |
|---|---|
| `guest-exec` 没有超时，qemu-ga 从不主动杀它起的进程。agent 这边等不等、等多久，都不影响 VM 里的进程继续跑 | QEMU `qga/commands.c`：全文件没有定时器；`guest_exec_child_watch` 只记退出状态 |
| 一个命令的结果只能取一次。`guest-exec-status` 看到进程已结束，返回结果后立即把这条记录从表里删掉；同一个进程号再问，报 `PID … does not exist` | `qmp_guest_exec_status` 结束分支里的 `QTAILQ_REMOVE` 和 `g_free` |
| 结束了但没人来取的命令，记录和它捕获的输出一直留在 qemu-ga 的内存里，没有清理 | 同上：删除只有上面那一处 |
| 标准输出、标准错误各自最多留 16 MiB（`GUEST_EXEC_MAX_OUTPUT`），超过的丢掉并标 `truncated`，进程不受影响 | `guest_exec_output_watch` |
| 开了捕获输出时，「已结束」要求进程退出**并且**两个输出管道都已关闭。命令起了后台子进程、子进程还拿着这两个管道，`exec-status` 就一直是没结束 | `finished &= gei->out.closed && gei->err.closed` |
| PVE 调 `guest-exec` 时总是开捕获输出，调用方关不掉 | qemu-server `PVE/QemuServer/Agent.pm` 的 `qemu_exec`：`'capture-output' => JSON::true` |
| PVE 每次 `agent/exec`、`agent/exec-status` 之前先发一次 `guest-ping`，超时 3 秒；随后的 `guest-exec`、`guest-exec-status` 用默认超时 5 秒。超时的报错形如 `… qga command 'guest-ping' failed - got timeout` | `Agent.pm` 的 `agent_cmd`、`qga_check_running`；`PVE/QMPClient.pm` 的 `cmd` |
| 经 PVE 再取同一个进程号：PVE 自己不记进程号，原样转给 qemu-ga；qemu-ga 回的错由 `check_agent_error` 包成 `Agent error: <qemu-ga 的描述>` 抛出，接口出错返回，正文就是这一句。按第 2.25 节实测的描述，是 `Agent error: PID ld does not exist`（2026-12-17 补，04 第 13 节第 28 项） | `PVE/API2/Qemu/Agent.pm` 的 `exec-status` 只调 `qemu_exec_status`；`Agent.pm` 的 `qemu_exec_status`、`agent_cmd`、`check_agent_error`；`QMPClient.pm` 的 `cmd` 把 qemu-ga 的错作为 `{error}` 交回，不在那里抛出 |

由此得出的做法（方案第 3 节）：

- 安装不能做成「发一条 `exec`，然后一直等 `exec-status`」。agent 在取到结果之后、落盘之前被杀，结果就再也取不回来；等待期间每 200 毫秒问一次，一项装 15 分钟就是几千次请求，每次还带一次 `guest-ping`。
- 改成「启动后立即返回，之后用短命令查」：启动的那条命令把安装放到后台，后台进程的标准输入、输出、错误都改指到 VM 里的文件，不拿着 qemu-ga 的管道。
- 超时在 VM 里用 `timeout` 管；agent 自己的时限只是兜底。
- 输出写进 VM 里的日志文件，不经 qemu-ga 捕获，所以 16 MiB 的上限碰不到。

**实验已核**（2026-12-17，第 2.25 节）：上表前五条在 Ubuntu 24.04 的 qemu-ga 8.2.2 上都复现了；PVE 那两条只对照了源码，实验没有经过 PVE 的接口。`test/fakepve` 的 `exec-status` 现在能反复取同一个结果，和真的不一样，实现时改成取一次就删。

### 2.22 Claude Code 的安装方式（官方文档，2026-12-17）

读的是 `code.claude.com/docs/en/setup`。没有在工作 VM 里试过。

| 项 | 内容 |
|---|---|
| 系统要求 | Ubuntu 20.04 以上；内存 4 GB 以上（工作 VM 正好 4 GiB，是下限）；x64；要能上网；使用地要在 Anthropic 支持的国家和地区内 |
| 官方推荐的装法 | `curl -fsSL https://claude.ai/install.sh | bash`，后面可以跟 `-s stable` 或 `-s <版本号>`。装到当前用户的 `~/.local/bin/claude` 和 `~/.local/share/claude/versions/`，自己在后台更新 |
| npm | `npm install -g @anthropic-ai/claude-code@latest`，要 Node.js 18 以上。npm 包装的是同一个原生程序（按平台的可选依赖加一个安装后脚本），装好的 `claude` 本身不调用 Node。文档写明不要用 `sudo npm install -g` |
| apt | 有签名的软件源 `https://downloads.claude.ai/claude-code/apt/stable`，签名密钥 `https://downloads.claude.ai/keys/claude-code.asc`，指纹 `31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE`。装到系统目录，不自己更新，随 `apt upgrade` |
| 核对 | `claude --version` 打印版本号 |
| 完整性 | 每个版本有 `manifest.json` 和对它的 GPG 签名（2.1.89 起）；Linux 的程序本身没有签名，apt 的由软件源签名保证 |

容器里试过（`ubuntu:24.04` 的 amd64 镜像，root，2026-12-24）：官方安装命令装得上，装的是 2.1.358；但装完 `~/.local/bin` 不在 root 的 PATH 里，新开的登录 shell 找不到 `claude`，安装程序自己也提示要加一行 `export PATH="$HOME/.local/bin:$PATH"`。经 npm 装的在 `/usr/local/bin`，没有这个问题。

对我们有影响的两点：出口 IP 所在地不在支持范围内的组，装得上也用不了，这要看给这一组分的代理；登录要租户自己的账号，平台不替他登录，也不往 VM 里放任何凭据。

**没核的**：Ubuntu 24.04 软件源里 `nodejs` 的版本（记忆里是 18.19，够 npm 包的要求，但 18 这条线上游已经不维护）；经网关的透明代理装 Node 和 Claude Code 实际要多久、下载多少。

### 2.23 Meridian 的安装方式（项目文档，2026-12-17）

读的是 `github.com/rynfar/meridian` 主干上的 `README.md`、`package.json`、`docs/deployment.md`、`docs/configuration.md`（后一份没读全）。没有装过，下面都是文档和包描述里写的，不是实测。

| 项 | 内容 |
|---|---|
| 是什么 | 一个跑在本机的接口转接程序：对外给出 Anthropic Messages、OpenAI Chat Completions 等接口，请求经 Anthropic 的 Agent SDK 走登录的 Claude 订阅账号。MIT 许可 |
| 装法 | `npm install -g @rynfar/meridian`。仓库里另有 Dockerfile、Nix、Homebrew；没有 curl 的安装脚本 |
| 版本 | 主干的 `package.json` 写 1.98.0；README 里举的是 1.74.0。npm 上当前是哪一版没查 |
| Node | `engines` 写 `>=22` |
| 依赖 | `@anthropic-ai/claude-agent-sdk`、`@anthropic-ai/claude-code`（`^2.1.322`）、`libsql`、`ajv`、`zod` 等。**Claude Code 是它的依赖**，`postinstall` 还会跑 `@anthropic-ai/claude-code/install.cjs`，失败时只打一行「skipped」不报错 |
| 装出来的命令 | `meridian`、`meridian-bookkeeping`、`claude-max-proxy`（后者同 `meridian`）。包自己不提供 `claude` 命令 |
| 启动 | `meridian`。缺省听 `127.0.0.1:3456`；`MERIDIAN_HOST`、`MERIDIAN_PORT` 可改 |
| 登录 | README 的顺序是 `npm install -g`、`claude login`、`meridian`。没有浏览器时：`meridian profile add <名字> --headless`（打印一个网址，贴回一段代码），或 `meridian profile add <名字> --oauth-token`（令牌来自 `claude setup-token`） |
| 看状态 | `meridian status`：按 `MERIDIAN_HOST`、`MERIDIAN_PORT` 去看，没有在跑时退出码 1。`GET /health`、`/livez`、`/readyz` 不要接口密钥。`/health` 在某些情况下回 503 |
| 接口的认证 | 2026-12-21 补读 `docs/configuration.md`。**缺省没有认证**：`MERIDIAN_API_KEY` 没设时谁连得上谁就能用。设了之后，接口和管理用的路径要带一样的值，`x-api-key` 或 `Authorization: Bearer` 都行；`/`、`/health`、`/livez`、`/readyz` 不要密钥；`GET /callback` 也不在密钥后面。2026-12-22 在沙箱里实测（1.100.0，没登录账号）：设了之后，`/v1/*`、`/messages`、`/settings*`、`/profiles*`、`/plugins*`、`/telemetry*`、`/metrics` 等不带密钥或密钥不对都回 401。**不带密钥能到的**：`/`、`/livez`、`GET /login`（填密钥的页面）回 200；`/health`、`/readyz` 没登录账号时回 503，`/health` 里看得到 Meridian 的版本和上游的状态；`/callback` 回 410 |
| 落盘 | 配置在 `~/.config/meridian`（含各账号的目录），会话在 `~/.cache/meridian`，Claude 的凭据和记录在 `~/.claude` |
| 做成服务 | 文档里只有 Nix 的 Home Manager 模块和 macOS 的启动脚本；给 npm 装法的 systemd 服务文件没有 |

对我们有影响的：

- Node 要 22 以上，Ubuntu 24.04 自己源里的多半不够（没核），所以 `nodejs` 这一项用官方压缩包。
- 单独不装 Claude Code 这一项，Meridian 也会把它的 npm 包带进来。
- 它只听本机，而租户经接入点拿不到端口转发，所以只能在工作 VM 里面用。M13 起可以经服务网址从外面用（08 第 5.20 条）：要它听 `0.0.0.0`，并且一定要设 `MERIDIAN_API_KEY`。
- 真的转发请求要先登录账号，这一步平台不做。

实测见第 2.25 节。

### 2.24 在 `ag3HVE` 的工作 VM 里手动装 Node 和 Meridian（负责人，真机，2026-12-17）

方案 `docs/proposals/work-software.md` 的 M10-00。负责人经接入点登进 `ag3HVE` 的工作 VM 自己装的，下面是他报的结果，输出没有贴回。

| 项 | 结果 |
|---|---|
| Node 和 npm | 用 NVM 装的最新版，成功。没有用方案第 14.3 节那段官方压缩包的命令 |
| Meridian | `npm install -g @rynfar/meridian @anthropic-ai/claude-code --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code`，成功。Claude Code 也一起装成了全局包 |
| 曲折 | 要带 `--allow-scripts`，不带装不成 |

由此可以当成事实的只有一条：**经这一组真的代理，NVM、Node、npm 仓库、Meridian 和它带的依赖都下得到、装得上。**

**`--allow-scripts` 的来由**（Claude Code 官方文档 `troubleshoot-install` 的「Fix an npm 12 install」一节，2026-12-17 读的）：npm 12 起默认跳过包的安装脚本，安装照样显示成功，只是脚本没跑；放行的写法是 `--allow-scripts=<包名,…>`，或者写进用户的 npm 配置（`npm config set "allow-scripts=…" --location=user`）。文档还说 12.0.x 有别的问题，建议升到 12.1 以上。Meridian 的 `postinstall` 会去跑 Claude Code 的安装程序（第 2.23 节），所以两个包名都要放行。Node 自带的 npm 还是 11（24.24.0 和 26.15.0 带的都是 11.21.3，`nodejs.org/dist/index.json`），负责人撞上 npm 12 是因为把 npm 升到了最新（见下）。

**负责人贴回的只读输出**（2026-12-17，同一台工作 VM，以 root 执行 `dpkg -s libatomic1 | head -3; node -v; npm -v`）：

| 项 | 输出 |
|---|---|
| `libatomic1` | `package 'libatomic1' is not installed and no information is available` |
| `node -v` | `v24.24.0` |
| `npm -v` | `12.2.3` |

由此得到的：

- **amd64 的工作 VM 里也没有 `libatomic1`。** 这台 VM 是用工作模板（Ubuntu 24.04 amd64 云镜像）开的，之后只手动装过东西，没有卸过包，所以模板里本来就没有。官方的 26.15.0（x64 也依赖 `libatomic.so.1`，第 2.25 节）在真机上不先装这个包就起不来；`nodejs` 安装项里先装它的那一步是必须的。
- 24.24.0 在没有这个包的 VM 里能跑，说明它的程序不依赖 `libatomic.so.1`（NVM 装的就是官方的程序）。这条是推断，没读它的 ELF。依赖是从哪一版开始有的没查。
- NVM 装的是 24.24.0，是上一条 LTS 线（Krypton）的最新版，不是 `dist/latest` 的 26.15.0（第 2.25 节）。两版同一天（2026-12-07）发布。自动安装取的会比这台 VM 上的新一个大版本；Meridian 要求 Node 22 以上，在 26.15.0 上沙箱里装过、起来过。
- 24.24.0 自带的 npm 是 11.21.3，这里是 12.2.3：负责人手动装时把 npm 升到了最新。和 `nodejs` 安装项里 `npm install -g npm@latest` 那一步的结果相同（沙箱里也是 12.2.3）。

还不知道的：Meridian 在这台 VM 里有没有起来过；用了多久、占多少磁盘和内存（沙箱里的数在第 2.25 节）。

NVM 的装法和压缩包不一样的地方（按 NVM 通常的做法写的，没在这台 VM 里核）：

- 装在用户自己的目录里（root 是 `/root/.nvm`），`node`、`npm` 和全局装的命令（`meridian`）都在 `…/versions/node/<版本>/bin` 下面。
- 这个目录是靠 `~/.bashrc` 里加的几行进 `PATH` 的，只有交互的 shell 会走到。安装步骤里跑脚本的 shell、systemd 的服务、定时任务都不是交互的，在它们里面 `node`、`meridian` 找不到，除非先执行 `. ~/.nvm/nvm.sh`。
- 全局装的包跟着 Node 的版本走：用 `nvm` 换一个版本，`meridian` 就不在了，要重装。
- 「最新版」不固定，今天和明天装的不一样。

### 2.25 安装实验：Guest Agent、安装壳、Node 和 Meridian（沙箱，2026-12-17）

方案 `docs/proposals/work-software.md` 的 M10-01。环境、脚本和每一步的输出在 `docs/reference/install-lab/`。

**和真机不一样的三处**：客户机是 arm64（真机 amd64）；直接出网，没有经网关的透明代理；直接连 Guest Agent 的套接字，没有经过 PVE 的接口（调用参数照 PVE 的写法）。经真的代理装得上这一条由第 2.24 节补上。

**经 Guest Agent 跑命令**（Ubuntu 24.04.5，qemu-ga 8.2.2）：

| 事实 | 实测 |
|---|---|
| 结果只能取一次 | 第二次问同一个进程号：`GenericError: PID ld does not exist`（报错里的进程号印成了 `ld`，是这一版 qemu-ga 的格式串写错了） |
| 结束了没人取，结果一直留着 | 20 秒后去取，还在 |
| 没人问也照样跑 | 发出后不再问，15 秒的命令自己跑完 |
| 后台子进程拿着输出管道，就不算结束 | 父进程已退出，`exited` 仍是假，直到子进程结束 |
| 用 `setsid` 并把三个文件描述符都改指以后 | 启动的那条命令 1 秒内显示已结束，后台的照常跑完 |
| 经 Guest Agent 起的进程的环境 | root；umask 0022（Alpine 上是 0077）；当前目录 `/`；**没有 `HOME`**；`PATH` 是 `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/snap/bin`；`LANG=C.UTF-8`；`/bin/sh` 是 dash |
| 镜像里有的工具 | `timeout`、`setsid`、`flock`、`python3`、`sha256sum`、`curl`、`tar`、`xz`、`gpg` 都有 |
| 首次开机后的 dpkg 锁 | cloud-init 做完时锁是空的；`apt-daily` 和 `apt-daily-upgrade` 的定时器排在十几个小时以后（时间是随机的）。没撞上锁，但撞得上，脚本里用 apt 仍然带 `DPkg::Lock::Timeout` |

**安装壳的原型**（`wrap.py`，不带安装项时 1.6 KiB）：

| 情形 | 结果 |
|---|---|
| `start` | 0.5 秒内返回 `started`；紧接着再发一次返回 `running`，只有一份在跑 |
| 装完 | `status` 返回 `done`；再发 `start` 直接返回 `done`，不重跑 |
| 脚本退出码 7 | `failed`，`stage` 为 `script`，带日志末尾 |
| 脚本成功、核对命令失败 | `failed`，`stage` 为 `verify` |
| 超时 | 到点返回 `timeout`（退出码 124）；脚本起的孙进程也被杀掉了 |
| 安装程序留下常驻进程 | 锁照样放开，下一项能启动。前提是运行脚本时关掉锁的文件描述符 |
| 脚本第一行是 `#!/bin/bash` | 按 bash 执行；`HOME=/root`、当前目录 `/root` |
| 安装中途重启 VM | `status` 返回 `absent`；再发 `start` 重新跑；之前装完的项仍是 `done` |

**正式的壳**（`internal/guest` 生成，M10-04；`goshell.sh`，`run-logs/13`）。不带安装项时 `start` 2.5 KiB、`status` 1.4 KiB。壳本身的行为另在 Ubuntu 24.04 的容器里逐条测（`make test-install-shell`，06 第 3 节）；这里只核经 Guest Agent 才看得到的：

| 情形 | 结果 |
|---|---|
| `start`，脚本在后台睡 20 秒 | 经 Guest Agent 0.1 到 0.6 秒显示已结束，回 `started`；紧接着再发回 `running`；20 秒后 `status` 回 `done`，再发 `start` 回 `done`，日志里只启动过一次 |
| 文件的权限 | `/var/lib/cc-install`、`/var/log/cc-install` 是 0700，日志 0600，都属 root |
| 安装中途硬重置 VM（QEMU `system_reset`，相当于断电） | `status` 回 `absent`；再发 `start` 整项重跑，跑完回 `done` |
| 硬重置时还没写回磁盘的文件 | **会丢**。第一次试时脚本建的标记文件和日志的前几行都没了（脚本里加 `sync` 之后才留下）。状态文件同理：刚写完就断电的话可能丢掉或是空的，`status` 读成 `absent`，结果是这一项整项重跑，所以对设计没有影响，安装项的脚本本来就要求能重复执行 |

壳后来为经 PVE 发送改成全 ASCII（M10-05：两处注释里的 `§` 换成 `section`，只动注释），2026-12-17 照同样的步骤在新起的沙箱 VM 里重跑了一遍（`run-logs/14`）：上表各项的结果相同，只有用时不同。这一轮仍是直接连 Guest Agent 的套接字，没有经过 PVE 的接口（04 第 13 节第 28 项）。

**Node**（`items/nodejs.sh`）：

| 事实 | 实测 |
|---|---|
| 官方的 Node 程序依赖 `libatomic.so.1` | x64 和 arm64 的 26.15.0 都是（读的 ELF 动态段）。arm64 的云镜像里没装 `libatomic1`，`node` 报 `error while loading shared libraries`。amd64 的工作 VM 里也没有（`ag3HVE`，第 2.24 节）。脚本里没有就装 |
| `tar` 以 root 解到 `/usr/local` | 不加 `--no-same-owner` 时，`/usr/local/bin`、`/usr/local/lib` 的属主被改成压缩包里的 1001 |
| 自带的 npm | Node 26.15.0 带的是 npm 11.21.3；`npm install -g npm@latest` 后是 12.2.3 |
| `dist/latest` 指的是哪一版 | 2026-12-17 是 26.15.0，它同时是最新的 LTS（Lithium）。另有 24.24.0（上一条 LTS 线 Krypton，同一天发布）和 27.0.0 的 alpha 版（2026-12-09），都不在 `dist/latest`（`nodejs.org/dist/index.json`）。脚本取文件名的写法只认 `node-v<数字和点>-linux-…`，alpha 版的文件名（`node-v27.0.0-alpha.0.3.0-linux-x64.tar.gz`）对不上，即使哪天出现在那里也不会被选中，脚本会失败而不是装上它（用这两个文件名试过） |
| 用时、下载、磁盘 | 19 秒；76 MB（含 `apt-get update` 和 `libatomic1`）；266 MB |

**Meridian**（`items/meridian.sh`，npm 12.2.3）：

| 事实 | 实测 |
|---|---|
| 以 root 全局安装 | 带 `--allow-scripts` 成功：`@rynfar/meridian` 1.98.0、`@anthropic-ai/claude-code` 2.1.351，共 110 个包 |
| 装出来的命令 | `/usr/local/bin` 下有 `meridian`、`claude`、`claude-max-proxy`、`meridian-bookkeeping`。`meridian --version`、`claude --version` 都能用 |
| 没登录时起不起得来 | 起得来，1 秒内听上 `127.0.0.1:3456`。日志里提示要 `claude login` |
| `meridian status` 的退出码 | 没在跑是 1；在跑是 0（没登录时显示 `Offline`，退出码仍是 0） |
| 没登录时各接口 | `/livez` 200；`/health` 503（`unhealthy`）；`/readyz` 503（`no profiles configured`）；`/` 200；`/v1/models` 200 |
| 它找 Claude Code 的办法 | 日志写 `Claude executable: /usr/local/bin/claude (resolved via path-lookup)`：用的是 `PATH` 里的那一个 |
| 内存 | 进程常驻约 116 MiB；系统已用内存多约 45 MiB |
| 终端里的登录 | `meridian profile add <名字> --headless` 打印一个 `claude.com` 的授权网址，等着贴回代码。没用账号，只看到这一步 |
| 落盘 | 起一次会在 `HOME` 下建 `.claude`、`.cache/meridian`；npm 的下载缓存 315 MB。脚本里用临时的 `HOME` 起、装完清缓存，`/root` 下只多一个空的 `.npm` |
| 用时、下载、磁盘 | 39 秒；267 MB；582 MB（清掉缓存之后） |

两项合计：约 1 分钟，下载约 343 MB，占磁盘约 850 MB，查进度 14 次。**这是直接出网的数字**，经代理多半更慢，流量相同。

装完后 sshd 仍然不允许密码登录，SSH 主机密钥没动。

**还没核的**：经真的代理的用时；经 PVE 接口这一层的行为（实现时对着真机核）；登录账号之后真的转发请求（方案第 14.1 节第三层，要账号）。前两条由第 2.26 节补上。

### 2.26 第一组带安装项的开通（真机，R14，2026-12-17）

M10-08。控制面和 agent 都是 `e47a76d`（agent 结构修订号 3，升级记录在 `TODO-owner.md`）。开的是 `yw492X`：号位 2，工作 VM 11002（模板 `work-2026.12.1`），网关 12002（`gw-2026.12.4`），出口 1.2.4.155；选 `nodejs`、`meridian`，都是修订号 1，就是仓库带的那两份。下面的时刻是 UTC 2026-12-18，本地是 12-17 晚上。

| 时刻 | 事 |
|---|---|
| 05:45:55 | `POST /api/v1/tenants`，当场调度 |
| 05:45:56 到 05:46:24 | `Admitted` 到 `GatewayConfigured` |
| 05:47:30 | `ProxyVerified` |
| 05:47:38、05:47:58、05:48:01 | `WorkCreated`、`WorkBooted`、`WorkVerified` |
| 05:48:01 到 05:48:50 | `WorkSoftwareInstalled`：`nodejs` 20 秒，`meridian` 22 秒；其余是两项之间查进度的间隔和装完后的探测 |
| 05:48:53 | `TENANT_READY`，交付 |

从提交到交付 2 分 58 秒，安装这一步 49 秒。

| 事实 | 实测 |
|---|---|
| 经 PVE 的接口发安装壳 | `agent/exec` 带 `input-data`（全 ASCII 的壳加脚本）收下了；`work-install-start` 都在 30 秒的硬超时之内显示已结束，`nodejs` 启动后第 1 秒的状态就是在装 |
| 经网关的透明代理装 | 两项都是一次装成，没有失败、没有重试。和沙箱直接出网时（19 秒、39 秒，第 2.25 节）差不多或更快；沙箱是另一台机器上的 arm64 虚拟机，两边的数字不能拿来算代理的开销 |
| amd64 上的 `libatomic1` | 模板和 `ag3HVE` 是同一个，里面没有它（第 2.24 节），`nodejs` 的脚本没有它就用 apt 装；核对命令 `node --version` 过了，说明装上了。apt 也是经这一组的代理出去的 |
| Meridian 起得来 | `meridian` 的脚本起一次、等 `/livez` 回 200 再停掉；这一项是 `Done`，就是起来过 |
| 主机公钥 | 装完后的探测比对 ed25519 主机公钥，没变（变了这一步会以 `hostKeyChanged` 失败，不交付） |
| 代理上的流量 | 负责人 06:00:02 读的（`pvesh get …/status/current`，两台都是开机以来，都没重启过：`uptime` 744、843 秒，对上 05:47:38、05:45:59 开机）。工作 VM 收 508,773,167 字节、发 1,479,869 字节。网关外侧网卡收 510,867,863、发 4,565,021；内侧网卡和工作 VM 的数字一样、方向相反，工作 VM 的流量全经网关。网关外侧只能往代理发（04 第 5.5 节），所以外侧网卡就是这一组在代理上的流量：**下行约 511 MB，上行约 4.6 MB**，其中网关自己的（开机、验代理、十几分钟的健康检查）约 2.1 MB、3.1 MB。工作 VM 的 509 MB 几乎都是两项安装下的，比沙箱量的合计 343 MB 多约 170 MB，没有拆开多在哪（沙箱是 arm64，压缩包和 apt 的索引都不同；这里数的是网卡上的字节，含包头）。下载都在安装的 42 秒里，平均至少约 12 MB/s |
| PVE 给的 `netin`、`netout` | 按 VM 的方向算，`netin` 是 VM 收到的（工作 VM 的大；网关内侧和它两两对调）。`status/current` 里按网卡分开给，顶层是各网卡之和（网关的两块网卡相加正好等于顶层） |
| 经 PVE 调 Guest Agent 的次数 | 宿主机 pveproxy 访问日志里对 VMID 11002 的 `agent/*`：`exec` 17 次、`exec-status` 50 次，全是 200；`ping` 回 500 有 8 次、回 200 有 2 次。日志里还混着 12-17 10:50 用过同一个 VMID 的上一组 `SsTajK`（不带安装项，已删），两组没分开数，所以这一组最多是这些。`ping` 回 500 是 qemu-ga 还没起来；这一组最后一次 500 在 05:47:53，05:47:55 回 200，`WorkBooted` 05:47:58 |
| 控制面看到的进度 | 05:46:14 到 05:48:01 之间，控制面镜像里这一组一直是阶段 `Pending`、十步都是 `NotEvaluated`，05:48:05 一下子九步都做完。agent 第一轮把能做的步骤一口气做完才发布状态（方案 `docs/proposals/step-progress.md`，已改为做完一步就发布，08 第 7.22 条） |
| 交付之后 | 对 11002 的最后一次 `exec` 是 05:48:50（装完后的探测），最后一次 `exec-status` 是 05:48:53（取它的结果），同一秒交付；到 06:00:02 读日志时再没有一次。控制面也没有收到这一组的事件 |

**还没核的**：

- 查进度的调用连着发几百次：没走到。两项都在 20 秒上下装完，按 agent 每 5 秒查一次，查进度的调用只有几十次。要等装得久的项（十几分钟）才走得到，到时看 pveproxy 的日志。
- 装上的版本、从接入点登进去看 `node`、`npm`、`meridian`、`claude`：这一组还没有登记公钥（`access.state` 是 `NoKey`）。版本记在 VM 里 `/var/log/cc-install/` 的日志里，交付后 agent 不读。
- 同一个进程号第二次取结果，经 PVE 返回什么：真机上没有触发（agent 不会去取第二次），只对照了源码（第 2.21 节）。

### 2.27 一轮做完一步就发布、条件时间（真机，2026-12-18）

M10-09（08 第 7.22 条）和 `lastTransitionTime` 的修复（`6877ba9`）上真机后的核对。下面的时刻是 UTC 2026-12-18，本地是 12-17 晚上。控制面和 agent 都升到 `80a0ce9`：06:58:57 备份（`cc-backup-20261218T065857Z-e5.tar.age`），控制面换上后连上；07:00:24 发起 agent 升级，07:00:32 确认，用时 8 秒。升级后宿主机 `Ready`，防火墙 `Confirmed`，`ag3HVE`、`yw492X` 都还是 `Ready`。

07:00:58 开测试组 `a4UGqS`（号位 3，不带安装项，备注「M10-09 test」），每 2 秒读一次控制面上的组详情：

| 控制面看到的时刻 | 已做完的步骤 | 正在做的那一步 | 这一步做完的事件 |
|---|---|---|---|
| 07:01:06（开始读） | 4 | `GatewayConfigured` 「进行中」 | 07:01:27 |
| 07:01:29 | 5 | `ProxyVerified` 「进行中」 | 07:02:34 |
| 07:02:35 | 6 | `WorkCreated` 「进行中」 | 07:02:40 |
| 07:02:42 | 7 | `WorkBooted` 「进行中」 | 07:02:59 |
| 07:03:00 | 8 | `WorkVerified` 「进行中」 | 07:03:03 |
| 07:03:04 | 10，`Ready` | — | 07:03:03 交付 |

| 事实 | 实测 |
|---|---|
| 控制面看到进度 | 每一步做完后，控制面在下一次读（2 秒内）就看到了；正在做的那一步是 `InProgress`，阶段是 `Provisioning`。R14 的 `yw492X` 在同样的位置有两分钟一直是 `Pending`、十步都没开始（第 2.26 节） |
| 条件的时间 | 十个步骤条件的 `lastTransitionTime` 和各自的 `TENANT_STEP_DONE` 事件逐秒相同（07:01:00、07:01:02、07:01:03、07:01:03、07:01:27、07:02:34、07:02:40、07:02:59、07:03:03、07:03:03），不再都是同一秒 |
| 开通用时 | 提交到交付 2 分 6 秒。`yw492X` 前九步用了 2 分 5 秒，一步一轮没有让开通变慢 |
| 其他 | 这段时间没有 Warning 以上的事件 |

没核的：第一次写 PVE 之前发来重启会被底线第 11 条拒绝、维护和新版本在步骤之间生效，这几条只在模拟环境里测过（06 的 M10 验收「一轮做完一步就发布」一行），真机上没有试。

### 2.28 改名要用到的 PVE 行为（对照源码，2026-12-18）

为改名为 claudam（08 第 3.5 条，方案 `proposals/rename-claudam.md`）对照的源码：pve-network 1.6.16（`d5e30e7`）、pve-manager 9.3.1 的 `PVE/API2/Pool.pm`、qemu-server 9.2.26（`f3896e4`）、pve-access-control 9.2.5。宿主机上 qemu-server 和 pve-access-control 的确切版本没读；下面引用的代码近几个月没改过。

| 事实 | 依据 |
|---|---|
| SDN 的 zone 名和 VNet 名都是 2 到 8 个字符，字母开头，只有字母和数字（不能带 `-`、`_`） | `Zones/Plugin.pm` 的 `pve_verify_sdn_zone_id`，`VnetPlugin.pm` 的 `pve_verify_sdn_vnet_id` |
| zone 和 VNet 各在各的配置文件里，名字不互相查重；不设 `dedicated-vrf` 的 simple zone 不生成以 zone 命名的网卡 | `API2/Network/SDN/Zones.pm`、`Vnets.pm` 的 create；`SimplePlugin::generate_zone_config` |
| zone、VNet、子网都不能改名（名字是配置段的键，更新接口没有改名参数），只能新建再删 | 三个 update 接口的参数 |
| VNet 能改 zone，但只在它没有子网时（看暂存的配置，所以在暂存里先删子网就行）：`can't change zone if subnets exist`。不查有没有 VM 在用这个 VNet；删 VNet 也只查子网 | `API2/Network/SDN/Vnets.pm` 的 update，`VnetPlugin::on_delete_hook` |
| 子网的编号是 `<zone>-<网段>-<掩码>`，zone 从编号里读回来；所以 VNet 换 zone 时子网要删掉、在新 zone 下重建 | `API2/Network/SDN/Subnets.pm` 的 create，`sdn_subnets_config` |
| 同一个 zone 里两个 VNet 不能有同一个网段的子网（编号相同）。不同 zone 里配置上允许，但两座网桥会有同一个地址，内核怎么处理没核；所以换名的 VNet 先删旧的再建新的，不并存 | 同上 |
| zone 还有 VNet 引用时删不掉：`zone … is used by vnet …` | `Zones/Plugin.pm` 的 `on_delete_hook` |
| 不设 `dedicated-vrf` 的 simple zone 生成的 `/etc/network/interfaces.d/sdn` 里不出现 zone 名；SNAT 行、`--zone 1`（这是 conntrack 的分区，不是 SDN 的 zone）、地址、网桥、`mtu`、`alias` 都只和 VNet、子网、zone 的 `mtu` 有关。所以 VNet 挪到选项相同的另一个 zone、子网按原样重建后，生成的配置只有首行 `#version:N` 和改了名的网桥不同 | `SimplePlugin::generate_sdn_config`，`Zones.pm` 的 `generate_etc_network_config`；源码里的测试 `src/test/zones/simple/ipv4snat` |
| 应用时 PVE 把挪了 zone 的 VNet 的 ACL 从 `/sdn/zones/<旧>/<VNet>` 挪到新路径（目标路径已有 ACL 时报错停下），资源池里的网络成员一起挪；删 zone 时删掉 `/sdn/zones/<zone>` 下的全部 ACL | `SDN.pm` 的 `commit_config` → `cleanup_access_control` |
| VM 用 VNet 时查的是 `/sdn/zones/<暂存配置里的 zone>/<VNet>` 上的 `SDN.Use` | pve-guest-common 的 `check_vnet_access` |
| IPAM 只在 zone 设了 `ipam` 时才用（接口没有缺省值）；设了的话按 zone 记，删子网前要清空分配。宿主机上 `cczone` 设没设，待核；迁的时候 agent 自己读出来，设了就不迁（第 2.30 节，04 第 15.4.1 节） | `Subnets.pm` 的 `add_subnet`、`del_subnet`；`Ipams/PVEPlugin.pm` |
| 把 VM 加进另一个资源池：不带 `allow-move` 时报错 `belongs already to pool`；带了就挪过去（要旧池上的 `Pool.Allocate`）。资源池不能改名；非空的资源池删不掉（已销毁的 VM 不算） | `PVE/API2/Pool.pm` 的 `update_pool`、`delete_pool` |
| 模板（`template: 1`）的 `name`、`description`、`tags` 能照常经 `config` 改；对模板的限制只在开机和磁盘上 | qemu-server `API2/Qemu.pm` 的 `$update_vm_api` |
| cloud-init 的实例号是 user-data 加网络配置的 SHA-1；user-data 里有 `hostname: <VM 名>`（名字里有 `.` 时只取第一段）和 `fqdn:`；`description`、`tags`、网卡接的网桥都不进这三份数据 | qemu-server `Cloudinit.pm` 的 `nocloud_gen_metadata`、`cloudinit_userdata`、`get_hostname_fqdn`、`nocloud_network` |
| 每次由 PVE 开 VM（迁移进来的除外）都重新生成 cloud-init 盘，不管有没有待生效的 cloud-init 改动；虚拟机里自己重启不重新生成 | `QemuServer.pm` 的 `vm_start_nolock` → `Cloudinit::apply_cloudinit_config` |
| 所以：改了 VM 名，下次由 PVE 开机时它的 cloud-init 实例号就变了。cloud-init 见到新实例号会怎么做（会不会重新生成 SSH 主机密钥、重设密码）是 cloud-init 的行为，没核；改名方案因此不改已交付的工作 VM 的名字 | 上两条 |
| PVE 用户、角色都不能改名：要建新的、重新授权（用户还要新令牌，秘密是新的），再删旧的。删角色不删引用它的 ACL 行，读配置时跳过（不再授权）；删用户连带删它的 ACL | pve-access-control `API2/User.pm`、`API2/Role.pm`，`AccessControl.pm` |
| 删用户（`DELETE /access/users/{userid}`）先把用户停用、存一次，再删用户条目、二次验证、组成员、ACL。令牌的条目在用户条目下面，跟着没了，但这个接口不调 `PVE::TokenConfig::delete_token`，`/etc/pve/priv/token.cfg` 里的秘密留着（用户没了，这个令牌也认证不了）。所以布局迁移删旧身份时先删令牌（`DELETE …/token/agent` 会删秘密），再删用户（04 第 15.5 节） | pve-access-control `API2/User.pm` 的 `delete_user`、`remove_token`（2026-12-18 对照 master） |
| 建令牌时令牌已存在：报 `Token already exists.`，不覆盖。master 上建令牌之前还查数据中心的令牌策略（`assert_token_policy`），`expire` 为 0 或不给时取策略里的缺省有效期；9.3.1 有没有这一段没核。布局迁移建新令牌用的命令和接入时 `init` 一样（04 第 3.1 节），受同样的约束 | 同上，`generate_token` |
| 宿主机上有没有 `perl` 的 `JSON::PP`（布局迁移在宿主机上解析 `pvesh` 建令牌的输出，让秘密不出宿主机）：`JSON::PP` 是 Perl 自带的模块，Debian 放在 `perl-modules-<版本>` 里，`pvesh` 本身是 Perl 程序。宿主机上装没装这个包没核；迁移的前置检查先跑一次 `perl -MJSON::PP -e 1`，不行就停下、不动宿主机（04 第 15.5 节第 1 步） | 待核（前置检查实地试） |

### 2.29 控制面装到宿主机上要用到的事实（容器实验，2026-12-18）

为方案 `proposals/control-plane-on-host.md` 核的，结论写进 08 第 1.16 条。两次实验都在 `debian:trixie` 容器里做（Debian 13.8，和宿主机同版本，容器有自己的网络命名空间），实验脚本没有留下；PostgreSQL 那一半由部署器的测试（`test/hostlab`，M12）在每次跑时重新核。

**Debian 13 的 PostgreSQL。** 源里是 `postgresql-17`，17.12，和 Compose 里用的是同一个大版本。

| 项 | 实测 |
|---|---|
| 多装的包 | 加 `--no-install-recommends` 多出约 50 个包，多半是库和 Perl 模块（宿主机上 PVE 已有的不会重装） |
| 装完 | 自动建一个 `main` 实例并启动（`postgresql@17-main.service`），听 `localhost:5432` |
| 套接字 | `/var/run/postgresql`，权限 0777 |
| `pg_hba.conf` | 允许本机任何系统用户按同名角色连（`local all all peer`） |
| 主配置 | 带 `include_dir = 'conf.d'`，部署器的设置放 `conf.d/claudam.conf`，不改主配置 |

**Docker 的缺省行为（所以宿主机上不装 Docker，08 第 9.7 条）。** 先摆出和宿主机一样的网络状态（第 2.16 节）：`iptables` 用 legacy 后端；全局转发关，`vmbr0` 的转发开；nat 表里有 agent 的链和挂钩。再从 Debian 的源装 `docker.io` 26.1.5、起 `dockerd`，对比前后：

| | 缺省配置 | 关掉 Docker 的 iptables、转发、网桥之后 |
|---|---|---|
| `filter` 表 `FORWARD` 的策略 | 由 `ACCEPT` 变成 `DROP`，另加 `DOCKER-*` 四条链和六条规则 | 不变 |
| nat 表 | `PREROUTING`、`OUTPUT` 各加一条跳到 `DOCKER`，`POSTROUTING` 加一条 `MASQUERADE` | 不变 |
| `net.ipv4.ip_forward` 和各网卡的 `forwarding` | 全局和每块网卡都变成 1（包括不让动的第二块网卡） | 不变 |
| 网卡 | 多一块 `docker0` | 不变 |

按第 2.16 节推：网关出网和接入点的端口转发都经宿主机路由，落到 `FORWARD` 的缺省策略，所以缺省配置一起 Docker，各组就断网，接入点也连不进。

**还要核的（部署器第一次装之前做，结论补在这里）。**

| # | 事 | 怎么核 | 不成立时 |
|---|---|---|---|
| 1 | 宿主机上从本机连 `127.0.0.1:9443` 和公网地址的 9443 不被防火墙挡（第 2.9 节记的入站链开头 `-i lo` 那条是不是无条件放行，待核） | 部署器的只读预检：在宿主机上对两个地址只做 TLS 握手，看得到 agent 的证书就算通过（握手不带客户端证书，agent 会拒，但能说明回环上的连接没被挡） | 不搬，先查规则 |
| 2 | 宿主机的 sshd 允许 TCP 端口转发（应急入口的前提）。agent 写的加固配置没碰它，Debian 的缺省是允许；`sshd_config` 有没有别处改过没核 | 部署器的只读预检：实际开一次 `ssh -L`，经它连宿主机的 `127.0.0.1:9443` 做一次握手 | 不搬；应急入口另想办法 |
| 3 | 域名解析到宿主机的公网地址；宿主机的时钟在同步（一次性码靠它） | 部署器的只读预检：在宿主机上用它自己的解析器解析（经 SSH，不在你电脑上：本机的解析器可能是代理，给假地址），A 记录都等于宿主机地址、没有 AAAA；`timedatectl show` 的 `NTPSynchronized=yes` | 不搬 |
| 4 | PostgreSQL 小版本升级（宿主机平常的软件包升级）时库会重启，claudam-control 要能自己重连 | `test/hostlab` 里重启 `postgresql@17-main`，之后接口照常。**在 hostlab 里核过**（2026-12-18）：几秒内照常，claudam-control 没有跟着重启（`InvocationID` 不变，单元对数据库是 `Wants=`） | 修代码 |

第 1 到 3 项的检查本身在 `test/hostlab` 里对着容器核过（每一项都有一个让它不过的用例）；对真机的结论等搬家前的预检。

**`test/hostlab` 里核过的（容器实验，2026-12-18，M12-07）。** Debian 13.8 的容器，systemd 257 当 1 号进程，`postgresql-17` 17.12；内核是 Docker Desktop 的虚拟机的，不是 PVE 的，所以沙箱的结论到真机上要再看一次（搬家后在宿主机上跑一次 `systemd-analyze security`）。

| 项 | 实测 |
|---|---|
| `EnvironmentFile=` 和 `InaccessiblePaths=` 指向同一个目录 | systemd 在套上沙箱之前读环境文件：claudam-web 拿得到 `/etc/claudam/control.env` 里的变量，它的进程里 `/etc/claudam` 和 `/var/lib/claudam` 是空的、读不了 |
| claudam-web 连数据库 | 连不上：用 claudam-web 单元 `[Service]` 的全部设置（`systemd-run` 临时起一个）跑 `psql`，以 2 退出，只报 `psql: error:`。挡住它的是 `RestrictAddressFamilies` 还是套接字的属组（claudam-web 不在 `claudam-db` 里）**待核**：`test/hostlab` 加了只留 `RestrictAddressFamilies=AF_INET AF_INET6`、换成 `claudam-control` 身份的用例，还没跑完一轮 |
| 别的系统用户连数据库 | `nobody`、`claudam-web` 进不了套接字（属组 `claudam-db`，0770）；`postgres` 进得了套接字但不能以 `claudam` 登录（`pg_ident` 只认 `claudam-control`）；TCP 上没有人听 |
| 两个服务的进程 | `/proc/<pid>/status`：claudam-control 的有效、边界、环境能力集全是 0；claudam-web 只有 `CAP_NET_BIND_SERVICE`（0x400）；两者 `NoNewPrivs: 1`、`Seccomp: 2`、不是 root。`ProtectSystem=strict` 下只有各自的目录可写，`/root` 是空的 |
| `systemd-analyze security` | claudam-control 2.7 OK；claudam-web 2.4 OK；`postgresql@17-main`（Debian 自带的单元，只加了 `MemoryMax`）9.6 UNSAFE。两个单元扣分的项都是 09 第 13.1 节没列的：`PrivateNetwork`、`IPAddressDeny`、`ProtectClock`、`ProtectHostname`、`ProtectProc`、`ProcSubset`、`PrivateUsers`、`RestrictSUIDSGID`、`RestrictRealtime`、`SystemCallArchitectures`、`MemoryDenyWriteExecute`、`RemoveIPC`，`@system-service` 里带着 `@privileged` 和 `@resources`；claudam-control 另有 `RestrictAddressFamilies` 没设 |
| 套接字和 TCP | 写了 `conf.d/claudam.conf` 并重启之后，套接字的属组是 `claudam-db`、权限 0770，`SHOW listen_addresses` 为空，5432 上没有人听；claudam-control 的连接都走套接字（`pg_stat_activity` 里 `client_port = -1`），没有 TCP 连接 |
| 装包中途被杀（`apt-get` 和 `dpkg` 一起杀掉） | `dpkg --audit` 报出半装的包；`dpkg --configure -a` 再 `apt-get install -f` 一般能补齐。正好断在一个包刚解开、还没记完的那一下，它的状态是 `reinstreq unpacked`，这两条每次都失败（`package is in a very bad inconsistent state`），要对它 `apt-get install --reinstall`（2026-12-26 在 `test/hostlab` 的容器里复现，重装后补齐）。补齐之后 `postgresql@17-main` 可能没在跑，要靠下一步的重启起来 |
| 对一个失败后等着自动重启（`activating`/`auto-restart`）的单元 `systemctl start` | 这个任务直接以失败结束（"the control process exited with error code"），`current` 已经改指回去的版本也没起来（退回被拒之后改回新版本那一步）。部署器因此改成先 `reset-failed` 再 `restart`；改过之后的这一步**待核**（那一轮没跑完） |
| 下载断在一半 | `curl` 以 92（HTTP/2 流没正常关）退出，不重试；临时目录随即删掉，版本目录不出现 |
| 真机上的只读预检（`claudam-deploy check`，2026-12-19，`adf6052`） | 14 项全过，宿主机上什么都没改（输出里没有 `+` 开头的行）：SSH 主机密钥、节点名对得上；Debian 13（trixie）、amd64，要用的命令都在；宿主机上连 `127.0.0.1:9443` 和公网地址的 9443、经部署器的 SSH 转发连 9443，看到的都是 agent CA 签的证书；域名在宿主机上解析只有一条 A 指向宿主机、没有 AAAA；7080、443 没人占；`/opt/claudam` 不存在、没装 PostgreSQL；根分区剩近 400 GiB；时钟在同步。宿主机有 RSA、ECDSA、Ed25519 三把主机密钥，部署器（Go 的 SSH 客户端，缺省的先后）协商到的是 ECDSA 那把，`SSH_HOST_KEY` 要填它的指纹 | 真机实测 |
| 真机上的搬家（`claudam-deploy restore`，2026-12-19，版本 `7b5d762`） | 一次跑完，没有断：Debian 源的 `postgresql-17` 装上；数据库配置改完重启后套接字属组 `claudam-db`、0770，5432 上没有人听；宿主机自己从 GitHub 下载发布包并核过 `SHA256SUMS`；密钥目录 13 个文件、`db.sql`（约 1.1 MB）核过 sha256 后导入；claudam-control 以只读方式起来、报出这个版本，接管把代际号从 5 换成 `6-…`，宿主机 0 个暂不下发、0 个冲突。Caddy 起来后约 4 秒从 Let's Encrypt 拿到证书（TLS-ALPN，经 443）。搬完 agent 照常连着（`CP_HOST_ONLINE`），没有重跑防火墙事务；宿主机详情的 `firewallConfirm.confirmedBy` 随开关变成 `local`（03 第 3.3 节）；接入点存着的外部探测结果清掉（03 第 3.2a 节）。从外面核：域名的证书是 Let's Encrypt 签的；8006 的证书和登记的一样；9443 的证书是 `ca-agents.crt` 签的；接入点端口用它自己登记的主机公钥握手 |

### 2.30 迁到新家族要用到的 PVE 行为（对照源码，2026-12-18）

M11-07（04 第 15.4 节）。和第 2.28 节同一批源码：pve-network 1.6.16（`d5e30e7`）、pve-manager 9.3.1（`ca3bcb0`）的 `PVE/API2/Pool.pm`、qemu-server（`f3896e4`）、pve-access-control 9.2.5（`7dfa5c9`）。都没在真机上试过；SDN 那一段要先在嵌套 PVE 里演练（04 第 15.4.7 节）。

| 事实 | 依据 |
|---|---|
| zone 设了 `ipam` 时，建子网当场把子网和网关登记进 IPAM，删子网当场从 IPAM 删；这两步不进 SDN 的暂存配置，回滚撤不回来。PVE 自带的 IPAM 写 `priv/ipam.db`（在它自己的锁里），子网里还有网关以外的分配时拒删：`cannot delete subnet '<网段>', not empty`；netbox、phpipam 改的是外部系统。没设 `ipam` 时这两步什么都不做。所以旧区域设了 `ipam` 的不迁 | `Subnets.pm` 的 `add_subnet`、`del_subnet`；`Ipams/PVEPlugin.pm` 的 `del_subnet` |
| simple 区域的选项只有 `nodes`、`mtu`、`dns`、`reversedns`、`dnszone`、`ipam`、`dhcp`、`dedicated-vrf`、`ct-zone`、`route`。`dedicated-vrf` 生成以区域名命名的 `vrf_<zone>` 并让 SNAT 走 VRF 的成员网卡；`ct-zone` 只在 `dedicated-vrf` 时分配；`dhcp` 按区域起 `dnsmasq@<zone>`，配置在 `/etc/dnsmasq.d/<zone>/` | `Zones/SimplePlugin.pm` 的 `options`、`generate_zone_config`、`generate_sdn_config`；`Zones.pm`；`Dhcp/Dnsmasq.pm` |
| 子网：`POST /cluster/sdn/vnets/{vnet}/subnets` 收 `subnet`（网段）、`type=subnet`、`gateway`、`snat`、`dnszoneprefix`、`dhcp-range`、`dhcp-dns-server`，编号由 VNet 暂存配置里的 zone 生成；`DELETE …/subnets/{编号}` 要完整编号（`<zone>-<网段>-<掩码>`）；列表每项的 `subnet` 是完整编号，另有 `cidr`、`zone`、`vnet`、`gateway`、`snat`、`network`、`mask` | `API2/Network/SDN/Subnets.pm` |
| VNet 的 `PUT` 换 zone 时新 zone 要存在（`api_get_zone_checked`），要求暂存里这张 VNet 没有子网（`get_subnets` 没有时返回空值，`can't change zone if subnets exist`）；`PUT` 只改给出的键，别的照旧 | `API2/Network/SDN/Vnets.pm` 的 `update` |
| 带 `pending=1` 的列表：新建、改过的对象的值放在 `pending` 下，带 `state`（`new`、`changed`、`deleted`）；没改过的照常在顶层、没有 `state` | `SDN.pm` 的 `pending_config` |
| 预看差异：新的一侧由暂存配置编译（不加版本号），但每张 VNet 的地址、SNAT、连接跟踪的行取的是已应用的子网；旧的一侧是现在的 `/etc/network/interfaces.d/sdn`；用 `diff -b -N -u` 比。所以删一张带子网的 VNet 时差异里删掉它整段，带 SNAT 的子网那几行里有 `vmbr0`；同一次新建的 VNet 那一段还没有地址行 | `API2/Network/SDN.pm` 的 `dry-run` 和 `get_diff`；`SimplePlugin::generate_sdn_config` 的 `get_subnets($vnetid, 1)` |
| VNet 的 `alias` 写进 `interfaces.d/sdn` 那一段（`alias <别名>`），改别名，这一行就变 | `SimplePlugin::generate_sdn_config` |
| 资源池：`PUT /pools` 带 `poolid`、`vms`（VMID 列表）、`allow-move`（缺省 0）；旧的 `PUT /pools/{poolid}` 还在，标了作废。VM 已是这个池的成员时报 `VM N is already a pool member`；在别的池里而没带 `allow-move` 时报 `belongs already to pool`，带了就从原来的池里删掉。要新池和原来那个池上的 `Pool.Allocate`，VM 上要 `Permissions.Modify` 或 `VM.Allocate`（`check_perm_modify`）；agent 的角色在 `/` 上有 `Pool.Allocate`、`VM.Allocate`（04 第 3.2 节） | `PVE/API2/Pool.pm` 的 `update_pool`；`RPCEnvironment.pm` 的 `check_perm_modify` |
| `DELETE /pools?poolid=<池>`（旧的 `DELETE /pools/{poolid}` 还在）：池里有子池、VM（已销毁的不算）、存储（存储配置还在的）、网络资源时报 `pool '<池>' is not empty (contains …)`；删池连带删它的 ACL。`GET /pools?poolid=<池>` 列出成员，每项带 `type`、`id`、`vmid` | `PVE/API2/Pool.pm` 的 `delete_pool`、`index` |
| `PUT …/qemu/{vmid}/config` 带 `digest`（读配置时返回的那个）时，配置文件的摘要变了就拒绝：`checksum mismatch (file change by other user?)` | qemu-server `API2/Qemu.pm` 的 `$update_vm_api`（`load_and_check_config`） |
| 运行中的 VM 只改网卡接的网桥（型号、MAC、队列、MTU 不变）是热插：拔下、断链、在旧网桥的 IPAM 里删地址（VNet 不在了或 zone 没有 IPAM 加 DHCP 时跳过）、在新网桥上按 IPAM 分配（同上，没有就不做）、接上（带防火墙时建防火墙网桥）、通链。缺省的 `hotplug` 是 `network,disk,usb`。热插失败时改动留在待生效里，`PUT …/config` 返回参数错误 `net0: hotplug problem - …`。`name`、`description`、`tags` 立即生效。迁移时旧网桥 `ccplat` 其实还在内核里（接入点的网卡挂着，ifupdown2 不删），从它热插到 `plat` 成功，但之后要再重载一次把 `ccplat` 删掉，接入点才通（第 2.31 节，嵌套 PVE 实测）。旧网桥在内核里也没有时（例如应用之后、换网卡之前重启过）运行中热插的表现没核。停着的 VM 改网卡不热插：`$update_vm_api` 见 VM 没在运行就走 `vmconfig_apply_pending`，网卡只在旧、新网桥所在 zone 设了 IPAM 加 DHCP 时动 IPAM（VNet 不在了直接跳过），然后写进配置，不看网桥在不在；接在 SDN VNet 上要对它有 `SDN.Use`（`check_bridge_access`，`root@pam` 免查）。所以重启之后停着的接入点照样能换到 `plat`（04 第 15.4.3 节；嵌套 PVE 实测过，第 2.31 节）| qemu-server `QemuServer.pm` 的 `vmconfig_update_net`、`vmconfig_hotplug_pending`、`vmconfig_apply_pending`、`check_bridge_access`；`API2/Qemu.pm` 的 `$update_vm_api`；pve-network `Vnets.pm` 的 `get_ips_from_mac`、`add_next_free_cidr` |

### 2.31 SDN 迁移的演练（嵌套 PVE，沙箱实测，2026-12-18）

为方案 `proposals/rename-claudam.md` 第 5.4 节的 SDN 段、第 6 节最后两行和 04 第 15.4.7 节做的。环境：这台开发电脑上软件模拟的 amd64 PVE 9.3.1（官方 ISO 自动安装），`libpve-network-perl` 1.6.16、`ifupdown2` 3.3.0-1+pmx14（`ifreload_down_changed=0`）、`pve-manager` 9.3.1、`qemu-server` 9.2.24、`pve-firewall` 6.0.9、内核 7.0.14-32，和宿主机相同；`vmbr0` 203.0.113.121/26。旧家族的 SDN 照 agent 的写法建，用旧家族的令牌 `cc-agent@pve!agent` 写；接入点、网关是不带系统的占位 VM（PVE 照常给它们接 `tap`、`fwbr`、`fwpr`），连通用接在网桥上的网络命名空间测。数据中心防火墙没开。和真机的差别、脚本和原始输出在 `reference/sdn-lab/`（`NOTES.md`）。

| 事实 | 依据 |
|---|---|
| 宿主机的 `cczone` 只有 `type`，没设 `ipam` 和别的选项（至少到 12-13 的录制）。`GET /cluster/sdn/zones` 的 `digest` 是 `zones.cfg` 整个文件的 SHA-1：文件只有 `simple: cczone` 加空行时是 `1a25e4c2954a9e739e7858db51d75d04a626dcab`，和 `testdata/pve-9.3.1/cluster_sdn_zones.json`（真机录制）的逐字相同；加了 `ipam pve` 是 `5a3fdac9…`。和第 2.7 节 R3 读回的 `gwout` 的 `ipam: 0` 一致 | 沙箱实测，对照真机录制 |
| 04 第 15.4.1 节的事务（12 个写，一把锁）在 9.3.1 上照做都成功，每个写 0.1 到 0.2 秒；手工先做 `ccplat` 再做 `gwout` 也成功 | `run-logs/03`、`05` |
| 预看差异：`ccplat` 整段删掉（SNAT 的两行带 `vmbr0`）、`plat` 一段加上（没有地址和 SNAT 行）、各组 VNet 的 `alias` 行换前缀；`gwout` 一行不变。和第 2.30 节按源码推的一样 | `run-logs/03` |
| 应用之后的 `interfaces.d/sdn`：除了 `#version` 行、`ccplat` 换成 `plat`（段落按名字排序挪了位置）、各组 VNet 的 `alias` 行，逐字相同。`vmbr0` 的地址、默认路由、ifindex 不变；`gwout` 和各组的 `tn…` 网桥不重建（ifindex 不变），上面的 VM 网卡一直接着，网关一侧一直通；`interfaces.new` 前后都不在 | `run-logs/03`、`05-harness-captures` |
| **`ccplat` 网桥在应用之后不会被删。** PVE 打过补丁的 ifupdown2（`ifupdownmain.py` 的 `_reload_default`）对配置里已经没有、但还挂着名字匹配 `^(tap\|veth\|fwpr)` 的端口的网桥只记 `cant remove bridge ccplat, port fwpr900p0 is present`，不停、不删、不执行它的 `post-down`。接入点的网卡挂在 `ccplat` 上，所以应用之后内核里 `ccplat` 和 `plat` 都在、都带 10.221.1.1/24，10.221.1.0/24 有两条路由，`ccplat` 的在前；接入点这时仍在 `ccplat` 上，照常通。PVE 的网桥列表（`GET /nodes/{节点}/network`）读的是配置，里面已经没有 `ccplat` | `run-logs/03`、`04`；ifupdown2 3.3.0-1+pmx14 源码 |
| 运行中的接入点把 `net0` 从 `ccplat` 改到 `plat`（`PUT …/config`，只换网桥）：同步返回，防火墙网桥的 `fwpr` 端口立刻挂到 `plat`。但宿主机回 10.221.1.0/24 的包仍走 `ccplat` 的路由（没有端口了，路由带 `linkdown`，内核照样用），接入点到宿主机、经 SNAT 出去都不通，一直到下一次节点重载或重启 | `run-logs/03`、`05` |
| 之后再做一次节点重载（`ifreload -a`，或再应用一次 SDN、什么都不改）：ifupdown2 的状态文件（`/run/network/ifstatenew`）里还记着 `ccplat`，它这时没有端口，就被停掉、删掉，执行一次它的 `post-down`；路由只剩 `plat` 的，接入点恢复 | `run-logs/04`、`05` |
| SNAT 和连接跟踪分区规则：迁移的那次应用 `gwout`、`plat` 的 `post-up` 各跑一次，`ccplat` 的 `post-down` 不跑；删 `ccplat` 的那次重载跑它的 `post-down`，删掉一份。迁移前有几份，之后还是几份上下（第 2.16 节），不会变成一份 | `run-logs/05` |
| `vmbr0` 的 `forwarding` 是 1，是 ifupdown2 设的：`addons/address.py` 的 `_set_bridge_forwarding` 把带地址的网桥设为 1（建 SDN 之前就是 1）。回答第 2.16 节读回里「来源没查」的那一项 | 沙箱实测；ifupdown2 源码 |
| 区域设了 `ipam=pve`、`gwout` 的子网里登记了一个地址时迁移：删 `ccplat` 的子网、在 `claudam` 下重建都当场改了 IPAM 的库，删 `gwout` 的子网时 PVE 拒绝（HTTP 500，`cannot delete subnet '10.200.1.0/24', not empty`）。SDN 回滚之后配置回去了，IPAM 的库没回去：`cczone` 下少了 10.221.1.0/24，已不存在的 `claudam` 下多了它和网关；之后在 `ccplat` 上登记地址报 `subnet '10.221.1.0/24' doesn't exist in IPAM DB`。PVE 9 自带 IPAM 的库是 `/etc/pve/sdn/pve-ipam-state.json`，不是 `priv/ipam.db`。04 第 15.4.1 节设了 `ipam` 就不迁，是对的 | `run-logs/06`；`Ipams/PVEPlugin.pm` |

对 agent 的影响：接入点的网卡换到 `plat` 之后要再重载一次网络，否则接入点一直不通；`sdntx` 第 9 步核「网桥已消失」看的是 PVE 的网桥列表（配置），节点上的网桥没删时它照样通过，要看内核；04 第 15.4.7 节「`plat` 网段的 SNAT 只有一条」不成立。agent 的演练程序（`test/sdnrehearse`，`536eece`）跑这一段的结果和手工的一样：预看检查、应用、`vmbr0` 都过，报「通过」时内核里 `ccplat` 还在。已改（2026-12-18）：04 第 4.2 节第 9 步看内核、加「留在内核里的网桥」和清理，第 15.4.3 节换网卡之后紧接着清理 `ccplat`，演练程序加 `-ap-vmid`（04 第 15.4.7 节）。改过的程序（`1b6d151`）在这里跑过了（下表，`run-logs/07` 到 `09`）。

| 事实 | 依据 |
|---|---|
| `ip -j link show` 每一项有 `ifname`；挂在网桥上的设备另有 `master`，值是网桥名（和文本输出里的 `master <网桥>` 对应）；网桥自己、没挂在网桥上的设备没有这个键。agent 按它判断网桥在不在内核里、上面挂着谁（04 第 4.2 节第 9 步）。和 `/sys/class/net/<网桥>/brif` 逐项一致：迁移前 `fwpr900p0`、`veth9001i0` 的 `master` 是 `ccplat`，清理之后是 `plat`；`tap900i0`、`fwln900i0` 的是 `fwbr900i0`。演练程序两种读法的对照没报不一致 | 沙箱实测（iproute2 6.15.0-1，`run-logs/07`、`09`） |
| 改过的迁移（`1b6d151`）整段照 04 第 15.4.7 节过了：只做 SDN 这一段时报 `ccplat` 留着、挂着 `fwpr900p0`，通过；接入点的 `net0` 换到 `plat`（1.8 秒）之后紧接着再应用一次，`ccplat` 从内核里删掉，10.221.1.0/24 只剩 `plat` 一条路由，接入点、网关、租户网都通。配置迁移前后逐字比只差版本行、平台网桥名和别名，清理那次只差版本行；`vmbr0` 的 ifindex、地址、默认路由一直不变；`gwout`、各组网桥不重建；`interfaces.new` 一直不在；nat 表的份数和上表说的一样（迁移前各 3 份，之后 5 份、4 份） | 沙箱实测，`run-logs/07` |
| 迁移期间每 0.2 秒一次的连续 ping：两次应用（迁移、清理）对 `gwout` 上的网关和各组网桥上的设备一次都没丢；接入点从网卡换到 `plat` 到清理做完不通，软件模拟里程序报 17 秒（其中应用连重载 15 秒左右）。真机上快多少没测 | 沙箱实测，`run-logs/07` |
| 应用之后、接入点换网卡之前重启：开机时 `ccplat` 不再建（内核里没有，平台网段只剩 `plat`）。`pve-guests` 起接入点失败，VM 停着、`net0` 仍在 `ccplat`：「全部启动」的任务（`startall`）日志写 `Starting VM 900 failed: bridge 'ccplat' does not exist`，任务本身却是 `TASK OK`；单独的 `qmstart` 任务的状态是 `bridge 'ccplat' does not exist`。之后把停着的 VM 的 `net0` 换到 `plat`：直接写进配置、不留待生效（`qm pending` 里没有），不用再应用 SDN，VM 照常起在 `plat` 上。重启后 nat 表里两个网段的 SNAT 各一条、连接跟踪分区规则两条 | 沙箱实测，`run-logs/08` |
| `ccplat` 上除了接入点的网卡还挂着别的（实验室里是命名空间的 veth）时：接入点的网卡照样换到 `plat`，清理那一步报 `BridgeNotRemoved`（Blocked，列出挂着的网卡）、不应用（配置的版本号不变）；拿走之后再跑，网卡不再写，清理照常。SDN 的网桥没有设 MAC，用挂着的网卡里最小的那个：迁移前 `ccplat` 的 MAC 是接入点的 `fwpr` 的；PVE 换网桥时把 `fwpr` 重建、MAC 是新的，`plat` 随之用新的。所以接入点换过去之后，宿主机这一头的 MAC 变了，接入点要重新解析 10.221.1.1；热插时它的网卡断一次链，接入点的系统断链时清不清 ARP 缓存**没核**，不清就要等缓存过期（Linux 缺省几十秒），断开会比清理做完晚。一直挂在 `ccplat` 上的命名空间就是因为 MAC 变了断的 | 沙箱实测，`run-logs/09`、`09-harness-swap-captures` |
| 真机上的对象迁移（PVE 9.3.1，2026-12-19，`7b5d762`）：发出第 4 代后 8 秒内 `SDNReady`、`PoolsReady`、`ObjectsMigrated` 都为真；其间从外面每 3 秒连一次接入点的一个账号端口、读到 SSH 的问候行才算通，一次也没断，所以接入点断开不到 3 秒（沙箱里 17 秒），上一行接入点清不清 ARP 缓存的事在真机上没造成看得见的中断（接入点里面没去看）。之后只读核对：区域只剩 `claudam`（只有 `type`），VNet 都在它下面、别名是 `claudam:`；`ccplat` 在配置和内核里都没了；接入点的网卡在 `plat` 上；`interfaces.new` 不存在，`vmbr0` 的地址和缺省路由不变；资源池只剩新的三个；网关、模板、接入点改了名，已交付的工作 VM 名字不变；nat 表只剩新的链。随后一次防火墙事务：规则的摘要不变，备注全是 `claudam:`，外部确认 | 真机实测 |

### 2.32 改名之后第一次开组，验收探测不过（真机，2026-12-20）

M11 之后第一次开新组（`hsirYT`，号位 1）。前八步都过了，`WorkVerified` 一直是 `ProbeFailed`（「probe checks failed: privateBlocked」，`details` 里只有失败项的名字）。M11-08 的四组只重建了网关，工作 VM 早已交付，不再跑验收探测，所以这是改名之后第一次真正跑这一步。

负责人在节点 Shell 里经 `qm guest exec` 从工作 VM 把六个私网目标逐个连了一遍（只读）：六个都是握手成功、约 0.3 秒后被重置，网关按设计拒绝了它们（第 2.1 节「sing-box 的 `reject`」）。网关的 sing-box 日志里，这几次手动连接都有记录；agent 刚跑过的那次探测，只记了 DNS 和 NTP，私网目标一条 TCP 连接都没有。也就是说，探测在连之前就出了异常。

原因：M11 把 `ccplat` 改名成 `plat` 时，探测脚本里读的变量改成了 `PLAT_GW`，agent 写在脚本顶部的却还是 `CCPLAT_GW=`。Python 读 `os.environ["PLAT_GW"]` 时报 `KeyError`，这一项判为不通过。网关和网络都没问题。单元测试只核了顶部参数的取值格式，没有核脚本里读的变量名和顶部写的对得上；真机上要等改名后第一次开组才会撞上。修正：顶部改回 `PLAT_GW`，并加一个测试，核对 Python 读的每个变量都由 shell 导出，导出的每个变量都有赋值。

### 2.33 网关为 ping 打开转发（容器实测，2026-12-20）

08 第 5.19 条，网关模板配方 3。Docker 里一个特权的 Alpine 3.24 容器，四个网络命名空间：工作 VM（`10.210.0.2/30`）、网关（组内网卡 `10.210.0.1/30`，出口网卡 `10.200.1.17/24`）、宿主机（`10.200.1.1`，另有 `203.0.113.121` 当公网地址，对出去的包做 SNAT）、外网的一个目标（`198.51.100.2`）。网关装的是 `claudam-gw` 渲染出的规则原文（`cmd/claudam-gw/testdata/` 的两份）。

| 项 | 没有 `icmp`、`ip_forward=0`（配方 2） | 有 `icmp`、`ip_forward=1`（配方 3） |
|---|---|---|
| ping 外网的目标 | 回「管理性禁止」（ping 显示 `Packet filtered`） | 通；目标看到的源地址是宿主机 SNAT 后的地址 |
| 1400 字节的 ping | 同上 | 通（不限包长） |
| ping 网关自己 | 通 | 通 |
| ping `gwout` 网关、宿主机公网地址、`192.168.0.1` | 管理性禁止 | 管理性禁止 |
| TTL 为 1 的 ping | — | 回「超时」（traceroute 的第一跳能看到） |
| 工作 VM 直连外网的 TCP、UDP | 不通（TCP 被重定向到 sing-box 的端口，没起 sing-box 时被拒） | 同左：TCP、UDP 不经转发 |
| 清空网关规则后直连外网的 TCP | 不通 | 不通。这里是因为没伪装的源地址 `10.210.0.2` 没有回程路由；真机上挡它的是网关的 PVE 防火墙（`ipfilter` 和出方向规则，04 第 6.1 节），容器里没有这一层，没测 |

**真机（2026-12-21，agent `a043f65`）。** 控制面、agent 升到 `a043f65`（agent 升级 2 秒内确认）；之后两组照常 `Ready`、没有重新配置的事件，配方 2 网关的防火墙摘要没变。建配方 3 的模板 `gw-2026.12.6`（镜像、sing-box 同上一个网关模板，约 1 分钟 `Ready`，清单里配方 3、`claudam-gw` `a043f65`），设为默认；两组先后 `rebuild-gateway` 换到它，各约 1 分 45 秒、1 分 54 秒回到 `Ready`，出口 IP 不变，没有 Warning。原来待核的三项：

| 项 | 结果 |
|---|---|
| VM 规则带 `icmp-type` | `host.fw` 里写成 `OUT ACCEPT -i net0 -p icmp -icmp-type echo-request # claudam:icmp`，读回的摘要对得上（`GatewayFirewalled` 通过） |
| 回应经 PVE 防火墙的连接跟踪回来 | 宿主机上 `tcpdump -ni any icmp` 抓到完整的一趟：工作 VM 的 `tap` → 网关组内网卡 → 网关出口网卡（源地址已伪装成 `10.200.1.x`）→ `fwln`/`fwpr` → `gwout` → `vmbr0`（源地址换成宿主机公网地址）→ 外网网卡；回应原路回到工作 VM 的 `tap`，三次都回 |
| 宿主机的 SNAT 对 ICMP 生效 | 同上，出 `vmbr0` 时源地址是宿主机公网地址 |

网关里读到：`/proc/sys/net/ipv4/ip_forward` 是 1，`forward`、`post_nat` 两条链和渲染的一致。同一次抓包里，工作 VM ping `gwout`、`plat` 网关都由网关回「管理性禁止」。

已交付的工作 VM 不再跑验收探测（01 第 6.8 节），重建网关之后核对靠 `verify` 动作带 `includeWork`（04 第 7.4 节）。第一组重建后 11 秒跑的那次，`pingAllowed` 为假、其余各项都过；3 分半后再跑通过，抓包就是这一次的。第二组重建后约 8 分钟跑，通过。第一次为什么不过**没查明**：推测是网关重建后组内网卡的 MAC 变了，工作 VM 的邻居缓存里还是旧网关的，最先跑的 ping 赶上了重新解析（TCP 的几项靠重传挺过去了）；没进工作 VM 看，不能当事实用。

### 2.34 Cloudflare 的代理（官方文档，2026-12-20 和 21）

08 第 5.20 条用到的几条。读的是 `developers.cloudflare.com` 的文档，**都没有实测**；「待核」一栏是方案 `proposals/work-service-access.md` 第 12 节的编号，在 M13 的真机那一轮用测试组核，核之前不能当既定事实来依赖。比较几种做法时查的其他产品（隧道、Workers、Spectrum 等）在 `proposals/work-service-access-options.md` 第 9 节。

| 事实 | 文档 | 待核 |
|---|---|---|
| 所有套餐都能建开代理的通配 DNS 记录；`*` 必须是最左一段；同名的精确记录优先于通配 | `dns/manage-dns-records/reference/wildcard-dns-records/` | C1、C11 |
| 免费的边缘证书盖域名本身和下面一级的名字，再深的不盖 | `ssl/edge-certificates/universal-ssl/limitations/` | C1 |
| 「完全」「完全（严格）」两种模式按访客用的协议回源：访客用 `http://`，就明文连源站的 80。严格模式只在走 HTTPS 时核源站证书。「严格（仅限 SSL 源拉取）」一律用 HTTPS 回源，只有企业版有 | `ssl/origin-configuration/ssl-modes/full-strict/`、`…/ssl-only-origin-pull/` | C2 |
| 源站 CA 的证书：有效期 7 天到 15 年；可以贴自己的签名请求，私钥不交给 Cloudflare；表单缺省填域名本身和下面一级的通配，至多 200 个名字；只有 Cloudflare 认它；到期不提醒 | `ssl/origin-configuration/origin-ca/` | C10 |
| 认证源站拉取：Cloudflare 回源时出示客户端证书，拒不拒由源站自己配。有全局的（全体客户共用一张）、区域级的、按名字的（后两种用自己上传的证书）。SSL 模式是「关闭」「灵活」时不起作用。各套餐都标「有」，没分开说哪种套餐能用哪种。区域级的可以在网页上传（也可以走接口），传的必须是末端证书（`CA:FALSE`），传 CA 的会被拒；到期前 30 天和 14 天可以设提醒 | `ssl/origin-configuration/authenticated-origin-pull/` | C9、C12 |
| 等源站的响应头最长 125 秒，超过回 524；往源站写数据 30 秒没进展就断；连源站 19 秒连不上回 522。免费到 Business 都改不了 | `fundamentals/reference/connection-limits/` | C5 |
| 请求体上限：免费套餐 100 MB，超过回 413 | `cache/concepts/default-cache-behavior/` | C5 |
| WebSocket 各套餐都支持；空闲多久断，官方只说「一段时间」，社区说约 100 秒；发布新版本时会断开，建议客户端发心跳、会重连 | `network/websockets/` | C3 |
| 代理缺省不把响应攒起来；会改写内容的功能可能会 | `rules/page-rules/reference/settings/` | C3 |
| gRPC 各套餐都可以，要在网页上打开；要 443、TLS、ALPN 协商出 HTTP/2，SSL 模式为「完全」或更严 | `network/grpc-connections/` | C4 |
| HTTP/2 回源要源站经 ALPN 宣告 h2，否则退回 HTTP/1.1 | `speed/optimization/protocol/http2-to-origin/` | C4 |
| 缺省按扩展名缓存（图片、CSS、JS、压缩包等），HTML 和 JSON 不缓存；认源站回的 `Cloudflare-CDN-Cache-Control`；免费套餐有 10 条缓存规则 | `cache/concepts/default-cache-behavior/`、`cache/concepts/cdn-cache-control/` | C6 |
| `CF-Connecting-IP` 是连到 Cloudflare 的客户端的地址；`X-Forwarded-For` 是追加，前面的部分客户端可以伪造。官方建议只在认证过的回源连接上信它。客户端自己带的 `CF-Connecting-IP` 会被换掉是社区的说法 | `fundamentals/reference/http-headers/` | C8 |
| 免费套餐要把整个域名的名称服务器换到 Cloudflare；先关掉注册商那边的 DNSSEC；导入的记录要自己逐条核对，包括代理开没开 | `dns/zone-setups/full-setup/setup/` | C11 |

### 2.35 从外面用工作 VM 里的服务：沙箱核对（2026-12-22）

08 第 5.20 条，M13-02。核的是方案 `proposals/work-service-access.md` 第 12 节的 V 各项；材料在 `docs/reference/service-lab/`。没碰真机，没碰 Cloudflare。

**环境。** 负责人电脑上的 Docker（ARM），一个特权容器里几个网络命名空间：Cloudflare 的边缘（用 `198.51.100.0/24` 代替它的地址段）、宿主机、网关、工作 VM。宿主机上是 Caddy 2.11.9 和仓库里的 `deploy/host/Caddyfile` 加服务站点，管理界面的证书向 Pebble 申请；网关里是 `claudam-gw` 现在渲染的规则加 M13 的几条，sing-box 1.14.8；claudam-control 的内部接口用假的代替。V5 另在嵌套的 PVE 9.3.1 里核；连接跟踪表在一台小 VM 里核（Alpine 3.24 的内核 6.18.70），因为表的大小在容器里改不了。

| # | 结果 |
|---|---|
| V1 | 过。通配站点用静态证书、要客户端证书，管理界面的站点自动申请证书，两者在同一个 443 上互不影响；不带客户端证书、带别的 CA 签的，握手被拒；`Host` 和 SNI 不一致回 421。没有站点文件时 Caddy 照常启动。源站证书里带了域名本身时，Caddy 真的会拿它给管理界面用、不再申请；`ignore_loaded_certs` 改不了这一点，所以部署器必须拒绝这种证书 |
| V3 | 过。WebSocket（单条 4 MiB）；SSE 每个事件的延迟不超过 17 毫秒；上传 300 MiB、下载 500 MiB，内容一致；45 秒才开始回的请求 |
| V4 | 过，做法改了（见下）。网关上只有宿主机的 `gwout` 地址连得到服务端口 |
| V5 | 过。网关看到的来源是 `10.200.1.1`；连接在分区 0 和 1 各有一条，回包正常；没开的端口、宿主机的别的地址、另一台网关（冒用 `10.200.1.1` 也一样）都连不到 |
| V6 | 过。Claude Code 2.1.356 用 `ANTHROPIC_BASE_URL` 加 `ANTHROPIC_AUTH_TOKEN` 经整条路能用，密钥错了被拒。Meridian 见第 2.23 节 |
| V8 | 每秒 300 个小请求：中位数 1 毫秒，Caddy 约 0.25 核，sing-box 和假的内部接口各约 0.05 核。内存和数值见下 |
| V10 | 过。gRPC 官方的 13 个互通用例（一元、双向流、trailer、错误码）走 `h2c`；`h2c`、`https`（自签）的上游对 HTTP/1.1、HTTP/2 的客户端都通；协议选错回 502 `upstream_unreachable` |
| V12 | 改了一处之后过。31 分钟：一个字节都没有的 WebSocket、每 15 秒一个事件的 SSE 都没断，网关的 nftables 和 sing-box 不掐长连接。安静超过 60 秒的几种流见下表最后一行；改好之后又核了安静 65 秒和 30 分钟的（SSE、上传、gRPC 双向流），一个都没断，之后的请求还走原来的连接；安静 31 分钟和 2 小时的 WebSocket、SSE，每 20 秒一个事件、连续 2 小时的 SSE（360 个事件一个不少），也都没断 |
| V14 | 过。`Authorization`、`Cookie`、`X-Api-Key`、`Origin`、预检请求原样到服务；`X-Forwarded-For` 只有 `CF-Connecting-IP` 的值，伪造的 `X-Forwarded-*`、`X-Claudam-*` 进出两个方向都被换掉或去掉；`Cloudflare-CDN-Cache-Control: no-store` 盖得住服务自己写的，平台的错误上也有。Caddy 会加 `Via`；客户端自己写的 `X-Real-IP` 原样过去，服务不能信它 |
| V16 | 过。地址段以外的来源、别的名字、域名本身、IP：直接断开，一个字节不回。只收 HTTPS 的端口回 308，路径和查询都在，`//` 开头的路径换成 `/`；`ws://` 通。例外：`Host` 是空的请求由 Caddy 的 HTTP 层先回一个空的 400 |

**和原来的设计不符、已经改了文档的：**

| 原来 | 沙箱里看到的 | 改成 |
|---|---|---|
| `cloudflare_only` 里直接写 `abort` | Caddy 把它排在 `route` 后面，地址段以外的来源从 80 进来了 | 写成 `handle @outside { abort }` |
| 错误处理不分状态码 | 421 被改成了 502；claudam-control 的 500、503 原样漏给调用方 | 只处理 502、503、504；5xx 的回答转成 502 `route_unavailable`（2026-12-25 起是 503） |
| 不记访问日志就够了 | 响应转到一半断了时 Caddy 记一条警告，里面 `X-Api-Key`、查询串是明文（只遮 `Authorization`、`Cookie`） | 主 `Caddyfile` 加日志过滤，去掉请求的头和网址 |
| `https` 上游没提 `Host` | Caddy 2.11 把 `Host` 换成网关的地址 | 显式写 `Host` |
| `h2c` 端口上的 WebSocket 没提 | 升级请求走不了 HTTP/2 的上游连接，502 | 升级请求改走 HTTP/1.1 |
| 每个服务端口一个 sing-box 入站 | 32768 以上的端口，sing-box 刚用它当过本地端口时听不上：49 秒里失败 25 次，`apply` 只等 20 秒 | nftables 把服务端口都重定向到一个入站（7892）。没有再失败；加端口不用重启 sing-box，开着的流不断 |
| 关端口只改规则 | 已经建立的连接照常能用 | 少了端口时重启 sing-box |
| 每秒 50 个新建，超过丢弃 | 200 个并发时大量请求等到超时或失败 | 每秒 500 个、突发 1000，超过回 RST |
| 连接跟踪表 16384 条 | 见下 | 65536 条，`TIME_WAIT` 30 秒 |
| 「平台自己不设读写超时」 | Caddy 2.11 自己有：每次读、写缺省各 60 秒（`modules/caddyhttp/app.go`）。HTTP/1.1 的响应，最后一次输出之后安静超过 60 秒再结束，收尾那几个字节发不出去，客户端看到的是 TLS 的 `bad record MAC` 或者半截响应；上传中间停 60 秒、gRPC 双向流里客户端 60 秒不说话，都会断 | 服务站点加 `timeouts`：写 1 分钟、读 24 小时。写的一侧数值没变，起作用的是它在请求结束时把时限重新算一遍 |

**连接数和新建速率。** 网关对一组合计 256 个并发，正好在第 257 个拒绝。Caddy 到网关的空闲连接也算在里面：每个端口最多留 256 个空闲的，刚忙过一个端口，另一个端口有约一半的请求回 502，空闲连接收掉才恢复；留 128 个以下就几乎没有。留得少，忙时就要不停新建。定为留 128 个、4 秒（比 Node 缺省的 5 秒短，免得用到服务正要关的连接）、每秒 500 个新建：

| 负载 | 结果 |
|---|---|
| 每秒 600 个、每个 300 毫秒，240 个并发 | 0 失败 |
| 200 个并发不停地发，每个 5 毫秒（12000 到 15000/秒）、50 毫秒（约 3600/秒） | 0 失败。每秒 200 个新建时，留 64 个失败约 30%，留 128 个失败约 15% |
| 200 个并发不停地发，服务立即回（约 14000/秒） | 5% 到 11% 回 502。真的服务到不了这个速度，没有再放宽 |
| 忙完一个端口 1 秒后，另一个端口 150 个并发 | 约 2000 个里 0 到 5 个失败（128 个空闲的加 150 个，短时间超过 256） |

**连接跟踪表会被撑满。** 每个服务连接在网关上占两条，关掉之后还要留 120 秒。表按现在的 16384 条，每秒 450 个新建，20 秒内就满；满了之后内核几乎不回收，直接丢包，工作 VM 自己往外的新连接 940 个里有 550 个超时。只把 `TIME_WAIT` 减到 10 秒不够，过期的条目不会马上清掉，照样满。改成 65536 条、30 秒之后，每秒 490 个服务连接加工作 VM 每秒 190 个往外的连接，持续 1 分钟，最多约 30000 条、7 MiB，一个包没丢。现在的网关也有同一个弱点：工作 VM 自己每秒 200 个新建（上限）持续几十秒，按数目算也会撑满它自己那台网关的表；没有实测，只影响这一组，换到配方 4 就跟着解决。

**Caddy 的内存。** 每条同时开着的流约 160 到 190 KiB：

| 内存上限 | 同时开着的流 | Caddy 用掉 |
|---|---|---|
| 256 MiB | 240 | 103 MiB |
| 256 MiB | 990 | 约 240 MiB |
| 256 MiB | 2400 | 被内核杀掉，管理界面和所有服务网址一起断，systemd 再拉起来 |
| 512 MiB | 2400 | 413 MiB，最高 425 MiB |
| 1 GiB | 4800 | 736 MiB，最高 772 MiB |

八组都开到上限是 2048 条，约 400 MiB：原定的 256 MiB 装不下。负责人据此定为 1 GiB（2026-12-22，08 第 5.20 条）。

**没核的。** Cloudflare 那一侧（第 2.34 节里标了待核的各条）；登录过账号的 Meridian；x86 上的 CPU 和内存数字（这里是 ARM）；真机上的任何一项。这些都在 R15、R16。

### 2.36 从外面用工作 VM 里的服务：真机（2026-12-23，R15，还没做完）

控制面和 agent 都是 `bfc26e5`，网关模板 `gw-2026.12.7`（配方 4）。一个测试组开 3456，里面是设了 `MERIDIAN_API_KEY`、还没登录账号的 Meridian 1.98.0。从外面访问都经 Cloudflare。

| 项 | 结果 |
|---|---|
| 建配方 4 的模板 | 58 秒 `Ready` |
| 测试组换到它 | 101 秒回到 `Ready`，出口 IP 不变，工作 VM 没重启；另一组没有变化。半分钟后带工作 VM 的核对只有 `pingAllowed` 不过，之后两次全过（和第 2.33 节一样，原因没查明） |
| 开第一个端口 | 5 秒 `live`，73 秒回到 `Ready`（多出来的是重新核对代理）。网关的 VM 防火墙多了规则 5：来源 `10.200.1.1`，端口 3456；另一组的规则没变 |
| 不带密钥、密钥不对 | `/v1/*`、`/profiles`、`/settings`、`/plugins`、`/telemetry`、`/metrics` 都回 401，是 Meridian 自己的回答。每秒一次共 40 次、30 个并发，全是 401；平均 0.64 秒（从美国西海岸） |
| 不经 Cloudflare 直连宿主机的 443、80 | 443 握手被拒，80 直接断开 |
| C1 | 开代理的 `*` 能用；边缘证书的名字是 `*.<域名>` 和 `<域名>` |
| C2 | 「始终使用 HTTPS」开着时 `http://` 回 301；边缘宣告 HTTP/3。关掉之后的那一半没核 |
| C6 | 加绕过缓存的规则之前，管理界面的静态文件第二次就是 `HIT`；加了之后一直是 `DYNAMIC`。服务自己的静态文件没核 |
| C7 | 空的、`python-requests`、`Go-http-client`、`claude-cli` 的 `User-Agent` 都没被拦；真的 SDK 没核 |
| C9 | 能用区域级的、自己上传的客户端证书，P-256 的收 |
| C10 | 能：主机名只填 `*.<域名>` 就签 |
| 没核的 | C3、C4、C5、C8、C11、C12，登录了账号的 Meridian |

**源站回的 502、504 会被 Cloudflare 换掉。** Meridian 还没起来时从外面看到的 502 没有 `X-Claudam-Error`，正文也不是平台的。官方文档说明了：源站回标准的 502、504 时，Cloudflare 回它自己的错误页（`support/troubleshooting/http-status-codes/cloudflare-5xx-errors/error-502-504/`）；让源站的错误页原样通过的设置（`origin_error_page_pass_thru`）只有企业版有。当时 03 第 4.11 节的 `upstream_unreachable`、`route_unavailable` 是 502，到不了调用方；2026-12-25 改成 503（08 第 5.22 条），从外面还没核过。租户的服务自己回 502、504 时，调用方同样看不到原来的正文。

**设了密钥的 Meridian，浏览器要用 1.99.0 以上。** 设了 `MERIDIAN_API_KEY` 之后，不要密钥的只有 `/` 和健康检查这几个路径；`/profiles`、`/settings`、`/telemetry`、`/plugins`、`/providers` 都要，因为它们能看、能改登录的账号。1.98.0 没有让浏览器交密钥的地方，点进去就是 401 的 JSON（真机上撞到的）。1.99.0（2026-12-21）加了登录页 `/login`。在本机容器里用 1.100.0、带上反代会带的头（公开的 `Host`、`X-Forwarded-Proto: https`）核过：没登录时浏览器打开上面五个页面被带到登录页；填对密钥后五个页面都是 200，填错是 401，从别的站点提交是 403；cookie 是 `Secure`、`HttpOnly`、`SameSite=Strict`，30 天；只带 cookie 调 `/v1/models` 仍是 401，接口照旧要密钥。真机上还没核。

### 2.37 用户端：Google 登录和两个站点的证书（官方文档、容器实测，2026-12-24）

对照 Google 的官方文档核过：

| 事实 | 出处 |
|---|---|
| 认人用 `sub`，不用邮箱。Gmail 地址，或 `email_verified` 为真且带 `hd` 的，Google 才对邮箱归属说了算 | developers.google.com/identity/gsi/web/guides/verify-google-id-token |
| 直接从 Google 的端点取回的 ID 令牌可以不核签名；`prompt` 只有 `none`、`consent`、`select_account`，没有「强制重新输密码」 | developers.google.com/identity/openid-connect/openid-connect |
| 支持 PKCE 的 `S256`；令牌端点是 `https://oauth2.googleapis.com/token` | accounts.google.com/.well-known/openid-configuration |
| 回调地址要是 HTTPS、公开的顶级域名、不能是 IP，`localhost` 除外；要和登记的一字不差 | developers.google.com/identity/protocols/oauth2/web-server |
| 品牌审核：首页不能只有登录框，隐私政策和首页同域名，域名要证明归属 | support.google.com/cloud/answer/13464321 |
| 只用基本权限时，测试状态下也没有名单和 7 天过期的限制 | support.google.com/cloud/answer/15549945 |

容器里试过（Caddy 2.11.9，和发布包同版本；证书用本地 CA，没有经过 ACME）。M13 的源站证书是 `*.claudam.example`，盖住了 `admin.`：

| 管理界面的站点怎么写 | `admin.claudam.example` 拿到的证书 | `claudam.example` | 服务网址 |
|---|---|---|---|
| 照现在的写法 | 通配的源站证书（只有 Cloudflare 认，浏览器打不开），日志写明跳过了自动申请 | 自己的证书 | 照旧要客户端证书 |
| `tls force_automate` | 自己的证书 | 自己的证书 | 照旧要客户端证书 |

2026-12-25 对着 Pebble（本地的 ACME 服务器）核过，Caddy 2.11.9，源站的通配证书装着：站点写 `tls force_automate` 时，Caddy 的日志照样有一句「skipping automatic certificate management」（说的是平常那一套），但证书经 TLS-ALPN-01 真的申请得下来，`admin.` 拿到的是自己的那张（`make weblab`；部署器搬过去、搬回来在 `make hostlab`）。申请不下来时 Caddy 隔 1 分钟、再隔 2 分钟重试，这期间拿出来的仍是通配的那张。

待核的在 12 第 11 节。

### 2.38 在 Meridian 的网页上登录 Claude 账号，和 Anthropic 的规定（文档、包的源码，2026-12-24）

读的是 Meridian 主干的 `docs/profiles.md`、`docs/configuration.md`，和 npm 上 1.98.0、1.99.0、1.101.0 三个包里的代码。没有运行，没有用账号登录过。

| 项 | 内容 |
|---|---|
| 网页上添加账号 | 能，不用进机器：Profiles 页填名字，打开 Claude 的登录页，把给的代码贴回来。1.98.0 的代码里已经有 |
| 先要过访问密钥 | 设了 `MERIDIAN_API_KEY` 时，浏览器先到 `/login` 填一次。这一页 1.99.0 起才有（第 2.36 节） |
| 登录之后 | 账号的令牌存在工作 VM 的 `~/.config/meridian` 下，能以 root 进这台 VM 的人都读得到 |
| 谁来启动 | 那时安装项只装上、试着起一次，不做成服务（2026-12-28 起做成服务，08 第 5.25 条）。用户不能登录机器时，要有人先设好密钥、让它听 `0.0.0.0`、把它跑起来，再把密钥交给用户 |

Anthropic 的规定（Claude Code 文档「Legal and compliance」，2026-12-24 读的）：

- 在自己的产品里预装或运行 Claude Code，要同意它的商用条款；程序不能改；不能替最终用户付费、转售或经手 Claude 的用量，每个用户用自己的凭据登录。
- 不允许第三方开发者在自己的应用里提供 Claude.ai 登录，也不允许替用户把请求经 Free、Pro、Max、Ultra 的订阅凭据转出去；不能收集、保存、经手 Claude.ai 的凭据或会话令牌。
- 用户用自己的订阅登录**没改过的** Claude Code，不受上一条限制，平台托管的也算。
- 可以用文字如实写「预装了 Claude Code」；不能让人以为是 Anthropic 做的、认可的或合作的。

由此：用户在自己的环境里登录没改过的 Claude Code，规定里写明可以。经 Meridian 用订阅账号没有这样的说法，而且它做的正是第二条说的事。负责人选了前一种（08 第 1.22 条）。

2026-12-25 重读了一遍，上面几条没有变，页面写明有疑问可以联系它的销售确认。08 第 1.24 条后来加的「由平台给 Meridian 签发访问密钥、绑定订阅」，请求正是经用户的订阅凭据转出去的，看来落在第二条里；这是我们的理解，不是 Anthropic 的答复。同日负责人定：签发的是某一台工作 VM 里 Meridian 的访问密钥，和 Anthropic 没有关系，照做（08 第 1.24 条）。

官方 Claude Code 在 SSH 终端里怎么登录（文档「Authentication」和「Troubleshoot installation and login」，2026-12-24 读的，没有用账号试过）：

1. 运行 `claude`，按提示走到登录。
2. 浏览器开不了时按 `c` 复制登录网址，或者在终端里选中复制，拿到自己电脑的浏览器里打开、登录。
3. 浏览器给出一段代码，贴回终端里 `Paste code here if prompted` 那一处。代码中间有 `#`，要复制全。贴不进去时换终端的另一种粘贴快捷键，或者改用 `claude auth login`。
4. 显示 `Login successful`，按回车。

要 Pro、Max、Ultra、Team、Enterprise 或 Console 账号，免费账号不行。退出用 `/logout`。Linux 上凭据在 `~/.claude/.credentials.json`，权限 0600。

**没核的**：经我们的接入点按 `c`，网址能不能进用户电脑的剪贴板（要看终端认不认这种写法），所以页面上两种复制办法都写。

<a id="meridian-local"></a>

### 2.39 Meridian 的接口（发布包，本机容器里实际运行，2026-12-26）

**发布包。** npm 上 2026-12-25 最新的是 1.101.0。读了包里的代码：

| 项 | 内容 |
|---|---|
| 认证 | 仍是一个实例共享的 `MERIDIAN_API_KEY`，没有多把密钥，也没有按密钥选账号。浏览器登录换来的 cookie 只管网页，不能调 `/v1/*` |
| 客户端选账号 | 请求头 `x-meridian-profile` 能逐个请求改选账号，而且优先。所以拿到共享密钥的人能用这个实例上的任何一个订阅 |
| TLS | 文档的做法是前面放反向代理，没有写自己收 HTTPS 或核客户端证书 |
| 额度的时间 | `/v1/usage/quota/all` 每个账号各有一个 `fetchedAt`，是真正取数的时刻；最外层的 `asOf` 是这次请求的时刻，不能当观测时间用（源码 1.62.7） |

所以多把密钥、逐把轮换和撤销，上游都没有，由平台在入口做（13 第 3 节）。

**运行起来看到的**（1.101.0，node 24 的容器，断网，没登录，没设 `MERIDIAN_API_KEY`）：

| 项 | 内容 |
|---|---|
| 启动 | 没有可读的 `/etc/machine-id` 就拒绝启动。工作 VM 有这个文件 |
| 有的模型接口 | `POST /v1/messages`、`/v1/chat/completions`、`/v1/responses`，`GET /v1/models`。没登录时前两个回 401，正文是 Anthropic 的错误格式。`/v1/messages/count_tokens`、`/v1/models/<名字>` 回 404 |
| 路径 | 它自己归一化：`/v1/messages/../../profiles/list` 和 `%2e%2e` 的写法都落到 `/profiles/list`，200。`/v1/%6dodels` 等于 `/v1/models`。带 `%2f`、双斜杠、末尾斜杠、大写的回 404。所以放行的路径要逐字比较 |
| 从外面不该碰到的 | `/profiles`、`/settings`、`/telemetry`、`/health`、`POST /v1/usage/quota/reset`（用掉一次额度重置）、`/v1/sessions/…` |
| 跨域 | 所有路径都带 `Access-Control-Allow-Origin: *`，`OPTIONS` 回 204 |
| `/profiles/list` | `{profiles, activeProfile, …}`。没建过配置时 `profiles` 是空的，`activeProfile` 是 `default`。每一项有 `id`、`type`、`email`、`loggedIn`、`planName`、`planLabel`、`subscriptionType` 等 |
| `/v1/usage/quota/all` | `{profiles, activeProfile, asOf}`。没建过配置时有一项 `default`，没有 `type`。每一项的 `windows` 是 `{type, utilization, resetsAt}`：`type` 取 `five_hour`、`seven_day` 等，比例是 0 到 1，时间是毫秒。没登录时 `windows` 是空的，`error` 是 `no_token`。用接口密钥的配置 `error` 是 `not_oauth` |
| `/health` | 登录着的时候有 `auth: {loggedIn, email, planName, planLabel, …}`；没登录回 503 |

没核的：登录了账号的 Meridian 的真实回答，真的调用一次。

**Caddy 问两次**（`claudam-web` 用的那个镜像，本机容器）。第一次的回答写明要核对密钥时才问第二次；普通端口的 `x-api-key`、`Authorization` 没有出现在 claudam-control 那一侧；核过之后上游收不到这两个头，查询照旧；客户端自己写的 `X-Claudam-` 头不起作用。

**接入点**的 sshd 是 `DisableForwarding yes`（04 第 14.8 节），用户不能经 SSH 转发端口，打不开 Meridian 的管理页面。

另核 [RFC 7636 第 4.5 节](https://www.rfc-editor.org/rfc/rfc7636#section-4.5)，Google 登录的 PKCE 交换需要客户端原始 verifier。临时状态的保存规则见 12 第 3.2 节。

---

### 2.40 搬管理界面：真机（2026-12-26，R17）

| 项 | 结果 |
|---|---|
| 升级控制面 | `bfc26e5` 到 `24dab15`（迁移 16、17），连备份、下载在内约 16 秒。备份拷到了负责人的电脑，摘要对得上 |
| 搬到 `admin.` | 一次做成，连申请证书在内不到 20 秒。没有走到退回那一步，退回只在 `test/hostlab` 里核过 |
| 从外面看 `admin.` | 200，证书是 Let's Encrypt 签的；没登录时管理接口 401，用户接口 404 |
| 从外面看主域名 | 503，「还没开放」的页面；管理接口和用户接口都是 503 |
| 服务网址 | 已开的端口升级前、升级后、搬完后都是 200，没有因为 08 第 8.19 条停下；没开的名字 404 |
| 在新地址登录 | 能登录（负责人确认） |
| `services-check` | 关掉代理后全部通过（负责人运行）：不带 Cloudflare 的客户端证书直连 443 被拒（`certificate required`），80 对 Cloudflare 以外的来源直接断开 |

**在开着代理的电脑上跑 `services-check` 会误报。** 升级前后和搬完后跑的三次，直连 443、80 那两项都不过：回答里带着 `Server: cloudflare` 和 `CF-RAY`，请求到了 Cloudflare，没有直连宿主机。关掉代理再跑就过了。

旧会话：主域名上管理接口已经是 503，旧会话在那里用不了；拿旧会话去新地址被拒，只在 `test/hostlab` 里核过。

没核的：平台自己的 503 经 Cloudflare 之后的样子。

### 2.41 打开用户端：真机（2026-12-27，R18，还没做完）

| 项 | 结果 |
|---|---|
| 打开之前 `portal-check` | 全部通过：版本里有用户端的页面，宿主机连得到 `oauth2.googleapis.com` 的 443，主域名只解析到宿主机。没带 `--smtp`，SMTP 服务器的端口没核 |
| `portal-on` | 一次做成，十几秒；页面、用户接口都有回答，主域名上没有管理接口 |
| 注册开关 | **开着**，任何人都能注册，条款还是草稿。发现后马上 `portal-off`，从打开到关上约半分钟。没填完的注册只在内存里，随重启清掉；这半分钟里有没有建成账号，等负责人在「用户」页看 |
| 第一次关上以后 | 主域名 503，管理界面和服务网址照常 |

原因：注册开关在用户端关着时也能打开，而 `portal-on` 只在做完之后说出注册的状态，不在之前核。当天改成注册开着就拒绝打开（09 第 16.3 节）。

**第二次打开**（同一天，负责人关掉注册之后）：`portal-on` 先核到注册关着，十几秒做成，用户端从这时起开着。从外面核过：首页、登录、注册、条款、隐私各页 200；没登录时用户接口 401；`portal-check` 全部通过（注册关着，邮件已配置，Google 没配）；主域名上没有管理接口，管理界面的名字上没有用户接口；已开的服务网址照常。

**装名单**（同一天，第二次打开之后约一分钟）：`portal-pilot --emails` 送上去 2 个地址，约 10 秒做成，输出里只有个数。从外面核过：用户端的选项里公开注册关着、受限演练开着；主域名、管理界面、已开的服务网址都是 200。用测试邮箱注册、收信、申请、连接还没试。

**测试邮件**（用普通的 Gmail 邮箱发，收件的也是 Gmail）：系统页写「发出去了」，但收件箱里没有。2026-12-26 的那一封在垃圾箱里找到，Gmail 写的理由是和以前认定的垃圾邮件相似；后来再发的一封，负责人没有找到，去向没查清。「发出去了」只说明发信服务器收下了，之后退信、进垃圾箱，控制面都不知道。能确定的是宿主机连得到这家 SMTP 服务器，登录也通过。

**换成 Resend**：宿主机连得到 `smtp.resend.com` 的 465。系统页的测试邮件收到了，用户端的注册信没收到。负责人找到的原因：演练名单里第一个地址写错了，注册时填的正确地址不在名单里，按设计不发信，页面也不提示。改好名单重新装上（约 7 秒，2 个地址）；改完之后再注册，负责人收到了注册信；在收件箱还是垃圾箱没有说。

**第一次开通停在装环境**：前九步都通过，`WorkSoftwareInstalled` 停在 `RetryBudgetExhausted`，`meridian` 第 1 版在脚本里退出，退出码 127（找不到命令），连着 3 次。脚本第一条就是 `npm install`，模板里没有 Node；页面上的失败记录和「没有先装 `nodejs`」对得上，日志原文没有看到。用户端的申请页按名字的次序提交，不是勾的先后：两项都勾，`meridian` 也排在 `nodejs` 前面，同样会停在这里。页面和批准时都不核对，只有说明里写着「排在 nodejs 后面」。因此加了「要先装」（08 第 5.23 条）。负责人在组详情的「改安装项」里加上 `nodejs`、排到前面，存了之后接着装，装好了，没有重开这一组。另有一处限制：当时保存的发件地址在 `resend.dev` 下，是 Resend 的试用地址，官方文档写明它只能发到注册 Resend 账号用的那个邮箱，发给别人回 403，要先验证自己的域名。当时主域名和几个常用的子域名上都没有 Resend 的 DKIM 和退信记录。

**升级到带「要先装」的版本**（同一天，用户端开着）：控制面 `24dab15` 到 `49cb292`（迁移 18），连备份、下载在内约 11 秒。备份拷到了负责人的电脑，摘要对得上。升级后核过：`portal-check` 全部通过（注册关着、受限演练开着、邮件已配置、Google 没配）；主域名、注册页、管理界面都是 200；两边送出来的页面里有「要先装」的新文字；`services-check` 和升级前一样，只有直连 443、80 的两项不过，这台电脑开着代理（第 2.40 节）。没核的：真的数据库里 `meridian` 带上了 `nodejs`，只勾 `meridian` 的申请，用新版本真的装一次。

**连接测试组**（同一天，升级之后）：负责人说连上了。登录 Claude Code 之后有没有正常问答，没有单独说。Meridian 还没试。

**升级到安装项全部自动装的版本**（2026-12-28，用户端开着）：控制面 `49cb292` 到 `3f97f55`（迁移 19），连备份、下载在内约 12 秒。备份拷到了负责人的电脑，摘要对得上。升级后核过：`portal-check` 全部通过；`services-check` 和升级前一样，只有直连 443、80 的两项不过；用户端、管理界面都是 200，送出来的页面里有「会装好这些」「安装次序」的新文字。升级之后负责人按新方式开了一个测试组，说两项都装上并交付了；安装次序那一页和各项的用时没有单独说。

部署器同一时间只让一条命令连宿主机（宿主机上有一把锁），只读的核对也算：两条一起跑，后一条直接报错退出，要一条一条跑。

主域名在公开 DNS 上没有 MX、SPF、DMARC（只读查过，两家公开解析和域名自己的服务器回答一致）：页面上写的联系邮箱在主域名上，现在收不到信。

### 2.42 Meridian 做成系统服务、运行中登录（本机容器里实际运行，2026-12-28）

Meridian 1.101.0，Claude Code 2.1.358，arm64 的容器，直接出网。没有用真账号。

| 项 | 实测 |
|---|---|
| 换端口 | `MERIDIAN_HOST=0.0.0.0 MERIDIAN_PORT=23456` 起得来，听在 `0.0.0.0:23456` |
| `meridian` 自己的命令 | `meridian status` 只看 `MERIDIAN_PORT`，没设就去找 3456、报没有在跑。所以端口也要写进 `/etc/profile.d` |
| 做成 systemd 服务（Debian 13） | 装和起共 39 秒，起来 1 到 2 秒；脚本重跑一遍照样成功；`SIGKILL` 之后 9 秒内自己回来；重启容器后自己起来；常驻约 67 MiB |
| 运行中登录 | 放一份假的登录文件 `~/.claude/.credentials.json`，不重启，56 秒内 `/health` 从 503 变成 200、`loggedIn` 变成真。没登录的结果它会留一会儿 |
| 登录的命令 | 是 `claude auth login`。`claude login` 在这一版已经不是命令，会被当成要开一个会话；Meridian 的日志里还写着旧的 |
| 只用 Claude Code 登录 | `/profiles/list` 是空的，`/health` 有 `loggedIn` 和套餐，`/v1/usage/quota/all` 有一项 `default`。和 13 第 6 节的读法一致 |

没核的：用真账号登录、真的调用一次、x86-64 的工作 VM 上经代理装。

### 2.43 VM 的历史数据（RRD，对照源码，2026-12-28）

读的是 git.proxmox.com 上 `pve-cluster`、`pve-manager`、`qemu-server` 的主干（核对时比真机的 9.3.1 新）。真机上待核的两项在表后。为 08 第 5.26 条核的。

| 事实 | 内容 | 出处 |
|---|---|---|
| 接口 | `GET /nodes/{node}/qemu/{vmid}/rrddata?timeframe=hour|day|week|month|year|decade&cf=AVERAGE|MAX`，要 `/vms/{vmid}` 上的 `VM.Audit`。返回数组，每个元素是一个时间桶：`time`（桶起点，Unix 秒）加各字段；没有数据的字段不出现 | qemu-server `API2/Qemu.pm`；pve-cluster `PVE/RRD.pm` |
| 存储格式 | PVE 9 新建的 VM 记在 `pve-vm-9.0/<vmid>`：平均值和最大值各四档，每分钟 1 点存 1440 点、30 分钟 1 点存 1440 点、6 小时存 1440 点、1 周存 570 点 | pve-cluster `pmxcfs/status.c` 的 `rrd_def_vm_pve9_0` |
| 各 `timeframe` 取回的点 | `hour`：60 秒 × 60；`day`：60 秒 × 1440；`week`：1800 秒 × 336；`month`：1800 秒 × 1440；`year`：6 小时 × 1440。起点是「当前时刻按分辨率取整，再往前数这么多个」，终点是取整后的前一秒；最后一桶只剩 `time` 时去掉 | `PVE/RRD.pm` 的 `create_rrd_data` |
| 旧格式 | 从 PVE 8 升上来的 VM 还有 `pve2-vm/<vmid>`，取的范围起点落在旧文件里时先从旧文件按旧的分辨率取。真机装的就是 9，工作 VM 都是之后建的 | 同上 |
| 字段 | `maxcpu`、`cpu`（占分配核数的比例，0 到 1）、`maxmem`、`mem`、`maxdisk`、`disk`、`netin`、`netout`、`diskread`、`diskwrite`、`memhost`、`pressurecpusome`、`pressurecpufull`、`pressureiosome`、`pressureiofull`、`pressurememorysome`、`pressurememoryfull`。`netin`、`netout`、`diskread`、`diskwrite` 是 DERIVE，取回的是每秒字节数；压力是 cgroup 的 `avg10`（百分比） | `rrd_def_vm_pve9_0`；pve-manager `Service/pvestatd.pm` 的 `update_qemu_status` |
| `disk` | 对 VM 一律是 0（源码注释「no info available」）；`maxdisk` 是引导盘的大小 | qemu-server `QemuServer.pm` 的 `vmstatus` |
| `mem` | 先取 VM 的 cgroup 内存占用（就是 `memhost`），有气球设备、VM 里报了 `total_mem` 和 `free_mem` 才改成两者之差。工作 VM 是 `balloon=0`（04 第 5.2 节），所以 `mem` 等于 `memhost`：宿主机为它实际占用的内存，VM 里用过就算进来，释放后基本不回落 | 同上 |
| `netin`、`netout` | 按 VM 的 tap 网卡算，`netin` 是 tap 的发送，也就是 VM 收到的 | 同上 |
| 采样 | pvestatd 大约每 10 秒更新一次，RRD 按 60 秒一桶平均；VM 停着时不写，那一段是空的 | pve-manager `pvestatd.pm` |

**真机上核过**（2026-12-28，负责人同意后由我经 SSH 只读执行 `qm list` 和 `pvesh get /nodes/<节点>/qemu/11001/rrddata --timeframe hour|day|week --cf AVERAGE|MAX --output-format json`，结果存在负责人电脑的 `.local/rrd/`，不进仓库；SSH 主机密钥按 `deploy.env` 里固定的 ECDSA 指纹核对后才连）。对象是一台交付过、在跑的工作 VM（11001，4 核、4096 MiB）：

| 项 | 实测 |
|---|---|
| 分辨率和点数 | `hour` 60 个、间隔都是 60 秒；`day` 1440 个、间隔都是 60 秒；`week` 336 个、间隔都是 1800 秒。和源码一致，是 `pve-vm-9.0` 格式 |
| 字段 | 每个桶都有上表那 17 个字段加 `time`，没有别的；这台 VM 一直开着，没有只剩 `time` 的桶 |
| `MAX` | `hour`、`day` 的 `MAX` 和 `AVERAGE` 逐字节相同（1 分钟那一档一个桶只有一个采样点）；`week` 的不同，CPU 最大值到过 23%，平均值不到 3%。所以界面只在 3 天、7 天画最大值是对的 |
| `mem` | 一天里都在 4.30e9 字节左右，比分配的 4096 MiB（4.29e9）还多一点（含 QEMU 自己的开销）；7 天里有一次从约 3.5 GiB 跳到 4 GiB，之后不再回落。和上表「`mem` 等于 `memhost`」一致：这张图基本是一条贴着上限的直线 |
| 压力 | CPU、内存的 `some` 一周里都是 0，IO 最高 0.001% |
| 数值写法 | `pvesh` 的 JSON 里都是数字，没有字符串 |

再经本机的模拟 PVE 原样回放、经 agent 程序和控制面取了一遍（`make metricslab RRD=.local/rrd`，06 M14-19）：五个范围的点数是 30、60、1440、144、336，没有空值，界面画得出来。

**升级之后经真的路径核过**（2026-12-28，控制面和 agent 都升到 `fc3c462` 之后，负责人让我接着做；经 SSH 转发用管理令牌调接口，另经 SSH 只读执行 `pvesh get …/rrddata` 和 `ls /var/lib/rrdcached/db/pve-vm-9.0/`）：

| 项 | 实测 |
|---|---|
| 整条路 | 两个交付过的组，五个范围都返回 200，点数 30、60、1440、144、336。同一时刻控制面的 `1h` 和 `pvesh` 的 `hour`/`AVERAGE` 逐点对上 60 个桶，CPU、内存、网络、磁盘写、IO 压力的差都是 0 |
| 删掉的 VM 的历史留着 | PVE 删 VM 时不删它的 RRD 文件：`pve-vm-9.0/` 下还有已经不存在的 11003 到 11008 等的文件（修改时间停在删掉的那天）。号位复用时，新 VM 取回的范围里会带上前一台同编号 VM 的数据：一个 08:33 新开的组，24 小时的图在 02:30 到 08:03 有前一个组（同一号位、已删）的数据，中间断开。控制面按组的建立时刻截掉（08 第 5.26 条，03 第 4.6 节） |

**按组建立时间过滤后的真机复验（2026-12-29，时间均为 UTC）。** 按负责人要求执行 `make host-deploy VERSION=0ae286a`，控制面从 `fc3c462` 升到 `0ae286a`，连备份、下载和重启约 12 秒。升级前的加密备份已取回本机并核对 SHA-256。控制面标识和代际未变，agent 保持 `fc3c462`、在线，两个组均为 `Ready`。

新组建于 12 月 28 日 08:33:13。12 月 29 日升级前 06:42 取的 24 小时数据里，有 111 个桶起点早于建组时间，其中 80 个有 CPU 读数。升级后 06:43 再取，五个范围都没有这样的桶，两个组的 `since` 都与各自的建立时间一致（精确到秒）。

| 范围 | 新组升级后点数 | 新组首点（UTC） | 已有组升级前后点数 |
|---|---:|---|---:|
| 30 分钟 | 30 | 12 月 29 日 06:14 | 30 |
| 1 小时 | 60 | 12 月 29 日 05:44 | 60 |
| 24 小时 | 1,330 | 12 月 28 日 08:34 | 1,440 |
| 3 天 | 44 | 12 月 28 日 09:00 | 144 |
| 7 天 | 44 | 12 月 28 日 09:00 | 336 |

两次取数之间，按分钟统计的时间窗口向前移动了 1 分钟。新组的 24 小时范围去掉了建组前开始的 111 个桶，又多了最新的 1 个。3 天和 7 天都去掉了从 08:30 开始、跨过建组时刻的半小时桶。已有组建于 7 天以前，五个范围的历史都保留。两组升级前后时间重叠且保留的点，数值均未变。

对每个组，逐点对照其工作 VM 的 `pvesh get …/rrddata`（`hour`、`day`、`week` 的 `AVERAGE` 和 `MAX`）。按两个组各五个范围分别计数，控制面共返回 3,518 个点，CPU 平均和峰值、内存、网络收发、磁盘读写、三项压力共 10 个字段均与 PVE 相同，空值也一致。经公网管理入口用只读会话再查，两组各五个范围都返回 200，与经 SSH 转发取到的回答在重叠时段逐点相同。

<a id="meridian-delivery"></a>

### 2.44 Meridian 新建工作 VM 的交付与升级（2026-12-29 至 30，UTC）

**范围。** 方案 C 随 `9e0fa3d` 部署到控制面和 agent。受管安装项只在新建工作 VM 时启用实例认证，主动重装产生的新一代也走这条流程。升级不改已交付的 VM。技术约束见 [13 第 7 节](13-meridian-integration.md#managed-meridian)，风险分析见[方案 C](proposals/meridian-origin-auth.md)。

#### 12 月 29 日 · 真机交付

新开一个独立测试组，控制面 `360e5c9`，agent `9e0fa3d`，协议修订号 8。测试开始时该组无归属，未签发用户平台密钥。对原有两组只读比对，声明、工作 VM 代次、交付、接入和服务端口未变，两组均为 Ready。

| 检查 | 观测 |
|---|---|
| 调度和安装 | 无空闲代理时停在 `NoFreeProxy`。代理可用后同一组自动继续。Node.js 修订 1 和 Meridian 修订 3 依次完成，用时 22 秒和 23 秒。两项均为 Done，脚本摘要与声明相符 |
| 交付 | 声明和观测版本均为 1，15 个条件全部通过，组为 Ready，SSH 为 Active。工作 VM 第 1 代只有一个受保护端口，证书名称与组、代次、网关、端口和凭据版本匹配 |
| 访问边界 | Meridian 只监听回环地址，systemd 持有组内 TLS 套接字。nftables 输入和输出限制生效，普通用户在本机连接两个端口都被拒。TLS 1.2 被拒，回源鉴权套接字权限为 `0660` |
| 实例认证 | 分别在 VM 内通过回环和校验证书的 TLS 入口请求 `/profiles/list`。两处无密钥、错误密钥均返回 401，正确实例密钥用 `X-Api-Key` 和 Bearer 都返回 200。经 TLS 带正确实例密钥请求 `/v1/models` 返回 200 |

**密钥检查。** 经授权从测试组 SSH 入口登录并固定主机公钥，交付后未调用工作 VM 的 Guest Agent。凭据目录和文件均归 root，权限分别为 `0700` 和 `0600`。Meridian 进程取得实例密钥，普通用户无法读取凭据文件或该进程的环境。

端口变更前，在 VM 内比对进程命令行、登录环境、TLS 转发进程环境、systemd 单元、安装状态与日志、npm 日志和本次启动的系统日志。另以一次性校验值比对组详情、历史、事件和审计。上述范围内未发现实例密钥明文或私钥标记。工作 VM 的 root 能读取本组凭据。检查未覆盖全量历史日志、宿主机内存或后续变更。

**公网入口和端口保护。** 公网请求只测试无密钥或错误平台密钥。实例密钥只用于 VM 内的认证测试。

| 操作 | 结果 |
|---|---|
| 按规定方法请求五个模型接口 | 无密钥均为 401。模型列表使用错误的 `X-Api-Key` 或 Bearer 均为 401。管理、健康等路径和错误的模型接口方法均为 404 |
| 冻结、解冻 | 冻结后为 404，解冻后无密钥为 401。两种状态直接去掉标记均为 409 `MeridianPort`。保留标记并启用明文 HTTP 或 h2c 均为 400 |
| 关闭后按普通服务重开 | 关闭后为 404，保护记录保留。省略标记、明确普通 HTTP、HTTPS、h2c、允许明文 HTTP、显式解除暂停六种提交均为 409 `MeridianPort`。声明仍为版本 2，公网仍为 404 |
| 按 Meridian 重开 | 只读确认声明版本 3 已收敛，端口为 live，保留标记，未启用明文。工作 VM 代次、实例密钥引用和 SSH 登录公钥未变 |

重开期间测试组归属发生变化，随即停止主动验证。最后一行只依据控制面状态，未再次登录 VM 或从公网复测重开的端口。

#### 12 月 30 日 · 隔离回归

- `d17b66f` 更新浏览器演练，由测试端报告 `WorkSoftwareInstalled`，在进程内模拟受限的第二次鉴权 `/internal/origin`。使用临时密钥初始化，避免向测试日志输出恢复密钥。没有连接真机回源。
- `make portallab` 在 Chromium、Firefox、WebKit 上共通过 20/20。新平台密钥返回 200，错误、轮换前和已撤销的密钥返回 401，冻结后为 404，恢复后有效密钥返回 200。另用 `make weblab` 的真实 Caddy 和模拟 TLS 上游核对凭据替换与证书校验，证书名称不符时为 503，上游未收到 HTTP 请求。
- `3094a5c` 同步两端共用的图表颜色后，完整 `make ci` 通过。管理端 334 项单元测试、134 项页面测试通过，用户端 23 项单元测试、81 项页面测试通过。手机环境按条件跳过 1 项仅限桌面的用例。

#### 12 月 30 日 · 真机升级

控制面和两端网页从 `360e5c9` 升至 `d17b66f`。agent 保持 `9e0fa3d`，未重启 agent 或宿主机。

| 检查 | 结果 |
|---|---|
| 发布包和回退 | 核对发布标签与 `SHA256SUMS`。升级前自动生成的本机加密备份非空，摘要核对通过，保留上一版。安装的 23 个文件逐一匹配独立核验的发布包 |
| 入口和服务 | 管理端与用户端实际返回的 HTML、CSS、JS 均与发布包一致。`portal-check` 10/10、`services-check` 9/9。控制面可写，agent 在线，防火墙已确认。观察期内控制面本次启动后未见再重启或错误 |
| 已交付组 | 升级前后 3 组均为 Ready，SSH 均为 Active。3 个服务端口均为 live，其中 2 个标记为 Meridian，只有 1 个是受管实例。声明、代次、归属、接入、密钥引用、电源状态和端口配置均未变 |

**R18 尚未完成。** 有效平台密钥的成功调用只在隔离环境核过。真机未用真实账号登录、比对订阅或经公网完成模型流式调用，也未独立确认经 sing-box 转发后 VM 看到的来源地址。本次未在真机重装工作 VM。

## 3. 编号、地址与容量

### 3.1 编号

编号 6 位，字符取自大小写字母和数字，用密码学随机数生成。三条细则：

第一，查重时不区分大小写。编号本身保留大小写，但不会发出两个只有大小写不同的编号。原因是好几处地方并不区分大小写：PVE 的标签默认会被转成小写并合并，主机名在 DNS 里不区分大小写，Mac 的文件系统默认也不区分。

第二，去掉容易看错的 6 个字符 `0 O o 1 l I`，剩 56 个字符，约 308 亿种组合。

第三，编号发出去就不再复用。

### 3.2 由编号派生的名称

以编号 `aB3xQ9` 为例：

| 对象 | 规则 | 例子 |
|---|---|---|
| 工作 VM 名称 | `claudam-work-<编号>` | `claudam-work-aB3xQ9` |
| 网关 VM 名称 | `claudam-gw-<编号>` | `claudam-gw-aB3xQ9` |
| 本组专用 VNet | `tn<编号>` | `tnaB3xQ9` |
| VM 备注里的归属标记 | `claudam:tenant=<编号>;role=<gw 或 work>;inc=<代次>` | `claudam:tenant=aB3xQ9;role=work;inc=1` |
| 密钥名 | `proxy-<编号>`、`workpw-<编号>` | `proxy-aB3xQ9` |

VNet 名称规定 2 到 8 个字符，`tnaB3xQ9` 正好 8 个，所以编号不能再加长。标签不放编号，只放角色。

改名之前建的宿主机（`pve01`）上，这一节和下一节里带 `claudam` 的名字都还是旧写法：`cc-work-<编号>`、`cc-gw-<编号>`、`cc:` 开头的标记、`ccplat`、`cczone`、`cc-work` 等资源池。宿主机按方案 `proposals/rename-claudam.md` 第 5.4 节迁过去之前，agent 在它上面照旧写这些名字；已交付的工作 VM 迁过之后也保留旧名字（08 第 3.5 条，第 2.28 节）。本文件里注明日期的实测记录照当时读到的原样保留。

### 3.3 号位、VMID、地址

VMID 必须是整数，IP 地址也需要规律，所以每组在所在机器上占一个号位（1 到 240），只在内部用。号位在组清除后可以再用，编号不可以。以机器号 1、号位 7 为例：

| 项 | 规则 | 例子 |
|---|---|---|
| 工作 VM 的 VMID | 机器号 × 10000 + 1000 + 号位 | 11007 |
| 网关 VM 的 VMID | 机器号 × 10000 + 2000 + 号位 | 12007 |
| 模板的 VMID | 机器号 × 10000 + 9000 到 9099，按模板版本顺序分配，不复用 | 19000、19001 |
| 平台接入点的 VMID | 机器号 × 10000 + 100 | 10100 |
| 共用出口网 `gwout` | 10.200.机器号.0/24，宿主机是 .1 | 10.200.1.0/24 |
| 建模板用的临时地址 | 10.200.机器号.2 到 .9 | 10.200.1.9 |
| 网关出口地址 | 10.200.机器号.(10 + 号位) | 10.200.1.17 |
| 平台网 `plat` | 10.221.机器号.0/24，宿主机是 .1 | 10.221.1.0/24 |
| 平台接入点地址 | 10.221.机器号.2 | 10.221.1.2 |
| 平台接入点上一组的账号 | 编号（大写不被接受时用编号的小写形式，第 6.5 节） | `aB3xQ9` |
| 平台接入点上一组的对外端口 | 每组一个：宿主机公网地址上的 TCP `basePort + 号位`（`basePort` 缺省 20000，整段 20001 到 20240），经 nat 表转到接入点、端口号不变（08 第 5.14 条） | 号位 7：203.0.113.121:20007 |
| 租户的登录 | `ssh -p <这一组的对外端口> <编号>@<宿主机公网地址>` | `ssh -p 20007 aB3xQ9@203.0.113.121` |
| 网页 SSH 中转端口 | 网关出口地址上的 TCP 2222 | 10.200.1.17:2222 |
| 组内地址 | 所有组相同：网关 10.210.0.1/30，工作 VM 10.210.0.2/30 | — |
| SDN 区域、资源池 | `claudam`；`claudam-work`、`claudam-gw`、`claudam-tpl` | — |

机器号的范围是 1 到 99。

### 3.4 一组的结构

```
互联网 ── vmbr0 ── 宿主机：gwout 上是 10.200.1.1，plat 上是 10.221.1.1；对外 SNAT；两张网之间路由
                      │                                        │
   gwout 10.200.1.0/24 共用出口网，开隔离端口         plat 10.221.1.0/24 平台网
                      │ eth0 10.200.1.17                       │
                      │   防火墙出：只到本组 SOCKS5          平台接入点 10.221.1.2
                      │   防火墙入：只收平台接入点的 2222
          claudam-gw-aB3xQ9    网关 VM  Alpine  1 核 / 512 MiB / 2 GiB
                      │ eth1 10.210.0.1      2222 转接到 10.210.0.2:22
          tnaB3xQ9             本组专用网，宿主机上无地址
                      │ eth0 10.210.0.2
          claudam-work-aB3xQ9  工作 VM  Ubuntu  2 核 / 4 GiB / 40 GiB，只有这一块网卡
```

### 3.5 容量规则与算例

准入公式（控制面调度和 agent 本机准入用同一个函数）：

| 资源 | 公式 |
|---|---|
| CPU | 所有非模板 VM 的核数之和 ≤ ⌊线程数 × 1.5⌋ |
| 内存 | 所有非模板 VM 的（配置内存 + 256 MiB 开销）之和 ≤ 物理内存 − 4 GiB − 物理内存 × 10% |
| 磁盘 | 每个存储分别算：其上所有虚拟磁盘的标称大小之和 ≤ 存储容量 − 预留（`local` 50 GiB，`data2` 5 GiB） |
| 平台接入点 | 当作一台 VM 计入：没建时用预留的规格（4 核、8 GiB 加 256 MiB 开销、50 GiB，在 `local` 上）；建了之后按预留与实际的较大者 |
| 其他 | 有空号位；代理池有空闲的 |

VM 都关闭内存气球；内存不超分，磁盘不超分，CPU 按 1.5 比 1。

本机的算例。关超线程后 20 线程，内存 62.77 GiB，`local` 433.6 GiB，`data2` 格式化后约 439 GiB（以实际为准）。每组 3 核、4.5 GiB 内存（加两台 VM 的开销是 5.0 GiB）、42 GiB 磁盘。

| 资源 | 上限 | 减去平台接入点后可分给租户 | 每组占用 | 能放几组 |
|---|---|---|---|---|
| CPU | 30 核 | 26 核 | 3 | 8 |
| 内存 | 52.49 GiB | 44.24 GiB | 5.0 GiB | 8 |
| 磁盘 `local` | 383.6 GiB | 333.6 GiB | 42 GiB | 7 |
| 磁盘 `data2` | 约 434 GiB | 约 434 GiB | 42 GiB | 10 |

结论是 8 组。CPU 差 1 核、内存差 0.76 GiB 就能到 9 组，两项都在临界点上。磁盘两边合计能放 17 组，有很大富余。超线程开着的话 CPU 能放 18 组，但内存仍然只够 8 组，所以关超线程在这台机器上不影响组数。

新的一组放到标称剩余空间更多的那个存储上，8 组大致两边各一半。同一组的两台 VM 放在同一个存储上。模板都在 `local`，所以一律用完整克隆。

### 3.6 更多组需要什么样的机器

按同样的口径（关超线程、CPU 按物理核数算、每台机器预留平台接入点），单台机器要达到的最低配置：

| 目标组数 | 物理核数 | 内存 | 磁盘 |
|---|---|---|---|
| 10 | 23 | 69 GiB | 520 GiB |
| 20 | 43 | 125 GiB | 940 GiB |
| 30 | 63 | 180 GiB | 1360 GiB |
| 40 | 83 | 236 GiB | 1780 GiB |

几种配置能放多少：

| 机器（物理核 / 内存 / 磁盘） | 能放几组 | 受限于 |
|---|---|---|
| 20 核 / 62.8 GiB / 两块盘约 870 GiB（现在这台） | 8 | CPU 和内存 |
| 24 核 / 128 GiB / 1 TB | 10 | CPU |
| 32 核 / 256 GiB / 2 TB | 14 | CPU |
| 48 核 / 256 GiB / 2 TB | 22 | CPU |
| 64 核 / 384 GiB / 4 TB | 30 | CPU |

关超线程之后，大机器的瓶颈变成 CPU：单台到 20 组要 43 个物理核，大约是双路 24 核。也可以多加几台小的，比如再加两台和现在一样的，三台共 24 组。

---

## 4. 网关：选型与实测

网关用 Alpine 3.24，规格 1 核、512 MiB、2 GiB，并发连接上限 2048。里面是 sing-box 1.14.8（必须用官方的 musl 版）、nftables、Guest Agent、chrony，去掉了 sshd、DHCP 客户端和镜像自带的初始化程序。不做 IP 转发：TCP 重定向到 sing-box，UDP 用透明代理，DNS 被接管后经出口走加密 DNS（返回真实地址，不用假地址）。退路是 Debian 13，代价是磁盘至少 3 GiB。

验证方法：沙箱里没有 PVE，也没有硬件虚拟化，所以用 QEMU 以纯软件模拟启动 Alpine 的官方云镜像，经 Guest Agent 的套接字下命令（与 PVE 的 `agent/exec` 是同一个协议）；网关两块网卡，一块出外网，一块接第二台 VM 扮演工作 VM；另起一个 sing-box 当 SOCKS5 服务器。实验用的文件在 `reference/gateway-lab/`。

### 4.1 功能

| 项目 | 结果 |
|---|---|
| 内核模块（透明代理、重定向、连接数限制、限速、拒绝等） | Alpine 的 virt 内核全部自带，能加载 |
| nftables 规则加载 | 通过（nftables 1.1.6） |
| sing-box 1.14.8 配置检查与启动 | 通过，要用官方的 musl 版 |
| 网关自检：经 SOCKS5 取得出口 IP | 通过，等于 SOCKS5 服务器的出口 |
| 网关自身直连外网 | 被拦住 |
| 工作 VM 按 IP 访问 HTTP | 通过 |
| 工作 VM 按域名访问 HTTPS | 通过，看到的是出口 IP |
| DNS：查默认服务器、指定 8.8.8.8 | 都由网关接管，经出口的加密 DNS 解析，返回真实地址 |
| UDP：对外发 NTP | 通过，经 SOCKS5 的 UDP 中继拿到应答 |
| ping 外网 | 不通 |
| 访问私网地址、访问宿主机管理口 | 被拒 |
| 停掉 sing-box | TCP 立即被拒绝 |
| 再清空网关规则 | 仍然不通，没有直连 |
| 冷启动后 | 规则、策略路由、sing-box 都自己起来 |

有两项没测成，如实说明。IPv6 地址查询应返回空结果这一项，第一次我的检查写错了，改对之后沙箱的网络出口变了（从境外变成境内直连，到 1.1.1.1 的加密 DNS 不通），没法再测；DNS 的其他结论来自网络变化之前那一轮。ping 被拒时应返回「管理性禁止」的提示，Alpine 自带的 ping 不显示这类提示，只确认了不通。

### 4.2 内存

每档内存各启动一次，先看空闲，再让工作 VM 保持一批长连接（每条连接每 2 秒收 1 KB 数据），看网关还剩多少可用内存。

| 分配给网关 | 系统实际可见 | 空闲时可用 | 300 条连接时可用 | 900 条连接时可用 | 约 1900 条连接时可用 | 结论 |
|---|---|---|---|---|---|---|
| 128 MiB | 90 MB | — | — | — | — | 不可用。sing-box 一直起不来，一个端口都没监听 |
| 160 MiB | 120 MB | 69 MB | 没测 | 没测 | 没测 | 能启动，自检通过，余量太小 |
| 192 MiB | 152 MB | 100 MB | 77 MB | 38 MB | 没测 | 能用，900 条连接时接近见底 |
| 256 MiB | 216 MB | 160 MB | 140 MB | 103 MB | 51 MB | 都正常，没有触发内存不足 |

几点解读：

128 MiB 不行的原因是 sing-box 的程序文件有 93 MB。可用内存放不下它，系统不停地把它的内容换出再读回，进程实际上没在工作。

每条代理连接占 60 到 75 KB，大部分是内核里的套接字和连接跟踪。按这个数推算，256 MiB 下 1024 条连接时还剩约 93 MB 可用；2048 条时只剩 50 MB 上下，而且实测里此时 sing-box 的程序内容已经被大量换出。

Claude Code 的正常使用远到不了这个量级，几百条连接已经是很重的场景。上限的意义是防滥用。

512 MiB 这一档没有做满载实测。按每条连接 60 到 75 KB、空闲约 45 MB 推算，2048 条连接约用 190 MB，系统可见的约 467 MB 里还剩一半以上。

### 4.3 遇到并修掉的问题

| 问题 | 表现 | 处理 |
|---|---|---|
| 文件句柄上限 | Alpine 的服务默认上限 1024，一条代理连接占两个句柄，连接多到几百条后 sing-box 报「打开的文件太多」 | 服务配置里把上限提到 65536，已重测 |
| 连接跟踪表太小 | 内核按内存自动定为 2048 条，一条代理连接占两条，不到 1000 条连接就满 | 开机时显式设为 16384，已重测 |
| 镜像自带的初始化程序 | 对 PVE 生成的配置盘（cloud-config 格式）：读到了，但没有配静态地址，仍然去找 DHCP，里面的附加命令也没执行。配置盘的 user-data 整个是一段 `#!/bin/sh` 脚本时，它会执行这段脚本 | 网关不用 PVE 的 cloud-init。建模板时用的是后一种方式；之后地址和代理参数由 agent 经 Guest Agent 写入 |
| sing-box 的版本选择 | 官方默认的 Linux 版依赖 glibc，在 Alpine 上跑不了 | 用官方的 musl 版 |
| 日志增长 | 默认日志级别下每条连接约写 550 字节，一轮测试就写了 2.5 MB | 模板里加按天轮转、压缩和总量上限 |
| 大小上限其实不起作用（容器，2026-12-18） | `alpine:3.24` 的 logrotate 3.22.0：`/etc/crontabs/root` 只在每天 2 点跑 `/etc/periodic/daily/logrotate`，`maxsize` 只在 logrotate 运行时才看；`/etc/logrotate.conf` 全局开了 `dateext`，转出的文件叫 `<名字>-<年月日>`，同一天第二次因大小要转时报 `destination … already exists, skipping rotation`、不转。同一个容器里：配置加 `nodateext`，往日志里写 40 轮、每轮后用 `run-parts /etc/periodic/15min` 跑一次，每轮都转了，文件个数停在 31（当前一个加 30 份），新的 `messages` 是 0600、属 root | 两个模板加 `/etc/periodic/15min/logrotate`（crond 每 15 分钟跑 `run-parts /etc/periodic/15min`），配置加 `nodateext`、`maxsize 20M`（04 第 6.8 节） |
| Guest Agent 会把收到的命令行记进系统日志 | 如果把密码写在命令行里，会留在网关的日志中 | 密码一律走标准输入，不进命令行 |

### 4.4 `ccgw` 与模板配方的实测（2026-12-09，M4）

第 4.1 到 4.3 节用的是手工脚本。这一节用的是要装到真机上的东西：模板控制器的配方（`internal/guest`）原样经 Guest Agent 执行，网关里跑交叉编译的 `ccgw`。环境是负责人的 Mac（M1 Pro）加 Homebrew 的 QEMU，纯软件模拟，做法见第 7 节和 `test/gwlab`（`make gwlab`）。出口是 QEMU 的用户态网络，代理是 `test/socks5`，跑在 Mac 上，网关看到的代理地址是 `203.0.113.1`；当时 Mac 的公网出口是一个美国家庭宽带地址。

模板配方：

| 项目 | 结果 |
|---|---|
| 配置光盘里 user-data 整个是 `#!/bin/sh` 脚本 | 镜像自带的 tiny-cloud 执行了它（装上并起了 Guest Agent），与第 4.3 节一致 |
| 光盘设备名 | `/dev/sr0` |
| 根文件系统 | 直接建在整块盘 `/dev/sda` 上，没有分区表。盘扩到 2 GiB 后第一次开机，根文件系统已是 1.9G，配方的扩容步骤判断够大，直接跳过。谁扩的没核（串口日志里没有开机输出），推断是 tiny-cloud |
| sing-box 1.14.8 的 musl 压缩包 | 校验和对得上，解开只有一层顶层目录，配方的 `*/sing-box` 取得到 |
| 装上的包 | ca-certificates-20261020-r0、chrony-4.8-r7、logrotate-3.22.0-r0、nftables-1.1.6-r1、qemu-guest-agent-11.0.5-r0；Alpine 3.24.1 |
| chrony | 软件模拟下没有 `/dev/ptp0`，chronyd 是停止状态。真机上的 ptp_kvm 仍按 04 第 13 节第 14 项去核 |
| 用时 | 构建 VM 的 Guest Agent 约 1 分 25 秒后应答；建模板这一步共 2 分 17 秒到 3 分 21 秒，其中装包 29 秒 |

`ccgw`（06 M4 的验收项）：

| 项目 | 结果 |
|---|---|
| 从模板克隆出的网关首次开机 | Guest Agent 约 38 秒后应答 |
| `apply` 输入不合法、版本号不认识 | 分别退出 10、11，文件不动 |
| 正常 `apply` | 约 8 秒，三个服务 `started`；同样的输入再来一次，什么都不改 |
| `status` | 可用内存约 412 MB（512 MiB 的网关），连接跟踪上限 16384 |
| `selfcheck`（两轮，间隔 10 秒） | `Pass`，出口 IP 等于 Mac 的公网出口，约 52 秒 |
| 工作 VM 经网关 | 访问 `https://1.1.1.1/cdn-cgi/trace` 看到的是代理出口；A 记录有结果，AAAA 为空；ping 外网不通；访问私网地址被拒 |
| 服务起不来时还原 | 先停 sing-box，另起一个进程占住 7890，再下发新配置：`apply` 退出 32，报 sing-box 没在五个端口上监听，三个文件换回原样。放开端口后 `restart-services` 成功，配置摘要回到原来的值 |
| 自检的失败判定 | 见本节最后的表 |

第一次跑时「服务起不来时还原」没有通过：`apply` 报成功。原因是 Alpine 的 sing-box 服务脚本用 `supervise-daemon`，`respawn_max=0`（无限次重拉）、`respawn_delay=2`。sing-box 一启动就因端口被占而退出，又被拉起，OpenRC 的状态一直是 `started`；sing-box 的日志里是一串 `bind: address already in use`。`ccgw` 原来只看 OpenRC 状态。已改成：状态是 `started`，并且第 6.3 节的五个端口都由 sing-box 进程在听，最长等 20 秒（04 第 6.2、6.3、6.8 节）。`status` 和自检里「在听」的判断同样只认 sing-box 进程的 socket。改后重跑通过。

自检的失败判定：

| 注入 | 判定 |
|---|---|
| 代理密码错误 | `ProxyAuthFailed` |
| 代理拒绝 UDP 关联 | `ProxyNoUDP`，细节 `Refused` |
| 代理停掉 | `ProxyUnreachable`，细节 `ConnectFailed` |
| 代理在同一端口恢复 | `Pass` |

密钥：把实验里用过的每个代理密码（含故意写错的那个）经标准输入交给网关，在 `/var/log`、`/etc`、`/root`、`/tmp`、`/var/lib`、`dmesg`、`logread` 里搜，只在 sing-box 配置和 `ccgw` 的备份里找到。Guest Agent 的日志里只有 `guest-exec called: "/bin/sh -s"` 这样的命令行，不含标准输入的内容。

整套实验 12 分 35 秒跑完。

服务端口（2026-12-22，M13，网关的配方 4；`make gwlab` 的「services」一步，Alpine 3.24.1）：

| 项目 | 结果 |
|---|---|
| 开第一个端口 | `apply` 约 5 秒，nftables 和 sing-box 重启，7892 在听；从出口一侧的网关地址连得到工作 VM 上的服务，没开的端口连不到 |
| 再加一个 | 只重启 nftables，sing-box 的进程号不变，两个端口都通 |
| 网关重启之后 | 不用再 `apply`，两个端口都通；连接跟踪表 65536、桶 16384、`TIME_WAIT` 30 秒、半连接队列 1024，都是配方 4 的值 |
| 全关掉 | 两个端口都连不到，7892 不听，三个文件和从没开过端口时逐字节相同 |

---

## 5. 磁盘、带宽、代理池

### 5.1 磁盘

两块盘都是 Intel D3-S4510 480 GB（企业级 SATA 固态盘，TLC 闪存，带掉电保护）。按 Intel 官方规格：随机读每秒 9.5 万次、随机写 1.8 万次，顺序读写 560 / 490 MB/s，标称寿命 1.2 PB 写入。

| 情况 | 做法 |
|---|---|
| 一个租户大量读写，拖慢同盘的人 | 每台工作 VM 的磁盘设读写上限，只防滥用。起始值按单盘能力的三分之一：随机写每秒 6000 次、随机读每秒 3 万次、读写吞吐各 160 MB/s，允许 60 秒突发；满载测试后调整；突发时的速率定为持续值的 2 倍 |
| 克隆时拖慢在用的租户 | 固态盘上影响不大；本来也是逐组串行 |
| 宿主机重启后所有 VM 同时开机 | 网关先起、工作 VM 后起，间隔可以很短 |
| 宿主机自身被拖慢，API 响应超时 | agent 用宽松的超时并轮询任务状态，不把慢当成失败 |
| 固态盘写坏 | 每组每天写 20 到 100 GB 时，一块盘上 4 组，按 1.2 PB 算能用 8 年以上（每组每天的写入量是我的估计）；agent 的巡检读两块盘的磨损和健康数据，低于阈值时提醒 |

两块盘在 RAID 卡后面各自作为一块盘呈现，系统和 PVE 的 API 都读不到真实的磨损数据，只能在宿主机上用 `smartctl` 隔着 RAID 卡去读，也就是附录 A 那段命令做的事。

### 5.2 带宽与流量

月流量的统计和额度、每组的带宽限速，本期都不做。不限速意味着一个租户可以占满 1G 的上联。需要时可以随时加：网卡的限速参数经接口设置，运行中修改立即生效。

### 5.3 代理池

每组独占一个代理，不同组的出口 IP 不应相同，控制面在网关自检通过时查重。代理释放后标为本轮已用，空闲耗尽后下一次分配开启新一轮（01 第 8.3 节）。

管理页上的连接和质量检测由控制面发起，只作排查参考。网关的网络环境可能不同，开通验收以网关自检为准。这次做沙箱验证时就遇到了：同一个沙箱，网络出口从境外切到境内之后，到 1.1.1.1 的加密 DNS 立刻不通。自检包括四项：TCP 连通、出口 IP、UDP 中继、经出口的 DNS。不过时按错误类别决定换不换（见 01 第 8.3 节）。UDP 不可用的代理直接换掉，不降级成关闭 UDP。

代理清单用表格文件导入，每行是地址、端口、账号、密码。地址要求是 IP，因为宿主机上网关的防火墙规则按 IP 放行；是域名的话导入时解析并固定下来。

代理密码存在三个地方：控制面的数据库（加密）、所在宿主机上 agent 的本地库（加密）、对应的网关 VM 内部。传递时走 9443 的请求体和 Guest Agent 的标准输入，不出现在任何命令行里。

---

## 6. 网页 SSH：经网关中转

网关上的中转口在 M4 做好。平台接入点 2026-12-14 起在本期范围（08 第 5.11 到 5.13 条）：租户用普通 SSH 客户端，经宿主机公网地址上这一组自己的端口和接入点进来（08 第 5.14 条）；浏览器里的终端以后再做。设计在 04 第 14 节，本节是事实和背景。

### 6.1 形态

工作 VM 只有一块网卡，接本组专用网，不再加管理网卡，也没有共享的管理网。

每台机器有一张平台网 `plat`（改名前建的宿主机上是 `ccplat`；10.221.机器号.0/24），宿主机在上面有地址 .1，并做 SNAT 让平台接入点能出网。平台接入点在 .2。

宿主机在 `plat` 和 `gwout` 之间路由，所以平台接入点能直接到达每个网关的出口地址。网关的默认路由本来就指向宿主机，回程不需要额外配置。

每个网关在出口地址上监听 TCP 2222，把连接转接到本组工作 VM 的 10.210.0.2:22。转接由网关里已有的 sing-box 完成（一个监听入站加一条改写目标的路由规则），是第四层的转接，网关依然不做 IP 转发。

平台接入点要连某一组，就连那一组网关出口地址的 2222，用平台私钥登录，并校验工作 VM 的主机公钥（开通时记录的）。

### 6.2 防护

| 层 | 规则 |
|---|---|
| 网关 VM 的 PVE 防火墙 | 入方向默认丢弃，只放行平台接入点地址到 TCP 2222 |
| 网关自身的 nftables | 只接受从出口网卡进来、来源是平台接入点地址的 2222 |
| 网关的 sing-box | 2222 只转接到 10.210.0.2:22 这一个目标 |
| 工作 VM | sshd 只收密钥；平台公钥只用于网页 SSH |
| 平台接入点 | sshd 只收各组登记的公钥，强制命令只转到本组的中转口；关闭端口转发、代理转发、X11、`sftp`，带命令的登录拒绝，这条通路只传终端（04 第 14.7 节） |

租户之间不共享任何网络：每台工作 VM 只接在自己的专用网上，那张网上只有它和自己的网关。这一点不依赖防火墙，防火墙服务停掉时也成立。

租户从工作 VM 访问网关的 2222，会被网关的规则当成普通出网流量交给 sing-box，而目标是私网地址，直接拒绝。

### 6.3 沙箱验证（2026-12-08）

用第 4 节那套虚拟机环境，网关 512 MiB，加上中转的配置后测了四项：

| 项目 | 结果 |
|---|---|
| 平台连网关的 2222 | 收到工作 VM 的 sshd 应答（`SSH-2.0-OpenSSH_10.3`） |
| 工作 VM 看到的来源 | 10.210.0.1，也就是网关 |
| 租户从工作 VM 连 10.210.0.1:2222 | 没有任何应答，网关日志显示它被当作出网流量处理 |
| 去掉网关上放行平台的那条规则后再连 | 超时 |

另外核对了中转流量没有经过 SOCKS5。沙箱里平台是用端口映射模拟的，宿主机在两张网之间路由、PVE 防火墙放行这两点没法在沙箱里测，留到做平台接入点的那一期。实验文件在 `reference/gateway-lab/`。

### 6.4 代价和要知道的

网关停了，本组的网页 SSH 也断。此时租户本来就上不了网，管理员仍可以用 PVE 的控制台。

SOCKS5 断了不影响网页 SSH，中转不经过代理。

外面怎么连到接入点：PVE 的 API 做不了端口转发；可以由 agent 在宿主机上配，但那是宿主机上又一处要维护的规则。负责人先定由接入点连出到他自己的服务器，当天改为在宿主机的 nat 表里转一个端口（08 第 5.12 条）。PVE 不会冲掉这条规则的依据在第 2.16 节。

多台机器时，每台机器上一个平台接入点，各自只管本机的组。

### 6.5 平台接入点：要在沙箱里先核的事

A1 到 A9 是 OpenSSH、Alpine 的行为；A10 是内核的行为，照 PVE 的规则复现。B1 到 B6 是每组一个端口、一个 sshd、一把主机密钥（08 第 5.14 条）带来的。用第 7 节的方法在沙箱里做，结果补在这里，再上真机。

| # | 事 | 为什么要核 |
|---|---|---|
| A1 | Alpine 3.24 的 `adduser` 接受带大写字母的用户名，sshd 按原样匹配 | 账号名就是编号（04 第 14.8 节）；不行就用小写形式 |
| A2 | 没有 PAM 的 sshd 把密码字段为 `!` 的账号当作锁定、连公钥也拒绝；`*` 可以 | 账号不能有密码，又要能用公钥登录 |
| A3 | `ForceCommand` 下带命令、`scp`（新旧两种协议）、`sftp` 都落到 `SSH_ORIGINAL_COMMAND` 非空，被 `ccap connect` 拒绝；`DisableForwarding yes` 下 `-L`、`-R`、`-D` 都被拒绝 | 只给终端（08 第 5.13 条） |
| A4 | `-e none` 和 `ClearAllForwardings` 下，租户在接入点那一跳上开不了转发 | 同上 |
| A5 | （作废：原来是反向隧道的断线重连，改选甲后没有隧道） | — |
| A6 | （作废：原来是负责人服务器上隧道账号的限制） | — |
| A7 | 撤掉账号时结束它的进程，那个会话立即断开；重启 sshd 不断开已建立的会话 | 04 第 14.7、14.8 节 |
| A8 | 每个会话占多少内存（接入点上的 sshd 加 ssh 客户端） | 定接入点的内存（04 第 14.1 节） |
| A9 | 用 Go 的 SSH 库只做密钥交换就能读到对方的 ed25519 主机公钥，不认证 | `ccap check`、宿主机到接入点的探测、控制面从外面的探测 |
| A10 | 照 PVE 的规则搭一份：外网卡、宿主机路由、开了 `br_netfilter` 的 VNet 网桥、防火墙网桥（`fwbr`/`fwpr`/`fwln`）、`raw` 表的 `-i fwbr+ -j CT --zone 1`、nat 表的 SNAT 和我们的 DNAT。从外面连进来能完成握手并正常传数据；接入点主动连网关的 2222 也照常。不行就试 04 第 14.2 节末尾的两条退路，各自的效果记下来给负责人定 | 端口转发能不能和接入点的 VM 防火墙并用 |
| B1 | Alpine 的 OpenRC 能用 `sshd.<编号>` 这样的服务名起多个 sshd，各自读自己的配置和 pid 文件；不能的话 `ccap` 自带的启动脚本怎么写 | 每组一个 sshd（04 第 14.8 节） |
| B2 | 一个空闲的 sshd 占多少内存；240 个时接入点要多少内存（接 A8） | 定 `sizes.memoryMiB`：缺省 2048 MiB 可能要加，平台接入点在容量里预留了 8 GiB（04 第 14.1 节） |
| B3 | `MaxStartups` 和 `PerSourcePenalties` 只在一个 sshd 进程内计；一个端口被打到拒绝新连接时，别的端口照常登录 | 组和组之间互不影响（04 第 14.8 节） |
| B4 | 按目标端口限速的 nftables 写法（每秒 10 个、突发 20 个）在 Alpine 3.24 的 nftables 上能用：超出的新连接被丢，已建立的不受影响 | 04 第 14.2、14.8 节 |
| B5 | iptables 的 DNAT 只写地址时保持原目标端口；PVE VM 防火墙规则的 `dport` 写成端口段（`20001:20240`）能生效，读回的写法和摘要一致。后一半先对照 pve-firewall 源码，核过记进第 2 节 | 04 第 14.2、14.4 节 |
| B6 | 每个 sshd 只用自己的 `HostKey`：连 A 组的端口读到的是 A 组的公钥，连 B 组的端口读到的是 B 组的 | 一把主机私钥泄露只冒充得了一组（04 第 14.8 节） |


**沙箱结果（2026-12-14，M8-01）。** 环境、脚本和原始输出在 `docs/reference/access-lab/`（`NOTES.md` 说明怎么重跑）。用的是负责人 Mac 上 Docker Desktop 的特权容器，内核 `7.0.14-linuxkit`（arm64），不是 PVE 的内核，也不是 Alpine 的 `linux-virt`：A10 是内核行为，真机上还要按 04 第 13 节第 26 项再核。Alpine 一侧是 3.24.4、OpenSSH 10.3p1-r2、OpenRC 0.63.2、nftables 1.1.6。

| # | 结果 | 对设计的影响 |
|---|---|---|
| A1 | 通过。busybox 的 `adduser` 接受 `aB3xQ9`；用小写的 `ab3xq9` 登录被拒，sshd 区分大小写 | 用户名就用编号，不用改小写（04 第 14.8 节已改） |
| A2 | 通过。`adduser -D` 建出的密码字段是 `!`，sshd 拒绝公钥登录，日志 `User aB3xQ9 not allowed because account is locked`；改成 `*` 后公钥登录正常，经 `ccap connect` 的命令行进到工作 VM | `ccap account put` 建完账号要显式改成 `*`（04 第 14.8 节已改） |
| A3 | 通过。带命令：`ccap connect` 拒绝，退出 1；`scp`（缺省走 SFTP）和 `sftp`：`subsystem request failed`，因为没定义 `Subsystem`，在强制命令之前就被拒；`scp -O`：落到 `SSH_ORIGINAL_COMMAND` 非空，被拒；`-R` 报 `remote port forwarding failed`，`-L`、`-D`、`-W` 什么都拿不到，日志 `refused local port forward` | 和设计一致 |
| A4 | 通过。租户一侧和接入点那一跳都是 `-e none` 时，`~C` 作为文字到了工作 VM 的 shell（`~C: not found`），接入点上没有出现 `ssh>` 提示 | 和设计一致 |
| A7 | 通过。`rc-service sshd.<编号> restart` 后，同一个中转客户端进程还在，会话随后的命令照常有输出；`pkill -KILL -u <编号>` 后 1 秒内租户的客户端退出 | 和设计一致 |
| A8 | 每个会话在接入点上约 3.3 MiB（按 Pss：`sshd-session` 的特权进程和用户进程，加中转用的 `ssh` 客户端；10 个会话合计 33 MiB）。按 Rss 的上限约 14 MiB，多数是共享页 | 见 B2 下面的内存估算 |
| A9 | 通过。`golang.org/x/crypto/ssh` 只做密钥交换、只收 `ssh-ed25519`，在主机公钥回调里取到公钥后返回错误中止，不认证；读到的指纹和私钥推出的一致 | `ccap check`、宿主机到接入点的探测、控制面从外面的探测都照此写 |
| A10 | 通过。照 PVE 的网桥接法和规则（`tap`→`fwbr`→`fwln`/`fwpr`→`ccplat`；filter 表照 pve-firewall 源码；raw 表的分区规则 6 份、nat 表的 SNAT 各 3 份，照宿主机读回）加上 04 第 14.4 节的转发：外面登录、各 32 MiB 双向传输、空闲 20 秒后继续用、接入点连网关的 2222，都正常；范围外的 20241 不转发；接入点的 VM 防火墙照常拦 `10.200.1.17:22`。同一条入站连接在连接跟踪里有两条：0 号分区那条带目的地址转换，1 号分区那条是防火墙网桥上记的。对照组去掉分区规则也能连通，但两趟落在同一分区里撞了，内核把客户端的源端口改掉了 | 两条退路不需要（04 第 14.2 节已改）；真机按 04 第 13 节第 26 项再核 |
| B1 | 通过。`/etc/init.d/sshd.<编号>` 是指向镜像自带 `/etc/init.d/sshd` 的链接，`/etc/conf.d/sshd.<编号>` 里写 `cfgfile`，各自的 pid 文件自动是 `/run/sshd.<编号>.pid`；`rc-update add`、`del` 正常。服务脚本缺省每次启动前跑 `ssh-keygen -A`，会把镜像的主机密钥生成回来，要写 `sshd_disable_keygen="yes"`；`ListenAddress` 写了具体地址而没有 `rc_need` 时，脚本自己加 `need net` 并打警告 | 不用 `ccap` 自带启动脚本（04 第 14.8 节已改） |
| B2 | 240 个 sshd 经 OpenRC 20 秒内全部起来、都在听。每个空闲的 sshd 约 1 MiB（Pss 985 KiB，几乎全是私有的匿名页；Rss 1.7 MiB），240 个约 230 MiB | 内存估算：系统本身按 100 MiB 估（没量），加 240 个空闲 sshd，约 0.35 GiB；每个会话约 3.3 MiB，每组最多 4 个会话（04 第 14.8 节），240 组都开满是 960 个、约 3.1 GiB。缺省 2048 MiB 够同时约 450 个会话；要按开满算就是约 3.5 GiB，在平台预留的 8 GiB 之内 |
| B3 | 通过。20007 被未认证连接占满时，日志 `drop connection #… Maxstartups`，同一来源登 20008 照常；从 .51 在 20007 上连续认证失败后，20007 的 sshd 记 `penalty: failed authentication` 并拒绝这个来源，同一来源登 20008 照常。另外看到：超过 `LoginGraceTime` 的未认证连接也被记罚（`grace-exceeded`），占满名额的那个来源随后在这个端口上也被拒 | 和设计一致：名额和罚都只在各自的 sshd 进程里 |
| B4 | 通过。`nft -c` 接受 04 第 14.2 节的写法；nftables 1.1.6 读回时把 `meter` 改写成动态集合（`add @ap_new { tcp dport limit rate over 10/second burst 20 packets }` 加一个 `set ap_new { type inet_service; flags dynamic }`）。2 秒内对 20007 发 60 个连接，进来 30 个（突发 20 加每秒 10 个），同时对 20008 的 5 个全部进来；洪水之前建好的会话不受影响 | 和设计一致。`ccap` 只核对自己写的文件（`filesIntact`），不读回 `nft list`，所以改写不影响；以后要读回比对，得按改写后的写法 |
| B5 | 通过。DNAT 只写地址时保持原目标端口：连 20007、20008 分别到了各自的 sshd。PVE 一侧对照源码核过（第 2.17 节）：端口段写 `20001:20240`，存、读都不改写 | 和设计一致 |
| B6 | 通过。20007、20008 各自出示自己那一组的主机公钥，和各自私钥推出的指纹一致，两者不同；镜像的主机密钥不存在（`sshd_disable_keygen`） | 和设计一致 |

**`ccap` 实物（2026-12-14，M8-03）。** 同样的容器（Alpine 3.24.4、OpenSSH 10.3p1-r2、OpenRC 0.63.2、busybox 1.37.0、nftables 1.1.6），这次装的是真的 `ccap`，输入由 agent 一侧的构造函数生成，私钥都是当次生成、跑完即删。用例在 `test/caplab`（`make caplab`，不在 `make ci` 里），73 项全部通过。按 04 第 14.8 节走了一遍：`apply`（首次约 3.4 秒、再来一次 15 毫秒不动任何东西）、两组的 `account put`（新建约 1.2 秒）、经 `ccap connect` 登进工作 VM（有终端、没终端）、`check`、只换租户公钥不重启 sshd、第 5 个会话被拒、`restart-services` 拉起被杀掉的一组且已建立的会话不断、带着 4 个会话 `account delete`（会话随即断开，另一组照常）、删了再建。新看到的事：

| 事 | 结论 | 对设计的影响 |
|---|---|---|
| busybox 的 `deluser <编号>` | 删掉 `/etc/passwd`、`/etc/shadow` 里那一行，`cctenant` 组还在（它不是同名组） | `ccap account delete` 删完再读 `/etc/passwd` 核对，不依赖退出码 |
| OpenRC 的状态 | `rc-service <服务> status` 的输出里有 `status: started`；sshd 进程被杀后是 `crashed` | `ccap` 按这一行判断，同 `ccgw` |
| 登录那一行日志 | `auth.info ccap[<pid>]: login tenant=… from=<地址> port <端口> relay=… tty=…`，以账号的身份写进 busybox 的 syslogd；会话结束由 sshd 记 `Disconnected from user …` | 和设计一致 |
| `ssh 主机 ''` | OpenSSH 的客户端不发执行请求，按交互登录处理，进到了工作 VM | 04 第 14.8 节 `ccap connect` 第 2 步改了括号里的说法；客户端发了执行请求而命令为空时仍按带命令拒绝（单元测试） |
| `scp -O`、`sftp`、`-W`、`-R` | 都被拒，没有文件落地 | 同 A3 |
| `/usr/local/sbin` | 镜像里没有，要先建 | 同 04 第 14.9 节 |

**接入点模板（2026-12-14，M8-04）。** 模板控制器的 `Access` 配方（`internal/guest`）原样经 Guest Agent 在 Alpine 官方云镜像 `generic_alpine-3.24.1-x86_64-bios-tiny-r0` 上执行，构建 VM 按 03 第 4.4 节的规格（1 核、512 MiB、4 GiB）；再从封好的盘克隆出接入点（2048 MiB），跑嵌进 agent 的 `ccap`。环境同第 4.4 节（负责人的 Mac 上 QEMU 纯软件模拟）。接入点在 QEMU 的用户态网络 10.0.0.0/8 里，Mac 是 10.221.1.1；一组的端口从 Mac 的 127.0.0.1 转进去，中转地址 10.200.1.17:2222 转到测试里一个扮演工作 VM 的 SSH 服务。私钥都是当次生成、跑完即删。用例在 `test/gwlab/aplab_test.go`（`make aplab`），整套约 4 分钟。

| 事 | 结论 | 对设计的影响 |
|---|---|---|
| 镜像自带的 | `openssh`（含 `openssh-server`、`openssh-sftp-server`、`openssh-client-default`，都是 10.3_p1-r0，仓库里已是 -r2）、`tiny-cloud`；`sshd` 在 `default` 运行级别，`syslog` 在 `boot`；`/etc/conf.d/syslog` 是 `SYSLOGD_OPTS="-t"`；有用户 `alpine`；`/etc/logrotate.d` 里没有管 `/var/log/messages` 的 | 配方按 04 第 14.9 节把 `sshd` 移出运行级别、删主机密钥和配置 |
| 镜像的 sshd 在构建 VM 第一次开机时起来，生成了主机密钥 | 清理时删掉；克隆出的接入点上 0 把主机密钥、没有 sshd 进程、什么都不听 | 和设计一致 |
| 装包 | `apk add` 不升级镜像里已装的包，openssh 留在镜像的 -r0；仓库里的 `openssh-server-pam` 只有 -r2，在这个镜像上装不上（要连带升级 openssh），所以自检的「装了 `openssh-server-pam`」一项没在这里注入 | 模板里的 openssh 是镜像带的版本，同网关模板的做法。2026-12-16 起接入点配方改用 `apk add --upgrade`（04 第 14.9 节），容器核对见本节末尾 |
| 自检 | 真镜像上 `sshd -t` 接受 `ccap` 写的公共配置；注入「`sshd` 在 `default`」「`sshd -t` 不通过」都退出 43，并说明原因 | 和设计一致 |
| 制品清单 | `chrony-4.8-r7`、`logrotate-3.22.0-r0`、`nftables-1.1.6-r1`、`openssh-client-default-10.3_p1-r0`、`openssh-server-10.3_p1-r0`、`qemu-guest-agent-11.0.5-r0`，`#ccap` 一行取到；根文件系统 3.7G | — |
| 清理后的运行级别 | 卸掉的 tiny-cloud 留下四个指向不存在服务的链接（`boot` 一个、`default` 三个），开机不受影响。网关模板用的是同一段清理，也会这样 | 不影响功能，先记下 |
| 克隆的接入点首次开机 | Guest Agent 约 34 秒后应答；`nftables` 起来、是初始规则；chronyd 停着（软件模拟下没有 `/dev/ptp0`，同第 4.4 节）；syslogd 带 `-t -s 0`；`ccap status` 的 `configDigest` 为 `null` | 和设计一致 |
| 经 Guest Agent 起的进程的 umask | 0077（第 2.1 节）。M8-03 的 `ccap` 按缺省权限建 `/etc/ccap/keys`、`known`、`relay`，在这里成了 0700，sshd 以租户账号的身份读不到公钥，登录被拒。容器里的沙箱 umask 是 022，所以没暴露 | `ccap` 一启动把 umask 设成 022，自己建的目录显式设权限（04 第 14.8 节），加了单元测试；改后三个目录 0755，登录正常 |
| `ccap apply`、`account put`、`check` | 约 5 秒、3 秒；`check` 经中转读到工作 VM 的主机公钥，结果 `Pass` | — |
| 终端登录 | Mac → 转进来的端口 → 这一组的 sshd → `ccap connect` → 中转 → 工作 VM，约 1 秒；带命令被拒（退出 1）；别的公钥被拒。`/var/log/messages` 里有 sshd 的 `Accepted publickey` 和 `ccap[…]: login tenant=…` 两行 | 和设计一致 |
| 日志轮转 | `/etc/periodic/daily/logrotate` 在，由 crond 每天跑；手动强制转一次后 `messages.1` 留着，新的 `messages` 是 0600、属 root；之后的登录写进了新文件 | 和设计一致。syslogd 开机时自己建的 `messages` 是 0640、属组 `wheel` |
| 重启 | 这一组的 sshd 开机自己起来，Guest Agent 应答后约 35 秒能登录；仍没有镜像的主机密钥；`ccap status` 的两个摘要不变 | 和设计一致 |
| 密钥 | 两把私钥（平台私钥、主机私钥）在 `/var/log`、`/etc`、`/root`、`/tmp`、`/var/lib`、`/home`、`dmesg` 里只出现在各自的文件 | 和设计一致 |

**真机发现（R13 第 5 步，2026-12-15）。** 撤销 `7KJ3VD` 时，第一轮 `ccap account delete` 报 `the account's processes did not end`（退出 40），会话其实在前一秒已经断了。原因在接入点的 1 号进程：Alpine 缺省的 busybox `init`（仓库里的模板配方没有改它）每收完一轮退出的子进程就睡 1 秒（`init/init.c` 主循环末尾的 `sleep1()`），睡的时候不收。`account delete` 先停这一组的 sshd，`init` 收掉这个 sshd 后正在睡；随后被 SIGKILL 的账号进程里，父进程也一起被杀的那些归给 `init`，在 `/proc` 里以僵尸（`State: Z`）留到 `init` 醒来，`Uid` 那一行还在，`ccap` 照样数到。在 `alpine:3.24` 容器（busybox 1.37.0）里照这个顺序复现：停一个 `init` 名下的进程，30 毫秒后按 `ccap` 的做法每 100 毫秒杀一轮某个账号的进程。1 号进程是 busybox `init` 时，6 次都是两个僵尸留了 8 轮（约 0.9 秒）才消失；1 号进程是 Docker 的 `--init`（tini）时，6 次都是第一轮就清。`ccap` 最多数 10 次、前后约 0.9 秒，正好卡在边上。M8-03 的 caplab 用 `--init`，所以没测出来。真机上 1 号进程是什么没有直接读过。对设计的影响（负责人定「按推荐改」，2026-12-15，04 第 14.6、14.8 节）：`ccap` 数进程时不算僵尸；`account delete` 先删这一组的公钥文件；健康纠正只照看要生效、摘要已对上的组，`restart-services` 只重启它列出的、记录完好的组。`test/caplab` 改用 busybox `init` 当 1 号进程（它的 `inittab` 只有跑实验脚本这一项，跑完发 SIGUSR2 关机，容器退出码 130），和接入点一样。

**R13 第 5 步发现第 2、3 条的核对（容器，2026-12-15）。** `alpine:3.24` 容器（OpenSSH 10.3p1、nftables 1.1.6、busybox `init` 之外的条件同上）：

| 事 | 结论 | 对设计的影响 |
|---|---|---|
| `UnusedConnectionTimeout` | `sshd -t` 接受；设 5 秒时，认证后不开通道的 `ssh -N` 5 秒被断开（客户端退出 255），开着会话的连接（强制命令跑 12 秒）不受影响、跑满 12 秒。按 `sshd_config(5)`：从认证完成算起，只看有没有打开的通道；缺省 `none` 是永不断开 | `common.conf` 加 `UnusedConnectionTimeout 60`。`ccap connect` 在会话通道里，会话开着就不算空闲 |
| 按端口限并发连接数 | `nft -c` 和加载都接受 `ct state new add @ap_conns { tcp dport ct count over 16 } reject with tcp reset`（集合 `type inet_service; flags dynamic; size 240`）。一个一个地连：上限 4 时第 5 个起被拒，上限 16 时第 17 个起被拒，已建立的不受影响；一个端口满了，别的端口照常；连接关掉以后名额回来。读回时集合元素带着 `ct count over 16` | 接入点的 nftables 在限速之后加这一条，每个端口最多 16 个并发连接（`ccap` 只核对自己写的文件，不读回 `nft list`，同 B4） |
| 中转 `ssh` 的提示 | 带终端退出时的 `Connection to <地址> closed.` 只在日志级别是 `INFO` 及以上、分配了终端时打（`clientloop.c` 的 `client_loop()` 末尾）。`-o LogLevel=ERROR` 不打这句，但主机公钥对不上时整段警告和 `Host key verification failed.` 照打，连不上时 `connect to host … Connection refused` 也照打（都带中转地址）；`-q` 把这些全去掉，主机公钥对不上时租户只看到连接断开 | 只加 `-q` 会让 04 第 14.8 节 `ccap connect` 第 5 步「租户看到的是它的报错」不成立，租户看不出为什么连不上。`-o LogLevel=ERROR` 去掉退出提示、报错照留，但报错里仍有中转地址。按负责人定的用 `-q`：中转地址任何情况下都不出现。代价是主机公钥对不上时租户只看到连接断开（退出 255），原因由平台自己的 `ccap check`（`HostKeyMismatch`）报给负责人；04 第 14.8 节第 5 步随之改 |

**接入点配方升级 openssh 的核对（2026-12-16，`make aplab`）。** 同 M8-04 的环境和镜像（`generic_alpine-3.24.1-x86_64-bios-tiny-r0`）。

| 事 | 结论 | 对设计的影响 |
|---|---|---|
| 只用 `apk add --upgrade` | `openssh-server`、`openssh-client-default` 和它们拉进来的包升到 -r2，但镜像里的元包 `openssh` 和 `openssh-sftp-server` 留在 -r0：装的那几个包不依赖它们 | 配方接着 `apk upgrade` 镜像里已装的全部 `openssh*` 包（04 第 14.9 节） |
| 改后 | 装包一步约 1 分钟（软件模拟），8 个 `openssh*` 包都是 10.3_p1-r2，`apk upgrade --simulate` 无事可做；制品清单是 `openssh-client-default-10.3_p1-r2`、`openssh-server-10.3_p1-r2`，其余包的版本和 M8-04 相同 | — |
| 自检 | 这时仓库里的 `openssh-server-pam` 装得上，于是补上这一项注入：退出 43，说明「`openssh-server-pam is installed`」；另两项注入照旧 | 自检的三项都在真镜像上注入过 |
| 之后 | 启动、`ccap apply`、建账号、从外面登进假工作 VM、日志轮转、重启、密钥不落地，`TestAccessLab` 8 段全过 | 和设计一致 |

---

## 7. 沙箱里做实验的方法

给以后要在没有硬件虚拟化的环境里（例如 AI 的沙箱）复现网关实验、开发 `ccgw` 的人。

| 事项 | 做法 |
|---|---|
| 得到 QEMU | 没有 root 时：下载发行版的 deb 包，用 `dpkg-deb -x` 解到自己的目录；设置 `QEMU_MODULE_DIR` 指向解出来的模块目录 |
| 启动参数 | `-accel tcg,thread=single -smp 1`；不设的话某些版本会在初始化时断言失败 |
| 下命令 | 给虚拟机加一个 Guest Agent 的 virtio 串口，宿主一侧是 Unix 套接字；用 `guest-exec`、`guest-exec-status` |
| 后台进程 | 沙箱里后台进程不跨调用保留：整个实验放在一次调用里跑完，输出写到文件再读 |
| 等待 | 软件模拟很慢，等待要按时间而不是按次数 |
| 网络 | `unshare -rn` 可以建网桥、虚拟网卡对、多个网络命名空间，加载 nftables 规则 |
| Go 工具链 | 从 go.dev 下载；国内网络环境下模块代理用 `GOPROXY=https://goproxy.cn,direct`，校验用 `GOSUMDB="sum.golang.org https://goproxy.cn/sumdb/sum.golang.org"` |
| 注意 | 沙箱的网络出口可能在境内和境外之间变化，到 1.1.1.1 的加密 DNS 时通时不通；探测目标要可配置，结论要注明当时的网络环境 |
| 在 macOS（ARM）上 | `brew install qemu`；参数同上（`-accel tcg`）。虚拟机之间的网线用 QEMU 的 `socket` 网卡（一端 `listen`、一端 `connect`）；出口用用户态网络，`net=` 和 `host=` 指定网段和本机地址，虚拟机发往这个地址的 TCP、UDP 都落到本机的回环上。做法固化在 `test/gwlab`（10 第 6 节） |
| 兼容 S3 的本机服务（2026-12-16，`make s3lab`） | MinIO 的镜像（Docker Hub 的 `minio/minio`、quay.io）已拉不到。用 `versity/versitygw:v1.12.0`：`--cert`、`--key` 开 TLS，`--iam-dir` 加 `admin create-user` 建用户，桶策略按用户只给 `s3:PutObject`、`s3:GetObject` 时删除和列目录都回 `AccessDenied`；命令行用 `amazon/aws-cli:2.44.1` |
| versitygw 在 Docker Desktop 上 | 数据目录不能放在 macOS 共享进来的目录里（`xattrs are not supported`），放容器内；证书目录要用 `--mount type=bind`，`-v` 在这里挂出来是空目录；桶名不能放在 IP 地址前，用路径风格 |

---

## 附录 A：磁盘检查用的只读命令

在节点 Shell 里执行，只读。2026-12-08 的结果：RAID 卡后面两块盘，型号都是 `INTEL SSDSC2KB480G8`，480 GB，固态；超线程 `on`。agent 的预检会自动做同样的读取。

```bash
for n in $(seq 0 31); do
  out=$(smartctl -i -d megaraid,$n /dev/sda 2>/dev/null)
  echo "$out" | grep -qE "Device Model|Product:|Model Number" || continue
  echo "== megaraid,$n"
  echo "$out" | grep -E "Vendor:|Product:|Device Model|Model Number|Rotation Rate|User Capacity|Form Factor"
done
echo "== smt: $(cat /sys/devices/system/cpu/smt/control 2>/dev/null)"
```

读 SSH 主机密钥指纹和 8006 证书指纹的命令在《09-operations.md》第 1 节。

---

## 变更记录

2026-12-09：首版，随 v0.4 设计包。

2026-12-09：实现 M2 时补：第 2.1 节加四条权限接口的事实（角色、授权、令牌、有效权限的参数与返回结构），出处 pve-access-control。

2026-12-09：实现 M2 时补：第 2.1 节加一条 pve-firewall 守护进程的事实（10 秒周期重读、没有重读命令、`stop` 清规则），出处 pve-firewall。

2026-12-08：实现 M3 时补：第 2.1 节加一条 SDN 锁令牌的存放方式（`/etc/pve/sdn/.lock`，UUIDv7），出处 pve-network `SDN.pm`。

2026-12-08：实现 M3 时补：第 2.1 节加一条应用接口的同步部分（提交配置、放锁在返回任务号之前完成）和任务类型名，出处 pve-network `API2/Network/SDN.pm`。

2026-12-08：实现 M4 时补：第 2.1 节加一条 `download-url` 校验不符时的任务结束信息，出处 pve-common `Tools.pm`。go-diskfs v1.9.3 生成的配置光盘（Rock Ridge 加 Joliet，卷标 `cidata`）在 Linux 容器里核过：`blkid` 读出卷标，内核以 iso9660 挂载后长文件名完整；卷标用 NUL 而不是空格补齐，不影响 `blkid`。Alpine 的初始化程序和 Ubuntu 的 cloud-init 是否认这张盘，仍待在网关实验环境或真机上核。

2026-12-08：实现 M4 时补：第 2.1 节加一条删卷任务的类型与 id，出处 pve-storage `Content.pm`。

2026-12-08：实现 M5 时补：第 2.1 节加一条网卡 MAC 的自动生成（`parse_net`），出处 qemu-server。网关的基线比较因此不比 MAC，`ccgw apply` 的 MAC 从读回的配置里取。

2026-12-09：R1 后补：第 2.5 节记接入时预检在真机上读到的结论（04 第 13 节第 1、3、4、5、25 项）。直接读 `smartctl /dev/sdX` 只到 RAID 卡虚拟盘，读不到健康数据。

2026-12-09：R1 后补：第 2.5 节第 5 项写明经 `megaraid,N` 读到的字段与退出码，加 systemd 单元的顺序。

2026-12-09：加第 2.6 节，记 R2 试写的结论（04 第 13 节第 2、8、9、10 项）；SDN 预看带 `frr-diff`，应用时是否改写 `/etc/frr/frr.conf` 待核。

2026-12-09：第 2.6 节补：应用 SDN 没有改写 `/etc/frr/frr.conf`，frr 服务未启用（负责人读回）。

2026-12-09：加第 2.7 节，记 R3 的进行情况和 SDN 反复应用的事故。

2026-12-09：第 2.7 节补：PVE 网络列表里 VNet 的实际返回内容（只有 `type: vnet` 等，没有地址），恢复后不再重载网络（负责人读回）。

2026-12-09：第 2.7 节补 R3 的第 2 版：`data2` 建成、重复声明无改动、事实漏了数据盘；关掉超线程后 PVE 仍报 40 个线程，待核。

2026-12-09：第 2.7 节：超线程关掉后 PVE 仍报 40 个线程的原因已核（`read_cpuinfo` 按进程缓存），线程数改读本机；`data2` 的精确容量已核。

2026-12-09：加第 2.8 节，记 systemd 容器里的核对：开机守卫的顺序、定时器回退、注入命令预演；`OnFailure=` 每次崩溃都触发。

2026-12-09：加第 2.9 节，记 R4 第一次启用失败的原因：新建防火墙规则总在第 0 位，别名读回去掉 `/32`（已核）。

2026-12-09：第 2.9 节补 ipset 与规则源地址的核对、不确认演练的结果和发现的缺口。

2026-12-09：第 2.9 节补正常启用、网页里关防火墙和改规则、超线程和 rpcbind 漂移的结果和内核规则的字样，R4 完成。

2026-12-09：第 7 节加在 macOS 上的做法（网关实验环境，10 第 6 节）。

2026-12-09：加第 4.4 节，记网关实验环境里模板配方和 `ccgw` 的实测；sing-box 反复崩溃时 OpenRC 仍报 `started`。

2026-12-09：加第 2.10 节；第 2.1 节「存储」补 pveproxy 解析上传表单的规矩（已核），第 2.3 节补库的 `UploadWithName` 不能用。

2026-12-09：第 2.10 节补两个模板建成的结果和核实的 04 第 13 节各项。

2026-12-09：第 2.10 节补「中途崩溃」演练的结果。

2026-12-09：加第 2.11 节，记 R6 关 SSH 密码登录和 SSH 密码漂移演练。

2026-12-09：第 2.1 节补 PVE 生成的 user-data 让 cloud-init 报弃用；第 2.11 节记第一组卡在 `WorkBooted`。

2026-12-09：第 2.1 节补 Ubuntu 24.04 上 `sshd -T` 与 `sshd -G` 的区别、sing-box `reject` 对 redirect 入站的行为；第 2.11 节记验收探测的两项误判。

2026-12-09：第 2.1 节补 `agent/exec` 的 `input-data` 只能放 ASCII（pveproxy 解码后不再编码）。

2026-12-09：第 2.11 节记 `igamNE` 到 `Ready` 和 04 第 13 节第 10、14、15、17 到 20 项的结果。

2026-12-09：第 2.1 节补 Alpine 的 chronyd 带 `-F 1` 时读 PHC 被 seccomp 杀掉；第 2.11 节第 14 项写明原因。

2026-12-09：第 2.1 节补 `-F 1 -F 2` 时按二级生效、能读 PHC；第 2.11 节第 14 项记负责人的决定。

2026-12-09：第 2.11 节记新网关模板 `gw-2026.12.3` 与这一组网关重建后 chronyd 不再崩溃。

2026-12-09：第 2.11 节第 14 项记 `chronyc tracking` 的结果：通过。

2026-12-10：新增第 2.12 节 R7 真机核对：`ProxyVerified` 的 `details` 补报；SDN 预看差异的上下文行被误当作改动；开通位在第一轮步骤中被另一组拿走；停住的组无间隔地空转；关控制面时一组照样完成；网关之间不通；空闲的宿主机被调度当成离线；不通的代理让自检超时；换代理后卡在 `Blocked`。

2026-12-10：第 2.12 节记第 4 步的结果：两个坏代理各自标 `Bad`、自动换两次后 `Ready`，连败计数通过后回到 0。

2026-12-10：第 2.12 节记第 6 步重建网关的结果，补克隆出的 VM 的 `meta`：`ctime` 是模板的，`uid`、`rtime` 每次克隆都变。

2026-12-10：第 2.12 节记第 7 步重装工作 VM 的结果；控制台开着时 PVE 记一条 `vncproxy` 活动任务，agent 因此等到控制台关掉。

2026-12-10：第 2.12 节记第 8 步销毁、撤销、删除的结果：删一整组 12 秒，宿主机上没有残留。

2026-12-10：第 2.12 节记第 9 步：密码哈希不进宿主机日志，通过。

2026-12-10：第 2.12 节记第 5 步：在用的组换到坏代理不自动换、换回后恢复、工作 VM 没重启；发现换代理后巡检的旧读数引起一次多余的网关重新配置。

2026-12-10：第 2.12 节改正第 5 步的缺陷描述：误判漂移的那次纠正先读了 `ccgw status`、摘要已对上，没有真的再 apply；补修正的去处。

2026-12-11：第 2.12 节记关控制面的补做：三组串行，两组在控制面停着时完成，回来后没有重做；停晚了 3 分钟（等待脚本在 zsh 下不分词）。

2026-12-11：第 2.12 节记巡检修复的真机核对：改两次限额，没有误判的配置漂移，修复通过。

2026-12-11：加第 2.13 节：VM `status/current` 的 `uptime` 的来历（对照 qemu-server 源码）。

2026-12-11：第 2.13 节记 VM 防火墙写接口在 VM 不存在时照样接受（删网关时 agent 写回了一次），以及 R8 后两处改动的真机核对。

2026-12-11：加第 2.14 节：R9 满载的内存、磁盘实测；QEMU 磁盘限流突发的实际时长（对照源码）。

2026-12-11：第 2.14 节补网关 2000 条并发连接、突发时长的真机复测。

2026-12-11：加第 2.15 节：R10 软件包升级与重启；agent 和开机批量启动撞车。

2026-12-13：第 2.15 节补活动任务的字段（令牌任务的 `user`、`tokenid`）、控制台任务的类型、VM 锁的取值，对照源码（04 第 4.1 节「在等什么」用）。

2026-12-14：第 2 节权限补两条：`PVEAuditor` 的权限组成；读单个存储配置要 `Datastore.Allocate`（准备一致性用例对着真机时对照源码）。

2026-12-14：平台接入点进本期范围（08 第 5.11 到 5.13 条）：第 2.4 节项数改为 27；第 3.3 节加账号名和登录方式；第 6 节开头、6.2、6.4 节改写；加第 6.5 节「要在沙箱里先核的事」。

2026-12-14：负责人把外面怎么连到接入点改选甲（08 第 5.12 条）：加第 2.16 节（pve-firewall 和 SDN 怎么用 nat、raw 表，对照源码）；第 3.3 节加对外端口、登录改用宿主机地址；第 6 节跟着改；第 6.5 节 A5、A6 作废，加 A10（连接跟踪分区和入站转发）。

2026-12-14：第 2.16 节加负责人读回的 nat、raw 表和转发开关：后端是 legacy；SNAT 和连接跟踪分区的规则各有重复；全局 `ip_forward` 为 0，`vmbr0` 的转发开关待读回。

2026-12-14：第 2.16 节加负责人第二次读回：`vmbr0`、`ccplat`、`gwout` 的转发开关都是 1，`rp_filter` 都是 2；SDN 文件里的规则各只有一行。

2026-12-14：每组一个对外端口、接入点上每组一个 sshd、每组一把主机密钥（08 第 5.14 条）：第 3.3 节对外端口和登录示例改为按号位；第 6 节开头跟着改；第 6.5 节加 B1 到 B6。

2026-12-14：加第 2.17 节（pve-firewall 的端口段写法，对照源码）；第 2.16 节记下沙箱结论和 `iptables -S` 读回的写法。

2026-12-14：第 6.5 节加沙箱结果（M8-01）：A1 到 A4、A7 到 A10、B1 到 B6 都通过，A8、B2 给出内存的量。

2026-12-14：加第 2.18 节（root 的二次验证：`tfa.cfg` 的结构，负责人读回、对照 `proxmox-tfa` 源码）；第 2.5 节第 25 项指向它。

2026-12-14：第 6.5 节加 `ccap` 实物在沙箱里的结果（M8-03，`test/caplab`）：busybox `deluser`、OpenRC 状态、登录日志的写法，`ssh 主机 ''` 按交互登录处理。

2026-12-14：第 2.1 节加 Guest Agent 起的进程的 umask；第 6.5 节加接入点模板在 Alpine 云镜像上的结果（M8-04，`make aplab`），其中 `ccap` 的目录权限因 umask 出错，已改。

2026-12-14：加第 2.19 节（M8-07）：克隆的 `pool` 不带与传空串的区别、资源池成员怎么读、防火墙端口列表的报错，对照源码。

2026-12-15：第 2.16 节加负责人第三次读回（R13 第 0 步）：和前两次相同，重复的 SNAT、连接跟踪分区规则没有变多。

2026-12-15：第 2.16 节加真机读回（R13 第 3 步之后）：`CC-AP` 链和 `PREROUTING` 的挂钩和沙箱里的写法逐字相同。

2026-12-15：更正第 2.16 节「R13 第 3 步之后」读回里抄错的宿主机地址，改成和负责人贴回的原文一致。

2026-12-15：第 6.5 节末尾加 R13 第 5 步的真机发现：接入点的 busybox `init` 收子进程有约 1 秒的空档，`ccap account delete` 把僵尸当成没结束的进程；容器里复现。

2026-12-15：第 6.5 节末段补负责人的决定和对应的改动，`test/caplab` 的 1 号进程改成 busybox `init`。

2026-12-15：第 2.16 节加 R13 第 6 步的真机核对：重启 pve-firewall 之后，`CC-AP` 链和挂钩没有被冲掉。

2026-12-15：第 6.5 节末尾加 R13 第 5 步发现第 2、3 条的容器核对：`UnusedConnectionTimeout`、按端口限并发连接数的 nftables 写法、中转 `ssh` 的 `-q` 和 `LogLevel=ERROR` 各藏掉哪些输出。

2026-12-16：第 6.5 节末尾加接入点配方升级 openssh 的核对：只用 `apk add --upgrade` 时元包 `openssh` 和 `openssh-sftp-server` 不升，配方改成再升镜像里已装的全部 `openssh*`；改后全是 -r2，自检补上 `openssh-server-pam` 的注入。

2026-12-16：第 7 节加两行：兼容 S3 的本机服务用 versitygw（MinIO 镜像拉不到），以及它在 Docker Desktop 上的两处做法（备份上传，08 第 2.16 条）。

2026-12-16：新增第 2.20 节：`libpve-network-perl` 1.6.16 去掉了 SNAT 行里网段的引号，预看差异因此带 `vmbr0`，删组被挡；容器里实测 ifupdown2 pmx14 重载这种改动只做 `up`，前提是 `ifreload_down_changed` 为 0（宿主机待读回）。第 1 节软件版本改为 1.6.16。

2026-12-16：第 2.20 节记负责人读回：宿主机的 `ifreload_down_changed` 是 0，`ifupdown2` 的配置文件没改过。

2026-12-16：第 2.16 节记 SNAT、连接跟踪分区规则每应用一次 SDN 多一份的原因（`SimplePlugin.pm` 只追加、`ifreload -a` 对所有自动启动的网卡重跑 `post-up`），和负责人第四次读回（各 10 份、20 份，和推算一致）。

2026-12-16：第 2.20 节「没核的」改为结论：PVE 的预看按已应用的子网生成地址行和 SNAT 行（`SimplePlugin.pm` 的 `get_subnets($vnetid, 1)`），待应用的子网带来的行不进差异，R3 因此没被挡。

2026-12-17：加第 2.21 节（经 Guest Agent 跑长命令：对照 QEMU 和 qemu-server 主干的源码，结果只能取一次、没有超时、后台进程拿着管道就不算结束；实验待核 5 项）、第 2.22 节（Claude Code 的三种装法和系统要求，读自官方文档）。为 `docs/proposals/work-software.md` 核的。

2026-12-17：加第 2.23 节（Meridian 的安装方式、依赖、启动和登录，读自项目文档，没实测）。负责人定初步验证只装 npm 和 Meridian。

2026-12-17：加第 2.24 节：负责人在 `ag3HVE` 的工作 VM 里手动装成了 Node（经 NVM）和 Meridian；细节没贴回，第 2.23 节和方案第 14.2 节的待核项照旧。

2026-12-17：第 2.24 节补：手动装 Meridian 时要带 `--allow-scripts`（npm 12 默认不跑安装脚本，读自 Claude Code 官方文档），Claude Code 一起装成了全局包；`nodejs.org/dist/latest/` 当天是 26.15.0。

2026-12-17：加第 2.25 节（M10-01 的沙箱实验：第 2.21 节的源码结论在 qemu-ga 8.2.2 上复现；安装壳的原型；Node 官方程序依赖 `libatomic.so.1`、解压要 `--no-same-owner`、自带 npm 11 升级后才是 12；Meridian 没登录时起得来，`/livez` 200、`/health` 503；用时、流量、磁盘）。第 2.21、2.23 节的待核项改为指向它。

2026-12-17：第 2.24 节加负责人贴回的只读输出：`ag3HVE` 的工作 VM（amd64）里没有 `libatomic1`，NVM 装的 Node 是 24.24.0，npm 是 12.2.3；改正「26.15.0 带的 npm 按负责人撞上的情形是 12」（带的是 11.21.3，12 是升级来的）。第 2.25 节 amd64 有没有 `libatomic1` 改为已知，加 `dist/latest` 指哪一版。

2026-12-17：第 2.25 节加「正式的壳」：`internal/guest` 生成的两种调用经 Guest Agent 在沙箱里跑过（M10-04），启动立即结束、硬重置后 `absent` 再整项重跑都对；记下硬重置会丢掉还没写回磁盘的文件，状态文件丢了也只是读成 `absent`。

2026-12-17：第 2.25 节「正式的壳」加一句：改成全 ASCII 之后的壳在沙箱里重跑过（M10 审查后补，`run-logs/14`），结果相同。

2026-12-17：加第 2.26 节，第一组带安装项的开通（真机，R14）：时刻、经 PVE 接口和经代理的结果、`libatomic1`、主机公钥；代理上的流量、经 PVE 调 Guest Agent 的次数、交付后没有再调，按负责人贴回的只读输出。第 2.21 节加一行：经 PVE 再取同一个进程号时的报错（对照源码）。

2026-12-18：第 2.26 节加一行：开通的第一轮里控制面两分钟看不到进度（08 第 7.22 条）。

2026-12-18：加第 2.27 节，一轮做完一步就发布、条件时间在真机上的核对（M10-09，`a4UGqS`）。

2026-12-18：第 2.1 节「防火墙」守护进程一行补 `pve-firewall status` 怎么判断、输出什么：编译当前配置和内核比，有不同就输出 ` (pending changes)`（对照 pve-firewall `2afc316` 的 `Service/pve_firewall.pm`）。04 第 9.3 节第 4 步据此要求没有未应用的改动才算生效；回退脚本早就按这个字样等（04 第 9.4 节）。真机上的平常状态是 `enabled/running`、没有这个字样（`TODO-owner.md` R10 一段）。

2026-12-18：第 4.3 节加一行：Alpine 上 logrotate 的 `maxsize` 因为只每天跑一次、全局开了 `dateext`，实际不起作用（`alpine:3.24` 容器核对）。

2026-12-18：加第 2.28 节，改名为 claudam 要用到的 PVE 行为（对照源码）：SDN 名字的规则、zone 和 VNet 不能改名、VNet 换 zone 的条件、生成的网络配置里没有 zone 名、ACL 和资源池成员跟着挪、资源池和 PVE 用户角色不能改名、改 VM 名会改 cloud-init 的实例号。

2026-12-18：第 3.2、3.3、3.4 节和第 6 节开头的名字换成 `claudam` 的写法（`claudam-work-<编号>`、`claudam:` 标记、平台网 `plat`、zone `claudam`、`claudam-*` 资源池），第 3.2 节末尾注明改名前建的宿主机上还是旧名字、迁移之前 agent 照旧写（08 第 3.5 条）。注明日期的实测记录照原样保留。

2026-12-18：仓库公开，第 1 节和全文里宿主机的地址、网关、节点名、证书指纹、服务商和机房，以及真机记录里代理和出口的地址，换成占位符（第 1 节开头写明）；真值只留在本地。

2026-12-18：加第 2.29 节，控制面装到宿主机上要用到的事实：Debian 13 的 PostgreSQL 缺省配置、Docker 的缺省行为（容器实验），和部署器第一次装之前要核的四件事。

2026-12-18：M11-07，加第 2.30 节：迁到新家族用到的 PVE 行为（IPAM 在删建子网时当场改它自己的库、simple 区域的选项、子网和 VNet 的接口、预看差异的两侧、资源池的挪和删、运行中改网卡网桥的热插、改配置时带 `digest`），对照源码；第 2.28 节 IPAM 一行补上迁移时的做法。

2026-12-18：第 2.28 节加三行（布局的迁移，M11-06）：删用户不删 `token.cfg` 里的令牌秘密，所以先删令牌；已存在的令牌不覆盖、master 上的令牌策略；宿主机上的 `JSON::PP` 待核，由迁移的前置检查实地试。

2026-12-18：第 2.8 节加一行，布局迁移在 systemd 容器里的核对（M11-06）。

2026-12-18：加第 2.31 节，SDN 迁移在嵌套 PVE 9.3.1 里的演练（沙箱实测，`reference/sdn-lab/`）：宿主机的 `cczone` 没设 IPAM（区域的 `digest` 和真机录制逐字相同）；生成的配置只差版本行、平台网桥名和别名，`vmbr0` 不变；`ccplat` 网桥因为挂着接入点的网卡不被删，接入点换到 `plat` 后不通，要再重载一次；设了 IPAM 时迁移失败、回滚撤不回 IPAM 的改动。第 2.16 节 `vmbr0` 转发开关的来源、第 2.30 节热插一行随之补上。

2026-12-18：第 2.29 节补 `test/hostlab` 里核过的（M12-07）：沙箱（`EnvironmentFile` 和 `InaccessiblePaths` 一起用、claudam-web 连不上数据库、进程的能力集）、`systemd-analyze security` 的结果、套接字的属组要重启才生效、装包中途被杀之后、对等着自动重启的单元 `start` 会失败、下载断在一半；第 3 项写明域名在宿主机上解析，第 4 项写明已核过。

2026-12-18：第 2.30 节热插一行补停着的 VM 改网卡（不热插，直接写进配置，不看网桥在不在，对照 qemu-server 源码）；第 2.31 节写明 agent 已按它改（04 第 4.2、15.4 节），加一条待核：agent 读内核网桥用的 `ip -j link show` 的 `master`，演练程序对照 `/sys/class/net/<网桥>/brif` 核。

2026-12-18：第 2.31 节记上改过的迁移（`1b6d151`）在嵌套 PVE 里重跑的结果（通过）：`ip -j link show` 的 `master` 那条待核的核过了；连续 ping 下网关一侧和租户网不断、接入点断到清理做完；应用之后重启时开机不建 `ccplat`、`startall` 任务在 VM 起不来时仍是 `TASK OK`、停着的接入点冷改网卡；`ccplat` 上挂着别的网卡时 `BridgeNotRemoved`、不应用；SDN 网桥的 MAC 跟着挂着的网卡变，接入点换过去后宿主机这一头的 MAC 是新的（接入点断链时清不清 ARP 缓存没核）。第 2.30 节热插一行注明冷改网卡实测过。

2026-12-19：第 2.31 节加真机上的对象迁移：接入点断开不到 3 秒，迁后的核对和防火墙事务。

2026-12-19：第 2.29 节加真机上的只读预检：14 项全过；部署器协商到 ECDSA 主机密钥。

2026-12-19：第 2.29 节加真机上的搬家：`restore` 一次跑完，证书约 4 秒拿到，接管 0 个冲突；外部确认关掉后的变化。

2026-12-20：加第 2.32 节：改名之后第一次开组，验收探测因参数名没跟着改名（`CCPLAT_GW`）而不过，网关的拒绝按设计工作。

2026-12-20：加第 2.33 节：网关为 ping 打开转发的容器实测（08 第 5.19 条），真机上待核的三项。

2026-12-21：第 2.33 节补真机：三项都核过；重建后立即跑的一次探测 `pingAllowed` 不过，原因没查明。

2026-12-21：第 2.23 节补 Meridian 接口的认证（缺省没有）；加第 2.34 节：Cloudflare 的代理，读自官方文档，都没有实测（08 第 5.20 条，M13）。

2026-12-21：第 1 节补一行：80 端口负责人说已经开放。2026-12-22 只读核过：在 PVE 网页手加的，防火墙状态因此是 `Drifted`；同一天补进声明并应用，回到 `Confirmed`。

2026-12-22：加第 2.35 节：从外面用工作 VM 里的服务的沙箱核对（M13-02）；第 2.23 节的 Meridian 认证改成实测的结论。

2026-12-22：第 4.4 节加网关配方 4 的服务端口在 Alpine 虚拟机里的结果。

2026-12-23：加第 2.36 节：从外面用工作 VM 里的服务在真机上的第一轮（没做完），C1、C9、C10 有结论；源站的 502、504 会被 Cloudflare 换成它自己的错误页。

2026-12-23：第 2.36 节补一条：设了密钥的 Meridian 要 1.99.0 以上才能在浏览器里登录（真机上 1.98.0 撞到，1.100.0 在本机容器里核过）。

2026-12-24：加第 2.37 节：Google 登录的官方事实；源站的通配证书盖住 `admin.` 子域名时 Caddy 怎么选证书（M14）。

2026-12-24：加第 2.38 节：Meridian 能在网页上登录账号，要的版本和前提；Anthropic 对托管 Claude Code 和订阅凭据的规定。

2026-12-24：第 2.38 节加官方 Claude Code 在 SSH 终端里的登录步骤；第 2.22 节加容器里装一遍的结果（root 的 PATH 要自己加一行）。

2026-12-25：第 2.39 节区分本机 Meridian 源码、接入待核能力与 PKCE 协议要求。

2026-12-25：第 2.38 节重读规定，写明和 08 第 1.24 条的关系；第 2.39 节加发布包 1.101.0 的结论。

2026-12-25：第 2.37 节补 `tls force_automate` 对着 Pebble 的结果（M14-12）。

2026-12-25：第 2.38 节写上负责人对 08 第 1.24 条的决定。

2026-12-25：第 2.36 节：平台自己回的 502 改成 503，从外面还没核。

2026-12-26：第 2.39 节改成实测：Meridian 1.101.0 在本机容器里跑起来，记路径、归一化、三个只读接口的格式；Caddy 问两次的核对。去掉按旧方案写的两张表。

2026-12-26：第 2.29 节补装包中途被杀的一种情况：包停在 `reinstreq unpacked` 时要重装才能补齐。

2026-12-26：加第 2.40 节，R17 在真机上的结果。

2026-12-26：第 2.40 节补上在新地址登录和 `services-check` 的结果，写明开着代理会误报。

2026-12-27：加第 2.41 节，R18 第一次打开用户端：注册开着，约半分钟后关回去。

2026-12-27：第 2.41 节补第二次打开用户端的结果，注册关着。

2026-12-27：第 2.41 节补装演练名单的结果。

2026-12-27：第 2.41 节补测试邮件进垃圾箱、主域名没有邮件记录。

2026-12-27：第 2.41 节补换成 Resend 之后注册信收不到的情况。

2026-12-27：第 2.41 节更正注册信收不到的原因：演练名单里的地址写错了。

2026-12-27：第 2.41 节补改好名单之后注册信收到了。

2026-12-27：第 2.41 节补第一次开通停在装环境的情况。

2026-12-27：第 2.41 节补加上 `nodejs` 之后装好了。

2026-12-27：第 2.41 节更正：用户端的申请页按名字的次序提交安装项，不是按勾的先后。

2026-12-27：第 2.41 节补上控制面升到 `49cb292` 的结果，和部署器一次只能跑一条命令。

2026-12-27：第 2.41 节补上负责人连上了测试组。

2026-12-28：第 2.41 节补上控制面升到 `3f97f55` 的结果。

2026-12-28：第 2.41 节补上升级后开的测试组：两项都装上并交付。

2026-12-28：加第 2.42 节：Meridian 做成系统服务、换端口、运行中登录，在本机容器里实际运行。

2026-12-28：加第 2.43 节：VM 的历史数据（RRD），对照源码；为工作 VM 的监控（08 第 5.26 条）核的，真机上两项待核。

2026-12-28：第 2.43 节两项待核在真机上核过（只读，`pvesh get …/rrddata`）：分辨率、点数、字段和源码一致；`hour`、`day` 的 `MAX` 等于 `AVERAGE`；`mem` 贴着分配的上限。

2026-12-28：第 2.43 节加升级之后经真的路径核过的两项：控制面的回答和 `pvesh` 逐点相同；PVE 删 VM 时不删它的 RRD 文件，号位复用时新组的图里会带上前一台同编号 VM 的数据。

2026-12-28：第 2.43 节：号位复用那一项写明由控制面按组的建立时刻截掉。

2026-12-29：第 2.43 节补上 `0ae286a` 真机复验，记录新组和已有组五个范围的点数及与 PVE 的比对结果。

2026-12-29：第 5.3 节更新代理轮换规则和手动检测的作用。

2026-12-30 · 第 2.44 节记录 Meridian 受管实例的真机交付、密钥检查、端口保护、隔离回归和升级结果。
