# 方案：开通时给工作 VM 自动装好环境

2026-12-17 起草，当天第三版。这是提给负责人的方案，不是设计文档。

**状态（2026-12-17 晚）：设计已经写进 01 到 06、09 到 11（M10-02 做完），以那些文档为准；本文留作来龙去脉，之后不再跟着改。第 0 节的 N1 到 N10 记在 08 第 5.17 条。代码：M10-03、M10-04、M10-05 做完了（2026-12-17），M10-06 起还没写。** 下面是写进设计文档之前的状态说明。W1 到 W6 已定（第 1 节），记在 08 第 5.9、5.16 条。第二版把设计细化到了可以照着写的程度，细化时多出几处你还没看过的选择（第 0 节）。第三版按你说的把初步验证的范围定为只装 npm 和 Meridian，不装 Claude Code 这一项（第 14 节）。你确认第 0 节之后，按第 11 节把结论写进 01、02、03、04、05、06、09、10、11 并记变更，然后才写代码（CLAUDE.md 硬性规则 1、4）。现在除了 07（核过的事实）和 08（你定的）以外，设计文档都没改，代码没写。沙箱核对（M10-01）做完了，结果在第 14.2 节和 07 第 2.25 节：第 3 节的做法在实际的 Guest Agent 上跑通，两个安装项在全新的 VM 上装通。

**需求**：工作 VM 开机、网关和代理都验过之后，自动装好一批环境。初步验证只装两样：Node（带 npm）和 Meridian（`https://github.com/rynfar/meridian`）。装哪些可以选，安装项本身可以配置。

**做法**：安装项存在控制面，开通时按组勾选。agent 在交付之前多做一步，在工作 VM 里逐项执行安装脚本，全部装完、再验一遍才算 `Ready`。交付之后仍然不进工作 VM。不碰宿主机，不新增 PVE 的写操作。

---

## 0. 这一轮要你看的

细化时定的，都有推荐。不回复的按推荐做。

| # | 事项 | 推荐 | 另一个办法 |
|---|---|---|---|
| N1 | 安装怎么执行 | 启动后立即返回，之后每 5 秒用一条短命令查进度。这是核过源码后改的，第一版写的是「一条命令等到底」，那样不行（第 3.1 节） | 没有别的稳妥办法 |
| N2 | 失败时带不带回日志 | 带回这一项日志的最后 1 KiB，滤成可打印的 ASCII，放在条件的 `details` 里。不带的话你得用控制台进 VM 才知道为什么失败 | 不带，只给退出码。日志是第三方安装程序打的，内容我们管不了；安装项不带密钥（W6），所以里面不该有密钥 |
| N3 | 同一项连续失败几次就停 | 3 次。安装失败多半是脚本本身的问题，重试 8 次没有用，每次还可能占半小时 | 和别的步骤一样 8 次 |
| N4 | 安装期间让不让出开通位 | 先不让出，守 08 第 5.10 条「逐组串行」。一批开 8 组、每组装 5 分钟，总共多 40 分钟 | 让出：安装不写 PVE，几组可以同时装，一批快得多。要改 5.10 条，并且要先量几组同时装时宿主机的负载。可以等实测了耗时再定，不影响声明的格式 |
| N5 | `claude-code` 这一项怎么装 | **撤回**：你定了先不装 Claude Code（2026-12-17）。以后要加，三种装法记在 07 第 2.22 节 | — |
| N6 | `nodejs` 这一项从哪装 | **已定**（你定的，2026-12-17）：Node 官方的压缩包，装到 `/usr/local`；Node 和 npm 都取当时的最新版，不固定版本。照官方同目录的校验文件核对 sha256 | — |
| N7 | 仓库里带几个安装项 | 两个：`nodejs`、`meridian`（你定的，2026-12-17）。Meridian 是用 npm 装的，不是 curl；curl 一类的写法写在 09 里 | — |
| N8 | 重装工作 VM 时安装项用哪一版 | 按这一组当时选的名字，取各项最新的内容。重装时也可以顺手换一份列表 | 沿用上次开通时抄下的那一版 |
| N9 | Meridian 装完要不要做成开机自启的服务 | 初步验证先不做：只装上，并在安装时起一次、确认它能听端口，然后停掉。没登录账号时它什么也服务不了；以什么用户、带什么配置常驻，等你验过第 14 节的第三层再定 | 装成 systemd 服务并开机自启。上游没有给 npm 装法配套的服务文件，要我们自己写 |
| N10 | 写代码之前，要不要先在一组测试组的工作 VM 里手动装一遍 | 要。第 14.3 节有两段命令，你经接入点登进测试组自己跑。这是在工作 VM 里，不是在宿主机上。几分钟就能知道经真的代理装不装得上、Meridian 起不起得来，比先写完全部代码再发现装不上划算 | 不手动验，等沙箱和代码都做完再在真机上开一组 |

第一版末尾的三个问题：

1. 第三方服务是哪个：Meridian（你说的，2026-12-17）。
2. 安装时要不要带令牌或账号：按不要做（W6）。Meridian 要登录一个 Claude 订阅账号才能真的转发请求，这一步由用的人在 VM 里自己做，平台不往 VM 里放任何凭据。
3. 开通时不写安装项：什么都不装，和现在一样。

读 Meridian 的项目文档时发现三件事，和你的打算有关（07 第 2.23 节）：

- **Claude Code 会跟着进来。** Meridian 的 npm 包把 `@anthropic-ai/claude-code` 列为依赖，安装后脚本还会跑它的安装程序。你手动装成的那条命令还把 `@anthropic-ai/claude-code` 一起装成了全局包（第 14.5 节），所以 `claude` 命令也在。「不装 Claude Code」我理解为不把它单独列成一个安装项；它是 `meridian` 这一项的一部分。
- **它只听 VM 本机。** 缺省听 `127.0.0.1:3456`。租户经接入点只拿得到终端，端口转发是被拒的（06 的 M8 验收），所以从租户自己的电脑上打不开它的页面，也连不到它的接口。要用它的客户端得跑在工作 VM 里；登录用终端里的办法（`meridian profile add <名字> --headless`，贴回一段代码）。
- **「可用」分三层**，自动能验到第二层，见第 14.1 节。

按你说的，政策和使用上的因素这一期不考虑，方案里不写。

## 1. 已定的

| # | 事项 | 决定 |
|---|---|---|
| W1 | 什么时候装 | 交付之前，作为开通的最后一步。不做进模板（你定的，2026-12-17） |
| W2 | 08 第 5.9 条「工作 VM 不预装软件」 | 改为「默认不装；开通时可以选安装项」 |
| W3 | 安装项存在哪 | 控制面的数据库，经接口增删改 |
| W4 | 某一项装失败了 | 挡住交付。交付出去的组一定是装全的 |
| W5 | 已经交付的组 | 不补装。要装只能重装工作 VM |
| W6 | 安装项里的密钥 | 这一期不支持 |

## 2. 和现有设计的关系

| 现有的规定 | 本方案 |
|---|---|
| 08 第 5.9 条：工作 VM 不预装软件 | 已改（W2）。模板仍然只有 Guest Agent |
| 08 第 8.4 条、01 第 5.5 节、04 第 7.4 节：交付后不对工作 VM 调用 Guest Agent | 不变。安装全部在 `everReady` 之前；底线 12 现有的检查已经会拒绝对交付过的工作 VM 发安装调用，加一条测试钉住 |
| 01 第 4.4 节：动作只执行一次，不参与对账 | 不用动作。装什么写在声明里，是开通的一个步骤 |
| 02 第 1.2 节：摘要在版本之间不变 | 新步骤没有输入字段。现有九步的输入不变，测试数据里已有的行一个字不改，只加新步骤的一行 |
| 01 第 7.6 节：先升 agent 再用新功能；新字段缺省等于功能关着 | 结构修订号 2 加到 3。不带安装项的组，声明的字节和现在完全一样，旧 agent 照收 |
| 01 第 6.1 节、08 第 5.10 条：开通逐组串行 | 不变（N4） |
| 每个会改 PVE 的操作走意图记录和四个注入点 | 安装不写 PVE，不走这一套，和接入点上加删账号一样（04 第 14.7 节）。崩溃安全靠 VM 里的锁和状态文件（第 6 节） |
| 01 第 6.8 节底线 11：有组在开通时不接受重启和升级软件包 | 不变。副作用是开通的时间变长，这段时间宿主机动作会被拒 |

## 3. 怎么执行

### 3.1 为什么不是一条命令等到底

对照 QEMU 和 qemu-server 的源码核过（07 第 2.21 节）：

- 结果只能取一次。`exec-status` 返回「已结束」的同时，qemu-ga 就把这条记录删了。agent 在取到结果之后、落盘之前被杀，重启后再也问不到这一项是成是败。
- qemu-ga 不管超时，也不杀进程。agent 这边放弃等待，VM 里的安装照样在跑；这时重试，同一项就有两份同时在跑。
- 现在的等待是每 200 毫秒问一次。一项装 15 分钟就是几千次请求，每次 PVE 还要先发一次 `guest-ping`。

所以改成三种短调用，每种都在现有的硬超时和 64 KiB 上限之内：

| 调用种类 | 硬超时 | 做什么 |
|---|---|---|
| `work-install-start` | 30 秒 | 把一项的脚本送进 VM，在后台启动，立即返回 |
| `work-install-status` | 15 秒 | 读这一项的状态文件，返回一行 JSON |
| `work-probe`（现有的） | 120 秒 | 全部装完后再跑一遍验收探测（第 3.5 节） |

三种都是 `agent/exec`，命令 `["/bin/sh","-s"]`，内容走 `input-data`，和验收探测的调用方式一样。

### 3.2 VM 里的文件

| 路径 | 内容 |
|---|---|
| `/var/lib/cc-install/` | 目录 0700，root |
| `…/lock` | 文件锁。后台的安装进程活着的时候一直拿着 |
| `…/<名字>.<修订号>.sh` | 这一项的脚本 |
| `…/<名字>.<修订号>.state` | 这一项的结果，一行 JSON。先写临时文件再改名 |
| `/var/log/cc-install/<名字>.<修订号>.log` | 这一项的全部输出，0600 |

这些文件交付后留在 VM 里。租户看得到装了什么、怎么装的，也可以删；agent 之后不会再读。

### 3.3 一项的过程

agent 发出的是一层固定的壳（嵌在 agent 程序里，随版本走）加这一项的参数和脚本。壳是 POSIX shell，输出 JSON 的那一行用镜像自带的 `python3` 生成（同验收探测，04 第 7.3 节）。

`work-install-start`：

1. 状态文件写着这一版已经装好：直接回 `done`。
2. 锁被占着：有安装在跑，回 `running`。
3. 其余情况：写脚本文件，删掉旧的状态文件，在后台启动安装进程，回 `started`。

后台的安装进程：

1. 用 `setsid` 脱离，标准输入接 `/dev/null`，输出和错误接日志文件。不这样做，qemu-ga 会一直认为启动的那条命令没结束（07 第 2.21 节）。
2. 拿锁。
3. `timeout -k 10 <这一项的超时> <脚本>`。脚本第一行是 `#!` 就按它执行，否则用 `/bin/sh`。脚本和 `verify` 不继承那把锁：安装程序留下的常驻进程要是拿着锁，后面的项会一直显示在跑（沙箱里核过）。
4. 脚本退出码为 0 时，再跑 `verify`，限 60 秒。
5. 把结果写进状态文件，放锁。

脚本的运行环境由壳设好，不依赖 Guest Agent 给的（它给的环境里没有 `HOME`，当前目录是 `/`，07 第 2.25 节）：root；`HOME=/root`；当前目录 `/root`；`PATH` 是系统默认的那一串；`DEBIAN_FRONTEND=noninteractive`；`LANG=C.UTF-8`；umask 022（壳自己设，不依赖 qemu-ga 给的）；另给 `CC_ITEM_NAME`、`CC_ITEM_REVISION`。

`work-install-status` 返回：

```json
{"schema":1,"state":"running","stage":"script","exit":0,"seconds":183,"tail":""}
```

| `state` | 含义 | agent 怎么办 |
|---|---|---|
| `running` | 锁被占着，还没有结果 | 5 秒后再查 |
| `done` | 脚本和 `verify` 都成功 | 记下这一项，做下一项 |
| `failed` | 脚本或 `verify` 的退出码不是 0；`stage` 说是哪一个 | 这一步失败，原因 `InstallFailed` |
| `timeout` | 被 `timeout` 杀掉 | 这一步失败，原因 `InstallTimeout` |
| `absent` | 没有结果，锁也没人拿：安装进程没了（VM 或宿主机重启过） | 这一步失败，原因 `InstallFailed`，`stage` 为 `interrupted` |

`tail` 只在 `failed`、`timeout` 时有，是日志最后 1 KiB 滤成可打印的 ASCII（N2）。agent 只认上面这几个字段，字符串限长，别的字段和别的 `state` 一律算失败。

### 3.4 时限和重试

| 项 | 值 |
|---|---|
| 一项的超时 | 安装项自己定，60 到 1800 秒，缺省 600。在 VM 里由 `timeout` 管 |
| `verify` 的超时 | 60 秒，固定 |
| 一组各项超时的合计 | 不超过 3600 秒，控制面在收下时检查 |
| agent 自己的时限 | 从看到 `started` 起，这一项的超时加 90 秒，用单调时钟。过了还是 `running` 就算 `InstallTimeout`。这只是兜底；agent 重启后从头计 |
| 查进度的间隔 | 5 秒。这一步返回「进行中」，沿用调和引擎现有的重排间隔，不计失败、不退避 |
| 失败后的重试 | 沿用步骤的退避（5 秒起翻倍）。装好的项有状态文件，重试时直接跳过；失败的那一项整项重跑，所以脚本必须能重复执行 |
| 同一项连续失败 | 3 次就停，组进 `Failed`（N3） |

### 3.5 装完再验一次

全部装完后，把 04 第 7.3 节的验收探测原样再跑一遍，要求：

- 各项检查仍然全部通过。安装程序改了解析配置、改了 sshd 的设置，这里会发现。
- ed25519 的 SSH 主机公钥和 `WorkVerified` 读到的那一把相同。接入点是按那一把校验的，安装时被换掉的话租户会连不上（`HostKeyMismatch`）。

不过就失败，原因 `PostInstallCheckFailed`，带上没过的检查名。这时 VM 已经被装过东西，改完安装项后要用重装来得到干净的环境（第 7.4 节）。

## 4. 安装项

| 字段 | 取值 | 说明 |
|---|---|---|
| `name` | 1 到 32 个字符，小写字母、数字、连字符，字母开头 | 例如 `meridian` |
| `revision` | 正整数 | 每改一次加一，控制面管 |
| `description` | 最长 200 字节 | 给人看的一句话，可以是中文，不下发 |
| `script` | 可打印的 ASCII 加换行和制表符，最长 16 KiB | `input-data` 里的非 ASCII 字符到 VM 里会变样（07 第 2.1 节） |
| `verify` | 同上，一行，最长 512 字节 | 一条命令，退出码 0 才算装上了，比如 `node --version` |
| `timeoutSeconds` | 60 到 1800，缺省 600 | |

一组最多 16 项，脚本合计不超过 64 KiB，名字不能重复。这些校验写在 `internal/resources`，控制面和 agent 共用一份。

**密钥的检查（W6）。** 控制面收下安装项时，按几种常见的写法拒收：PEM 私钥的头、`sk-ant-`、`ghp_` 和 `github_pat_`、`AKIA` 加 16 位、`xox` 开头的 Slack 令牌。返回 400，只说命中了哪一种，不回显内容。这只是提醒，挡不住所有写法。

**对脚本的要求**（写进 09）：

- 重复执行结果一样。
- 不等人输入。
- 用 apt 时带 `-o DPkg::Lock::Timeout=300`：云镜像的 apt 定时任务可能正占着锁。沙箱里首次开机后没撞上，定时器排在十几个小时以后，但时间是随机的（07 第 2.25 节）。
- 下载的东西能固定版本和校验值的就固定。
- 只依赖前面各项装好的结果。先后就是列表里的次序，不做依赖解析。

**仓库里带的两项**，在迁移里插入一次，以后改、删都随你，新版本不会改回去：

| 名字 | 内容 | `verify` |
|---|---|---|
| `nodejs` | 从 `https://nodejs.org/dist/latest/` 取当时最新的 Linux x64 压缩包，照同目录的 `SHASUMS256.txt` 核对，解到 `/usr/local`；再 `npm install -g npm@latest`（N6） | `node --version && npm --version` |
| `meridian` | `npm install -g @rynfar/meridian @anthropic-ai/claude-code --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code`（你在 `ag3HVE` 里装成的那一条），然后起一次、等它听上端口、停掉（N9）。排在 `nodejs` 后面 | `command -v meridian && command -v claude` |

## 5. 声明、步骤、状态

### 5.1 声明

`Tenant` 的 `spec.work` 加一个字段：

```yaml
work:
  software:
    - {name: nodejs, revision: 1, script: "…", verify: "node --version && npm --version", timeoutSeconds: 600}
    - {name: meridian, revision: 1, script: "…", verify: "command -v meridian && command -v claude", timeoutSeconds: 900}
```

- 脚本的内容整份在声明里。agent 只靠声明就能做完，控制面离线也一样（08 第 7.1 条）。
- 列表为空时控制面**不写这个字段**，不是写成空列表。这样不带安装项的组，声明的字节和现在一样。
- 可变性是「仅创建时」，和密码哈希、平台公钥一样：改了被采纳，但不触发任何动作。这一步还没做完的组，下一次做的时候用的是新值；已经交付的组，下次重装才用到。
- 它不是任何步骤的输入。写成输入的话，改列表会让交付过的组重做这一步，那就要进交付过的 VM。

### 5.2 步骤

`WorkVerified` 之后加第十步 `WorkSoftwareInstalled`。

| 项 | 内容 |
|---|---|
| 输入字段 | 无 |
| 连带重做 | `WorkCreated`、`WorkBooted`、`WorkVerified` 的连带重做里各加上它。所以它只在开通和重装时做 |
| 观察 | 这一代交付过，算完成；本地库里记着这一代已经装完并验过，算完成；列表为空，算完成 |
| 动作 | 第 3 节。逐项做，一次调和里只前进一小步，然后返回「进行中」 |
| 放在 `WorkVerified` 之后的理由 | 网络已经验过，这一步失败就是安装本身的问题，好查 |

所有的组都有这一步，没选安装项的组一进来就算完成。

原因码：

| 原因码 | 何时 | `details` |
|---|---|---|
| `InstallFailed` | 脚本或 `verify` 失败；安装进程没了 | `item`、`revision`、`stage`（`script`、`verify`、`interrupted`）、`exit`、`logTail` |
| `InstallTimeout` | 超时 | `item`、`revision`、`seconds`、`logTail` |
| `PostInstallCheckFailed` | 装完后的验收探测没过，或主机公钥变了 | 没过的检查名 |
| `GuestAgentTimeout` | 短调用本身超时 | |

另有步骤通用的那几个（`InProgress`、`RetryBudgetExhausted`、`Paused`、`WaitingForHost`）。在装的时候是 `InProgress`，信息写「installing meridian (2 of 2), 140 s」。

### 5.3 状态和事件

`status.work` 加：

```yaml
software:
  - {name: nodejs, revision: 1, state: Done, seconds: 42}
  - {name: meridian, revision: 1, state: Running, seconds: 140}
```

`state` 取 `Pending`、`Running`、`Done`、`Failed`。

不加新的事件代码。这一步做完照旧记一条 `TENANT_STEP_DONE`，进 `Failed` 记一条 `TENANT_STEP_FAILED`，后者的 `details` 多带 `item`。开通一组的 `TENANT_STEP_DONE` 从九条变成十条，重装从三条变成四条。

### 5.4 结构修订号和升级

- agent 的结构修订号从 2 加到 3。`resources.MinSchemaRevision` 对带了 `work.software` 的 `Tenant` 返回 3，其余不变。
- 调度带安装项的组时，agent 修订号不到 3 的宿主机不算可调度，这一组停在 `Unschedulable`，原因 `AgentTooOld`（控制面的新原因），每分钟重新调度时自动过去。不带安装项的组不受影响。
- agent 升到新版后，已有的组第一次调和时会多出这一步：观察到已经交付，直接记为完成，不进 VM。每组记一条 `TENANT_STEP_DONE`，阶段不变。
- 控制面和 agent 谁先升都要能用：旧控制面收到带新条件的状态不能出错，新控制面不会给旧 agent 发安装项。两种次序都有测试。

## 6. 中途被打断

| 发生了什么 | 结果 |
|---|---|
| agent 被杀或升级，安装还在 VM 里跑 | 安装不受影响。agent 起来后查状态：`running` 就接着等，`done` 就记下。发 `start` 也安全：锁被占着只会回 `running` |
| agent 在一项装完之后、落盘之前被杀 | 状态文件还在，重启后读到 `done` |
| 工作 VM 被重启，或宿主机重启 | 安装进程没了，查到 `absent`，算一次失败，退避后整项重跑 |
| 这期间 Guest Agent 不应答 | 短调用超时，`GuestAgentTimeout`，按步骤暂时性失败退避 |
| agent 的本地库丢了，这一组交付过 | 按 04 第 7.4 节认领，这一步和 `WorkBooted`、`WorkVerified` 一样直接算完成，不进 VM。`status.work.software` 在下次重装之前是空的 |
| 本地库丢了，这一组还没交付 | 从 `WorkBooted` 重做。到这一步时各项的状态文件还在，逐项读到 `done`，很快过去 |
| 控制面离线 | 不影响，声明里什么都有 |
| 暂停开关生效 | 不启动新的一项。已经在跑的那一项不杀，让它跑完 |
| 你在装的过程中销毁这一组 | 照常删除，VM 连同里面的进程一起没了 |
| 工作 VM 带锁或有别人的活动任务 | 和别的步骤一样当作进行中（04 第 4.1 节） |

## 7. 控制面

### 7.1 表

`software_items`：`name`（主键）、`revision`、`description`、`script`、`verify`、`timeout_seconds`、`created_at`、`updated_at`。删除就是删行；谁在什么时候改了哪一项看审计。

`tenants` 加一列 `software`（jsonb，名字的列表）：这一组选的是哪些。还没调度的组没有声明，重装时也要按它重新取内容，所以要单独存。

迁移只向前，只加表、加列。两个内置项在同一个迁移里插入。

### 7.2 接口

| 接口 | 请求 | 说明 |
|---|---|---|
| `GET /api/v1/software` | — | 列表：`{name, revision, description, verify, timeoutSeconds, scriptSha256, updatedAt}` |
| `GET /api/v1/software/{name}` | — | 上面各项加 `script` |
| `PUT /api/v1/software/{name}` | `{description, script, verify, timeoutSeconds?}` | 新建或修改，修订号加一。内容没变返回 200、不加修订号 |
| `DELETE /api/v1/software/{name}` | — | 删除。已经抄进各组声明的不受影响；还选着它的组，下次重装会报这一项不存在 |
| `POST /api/v1/tenants` | 加 `software?: ["nodejs", "meridian"]` | 对这一批都生效。有不存在的名字返回 400，`details.unknown` 列出来。幂等键的比对包含这个字段 |
| `PATCH /api/v1/tenants/{id}` | 加 `software?: [名字…]` | 替换这一组的列表，按当前内容重抄进声明，版本加一。空列表表示不装 |
| `POST …/{id}/actions/reset-work` | 加 `software?: [名字…]` | 不给就沿用这一组现在的列表。两种情况都取各项最新的内容（N8） |
| `GET /api/v1/tenants/{id}` | — | `spec.work.software` 里不带 `script`，换成 `scriptSha256`；`status.work.software` 照给 |

审计里记名字、修订号和脚本的 sha256，不记脚本内容。OpenAPI 同步更新。

### 7.3 什么时候抄进声明

调度成功的那个事务里，按 `tenants.software` 的名字取各项当时的内容，写进声明。之后改安装项，不影响已经有声明的组，直到 `PATCH` 带 `software` 或重装。

### 7.4 装失败了怎么救

这一组停在 `Failed`，条件 `WorkSoftwareInstalled` 的原因和 `logTail` 说明是哪一项、为什么。

| 想怎样 | 做法 |
|---|---|
| 再试一次（比如刚才是网络抖动） | `retry`（`Steps`） |
| 改好脚本再试 | `PUT …/software/{name}`，再 `PATCH` 这一组的 `software`（列表不变也行，为的是重抄内容），再 `retry`。装好的项不会重装 |
| 不要这一项了，先交付 | `PATCH` 这一组的 `software` 去掉它，再 `retry`。这一项装了一半的东西留在 VM 里 |
| 要干净的环境 | `reset-work`。计入删除额度，和现在一样 |

## 8. 管理界面

排在 M9 现有的工作包之后，不插队。

| 页面 | 加什么 |
|---|---|
| 开通的表单 | 一组勾选框，列出安装项的名字和说明；可以拖动次序 |
| 组详情 | 第十个步骤条件；每一项的状态和用时；失败时展开 `logTail`；声明里各项的名字、修订号、脚本的 sha256 |
| 重装的确认框 | 可以改安装项的列表 |
| 新页「安装项」（导航第八项） | 列表、查看脚本、新建、修改、删除 |

分档（11 第 6 节）：

| 接口 | 档 | 界面上要输入的 |
|---|---|---|
| `POST /api/v1/tenants` 带 `software` | 一（不变） | — |
| `PATCH /api/v1/tenants/{id}` 只改 `software` | 一 | — |
| `PUT /api/v1/software/{name}` | 二 | 安装项的名字 |
| `DELETE /api/v1/software/{name}` | 二 | 安装项的名字 |

改安装项归第二档，是因为它决定了以后每台新开的工作 VM 里以 root 执行什么。读安装项对会话放开，包括只读的会话：脚本里没有密钥（W6）。

## 9. 安全

| 项 | 说明 |
|---|---|
| 交付后不进 VM | 不变。底线 12 的检查不改，加一条「对交付过的工作 VM 发安装调用被拒」的测试 |
| 第三方脚本以 root 跑 | 只在这一组的工作 VM 里。它出网只有本组网关这一条路，到不了宿主机、别的组和私网，这在前一步已经验过（`privateBlocked`）。租户本来就有这台 VM 的 root |
| `curl … | sh` 的内容不受我们控制 | 今天和明天装的可能不一样。内置的两项按你定的都取最新版，也是这样：不同日子开的组，装到的版本不同；上游哪天发了一版坏的，开通会停在这一步，由装完后的核对拦住，不会交付出去 |
| 脚本不是密钥 | 它在声明、历史、备份、VM 里的文件里都是明文。agent 的日志只记名字、修订号和 sha256，不记内容 |
| 日志末尾带回控制面（N2） | 当作不可信的数据：限长 1 KiB，只留可打印的 ASCII，只放在条件的 `details` 里，不进事件的 `message` |
| 能改安装项的人 | 等于能在以后每台新开的工作 VM 里以 root 执行任意命令。只有管理令牌和放开了第二档的会话能改，每次改动进审计 |
| VM 里的状态文件 | 交付前 VM 里只有我们和安装程序。安装程序可以伪造「装好了」，那只骗得了它自己这一项；装完后的验收探测不看这些文件 |

## 10. 代价和风险

| 项 | 说明 |
|---|---|
| 开通变慢 | 下载都经这一组自己的代理。沙箱里直接出网装两项约 1 分钟（07 第 2.25 节），经代理的用时没量。这期间开通位被占着（N4） |
| 代理的流量 | 安装的下载算在这一组的代理上，两项合计约 343 MB（沙箱实测），另占磁盘约 850 MB |
| 代理慢或不稳 | 安装会超时。同一项 3 次停在 `Failed`，要你处理。不会因此自动换代理：能走到这一步，代理已经通过了两轮自检 |
| 内存 | Meridian 带着 Claude Code，后者要求 4 GB 以上，工作 VM 正好 4 GiB，是下限（07 第 2.22 节）。Meridian 自己空转时常驻约 116 MiB；转发请求时占多少没量 |
| 宿主机动作被拒的时间变长 | 有组在开通时不能重启、不能升级软件包（底线 11） |
| 最坏情况占多久 | 一组各项超时合计最多 1 小时，同一项最多试 3 次。一组卡在这一步，最坏占开通位 3 小时多 |
| 沙箱和真机的差别 | Guest Agent 的行为在同一版 qemu-ga 上核过了（07 第 2.25 节）。没核的是经 PVE 接口的那一层和 amd64 的镜像，实现后第一次上真机时看 |

## 11. 确认后各文档改什么

| 文档 | 改动 |
|---|---|
| 01 | 第 5.5 节步骤表加第十步、常见改动表加「改安装项」一行；第 5.6 节 `phase_reason` 加 `AgentTooOld`；第 6.8 节底线 12 的说明里加三种新调用；第 9.3 节「工作 VM 除了 Guest Agent 不预装任何东西」改为模板不预装、开通时可选；第 16 节记 N1 到 N8 |
| 02 | 第 4.1 节 `work.software`、可变性；第 4.2 节 `status.work.software`；第 5 节步骤表和连带重做；第 7.2 节条件和原因码；第 8 节步骤事件的条数、`details.item`；第 9 节三种调用的超时、各项上限；新加一节「安装项」的字段和校验 |
| 03 | 第 3.2 节调度看修订号 3；第 4.6 节 `tenants` 的三处；新加一节 `software` 的四条接口；第 4.9 节会话的放行 |
| 04 | 第 5 节步骤的接口表加一行；第 7.1 节改写；第 7.3 节后加一节「安装」（本方案第 3 节）；第 7.4 节本地库丢失时这一步怎么算；第 13 节加 07 第 2.21 节的待核项 |
| 05 | `software_items`、`tenants.software`；事务边界里「开通一组」「重装」加抄安装项；agent 本地库里这一组的记录加安装进度 |
| 06 | 加 M10 的任务和验收表（本方案第 12 节）；第 4.2 节加不经过 PVE 的注入点 |
| 07 | 已加第 2.21 到 2.25 节，沙箱的结论在第 2.25 节。实现后上真机时补经 PVE 接口那一层的结论 |
| 08 | 已改第 5.9 条，加第 5.16 条。确认后补 N1 到 N8 |
| 09 | 加一节「安装项」：怎么写、怎么改、装失败了怎么办（本方案第 4、7.4 节） |
| 10 | 加 M10 的工作包（本方案第 12 节） |
| 11 | 第 5 节的页面、第 6 节的分档表（改动接口从 43 条变 45 条）、导航加一项 |
| `api/public/openapi.yaml` | 实现到哪条改哪条 |
| CLAUDE.md | 「交付后不对工作 VM 调用 Guest Agent」那一条后面加半句：安装只在交付之前 |

## 12. 工作包和验收

记作 M10。M10-01 到 M10-06 不依赖 M9；M10-07 要等 M9 的第二档做完。

| 编号 | 工作包 | 代码位置 | 依赖 | 规模 |
|---|---|---|---|---|
| M10-00 | 手动预检（N10）。**做过了**（2026-12-17，`ag3HVE`，07 第 2.24 节）：经 NVM 装 Node、经 npm 装 Meridian（要带 `--allow-scripts`），都成功 | — | 由你发起 | 小 |
| M10-01 | **做过了**（2026-12-17，第 14.2 节，07 第 2.25 节）。沙箱：07 第 2.21 节的 5 项待核；壳的原型在工作模板的镜像里跑通（后台启动、锁、超时、状态文件、VM 重启后变 `absent`）；经网关的透明代理装 `nodejs` 和 `meridian`，量时间、流量、磁盘和内存；第 14.2 节的待核项。结论补进 07。和第 3 节不符就停下找负责人 | `docs/reference/`、07 | 你确认第 0 节 | 中 |
| M10-02 | **做过了**（2026-12-17）。改设计文档（第 11 节） | `docs/` | M10-01 | 中 |
| M10-03 | `internal/resources`：`work.software` 的类型、校验、可变性；步骤表和连带重做；原因码；三种调用的超时；修订号 3。摘要的测试数据加一行、旧的不动 | `internal/resources`、`internal/version` | M10-02 | 小 |
| M10-04 | 壳和它的输入输出：生成、解析（当不可信数据）、对着真的 `sh` 跑的测试 | `internal/guest` | M10-01 | 中 |
| M10-05 | agent：第十步、进度记在本地库、状态里的 `software`、失败 3 次即停、装完再验；`test/fakepve` 的 `exec-status` 改成取一次就删，加一个模拟安装过程的 Guest 处理函数 | `controllers/tenant`、`test/fakepve` | M10-03、M10-04 | 大 |
| M10-06 | 控制面：迁移（表、列、两个内置项）、四条接口、密钥写法的检查、调度时抄进声明、`PATCH` 和 `reset-work` 的 `software`、调度看修订号、组详情里去掉脚本内容、审计、OpenAPI | `internal/control`、`api/` | M10-03 | 大 |
| M10-07 | 管理界面（第 8 节）和固定数据 | `web/admin` | M10-06；M9-07 | 中 |
| M10-08 | 真机：升级 agent 和控制面，开一组带两项的，核对；改 09 | — | M10-05、M10-06，由你发起 | 小 |

验收：

| 检查 | 环境 | 标准 |
|---|---|---|
| 不带安装项的组不受影响 | 单元、模拟 | 声明的字节和改动前一样；九步的输入摘要一个不变；开通过程除多一条 `TENANT_STEP_DONE` 外和现在相同 |
| 字段的校验 | 单元 | 非 ASCII、超长、超过 16 项、合计超 64 KiB、超时越界、合计超 3600 秒、重名、名字不合规，逐条拒收；控制面和 agent 用同一份 |
| 密钥写法 | 单元 | 第 4 节列的每一种都被拒；返回里没有脚本内容 |
| 正常装完 | 模拟 | 两项依次装完，再验一遍，组到 `Ready`；`status.work.software` 逐项是 `Done` |
| 一项失败 | 模拟 | 原因 `InstallFailed`，带 `item` 和 `logTail`；同一项第 3 次失败后组进 `Failed`；`retry` 后装好的项不重装 |
| 超时 | 模拟 | 原因 `InstallTimeout`；状态一直是 `running` 时 agent 自己的时限也会让它失败 |
| 中途杀 agent | 模拟 | 在发出 `start` 之后、读到 `done` 之后落盘之前各杀一次：重启后同一项没有被启动第二次，最终收敛到 `Ready` |
| 安装进程没了 | 模拟 | 状态 `absent`：记一次失败，整项重跑 |
| 输出不可信 | 单元、模拟 | 不是 JSON、多出字段、未知的 `state`、超长、被截断，都算失败，不会崩；`logTail` 里的控制字符被滤掉 |
| 装完后的验收 | 模拟 | 探测有一项不过、或主机公钥变了：`PostInstallCheckFailed`，不交付 |
| 交付后不进 VM | 单元、模拟 | 对交付过的工作 VM 发三种调用都被底线 12 拒绝；交付后改 `software`，Guest Agent 的调用次数不增加 |
| 本地库重建 | 模拟 | 交付过的组：这一步直接完成，调用次数不增加。没交付的组：重做后读到各项已装好 |
| 升级 | 模拟 | 已交付的组在 agent 升级后多出这一步且直接完成，阶段不变；旧控制面收下带新条件的状态；新控制面不给修订号 2 的 agent 发带安装项的组，这一组是 `Unschedulable`（`AgentTooOld`） |
| 改列表和重装 | 模拟 | 第 7.4 节的四种做法各走一遍 |
| 密钥不落地 | 模拟 | 开通一组带安装项的之后，agent 的日志里没有脚本内容；root 密码哈希、代理密码照旧搜不到 |
| 壳 | 沙箱 | 对着真的镜像：后台启动后 `exec` 立刻结束；两次 `start` 只有一份在跑；超时后进程组都没了；VM 重启后是 `absent` |
| 两个内置项 | 沙箱 | 经网关的透明代理装完，`verify` 通过；记下用时和流量 |
| 界面 | 固定数据 | 开通表单、组详情（在装、装完、失败三种）、安装项页的单元和整页测试 |
| 真机 | 真机 | 开一组带 `nodejs`、`meridian` 的：到 `Ready`；从接入点登进去，`node`、`npm`、`meridian` 都在，Meridian 起得来（第 14.1 节第二层）；主机公钥没变；交付后 agent 没有再调 Guest Agent。第三层由你用自己的账号验 |

## 13. 这一期不做的

- 交付之后补装、升级、卸载。
- 安装项带密钥。
- 做进工作模板（W1，你定的）。
- 租户自己选装什么（没有租户页面）。
- 安装项之间的依赖解析。
- 按宿主机设缺省的安装项列表。
- 替租户登录 Meridian 或任何账号。
- 把 Meridian 的端口开给 VM 外面。

## 14. 初步验证：只装 npm 和 Meridian

你定的范围（2026-12-17）：先不装 Claude Code 这一项；只验证装不装得上、装完能不能用。

### 14.1 「可用」验到哪一层

| 层 | 含义 | 怎么验 | 谁验 |
|---|---|---|---|
| 一 | 装上了 | `node`、`npm`、`meridian`、`claude` 都在 `PATH` 里，`node --version` 不低于 22 | 自动：各项的 `verify` |
| 二 | 起得来 | 以 root 启动 `meridian`，30 秒内 `meridian status` 退出码为 0，并且 `http://127.0.0.1:3456/livez` 回 200；然后停掉 | 自动：`meridian` 这一项的脚本末尾 |
| 三 | 真的转发得了请求 | 登录一个 Claude 订阅账号，对 `/v1/models`、`/v1/messages` 各发一个请求 | 手动：要账号。平台不替任何人登录（W6），这一层只能由你在测试组里做 |

自动的那两层过了，组才交付。第三层不在开通的流程里。

### 14.2 沙箱核对的结果（M10-01，2026-12-17）

环境和每一步的输出在 `docs/reference/install-lab/`，事实记在 07 第 2.25 节。客户机是 arm64、直接出网、没有经过 PVE 的接口，这三处和真机不一样。

| 要核的 | 结果 |
|---|---|
| 07 第 2.21 节的源码结论 | 在 Ubuntu 24.04 的 qemu-ga 8.2.2 上都复现了：结果只能取一次；没人问也照样跑；后台进程拿着管道就不算结束；改指文件描述符之后启动的命令立刻结束 |
| 壳要用的工具 | `timeout`、`setsid`、`flock`、`python3` 镜像里都有 |
| 壳的原型 | 正常、失败、核对失败、超时、留下常驻进程、bash 脚本、中途重启 VM，八种情形都和第 3 节写的一致 |
| 装 Node | 通了，但撞上两处，脚本已改：官方的 Node 程序依赖 `libatomic.so.1`，云镜像里没有；解压要加 `--no-same-owner`，否则 `/usr/local/bin` 的属主被改掉 |
| 装 Meridian | 通了。`meridian`、`claude` 都在 `PATH` 里 |
| 没登录时起不起得来 | 起得来，1 秒。`meridian status` 退出码 0；`/livez` 回 200；`/health`、`/readyz` 回 503，因为没有登录的账号 |
| 终端里登录的流程 | `meridian profile add <名字> --headless` 打印授权网址、等着贴回代码。没用账号，只看到这一步 |
| 用时、下载、磁盘 | Node 19 秒、76 MB、266 MB；Meridian 39 秒、267 MB、582 MB。合计约 1 分钟、343 MB、850 MB。直接出网的数字，经代理会慢 |
| 内存 | Meridian 常驻约 116 MiB |

由此改的设计：

- 第二层「起得来」的判据定为：`meridian status` 退出码 0，并且 `/livez` 回 200。`/health` 不能用，没登录时它是 503。
- 升到最新的 npm 才是 12；Node 26.15.0 自带的是 11.21.3。你要 npm 最新，所以 `--allow-scripts` 留着。
- 起一次试的时候用临时的 `HOME`，装完清 npm 的缓存（315 MB），不在租户的 `/root` 下留东西。

还没核的：amd64 的云镜像里有没有 `libatomic1`（脚本两种情况都处理了）；经真的代理的用时；经 PVE 接口这一层；登录之后真的转发请求。

### 14.3 两个安装项的脚本（定稿）

在全新的 VM 上从头到尾跑通过（`docs/reference/install-lab/run-logs/12-clean-run.log`）。和上一版草稿不同的地方都来自沙箱里撞上的问题。

`nodejs`，核对命令 `node --version && npm --version`，超时 600 秒：

```sh
set -eu
case $(uname -m) in
x86_64) arch=x64 ;;
aarch64) arch=arm64 ;;
*) echo "unsupported machine $(uname -m)"; exit 1 ;;
esac
# The official binary links libatomic.so.1, which the cloud image lacks.
if ! dpkg -s libatomic1 >/dev/null 2>&1; then
	apt-get -o DPkg::Lock::Timeout=300 update
	apt-get -o DPkg::Lock::Timeout=300 install -y --no-install-recommends libatomic1
fi
cd /tmp
base=https://nodejs.org/dist/latest
curl -fsSLO "$base/SHASUMS256.txt"
f=$(grep -o "node-v[0-9.]*-linux-$arch\.tar\.gz" SHASUMS256.txt | head -n 1)
curl -fsSLO "$base/$f"
grep " $f\$" SHASUMS256.txt | sha256sum -c -
tar -xzf "$f" -C /usr/local --strip-components=1 --no-same-owner
rm -f "$f" SHASUMS256.txt
node --version
npm --version
npm install -g npm@latest
node --version
npm --version
```

2026-12-17 取到的是 26.15.0。校验文件和压缩包来自同一个站，核对防的是下载坏了，防不了站点本身被换。`npm install -g npm@latest` 是我对「npm 要最新版」的理解；你的意思要是「用 Node 自带的就行」，去掉这一行，那样 npm 是 11，Meridian 那一条的 `--allow-scripts` 也就用不着了。

`meridian`，核对命令 `command -v meridian && command -v claude`，超时 900 秒：

```sh
set -eu
npm install -g @rynfar/meridian @anthropic-ai/claude-code \
  --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code
meridian --version
claude --version
# Start it once with a throwaway home, so nothing is left in /root.
h=$(mktemp -d)
HOME=$h meridian >"$h/run.log" 2>&1 &
pid=$!
i=0
until HOME=$h meridian status >/dev/null 2>&1 &&
	[ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:3456/livez)" = 200 ]; do
	i=$((i + 1))
	if [ "$i" -ge 30 ]; then
		kill "$pid" 2>/dev/null || true
		cat "$h/run.log"
		echo "meridian did not come up"
		exit 1
	fi
	sleep 1
done
echo "meridian came up after ${i}s"
kill "$pid"
wait "$pid" 2>/dev/null || true
rm -rf "$h"
# The download cache is not needed once both packages are in place.
npm cache clean --force
```

### 14.4 这一期里它不做什么

- 不把 Meridian 做成服务（N9）。
- 不配 `MERIDIAN_API_KEY`、不改它听的地址：它只听本机。
- 不预置任何账号、令牌、配置文件。

### 14.5 手动预检的结果

你在 `ag3HVE` 的工作 VM 里装成了（2026-12-17，07 第 2.24 节）：

- Node 和 npm：用 NVM 装的最新版。
- Meridian：`npm install -g @rynfar/meridian @anthropic-ai/claude-code --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code`。
- 曲折在 `--allow-scripts`：不带这个参数，npm 12 不跑两个包的安装脚本。

由此定下来的：

| 事项 | 结论 |
|---|---|
| 经真的代理装不装得上 | 装得上（核过） |
| 自动安装里 Node 怎么装 | 官方压缩包，不用 NVM（你定的）。NVM 只在交互的 shell 里把 `node` 放进 `PATH`，安装步骤里的脚本和以后的服务都找不到它 |
| 版本 | Node、npm、Meridian 都取当时的最新版（你定的） |
| Meridian 的安装命令 | 用你装成的那一条，连同 `--allow-scripts` |

当时还不知道的（起不起得来、各接口回什么、占多少磁盘和内存、用多久）后来在沙箱里量了，见第 14.2 节。Meridian 在 `ag3HVE` 里有没有起来过仍然不知道。

`ag3HVE` 现在是一台手动装过东西的工作 VM，Node 是 NVM 装的，和以后自动装出来的不一样。要干净的就重装。

---

## 变更记录

2026-12-17：第一版。提出 W1 到 W6。

2026-12-17：负责人定 W1（交付之前装，不放进模板），其余按推荐。

2026-12-17：第二版，只细化设计，不实现（负责人要求）。对照源码核了经 Guest Agent 跑长命令的行为（07 第 2.21 节），执行方式由「一条命令等到底」改为「启动后查进度」；读了 Claude Code 的官方安装文档（07 第 2.22 节）。补了 VM 里的文件、时限、装完再验、各种中断、表和接口、出错怎么救、界面的分档、各文档要改什么、工作包和验收表。新提 N1 到 N8。内置的安装项由三个改为两个。

2026-12-17：第三版。负责人定初步验证只装 npm 和 Meridian，先不装 Claude Code，政策和使用上的因素这一期不考虑。读了 Meridian 的项目文档（07 第 2.23 节）。N5 撤回；N6、N7 按 Meridian 改；新提 N9（不做成服务）、N10（写代码前先手动预检）；加第 14 节（「可用」分三层、沙箱待核 6 项、手动预检的命令）；加 M10-00。内置的安装项改为 `nodejs`、`meridian`。

2026-12-17：负责人在 `ag3HVE` 的工作 VM 里手动装成了 Node（经 NVM，最新版）和 Meridian（M10-00，07 第 2.24 节）。加第 14.5 节：NVM 和压缩包对自动安装的差别、三种做法、还要补的细节。N6 改为待定。

2026-12-17：负责人定 N6：自动安装里 Node 用官方压缩包，Node 和 npm 取最新版；并说明手动装时的曲折是 npm 要带 `--allow-scripts`。第 4 节两个内置项、第 14.3 节（改为两项脚本的草稿）、第 14.5 节按此改写。两项都不固定版本。

2026-12-17：M10-01 沙箱核对做完（`docs/reference/install-lab/`，07 第 2.25 节）。第 14.2 节改为结果；第 14.3 节的两个脚本定稿（加 `libatomic1`、`--no-same-owner`、按机器架构取包、用临时 `HOME` 起一次、清 npm 缓存）；第二层的判据改为 `/livez`；第 3.3 节补「脚本不继承锁」和运行环境由壳设；第 10 节填上实测的用时、流量、磁盘。

2026-12-17：负责人说开始改设计文档。M10-02 做完：按第 11 节写进 01 到 06、09 到 11、08 第 5.17 条、CLAUDE.md。写的时候和本文不一样的几处，以设计文档为准：安装那一节在 04 里编号 7.3a；状态的 `stage` 多一个 `output`（返回不合规）；`PATCH`、`reset-work` 对旧 agent 上的组带非空列表返回 409；删安装项要 `confirm`、删掉再建时修订号接着加（多一张 `software_revisions`）；agent 的进度表叫 `work_install`；多一条待核：agent 回滚到不认识安装项的版本时怎么表现（04 第 13 节第 30 项）。

2026-12-17：负责人说开始写代码。M10-03（共用的规则）和 M10-04（安装的壳）写完，见 10 的这两行；状态行跟着改。
