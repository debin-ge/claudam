# 安装实验（M10-01）

2026-12-17。为《docs/proposals/work-software.md》核的：经 Guest Agent 跑长命令的行为、安装壳的原型、`nodejs` 和 `meridian` 两个安装项。结论记在 07 第 2.25 节。

## 环境

| 项 | 值 |
|---|---|
| 宿主 | 这台开发电脑（macOS，ARM），QEMU 11.1.4，硬件加速（`-accel hvf`） |
| 客户机 | Ubuntu 24.04.5 云镜像，**arm64**（真机是 amd64）；2 核、4 GiB、40 GiB；镜像 sha256 `ea34206e…cbe73a7`，照官方 `SHA256SUMS` 核过 |
| Guest Agent | 和工作模板一样由配置光盘装（`user-data` 同 `internal/guest` 里 `Work` 角色的那一份）；qemu-ga 8.2.2 |
| 下命令 | 直接连 QEMU 的 Guest Agent 套接字，参数和 PVE 的 `qemu_exec` 一样：总是开捕获输出，内容走 `input-data` |
| 网络 | QEMU 的用户态网络，直接出网。**没有经网关的透明代理** |

和真机不一样的三处，读结论时要记着：架构是 arm64；没有经代理；没有经过 PVE 的接口这一层。

## 文件

| 文件 | 内容 |
|---|---|
| `lab.sh` | 取镜像并核对、做配置光盘、起停 VM |
| `qga.py` | 照 PVE 的方式调 Guest Agent |
| `wrap.py` | 安装壳的原型：`start`、`status` 两种调用要送进 VM 的内容（M10-01 用；正式的壳在 `internal/guest`，见下面 M10-04 一节） |
| `shellgen/` | 调 `internal/guest` 生成正式的两种调用，解析 VM 的回答（M10-04） |
| `goshell.sh` | 正式的壳经 Guest Agent 的那一轮（M10-04） |
| `items/nodejs.sh`、`items/meridian.sh` | 两个安装项的脚本（定稿） |
| `items/meridian-service.sh` | 2026-12-28 起的 `meridian`：做成系统服务，`@SERVICE_PORT@` 由控制面换成端口（迁移 20，07 第 2.42 节） |
| `items/meridian-install-only.sh` | 只装不启动的那一版，探查用过 |
| `run-logs/` | 各步的输出，按先后编号 |

镜像和磁盘在 `~/Library/Caches/cc-install-lab`，不在仓库里。

## 怎么重跑

```sh
sh lab.sh fetch
sh lab.sh start
python3 qga.py wait 420
python3 wrap.py start nodejs 1 600 'node --version && npm --version' <items/nodejs.sh | python3 qga.py sh 30
python3 wrap.py status nodejs 1 | python3 qga.py sh 15
sh lab.sh stop
```

## 过程里撞上的

1. Node 官方的程序依赖 `libatomic.so.1`，云镜像里没有，`node` 起不来（`run-logs/05`、`06`）。x64 和 arm64 的程序都依赖它。amd64 的工作 VM 里同样没有（负责人在 `ag3HVE` 上读到，07 第 2.24 节）。脚本里先装 `libatomic1`。
2. `tar` 以 root 解压时会把压缩包里的属主（1001）带到 `/usr/local/bin`、`/usr/local/lib` 上（`run-logs/08`、`11`）。加 `--no-same-owner`。
3. Node 26.15.0 自带的 npm 是 11.21.3；`npm install -g npm@latest` 之后是 12.2.3。要带 `--allow-scripts` 是升到 12 以后的事。
4. `dash` 的 `command -v` 一次只认一个名字，后面的被忽略。
5. 起 Meridian 试一下会在 `HOME` 下留目录，改成用临时的 `HOME`；npm 的下载缓存有 315 MB，装完清掉。
6. 安装项的脚本不能继承壳的锁：否则安装程序留下的常驻进程会一直拿着锁，后面的项都显示「在跑」。运行脚本时把那个文件描述符关掉（`9>&-`）。

## M10-04：换成正式的壳

壳写进了 `internal/guest`（`install.go` 和 `files/install/`）。这一轮把它生成的两种调用经 Guest Agent 送进 VM，只核容器里看不到的两件事：`start` 经 Guest Agent 立即结束；硬重置 VM 后是 `absent`，再 `start` 整项重跑。结论在 07 第 2.25 节「正式的壳」。

```sh
sh lab.sh start
python3 qga.py wait 600
sh goshell.sh >run-logs/13-go-shell.log 2>&1
sh lab.sh stop
```

`shellgen` 也能单独用，替代 `wrap.py`（在仓库根目录下跑）：

```sh
go run ./docs/reference/install-lab/shellgen start nodejs 1 600 'node --version && npm --version' <docs/reference/install-lab/items/nodejs.sh | (cd docs/reference/install-lab && python3 qga.py sh 30)
go run ./docs/reference/install-lab/shellgen status nodejs 1 | (cd docs/reference/install-lab && python3 qga.py sh 15)
```

2026-12-17 M10 审查后用改成全 ASCII 的壳（M10-05 只改了两处注释）照上面的步骤重跑了一遍，输出在 `run-logs/14-go-shell-ascii.log`，除了用时都和 `run-logs/13` 相同。镜像缓存当时已被清掉，先 `sh lab.sh fetch` 重新取了一次，sha256 和上面记的相同。

壳的其余行为（锁、并发的 `start`、失败和超时、常驻进程、环境、被改坏的状态文件）在 Ubuntu 24.04 的容器里逐条测，`make test-install-shell`，每次 `make ci` 都跑。

这一轮撞上的：

1. 硬重置会丢掉还没写回磁盘的文件。第一次跑时，脚本建的标记文件和日志的前几行都没了，重跑的那一次看不出是「重跑」；`goshell.sh` 里的脚本建完标记后加了 `sync`。状态文件同理，丢了就是 `absent`，整项重跑。
2. 容器里的 `docker exec` 在主进程退出时就返回，不等后台进程放开输出管道，和 Guest Agent 不一样。容器测试里改成 `bash -c '/bin/sh -s 2>&1 | cat'`：`cat` 要等所有拿着管道的进程都放手才结束。
3. 在这台 Mac 上 amd64 的容器经 Rosetta 转译，它自己会开几个低号的文件描述符（3 到 9 都见过），所以「锁没有传给脚本」要看描述符指向哪个文件，不能看 9 号在不在。
4. 写测试时发现：脚本在时限之前被 `SIGKILL` 杀掉（比如内存不够）退出码也是 137，原来会报成超时。改成 124、137 还要用时到了时限才算超时（04 第 7.3a 节）。
