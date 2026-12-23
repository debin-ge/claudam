# 从外面用工作 VM 里的服务：沙箱核对

2026-12-22，M13-02。核的是 `docs/proposals/work-service-access.md` 第 12 节的 V 各项，结论在《07-facts-and-environment.md》第 2.35 节。这个文件夹是原始材料，不是产品代码；实现 M13-04（网关）、M13-07（Caddy）时照着抄。没碰真机，没碰 Cloudflare。

## 环境

负责人的 Mac（ARM）上的 Docker。一个特权容器里四个网络命名空间，地址都是文档里的占位值：

| 命名空间 | 扮演 | 里面跑的 |
|---|---|---|
| `ext` | Cloudflare 的边缘（`198.51.100.10`）和别的来源（`192.0.2.50`） | `servicelab` 的客户端 |
| 容器自己的 | 宿主机（`203.0.113.121`，`gwout` 上 `10.200.1.1`） | Caddy 2.11.9，假的内部接口，Pebble |
| `gw` | 网关（`10.200.1.17`、`10.210.0.1`） | nftables 规则，sing-box 1.14.8 |
| `work` | 工作 VM（`10.210.0.2`） | `servicelab` 的服务，或者真的 Meridian |

容器用 `--network none`，什么都出不去。最初几次没加，其中一次试 `auto_https ignore_loaded_certs` 时 Caddy 向 Let's Encrypt 真的发了一次申请（名字是占位的 `*.claudam.example`，被拒）。

下载的东西和编译结果在 `~/Library/Caches/claudam-svc-lab/`（环境变量 `CLAUDAM_SVC_LAB` 可改）：Caddy、sing-box、Pebble、`claudam-gw`、`servicelab`，都是 linux/arm64。镜像 `claudam-svclab` 是 Alpine 3.24 加 bash、python3、iproute2、nftables、conntrack-tools、curl、tcpdump。

## 文件

| 文件 | 内容 |
|---|---|
| `conf/services.caddy`、`conf/cloudflare-ips.caddy` | 核过的服务站点。`{$IDLE}`、`{$KEEP}`、`{$MAXC}` 是实验用的旋钮，正式的写成固定值 |
| `conf/services-draft.caddy`、`conf/cloudflare-ips-draft.caddy` | 方案上一稿的写法，留着对照 |
| `conf/edge.caddy` | V6 里扮演 Cloudflare：收公开的 HTTPS，带客户端证书回源 |
| `conf/sing-box.json`、`conf/pebble.json` | 网关现在的 sing-box 配置（`gateway.sh` 往里加 M13 的部分）；Pebble 的配置 |
| `lab/` | `servicelab`：证书、假的内部接口、工作 VM 里的服务、客户端的检查、加压、长连接。单独的 Go 模块 |
| `run.sh`、`up.sh`、`gateway.sh`、`caddy.sh`、`route.sh` | 起容器、搭网络、装网关的规则、起 Caddy、起假的内部接口 |
| `suite.sh`、`unavailable.sh`、`load.sh`、`variant.sh`、`v4.sh`、`openclose.sh` | 各项检查；`par.sh` 让几条命令一起跑、都等完 |
| `gateway-real.sh`、`openclose-real.sh` | M13-04 之后加的：用真的 `claudam-gw apply` 装网关（OpenRC 用两个小脚本代替），开关端口时看流断不断、谁连得到、7892 被占时怎样 |
| `pve-v5.sh` | V5，在嵌套的 PVE 里跑（`../sdn-lab` 那块盘的一份拷贝） |
| `v6-install.sh`、`v6.sh` | V6：装 Meridian 和 Claude Code，再在没有网络的命名空间里跑 |
| `conntrack-vm.sh`、`conntrack.py` | 连接跟踪表。表的上限是整台机器的，容器里改不了，所以起一台小 VM，内核和网关的同一个系列 |

## 怎么跑

```
cd lab && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o ~/Library/Caches/claudam-svc-lab/servicelab .
export LAB_NAME=svclab-a
sh run.sh up
sh suite.sh services.caddy basic headers port80 upstreams limits idle
sh run.sh down
bash variant.sh b r300 slow burst two           # 加压，自己起一个容器
TW=30 MAX=65536 BUCKETS=16384 PROBE=190 bash conntrack-vm.sh 490 70
```

## 运行记录

| 文件 | 内容 |
|---|---|
| `01-draft.log`、`02-fixed.log` | 上一稿的站点；改过的站点 |
| `03`、`04`、`05` | 上游协议和 gRPC；WebSocket、SSE、大文件；连不上时回什么，日志里有没有凭据 |
| `06` 到 `08` | 开销；空闲连接、新建速率的几种取值；两个端口互相挤 |
| `09-*` | 流的条数和 Caddy 的内存 |
| `10`、`11-*`、`13` | 嵌套 PVE；网关的监听，两种做法；开关端口时的连接 |
| `12-*` | Meridian 和 Claude Code |
| `14`、`20-*`、`21`、`22`、`23` | 单入站的整套检查；最后定的数值下再跑一遍；定数值时的比较 |
| `24-*` | 连接跟踪表 |
| `26-*` | 真的 `claudam-gw`（M13-04） |
| `25-*` | 长时间的流（V12）：`idle-default` 是 Caddy 缺省的时限，`idle-fixed` 是加了 `timeouts` 之后；`long-31m-before` 是改之前跑的 31 分钟，里面那条 `bad record MAC` 就是这样发现的；`long-idle-30m`、`long-hold-31m`、`long-hold-2h` 是改之后跑的 30 分钟、31 分钟和 2 小时 |

读记录时要知道的：

- `port80` 那一组总有一项 FAIL：`Host` 是空的请求得到 Caddy 的 400，不是断开。接受，写在 07 第 2.35 节。
- 加压的客户端和被测的程序在同一台电脑上，绝对数字只能当量级看。
- `11-v4.log` 末尾「事先占住端口号」的那一段没跑成（脚本出错），那条路后来不用了。
- 记录里伪造的来源地址原来写的是一个真的公网地址，存进来之前统一换成了 `192.0.2.66`。
