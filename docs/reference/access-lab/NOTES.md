# 平台接入点的沙箱核对：文件说明

2026-12-14 为 M8-01 做的沙箱核对（07 第 6.5 节 A1 到 A10、B1 到 B6），结论写在《07-facts-and-environment.md》第 6.5 节，PVE 源码的结论在第 2.16、2.17 节。这个文件夹是原始材料：脚本可以原样重跑，`run-logs/` 是当天的输出。

## 环境

负责人的 Mac（M1 Pro）上的 Docker Desktop 29.8.2，内核 `7.0.14-linuxkit`（arm64），用特权容器。和 07 第 7 节的 QEMU 做法不同：这次要核的是内核的网络行为和 Alpine 用户态的行为，用不着整台虚拟机，容器快得多。代价是内核不是 PVE 的内核、也不是 Alpine 的 `linux-virt`，所以 A10 的结论在真机上还要核一次（04 第 13 节第 26 项）。

| 容器 | 用途 | 版本 |
|---|---|---|
| `debian:trixie` | A10：扮演 PVE 宿主机，各 VM 用网络命名空间代替 | `iptables` 1.8.11（legacy，和宿主机相同）、OpenSSH（Debian 的） |
| `alpine:3.24` | A1 到 A4、A7 到 A9、B1 到 B4、B6：扮演接入点 | Alpine 3.24.4、OpenSSH 10.3p1-r2、OpenRC 0.63.2、nftables 1.1.6、busybox 1.37.0 |

## 文件

| 文件 | 内容 |
|---|---|
| `a10.sh`、`run-a10.sh` | A10。容器当宿主机：`vmbr0`、`ccplat`、`gwout` 三个网桥；接入点和一台网关各是一个命名空间，网卡照 PVE 开了防火墙时的接法（`tap` → `fwbr` 网桥 → `fwln`/`fwpr` 虚拟网卡对 → VNet）。filter 表照 pve-firewall 源码生成的结构写，raw 表的分区规则和 nat 表的 SNAT 照宿主机读回的写（含重复）；转发规则照 04 第 14.4 节的写法和命令。`run-a10.sh main` 是设计本身，`run-a10.sh nozone` 是去掉分区规则的对照组 |
| `alpine.sh`、`run-alpine.sh` | Alpine 一侧的各项。容器自己的网络命名空间当接入点（`net0` = 10.221.1.2），命名空间 `cli` 当外面的租户；工作 VM 用 127.0.0.1:2222 上另一个 sshd 代替（中转那一跳在 07 第 6.3 节和 A10 里核过）。sshd 经 OpenRC 起，配置照 04 第 14.8 节；`ccap connect` 用一段 shell 代替，`exec` 的 ssh 命令行和设计一字不差 |
| `keyscan/main.go` | A9：用 `golang.org/x/crypto/ssh` 只做密钥交换、只收 `ssh-ed25519`，不认证就读到对方的主机公钥。带构建标签 `aplab`，不进 `make ci` |
| `run-logs/` | 当天的输出：`a10-main.log`、`a10-nozone.log`、`alpine.log` |

## 重跑

```bash
docs/reference/access-lab/run-a10.sh main
```

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags aplab -o /tmp/aplab-bin/keyscan ./docs/reference/access-lab/keyscan
```

```bash
docs/reference/access-lab/run-alpine.sh /tmp/aplab-bin
```

`GOARCH` 按 Docker 的架构填（`docker info --format '{{.Architecture}}'`，`aarch64` 对应 `arm64`）。两个实验都要联网装软件包。

## 读记录时要知道的

- 实验里的私钥都是现生成的，随容器一起删掉，没有一把出现在这个文件夹里。
- 带终端的会话会把发过去的输入回显回来，所以「登进去了」的判据是远端算出来的 `M42`（发的是 `echo M$((6*7))`），不是发过去的那串字。第一次跑时用的是固定字符串，被回显骗过，后来改了；那次的输出没有保留。
- `alpine.sh` 里每组的服务文件是指向 Alpine 自带 `/etc/init.d/sshd` 的链接，配置在 `/etc/conf.d/sshd.<编号>`：这正是 B1 要核的写法。
- `run-alpine.sh` 用 `docker run --init`：脚本当 PID 1 时，被过继给它的孤儿进程会让 busybox 的 `wait` 一直等下去，第一次跑时卡在 A7 之后。
- `alpine.log` 里 B3 的「unauthenticated on 20007 now」那一行是我写的进程名匹配不对，计数没有意义；判定看下面那次登录被 `Connection reset by peer` 和日志里的 `drop connection … Maxstartups`。
- B3 用 30 个占位连接，不是 12 个：`MaxStartups 4:50:10` 在 4 到 10 个未认证连接之间按概率丢弃，被丢的不占名额，12 个不一定占得满。B4 里那个洪水之前建好的会话从 10.221.1.52 发起，因为 .50 在 B3 里已经被 20007 的 sshd 记了罚（未认证连接超过 `LoginGraceTime` 也计罚）。
