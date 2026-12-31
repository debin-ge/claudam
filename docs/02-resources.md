# 02 资源与对象规格

> 2026-12-30 · [购买与续费](14-commerce.md)更新　服务期限属于控制面。暂停通过现有 Tenant 工作机电源声明和接入点账号生效，恢复核对已观察到的版本。无需新增 agent 资源或改变协议版本。

日期：2026-12-09（北京时间）
配套：《01-architecture.md》v0.4 第 4、5 节。本文给出字段、类型、取值范围、可变性、条件与原因码、事件代码。实现时 `internal/resources` 包以本文为准。

例子里的数字以本机为例：节点 `pve01`，机器号 1，编号 `aB3xQ9`，号位 7。

---

## 1. 通用约定

### 1.1 封套

```yaml
apiVersion: claudam/v1
kind: Tenant                    # HostConfig | Template | Tenant | AccessPoint
metadata:
  name: aB3xQ9                  # 在一台宿主机内、同一种类里唯一
  host: pve01             # 必须等于本机节点名
  generation: 4                 # 正整数，控制面每改一次 spec 加一
spec: {}                        # 控制面写
status: {}                      # agent 写；下发时不带
```

| 种类 | `name` 的规则 |
|---|---|
| `HostConfig` | 等于节点名；每台宿主机恰好一份 |
| `Template` | `gw-<年>.<月>.<序号>`、`work-<年>.<月>.<序号>` 或 `ap-<年>.<月>.<序号>`，如 `gw-2026.12.1` |
| `Tenant` | 编号：6 位，字符集为大小写字母和数字去掉 `0 O o 1 l I` |
| `AccessPoint` | `ap-<序号>`，序号在本机从 1 起递增、不复用；同一时刻每台宿主机至多一份没有清除的（第 10 节）。不用节点名：删掉的资源留墓碑，同名不能再建 |

`apiVersion` 是 `claudam/v1`；改名前的 `cc/v1` 同样收、含义相同（结构修订号 4 起，01 第 7.6 节）。控制面在 agent 的 `/v1/info` 里看到 `claudam/v1` 之前发 `cc/v1`。`apiVersion` 不进摘要（摘要只对 `spec` 算）。

### 1.2 序列化与摘要

| 规则 | 说明 |
|---|---|
| 规范化 JSON | UTF-8；对象的键按字节序排序；没有多余空白；整数不带小数点；字符串里的 `<`、`>`、`&` 原样写，不转义成 `\u003c` 一类 |
| 把 `spec` 的字节嵌进别的 JSON | 信封（控制面下发）和 agent 的资源视图（`GET /v1/resources/…`，接管时控制面照它导入）里，`spec` 的字节原样嵌进去，一个字节都不能变。Go 的 `json.Marshal` 会把嵌入的原始字节里的 `<`、`>`、`&` 改写成转义形式，所以这两处都用关掉 HTML 转义的编码器（`resources.EncodeEnvelope`、agent 接口的应答）。安装项的脚本和核对命令里总有 `&&`、`>`（第 4.3 节），改写之后 agent 会以「不是规范化 JSON」拒收，摘要也对不上 |
| 不用浮点数 | `spec` 里所有数值都是整数，带单位的字段名里写明单位（`MiB`、`GiB`、`Percent`、`Seconds`） |
| 资源摘要 `specDigest` | 对控制面发出的 `spec` 字节取 SHA-256，写成 `sha256:<十六进制>`。只由控制面算；agent 原样保存字节和摘要 |
| 步骤输入摘要 `inputsDigest` | agent 按第 5 节的表，从 `spec` 里取出这一步依赖的字段，规范化后取 SHA-256。只在 agent 内部比较，不跨两端比较，所以不受两端版本差异影响 |
| 摘要在版本之间不变 | agent 自己算、并且落盘后拿来比较的摘要有三种：步骤的 `inputsDigest`、网关和平台接入点的 `configDigest`（04 第 6.4、14.8 节；接入点每个账号的 `accountDigest` 同此）、宿主机防火墙和 VM 防火墙的规则摘要（04 第 9.1、5.5 节）。同一份输入在 agent 的任何版本上都必须算出同一个值，否则一次升级就会让在用的组被当成输入变了而重做，或者让防火墙变成 `Drifted`。规则有三条：每种摘要有一组「固定输入对固定输出」的测试数据，随代码提交；以后新增的输入字段，缺省时不参与摘要；确实要改算法时，新版本要同时认旧值（库里存的由迁移换算，网关里记的按新旧两种算法各比一遍），不能让升级本身触发重做 |
| 默认值 | 只在控制面填。下发的 `spec` 里每个字段都有值；agent 遇到缺字段拒收 |
| 未知字段 | agent 拒收 |

### 1.3 可变性的三种标记

| 标记 | 含义 | agent 的行为 |
|---|---|---|
| 可变 | 改了会收敛到新值 | 对应步骤重做，或由健康条件就地改 |
| 仅创建时 | 只在对象被创建（或代次加一后重建）时用到 | 改了被采纳，但不触发任何动作；`status` 里如实显示对象当前用的值 |
| 不可变 | 资源存在期间不能改 | 新版本里这个字段变了，整份拒收（`ImmutableFieldChanged`） |

另有几个字段用单向的规则，写在各自的表里：只增（代次号）、`Present` 改成 `Absent` 后不能改回、集合和列表只能加项、`ssh.passwordAuthentication` 只能由 `true` 改为 `false`。违反同样整份拒收（`ImmutableFieldChanged`）。

### 1.4 `status` 的通用部分

```yaml
status:
  observedGeneration: 4
  phase: Ready
  conditions:
    - type: GatewayConfigured
      class: Step                 # Step | Health
      status: "True"              # True | False | Unknown
      reason: Done                # 第 7 节的枚举
      message: ""                 # 给人看的一句话，不含密钥
      observedGeneration: 4
      inputsDigest: "sha256:…"    # 只有步骤条件有
      lastTransitionTime: "2026-12-09T03:00:00Z"
      details: {}                 # 按条件类型定义的结构化内容
```

每个资源的 `status` 里还有 `lastAction: {id, kind, state}`，记最近一个以它为对象的动作。动作的状态一变，这个字段跟着变，状态序号加一，所以控制面经长轮询就能知道动作结束了。

`lastTransitionTime` 只在 `status` 的真假发生变化时更新。时间取变化那一刻宿主机的时钟：一轮里做完好几步时，每一步取它自己做完的时刻，不取这一轮开始的时刻。只用于显示，任何逻辑都不比较它。

---

## 2. HostConfig

### 2.1 `spec`

```yaml
spec:
  identity: {node: pve01, hostNumber: 1, wanBridge: vmbr0, publicAddress: 203.0.113.121}
  ssh: {exposure: Open, passwordAuthentication: false, maxAuthTries: 3}
  kernel: {smt: "Off", ipv6DefaultDisabled: true, ksm: "Off"}
  services: {rpcbind: Disabled}
  storage:
    local: {content: [backup, images, import, iso, vztmpl]}
    dataDisks:
      - {name: data2, deviceById: "scsi-3600…", sizeBytes: 479559942144, filesystem: ext4, content: [images]}
  firewall:
    enabled: true
    localNetwork: 203.0.113.121/32
    extraRules:
      - {iface: vmbr0, proto: icmp, icmpType: echo-request, comment: ping}
      - {iface: enp3s0f1, proto: udp, sport: 67, dport: 68, comment: dhcp}
  sdn:
    zone: claudam
    vnets:
      gwout:  {subnet: 10.200.1.0/24, gateway: 10.200.1.1, snat: true, isolatePorts: true}
      plat: {subnet: 10.221.1.0/24, gateway: 10.221.1.1, snat: true, isolatePorts: false}
  pools: [claudam-gw, claudam-tpl, claudam-work]
  capacity:
    cpuRatioPercent: 150
    memoryReserveMiB: 4096
    memoryMarginPercent: 10
    vmOverheadMiB: 256
    diskReserveGiB: {local: 50, data2: 5}
    platformReserve: {cores: 4, memoryMiB: 8192, diskGiB: 50, storage: local}
  policies: {retryBudget: 8, backoffMaxSeconds: 600, deleteQuotaPerHour: 3, flapLimitPerHour: 5}
```

| 字段 | 类型与取值 | 可变性 | 说明 |
|---|---|---|---|
| `identity.*` | 见例子 | 不可变 | 必须与本机 `/etc/claudam-agent/agent.yaml` 一致（底线 2） |
| `ssh.exposure` | `Open` | 不可变（本期只有这一个值） | `Closed` 和临时打开推后 |
| `ssh.passwordAuthentication` | `false`、`true` | 只能由 `true` 改为 `false` | 为 `true` 时 SSH 段不动 `sshd`，`SSHHardened` 为假（原因 `PasswordAuthAllowed`），宿主机因此不是 `Ready`、不可调度；控制面生成的初始值是 `false`。由 `false` 改回 `true` 拒收：那是推后的「临时开关 SSH」（08 第 1.11 条） |
| `ssh.maxAuthTries` | 1 到 10 | 可变 | |
| `kernel.smt` | `"Off"`、`"On"` | 可变 | 关闭是立即写开关加开机单元，不改内核启动参数 |
| `kernel.ipv6DefaultDisabled` | 布尔 | 可变 | 新建网络接口默认不启用 IPv6 |
| `kernel.ksm` | `"Off"` | 不可变 | 另外每台 VM 设 `allow-ksm=0` |
| `services.rpcbind` | `Disabled` | 不可变 | |
| `storage.local.content` | PVE 内容类型的集合，已排序 | 可变 | 必须含 `images`、`iso`、`import` |
| `storage.dataDisks[]` | 0 到 4 项 | 可以加；已建成的项不可变、不可删 | `deviceById` 是 `/dev/disk/by-id/` 下的名字；`sizeBytes` 允许 1% 误差；`filesystem` 为 `ext4` 或 `xfs` |
| `firewall.enabled` | 布尔 | 可变 | 为假时宿主机不可调度。本期控制面生成的总是真 |
| `firewall.localNetwork` | 单个地址加 `/32` | 不可变 | 必须是 `identity.publicAddress/32` |
| `firewall.extraRules[]` | 入方向放行规则，0 到 32 条 | 可变，但只经防火墙事务生效 | 字段：`iface`、`proto`（`tcp`、`udp`、`icmp`）、`source`（可选）、`sport`、`dport`、`icmpType`、`comment`。不能涉及 22、8006、9443（底线 1）。现在用到的：443（管理界面，M12），80（收明文的服务端口，M13，08 第 5.20 条） |
| `sdn.zone` | `claudam` 或 `cczone` | 不可变（迁家族例外，见下） | Simple 类型的区域。它定这台宿主机的名字家族（见下） |
| `sdn.vnets.gwout`、`plat` | 见例子 | 不可变 | 网段必须是 `10.200.<机器号>.0/24`、`10.221.<机器号>.0/24`。平台 VNet 的键在旧家族是 `ccplat`；`plat`、`ccplat` 恰好有一个，和 `sdn.zone` 同家族 |
| `pools` | 已排序的集合 | 可以加（迁家族时旧家族的三个换成新家族的三个） | 必须含本家族的三个，不能含另一个家族的 |

**名字的家族（08 第 3.5 条）。** `sdn.zone` 是 `cczone` 的是改名前的旧家族：平台 VNet 的键是 `ccplat`，资源池是 `cc-gw`、`cc-tpl`、`cc-work`；agent 在这台宿主机上写的 VM 名、标签、归属标记、nat 表的链和注释、防火墙规则的注释都用 `cc` 的写法（04 第 5.4 节）。`sdn.zone` 是 `claudam` 的是新家族，用上面例子里的名字。两个家族的名字混在一份声明里拒收（`SchemaInvalidValue`）。改名前建的宿主机，本地库和控制面库里存的是旧家族的声明，照常读，步骤的输入摘要不变（输入是整个 `sdn`、`pools` 子树，字节没变）。家族不经 `PATCH` 改（`PATCH` 里换家族返回 `ImmutableFieldChanged`，`details.field` 为 `sdn.zone`）。从旧家族迁到新家族只经 `migrate-objects`（03 第 4.3 节，04 第 15.4 节，方案 `proposals/rename-claudam.md` 第 5.4 节）：新一代和上一代比，只许 `sdn.zone` 由 `cczone` 换成 `claudam`、`sdn.vnets.ccplat` 原样换成 `sdn.vnets.plat`、`pools` 里旧家族的三个换成新家族的三个（别的池留着），其余字段照上表；agent 收下声明时按同一条规则查（底线 4）。反方向、只换一部分的都拒收。要修订号 4 的只有新家族的声明；`migrate-objects` 要 agent 的修订号 5（01 第 7.6 节）。
| `capacity.*` | 整数 | 可变 | 改了只影响之后的准入，不影响已通过准入的组 |
| `policies.retryBudget` | 1 到 20 | 可变 | 步骤连续失败多少次进入 `Failed` |
| `policies.backoffMaxSeconds` | 60 到 3600 | 可变 | |
| `policies.deleteQuotaPerHour` | 0 到 10 | 可变 | 0 表示所有破坏性操作都要先批额度 |
| `policies.flapLimitPerHour` | 1 到 20 | 可变 | |

### 2.2 `status`

```yaml
status:
  observedGeneration: 3
  phase: Ready                    # Converging | Ready | Degraded | Maintenance | Paused
  conditions: [...]               # 第 7.1 节
  firewall:
    state: Confirmed              # Disabled | Armed | PendingConfirm | Confirmed | Drifted
    pendingChange: false          # spec 的规则摘要 ≠ 基线摘要；或新家族的宿主机上规则的备注还是 cc: 开头（04 第 15.4.5 节）
    baselineDigest: "sha256:…"
    transaction: null             # 进行中时：{id, nonce, canaryPort, rulesDigest, firstEnable}
    lastTransaction: {id: "01JF…", result: Confirmed, reason: ""}   # Confirmed | Reverted | Aborted
  agent: {version: 0.4.0, schemaRevision: 1, state: Running, lastConfirmed: 0.4.0}
  boot: {id: "9f1c…", time: "2026-12-09T01:00:00Z"}
  paused: {active: false, until: null}
  capacity:
    cpu: {limitCores: 30, usedCores: 10}             # 平台接入点预留 4 + 两组各 3
    memory: {limitMiB: 53752, usedMiB: 18688}        # 预留 8192+256，加两组各 5120
    storage: {local: {limitGiB: 383, usedGiB: 50}, data2: {limitGiB: 434, usedGiB: 84}}
  deleteQuota: {usedInWindow: 1, grantRemaining: 0}
```

`firewall.lastTransaction.result` 里的 `Aborted` 指事务在动任何规则之前就失败了。

宿主机的硬件与软件事实（CPU、内存、存储、PVE 版本、磁盘健康）不放在 `status` 里，走 `GET /v1/facts`，避免每次巡检都让状态序号加一。

---

### 2.3 控制面生成的初始声明

接入成功后控制面**不**自动下发 `HostConfig`：接入（真机窗口 R1）只装 agent，宿主机上的改动从你决定的那一刻才开始（R3）。你第一次调 `PATCH /api/v1/hosts/{h}/config`（正文可以是空对象 `{}`）时，控制面以下面的初始值为底合并你的补丁，生成第 1 版并下发。初始值就是第 2.1 节例子里的值，只有下面几处随宿主机变化或刻意留空：

| 字段 | 初始值 |
|---|---|
| `identity` | 节点名、机器号、对外网桥、公网地址取自宿主机的登记信息 |
| `firewall.localNetwork` | `<公网地址>/32` |
| `firewall.extraRules` | 只有一条：对外网桥上放行 ping。例子里第二块网卡上的 DHCP 规则不默认带 |
| `sdn.vnets` | 网段按机器号算：`10.200.<机器号>.0/24`、`10.221.<机器号>.0/24`，网关是各自的 `.1` |
| `storage.dataDisks` | 空。格式化是破坏性的，不自动挑盘：你从预检报告里读出 `by-id` 名字和容量，经 `PATCH /api/v1/hosts/{h}/config` 加上 |
| `capacity.diskReserveGiB` | `{local: 50}`；加数据盘时一并加它的预留 |

## 3. Template

### 3.1 `spec`

```yaml
spec:
  state: Present                  # Present | Absent
  role: Gateway                   # Gateway | Work | Access
  vmid: 19001
  storage: local
  buildAddress: 10.200.1.9/24
  image:
    url: https://dl-cdn.alpinelinux.org/alpine/v3.24/releases/cloud/generic_alpine-3.24.1-x86_64-bios-tiny-r0.qcow2
    checksum: "sha512:c245c259…3327e"
    filename: alpine-3.24.1-tiny.qcow2
  recipe:
    version: 2
    singBox:                      # 只有网关模板有
      url: https://github.com/SagerNet/sing-box/releases/download/v1.14.8/sing-box-1.14.8-linux-amd64-musl.tar.gz
      checksum: "sha256:b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee"
  sizes: {cores: 1, memoryMiB: 512, diskGiB: 2}
```

| 字段 | 取值 | 说明 |
|---|---|---|
| `state` | `Present`、`Absent` | 唯一可变的字段。还有组引用时设 `Absent` 会被拒绝 |
| `role` | `Gateway`、`Work`、`Access` | `Access` 是平台接入点的模板（04 第 14.9 节） |
| `vmid` | 机器号 × 10000 + 9000 到 9099 | 控制面按版本顺序分配，不复用 |
| `storage` | `local` | 模板都放在 `local` |
| `buildAddress` | `gwout` 里的 `.2` 到 `.9` | 建模板时临时 VM 用的地址 |
| `image.url`、`checksum`、`filename` | `checksum` 是 `sha256:` 或 `sha512:` 加十六进制；`filename` 必须以 `.qcow2` 结尾 | Ubuntu 的 `.img` 下载时改名为 `.qcow2`（PVE 的导入类型只认这几种后缀） |
| `recipe.version` | 正整数 | 对应 agent 里嵌的配方版本；agent 不认识的版本拒收。各角色自己编号：`Work` 只有 1；`Gateway` 现在是 4（能开放服务端口，08 第 5.20 条；M13 起），3（工作 VM 能 ping 外网，08 第 5.19 条）已退役：照常用、照常能克隆，只是不能开端口，`Access` 现在是 2（模板里装的是 `claudam-gw`、`claudam-ap`）；1 是改名前的（`ccgw`、`ccap`），和网关的 2 一样已退役：收、照常用，不再建（第 7.3 节 `RecipeRetired`）。配方 2 的网关、接入点模板要修订号 4，配方 3 的网关模板要修订号 6，配方 4 的要 7（01 第 7.6 节） |
| `recipe.singBox` | 地址与校验值 | 只有 `Gateway` 有；另两种角色不能带 |
| `sizes` | 整数 | 模板自身的规格；一组的规格以 `Tenant` 为准，接入点的以 `AccessPoint` 为准。`Access` 模板的磁盘就是接入点的磁盘（4 GiB），克隆后不扩 |

除 `state` 外全部不可变。要改就声明一个新名字的模板。

### 3.2 `status`

```yaml
status:
  observedGeneration: 1
  phase: Ready                    # Pending | Downloading | Building | Installing | Sealing | Ready | Failed | Retired
  conditions: [...]               # ImageDownloaded、BuildVMCreated、Installed、Sealed（都是步骤条件）
  manifest:                       # Ready 时填
    imageChecksum: "sha512:…"
    recipeVersion: 1
    singBox: {version: 1.14.8, checksum: "sha256:…"}     # 只有网关模板有
    gwVersion: 0.4.0                                   # 只有网关模板有
    apVersion: 0.5.0                                   # 只有接入点模板有
    packages: ["nftables-1.1.6-r0", "qemu-guest-agent-…", "…"]
  referencedBy: 3                 # 引用它的组数
```

`gwVersion`、`apVersion` 在改名之前叫 `ccgwVersion`、`ccapVersion`（08 第 3.5 条）。改名之前的 agent 存在本地的清单用的是旧键，agent 读的时候两种都认，报出去的总是新键；控制面收到旧 agent 报的旧键原样存、原样给。

---

## 4. Tenant

### 4.1 `spec`

```yaml
spec:
  state: Present
  slot: 7
  storage: data2
  templates: {gateway: gw-2026.12.1, work: work-2026.12.1}
  network: {vnet: tnaB3xQ9}
  gateway:
    vmid: 12007
    incarnation: 1
    sizes: {cores: 1, memoryMiB: 512, diskGiB: 2}
    egressAddress: 10.200.1.17/24
    innerAddress: 10.210.0.1/30
    proxy: {address: 1.2.3.161, port: 17842, udp: true, credentials: {name: proxy-aB3xQ9, version: 2}}
    limits: {maxConnections: 2048, newTcpPerSecond: 200, newUdpPerSecond: 100}
    relay: {port: 2222, allowFrom: 10.221.1.2}
    dns: {doh: 1.1.1.1}
    services: {ports: [3456, 8000]}   # 没有开放的端口时整个字段不出现，见第 4.4 节
  work:
    vmid: 11007
    incarnation: 1
    sizes: {cores: 2, memoryMiB: 4096, diskGiB: 40}
    address: 10.210.0.2/30
    power: Unmanaged
    rootPasswordHash: {name: workpw-aB3xQ9, version: 1}
    platformPublicKey: "ssh-ed25519 AAAA… claudam:aB3xQ9"
    diskLimits:
      iopsRead: 30000
      iopsWrite: 6000
      mbpsRead: 160
      mbpsWrite: 160
      burstIopsRead: 60000
      burstIopsWrite: 12000
      burstMbpsRead: 320
      burstMbpsWrite: 320
      burstSeconds: 60
    software:                     # 没有安装项时整个字段不出现，见第 4.3 节
      - {name: nodejs, revision: 1, script: "…", verify: "node --version && npm --version", timeoutSeconds: 600}
      - {name: meridian, revision: 1, script: "…", verify: "command -v meridian && command -v claude", timeoutSeconds: 900}
```

| 字段 | 取值 | 可变性 | 用在哪一步 |
|---|---|---|---|
| `state` | `Present`、`Absent` | 可变（`Absent` 之后不能改回） | 删除 |
| `slot` | 1 到 240，本机内唯一 | 不可变 | 校验 |
| `storage` | 本机的存储名 | 不可变 | `Admitted`、`GatewayCreated`、`WorkCreated` |
| `templates.gateway`、`work` | 模板名 | 仅创建时 | `GatewayCreated`、`WorkCreated` |
| `network.vnet` | `tn` 加编号 | 不可变 | `NetworkReady` |
| `gateway.vmid` | 机器号 × 10000 + 2000 + 号位 | 不可变 | |
| `gateway.incarnation` | 正整数，只增 | 可变 | `GatewayCreated`：加一即重建 |
| `gateway.sizes` | 整数 | 仅创建时 | `Admitted`、`GatewayCreated` |
| `gateway.egressAddress` | `10.200.<机器号>.<10+号位>/24` | 不可变 | |
| `gateway.innerAddress` | `10.210.0.1/30` | 不可变 | |
| `gateway.proxy.address` | 公网单播 IPv4（底线 6） | 可变 | `GatewayFirewalled`、`GatewayConfigured`、`ProxyVerified` |
| `gateway.proxy.port` | 1 到 65535 | 可变 | 同上 |
| `gateway.proxy.udp` | `true` | 不可变（本期必须为真） | |
| `gateway.proxy.credentials` | 密钥引用（名字加版本） | 可变 | `GatewayConfigured`、`ProxyVerified` |
| `gateway.limits.*` | `maxConnections` 64 到 8192 | 可变 | `GatewayConfigured` |
| `gateway.relay.port` | 2222 | 不可变 | |
| `gateway.relay.allowFrom` | `10.221.<机器号>.2` | 不可变 | |
| `gateway.dns.doh` | 公网 IPv4 | 可变 | `GatewayConfigured` |
| `gateway.services.ports` | 整数的列表，1 到 8 个，从小到大、不重复；每个 1024 到 65535，不能是 1080、2222、5353、7890、7891（底线 15）。可以没有这个字段（第 4.4 节） | 可变 | `GatewayFirewalled`、`GatewayConfigured` |
| `work.vmid` | 机器号 × 10000 + 1000 + 号位 | 不可变 | |
| `work.incarnation` | 正整数，只增 | 可变 | `WorkCreated`：加一即重装，数据清空 |
| `work.sizes.cores`、`memoryMiB` | 整数 | 仅创建时 | `Admitted`、`WorkCreated` |
| `work.sizes.diskGiB` | 整数 | 仅创建时 | 在线扩容推后 |
| `work.address` | `10.210.0.2/30` | 不可变 | |
| `work.power` | `Unmanaged`、`Running`、`Stopped` | 可变 | 健康条件 `WorkPower` |
| `work.rootPasswordHash` | 密钥引用 | 仅创建时 | `WorkCreated` |
| `work.platformPublicKey` | 一行 OpenSSH 公钥 | 仅创建时 | `WorkCreated` |
| `work.diskLimits.*` | 正整数；突发值不小于持续值 | 可变 | 健康条件 `ConfigInSync` 就地改，不重做步骤 |
| `work.software` | 安装项的列表，可以没有（第 4.3 节） | 仅创建时 | `WorkSoftwareInstalled` 做的时候读它，但它不是这一步的输入 |

唯一性校验（底线 5）：`slot`、两个 `vmid`、`egressAddress`、`proxy.address` 加 `port`，在本机所有未清除的 `Tenant` 之间不能重复。

### 4.2 `status`

```yaml
status:
  observedGeneration: 4
  phase: Ready                    # Pending | Provisioning | Ready | Degraded | Updating | Blocked | Failed | Deleting | Deleted
  everReady: true
  blocked: null                   # Blocked 时：{reason, step, since}
  failed: null                    # 删除用完重试次数时：{step, reason, message, since}，见下
  waiting: null                   # 在等带锁或有活动任务的 VM 时（04 第 4.1 节），见下
  conditions: [...]               # 第 7.2 节
  gateway: {vmid: 12007, incarnation: 1, power: running, template: gw-2026.12.1, configDigest: "sha256:…", secretVersion: 2}
  work: {vmid: 11007, incarnation: 1, power: running, template: work-2026.12.1,
         sshHostKeys: ["ssh-ed25519 AAAA…"],
         software: [{name: nodejs, revision: 1, state: Done, seconds: 19},
                    {name: meridian, revision: 1, state: Running, seconds: 140}]}
  egressIP: 1.2.3.161
```

`work.sshHostKeys` 是 `WorkVerified` 那一步在交付之前读到的。控制面在这一组（这一代）第一次 `Ready` 时把其中的 ed25519 那把另存一份（05 第 2.3 节 `tenants.work_host_key`），写进接入点的账号（第 10.1 节）；本地库重建后这里是空的，接入点照样用控制面存的那份。

`work.software` 是这一代的工作 VM 里各安装项的进度，次序同声明。`state` 取 `Pending`（还没轮到）、`Running`、`Done`、`Failed`；`seconds` 是这一项已经用的或总共用的秒数，`Pending` 时省略。它是 `WorkSoftwareInstalled` 那一步在交付之前记下的，交付之后不再更新：之后改声明里的列表，这里不变，下一次重装才重记。没有安装项时省略；本地库重建后，交付过的组这里是空的（04 第 7.4 节）。

`failed`：`{step, reason, message, since}`，只在 `spec.state` 为 `Absent`、删除用完重试次数、阶段为 `Failed` 时有，其余时候省略。`step` 为 `Delete`；`reason` 是原因码（第 7.2 节末）；`message` 是用完次数的那条错误的第一行，最长 300 字节（字节截断后去掉不完整的 UTF-8 尾巴），发布前把这一组的代理密码、账号等密钥值换成 `***`；`since` 是进 `Failed` 的时刻，只用于显示。删除的错误来自 PVE、SDN 和宿主机，本来不含密钥；替换是为以后有人往这条路径加代码时兜底。`Retry`（`Steps`）清掉失败计数后这个字段随之消失。开通失败的原因仍在步骤条件里，不填这个字段。

`waiting`：`{step, vmid, lock, tasks: [{type, user, since, own}], foreign, since, overdue, message}`。`step` 是步骤条件名、`Delete` 或 `Health`；`lock` 没有锁时省略；`tasks` 是活动任务，`own` 为真的是 agent 自己的；`foreign` 为真表示在等别人的任务或锁；`since` 是开始等的时刻，只用于显示；`overdue` 在等别人的满 5 分钟后为真；`message` 是给人看的一句话，例如「VM 11008 has an active task vncproxy by root@pam since 13:46:10Z (a console is open; close it)」。

### 4.3 安装项（`work.software`）

开通时在工作 VM 里装的东西（08 第 5.16 条）。安装项存在控制面（05 第 2.3 节 `software_items`），控制面在生成声明时把全部安装项按安装项页上的次序（08 第 5.24 条）**连同脚本的内容**抄进来：agent 只靠声明就能装完，控制面离线也一样。

| 字段 | 取值 | 说明 |
|---|---|---|
| `name` | 1 到 32 个字符，小写字母、数字、连字符，字母开头 | 列表内不能重复 |
| `revision` | 正整数 | 控制面管，每改一次内容加一 |
| `script` | 1 字节到 16 KiB。只能有可打印的 ASCII（0x20 到 0x7E）、换行、制表符 | 在工作 VM 里以 root 执行。第一行是 `#!` 就按它执行，否则用 `/bin/sh`。只收 ASCII 是因为 `input-data` 里的非 ASCII 字符到 VM 里会变样（07 第 2.1 节） |
| `verify` | 1 到 512 字节，字符集同上，不能有换行 | 一条命令，脚本成功之后跑，限 60 秒，退出码 0 才算装上了 |
| `timeoutSeconds` | 60 到 1800 | 脚本的时限。缺省 600 由控制面填，下发的声明里总有值 |

**要端口的安装项**（08 第 5.25 条）。控制面存的脚本里可以写 `@SERVICE_PORT@`，抄进一组的声明时换成这一组 Meridian 端口的号码，所以同一版安装项在各组的声明里脚本不同，`scriptSha256` 也不同。至多一项能写；只在 `script` 里认，`verify` 里写了拒收。agent 收到的已经是换好的。新建工作 VM 自动分配端口只接受内置受管脚本和验证命令，agent 交付凭据前核对展开后的脚本和端口。

修订号 8 的 `work.meridian` 记录 `port`、签发编号 `issue` 和 `key` 引用。`MeridianKey` 密文包含实例密钥、TLS 名称、专用 CA 证书和本实例的证书与私钥。声明不含这些密钥。agent 在写入 VM 前核对 TLS 名称与组、工作 VM 代次、网关、端口、密钥版本和签发编号匹配。`work.meridianPorts` 是本代曾经标记的端口，升序且不重复。同代只能追加，关闭也保留。

一份列表的上限：最多 16 项；各项 `script` 合计不超过 64 KiB；各项 `timeoutSeconds` 合计不超过 3600。

规则：

- **没有安装项时不写这个字段。** 控制面不发空列表，agent 收到空列表按 `SchemaInvalidValue` 拒收。这样不带安装项的组，声明的字节和加这个字段之前完全一样，旧版本的 agent 照收。它是第 1.2 节「下发的 `spec` 里每个字段都有值」的一处例外，缺省的含义是不装。
- **仅创建时**，和密码哈希、平台公钥一样：改了被采纳，不触发任何动作，不让任何一步重做。`WorkSoftwareInstalled` 还没做完的组，下一次做的时候用新值；做完了的，下一次代次加一才用到。
- **它不是任何步骤的输入**（第 5 节）。写成输入的话，改列表会让交付过的组重做这一步，那就要进交付过的 VM。
- 安装的先后就是列表里的次序。一项依赖别的项时，在安装项上写「要先装」（`requires`，03 第 4.10 节）；它只存在控制面，不下发，不算进修订号。控制面存安装项、存次序、收下一份列表时都核对：每一项「要先装」的项都在、都排在它前面，不对就拒收，**不替你补、不替你改次序**。agent 不知道有这回事，只按次序装（08 第 5.23 条）。
- 校验写在 `internal/resources`，控制面和 agent 用同一份。带这个字段的 `Tenant` 要求 agent 的结构修订号不低于 3（01 第 7.6 节）。
- **脚本不是密钥**：它在声明、历史、备份和 VM 里的文件里都是明文，所以安装项里不能放密钥（08 第 5.16 条）。agent 的日志、事件、审计只记名字、修订号和脚本的 SHA-256，不记内容。控制面收下安装项时按几种常见的密钥写法拒收（03 第 4.10 节），那只是提醒。

脚本的运行环境、VM 里的文件、状态的格式在 04 第 7.3a 节。

### 4.4 开放的服务端口（`gateway.services`）

从外面能连到的工作 VM 端口（08 第 5.20 条，M13）。声明里**只有端口号**：网关只转 TCP 字节，用不着知道别的。

规则：

- **没有开放的端口时不写这个字段。** 控制面不发空列表，agent 收到空列表按 `SchemaInvalidValue` 拒收。没开端口的组，声明的字节、两个步骤的输入摘要、`claudam-gw` 的 `configDigest`、防火墙规则摘要都和加这个字段之前一样（第 1.2 节）。它和 `work.software` 一样是「每个字段都有值」的例外，缺省的含义是一个都不开。
- 带这个字段的 `Tenant` 要求 agent 的结构修订号不低于 7，网关克隆自配方 4 及以后的模板（01 第 7.6 节）。控制面在收下请求时就核（03 第 4.6 节）；agent 遇到网关的配方不够，按 `ApplyRejected` 报，不重试。
- 列表的次序没有意义，规定从小到大是为了同一组端口只有一种写法、一个摘要。
- 目标不写在声明里：总是这一组的 `work.address`、同一个端口号。允许的来源也不写：总是本机的 `gwout` 地址（底线 15）。

下面几样只存在控制面（05 第 2.3 节 `tenants.service_ports`），不下发，改它们不加版本、不动网关：

| 字段 | 取值 | 缺省 | 含义 |
|---|---|---|---|
| `protocol` | `http`、`h2c`、`https` | `http` | 宿主机到服务这一段说什么。`h2c` 是 HTTP/2 明文（gRPC）；`https` 不核服务的证书 |
| `plainHttp` | 布尔 | `false` | 对外是不是也收明文 `http://`。假：`http://` 来的回 308 跳到 `https://` |
| `note` | 最多 100 个字符，不能有控制字符 | 空 | 给人看的 |

网址由编号和端口拼出来：`<编号的小写><端口>.<服务域名>`。反过来拆：前 6 个字符是编号，其余是端口，格式 `^([2-9a-np-z]{6})([1-9][0-9]{3,4})$`。拼和拆写在 `internal/core`，只写一份。

---

## 5. 步骤的输入与重做范围

agent 的 Tenant 控制器按这张表计算每一步的 `inputsDigest`。某一步的摘要变了，这一步和「连带重做」一栏里的步骤都标为待重做。

| 步骤 | 输入字段 | 连带重做 |
|---|---|---|
| `Admitted` | 无 | 无。只在第一次开通时评估一次，评估时用到 `storage` 和两台 VM 的 `sizes`；通过后锁定 |
| `NetworkReady` | `network.vnet` | 无 |
| `GatewayCreated` | `gateway.vmid`、`gateway.incarnation`、`storage` | `GatewayFirewalled`、`GatewayConfigured`、`ProxyVerified` |
| `GatewayFirewalled` | `gateway.egressAddress`、`gateway.proxy.address`、`port`、`udp`、`gateway.relay.*`、`gateway.services.ports`（没有时不参与） | `GatewayConfigured`、`ProxyVerified` |
| `GatewayConfigured` | `gateway.egressAddress`、`innerAddress`、`gateway.proxy.*`（含密钥引用）、`gateway.limits.*`、`gateway.relay.*`、`gateway.dns.*`、`gateway.services.ports`（没有时不参与）、`work.address` | `ProxyVerified` |
| `ProxyVerified` | `gateway.proxy.address`、`port`、`credentials` | 无 |
| `WorkCreated` | `work.vmid`、`work.incarnation`、`storage` | `WorkBooted`、`WorkVerified`、`WorkSoftwareInstalled` |
| `WorkBooted` | 无 | `WorkVerified`、`WorkSoftwareInstalled` |
| `WorkVerified` | 无 | `WorkSoftwareInstalled` |
| `WorkSoftwareInstalled` | 无 | 无 |

开、关服务端口因此会重做网关的防火墙和配置，再跑一遍代理自检：网关里的规则重装一次；开第一个端口、关任何一个端口时 sing-box 也重启，这一组已有的连接断一次，已经开着端口时再加则不断（04 第 6.2 节）。这一组显示 `Updating` 一两分钟，工作 VM 不动。一次改几个端口只重做一遍。

「仅创建时」的字段不在输入里：改它们不触发重做，下一次代次加一时才用到新值。`work.software` 也是这样，所以 `WorkSoftwareInstalled` 只在开通和重装工作 VM 时做。

加 `WorkSoftwareInstalled` 不改前九步的输入：测试数据里已有的各行一个字不改，只加这一步的一行（第 1.2 节）。它的输入是空的，摘要是固定值。agent 升到带这一步的版本后，已有的组第一次调和时多出这一步：观察到这一代交付过，直接记为完成，不进 VM。

代次加一重建一台 VM 时，如果此时 `spec` 里的规格比现有那台大，重建之前对增量部分再做一次准入；不够就停在 `Blocked`（`InsufficientCapacity`），旧的那台不动。

网关被重建之后工作 VM 不动：两者只通过组内那张网相连，网关的地址不变。

`HostConfig` 的各段同样按输入摘要决定是否重做。输入是各段对应的 `spec` 子树：`SSHHardened` 是 `ssh`，`KernelConfigured` 是 `kernel`，`ServicesConfigured` 是 `services`，`LocalStorageReady` 是 `storage.local`，`DataDiskReady` 是 `storage.dataDisks`，`SDNReady` 是 `sdn`，`PoolsReady` 是 `pools`，`ObjectsMigrated` 是 `sdn.zone`（04 第 15.4.3 节；加这一步不改前面各段的摘要，测试数据里只加它的一行）。各段之间没有连带重做。`FirewallConfirmed` 不在其中：规则变了只把 `firewall.pendingChange` 标为真，要等 `FirewallApply` 动作（01 第 5.3 节）。

`Template` 的四步：`ImageDownloaded` 的输入是 `storage`、`image`；其余三步是 `state` 以外的整个 `spec`。`spec` 除 `state` 外不可变，所以这些摘要对一个模板名不会变；重建靠 `Retry` 或 agent 重启后删半成品（04 第 8.6 节），不靠摘要。

---

## 6. 对象

### 6.1 Secret

```yaml
name: proxy-aB3xQ9
version: 2
type: ProxyCredentials            # ProxyCredentials | PasswordHash | SSHPrivateKey
data: {username: "…", password: "…"}       # PasswordHash 时是 {hash: "$6$…"}；SSHPrivateKey 时是 {privateKey: "-----BEGIN OPENSSH PRIVATE KEY-----…"}
```

| 规则 | 说明 |
|---|---|
| 命名 | `proxy-<编号>`、`workpw-<编号>`；`SSHPrivateKey` 两种：`platkey-<编号>`（一组的平台私钥）、`aphost-<编号>`（这一组在接入点上的 SSH 主机私钥，08 第 5.14 条） |
| 不可变 | 同一个（名字，版本）再发来内容不同，拒收 `SecretVersionConflict`；内容相同视为重复 |
| 大小 | 序列化后不超过 4 KiB |
| `PasswordHash` | 必须是 `$6$` 开头的 SHA-512 crypt 格式；明文只在控制面 |
| `SSHPrivateKey` | OpenSSH 格式、不加口令的 ed25519 私钥，只含 ASCII。都由控制面生成（03 第 4.6、4.8 节），agent 只经 Guest Agent 的标准输入送进接入点 |
| 读 | 只能列出名字、版本、类型、是否被引用。没有内容，也没有内容的摘要 |
| 删 | 还被某个未清除的资源引用时拒绝 |

### 6.2 Action

```yaml
id: 01JFZ8K3…                     # ULID
kind: Reboot
target: {kind: HostConfig, name: pve01}
ttlSeconds: 900
preconditions: {bootId: "9f1c…"}
params: {}
---
status:
  state: Succeeded                # Accepted | Running | Succeeded | Failed | Rejected | Expired
  reason: ""
  result: {}
  acceptedSeq: 1841               # 收下时的状态序号
```

| 种类 | 对象 | 前置条件 | 参数 | 结果 | 默认有效期 |
|---|---|---|---|---|---|
| `FirewallApply` | HostConfig | `rulesDigest`：当前 `spec` 的规则摘要；`generation` | — | `transactionId` | 5 分钟 |
| `FirewallConfirm` | HostConfig | `transactionId`、`nonce` | — | `baselineDigest` | 5 分钟 |
| `Reboot` | HostConfig | `bootId` | — | `newBootId` | 15 分钟 |
| `UpgradePackages` | HostConfig | `bootId` | — | `before`、`after`（版本清单）、`rebootRequired`、`pveVersion` | 15 分钟 |
| `RunChecks` | HostConfig | — | — | 各巡检项的结果 | 5 分钟 |
| `AllowBulkDelete` | HostConfig | — | `count`（1 到 240）、`validSeconds`（最多 3600） | — | 5 分钟 |
| `Pause` | HostConfig | — | `durationSeconds`（最多 86400）、`note` | — | 5 分钟 |
| `Resume` | HostConfig | — | — | — | 5 分钟 |
| `Verify` | Tenant | `generation` | `includeWork`（默认假） | 网关自检结果；可选的工作 VM 探测结果 | 15 分钟 |
| `RestartGatewayServices` | Tenant | `gatewayIncarnation` | — | 各服务状态 | 15 分钟 |
| `Retry` | 任一资源 | `generation` | `scope`：`Steps`（清失败计数）、`Flapping`（恢复纠正）、`DeleteQuota`（让被额度挡住的继续） | — | 15 分钟 |

通用规则见 01 第 4.4 节。补充：

| 规则 | 说明 |
|---|---|
| 互斥 | 同一个对象上同一种类的动作同时只能有一个在 `Accepted` 或 `Running`；再来一个不同 `id` 的，拒绝 `ActionInProgress` |
| 被拒与过期 | 结构不对、种类不适用于对象、同类动作正在进行：返回 HTTP 错误，不留记录。前置条件不满足：留一条 `Rejected` 的记录，`reason` 写 `PreconditionFailed` 和是哪一项。收下后到期还没开始：`Expired`。同一个动作号再发来，返回的都是已有的那条记录 |
| 宿主机级的排他 | `Reboot`、`UpgradePackages` 执行前要求：没有组处于 `Provisioning`、`Updating`、`Deleting`；没有模板在建；没有未决的防火墙事务；距上次同类动作超过最小间隔（底线 11） |
| 维护状态 | 这两种动作 `Running` 期间，`HostConfig` 的阶段为 `Maintenance`，Tenant 和 Template 控制器不取新步骤 |
| 保留 | 动作记录保留 90 天：只清已结束的（`Succeeded`、`Failed`、`Rejected`、`Expired`），按结束时间算；`Accepted`、`Running` 的一直留着。清掉的动作号不会再被收下执行：控制面只在有效期内发出还是 `Pending` 的动作（有效期最长 15 分钟），过了有效期的标为 `Expired`、不再发，从旧备份恢复出来的控制面也一样（03 第 3.2 节） |

### 6.3 AgentRelease

```yaml
schema: claudam.agent-release/1  # 改名前是 cc.agent-release/1，两种都收；不改别的
version: 0.4.1
sha256: "…"
signature: "…"                    # 对 sha256 的 ed25519 签名，base64
force: false                      # 为真时忽略失败名单
```

状态走 `HostConfig.status.agent`：`state` 为 `Running`、`Staged`、`Draining`、`Trial`、`RollingBack` 之一；另有 `target`（正在尝试的版本）、`lastConfirmed`、`lastFailure`（版本、指纹、原因）。

---

## 7. 条件、原因码、阶段

条件为真时原因码是固定的：步骤条件 `Done`，健康条件 `Healthy`。条件为 `Unknown` 时是 `NotEvaluated`（还没轮到）或 `InProgress`。下面各表只列为假时的原因码。

### 7.1 HostConfig 的条件

| 条件 | 类 | 为假时的原因码 |
|---|---|---|
| `SSHHardened` | 步骤 | `NoAuthorizedKey`、`DropInNotIncluded`、`SyntaxCheckFailed`、`PasswordStillAccepted`、`PasswordAuthAllowed`、`RetryBudgetExhausted` |
| `KernelConfigured` | 步骤 | `SMTControlUnavailable`、`SysctlFailed`、`RetryBudgetExhausted` |
| `ServicesConfigured` | 步骤 | `RetryBudgetExhausted` |
| `LocalStorageReady` | 步骤 | `StorageMissing`、`RetryBudgetExhausted` |
| `DataDiskReady` | 步骤 | `DiskNotFound`、`DiskSizeMismatch`、`DiskNotBlank`、`DiskIsSystemDisk`、`WrongDeviceMounted`、`RetryBudgetExhausted` |
| `FirewallConfirmed` | 步骤 | `NotApplied`（还没发起事务）、`TransactionPending`、`Reverted`、`Drifted`、`Disabled` |
| `SDNReady` | 步骤 | `PendingNetworkChanges`、`ForeignPendingSDNChanges`、`ApplyFailed`、`BridgeMissing`、`UplinkChanged`、`OwnershipConflict`、`LegacyZoneUnsupported`（迁家族时旧区域设了 IPAM 等，04 第 15.4.1 节）、`RetryBudgetExhausted` |
| `PoolsReady` | 步骤 | `LegacyPoolNotEmpty`（迁家族时旧池里还有存储、网络资源或子池，04 第 15.4.2 节）、`RetryBudgetExhausted` |
| `ObjectsMigrated` | 步骤 | `BridgeNotRemoved`（接入点的网卡挪走之后 `ccplat` 还留在内核里：上面挂着别的网卡时 `Blocked`，`details` 写 `bridge`、`ports`；没挂网卡、再应用一次之后还在时暂时失败，04 第 4.2 节最后、第 15.4.3 节）、清理那次 SDN 事务的 `PendingNetworkChanges`、`ForeignPendingSDNChanges`、`ApplyFailed`、`UplinkChanged`、`RetryBudgetExhausted`。迁家族时 VM 的标记、名字、标签、接入点的网卡、VM 防火墙的注释都已是新家族的，内核里没有 `ccplat` 网桥（04 第 15.4.3 节）；旧家族的宿主机上恒为真 |
| `PVEHealthy` | 健康 | `APIUnreachable`、`ConfigFSReadOnly`、`FirewallServiceDown`、`TokenInvalid`、`Flapping` |
| `FirewallEnforced` | 健康 | `DisabledExternally`、`Flapping` |
| `HostSettingsInSync` | 健康 | `SMTEnabled`、`PasswordAuthEnabled`、`RpcbindRunning`、`SysctlDrifted`、`Flapping` |
| `TimeSynced` | 健康 | `NotSynchronized` |
| `DisksHealthy` | 健康 | `WearHigh`、`SmartFailing`、`Unreadable` |
| `StorageSpaceOK` | 健康 | `LowSpace` |
| `CertificateValid` | 健康 | `ExpiringSoon`、`Expired` |
| `RootLoginProtected` | 健康 | `NoSecondFactor` |
| `NoOrphans` | 健康 | `OrphansFound` |
| `PVEVersionSupported` | 健康 | `Untested` |

阶段：有动作让它处于维护中是 `Maintenance`；暂停开关生效是 `Paused`；有步骤条件没完成是 `Converging`；步骤都完成而有健康条件为假是 `Degraded`；否则 `Ready`。`RootLoginProtected`、`NoOrphans`、`PVEVersionSupported` 为假只产生事件，不让阶段变成 `Degraded`。

**`PVEHealthy` 怎么得出。** HostConfig 每一轮先读一次本机 PVE 的 `GET /version`。读不到（连不上、595、596）为 `APIUnreachable`，401、403 为 `TokenInvalid`：记一次全局暂时性错误（01 第 6.4 节），这一轮不做别的检查，把上一次的状态再发一遍，只把 `PVEHealthy` 换成假、阶段按换过的条件重算（步骤都完成时就是 `Degraded`），`observedGeneration` 和其他条件都不动——这一轮没有评估新的声明。读得到而全局错误的原因是这两个之一时，退避立即清零。读得到、而最近一次全局暂时性错误是 `ConfigFSReadOnly`、之后还没有一次写成功时，为 `ConfigFSReadOnly`。否则看 `pve-firewall` 服务：没在跑就启动（自动纠正，01 第 6.5 节），没启动起来为 `FirewallServiceDown`，纠正得太频繁为 `Flapping`。

### 7.2 Tenant 的条件

| 条件 | 类 | 为假时的原因码 | `details` |
|---|---|---|---|
| `Admitted` | 步骤 | `InsufficientCPU`、`InsufficientMemory`、`InsufficientDisk` | 各项的需求与余量 |
| `NetworkReady` | 步骤 | `PendingNetworkChanges`、`ForeignPendingSDNChanges`、`ApplyFailed`、`BridgeMissing` | |
| `GatewayCreated` | 步骤 | `OwnershipConflict`、`TemplateNotReady`、`CloneFailed`、`Rebuilding` | |
| `GatewayFirewalled` | 步骤 | `ApplyFailed` | |
| `GatewayConfigured` | 步骤 | `WaitingForSecret`、`GuestAgentTimeout`、`ApplyRejected`、`ServiceFailed` | `claudam-gw` 的退出码与阶段 |
| `ProxyVerified` | 步骤 | `LocalFault`、`HostNetworkFault`、`Inconclusive`、`ProxyUnreachable`、`ProxyAuthFailed`、`ProxyNoUDP`、`ProxyDNSFailed`、`EgressDuplicate` | `proxy`、`secretVersion`、`egressIP`、`rounds` |
| `WorkCreated` | 步骤 | `OwnershipConflict`、`TemplateNotReady`、`WaitingForSecret`、`CloneFailed`、`Rebuilding` | |
| `WorkBooted` | 步骤 | `StartFailed`、`GuestAgentTimeout` | |
| `WorkVerified` | 步骤 | `ProbeFailed`、`ProbeTimeout`、`EgressMismatch` | 各探测项的结果 |
| `WorkSoftwareInstalled` | 步骤 | `WaitingForSecret`、`InstallFailed`、`InstallTimeout`、`PostInstallCheckFailed`、`GuestAgentTimeout` | 见下 |
| `GatewayRunning` | 健康 | `Stopped`、`Missing`、`Flapping` | |
| `GatewayHealthy` | 健康 | `ServiceDown`、`ConfigDrifted`、`FilesModified`、`GuestAgentTimeout`、`Flapping` | |
| `ProxyHealthy` | 健康 | 同 `ProxyVerified` 的代理一侧原因 | `egressIP`、连续失败轮数 |
| `WorkPower` | 健康 | `ShouldBeRunning`、`ShouldBeStopped`、`Missing` | `power` 为 `Unmanaged` 时恒为真（`Missing` 除外） |
| `ConfigInSync` | 健康 | `SizesChanged`、`FirewallRulesChanged`、`DiskLimitsDiffer`、`MarkerMissing` | 差异列表 |

任何步骤条件都可能出现的通用原因：`RetryBudgetExhausted`、`Paused`、`WaitingForHost`（`HostConfig` 的相关条件未就绪）、`InProgress`。

步骤失败时带的 `details`（上表最后一列）和错误一起记在 agent 的本地库里（05 第 3.2 节 `step_state.last_details`）：等退避、进 `Failed` 期间，条件上照样带着这次失败的 `details`；下一次尝试换成新的结果，做完时清掉。

`WorkSoftwareInstalled` 的原因码：

| 原因码 | 何时 | `details` |
|---|---|---|
| `InstallFailed` | 脚本或 `verify` 的退出码不是 0；或安装进程没了（VM 或宿主机重启过）；或状态的输出不合规 | `item`、`revision`、`stage`（`script`、`verify`、`interrupted`、`output`）、`exit`、`logTail` |
| `InstallTimeout` | 脚本超过了它的 `timeoutSeconds`；或 agent 自己的时限到了状态还是在跑 | `item`、`revision`、`seconds`、`logTail` |
| `PostInstallCheckFailed` | 全部装完后再跑的验收探测有一项不过，或 ed25519 主机公钥和 `WorkVerified` 读到的不同 | 没过的检查名（公钥变了是 `hostKeyChanged`，探测的输出读不懂是 `output`） |
| `GuestAgentTimeout` | 启动或查进度的那次短调用本身超时 | |

声明绑定 Meridian 实例密钥时省略 `logTail`。其他组的 `logTail` 是这一项日志的最后 1 KiB，只留可打印的 ASCII 和换行，别的字节换成 `?`。它是第三方安装程序的输出，当作不可信的数据：只放在条件的 `details` 里，不进条件和事件的 `message`，不进 agent 的日志。在装的时候原因是 `InProgress`，`message` 形如 `installing meridian (2 of 2), 140 s`。

这一步的重试和别的步骤有一处不同：**同一项连续失败 3 次就停**（`RetryBudgetExhausted`，组进 `Failed`），不用 `retryBudget` 的 8 次。安装失败多半是脚本本身的问题，每次重试还可能占掉这一项的全部时限。`PostInstallCheckFailed` 也按 3 次算。`GuestAgentTimeout` 不算在这 3 次里，照旧用 `retryBudget`。

阶段为 `Blocked` 时 `status.blocked.reason` 取：`ProxyCheckFailed`、`InsufficientCapacity`、`DeleteQuotaExceeded`、`OwnershipConflict`、`PendingNetworkChanges`、`ForeignPendingSDNChanges`、`BridgeNotRemoved`（删除时 VNet 删掉了，它的网桥上还挂着别的网卡、留在内核里，`step` 是 `Delete`，04 第 4.6 节）。

删除用完重试次数时 `status.failed.reason` 取那条错误带的原因码。删除流程里会出现的有 `ApplyFailed`、`BridgeMissing`（SDN 事务，同 `NetworkReady`）、`BridgeNotRemoved`（VNet 删掉之后网桥上没挂网卡、再应用一次还在内核里，04 第 4.2 节最后）和 `NICsAttached`（还有网卡接在这一组的 VNet 上，04 第 4.6 节第 7 步）；错误没带原因码时（例如 PVE 接口直接报错、任务失败）为 `DeleteFailed`。

阶段按 01 第 4.3 节的优先级表推出。

### 7.3 Template 的条件

`ImageDownloaded`（`ChecksumMismatch`、`DownloadFailed`、`RecipeRetired`）、`BuildVMCreated`（`OwnershipConflict`、`ImportFailed`、`RecipeRetired`）、`Installed`（`GuestAgentTimeout`、`InstallFailed`、`ArtifactChecksumMismatch`、`SelfTestFailed`、`RecipeRetired`）、`Sealed`（`ConvertFailed`）。全部是步骤条件。

`RecipeRetired`：模板的配方版本已退役（网关和访问点的配方 1，08 第 3.5 条；网关的配方 2，08 第 5.19 条；M13 起网关的配方 3，08 第 5.20 条）。已经建好的这种模板照常使用、照常核对，但 agent 不再建它：还没下载镜像时在 `ImageDownloaded` 报；镜像已经在（同名的镜像文件别的模板下过）、构建 VM 还没建好时在 `BuildVMCreated` 报，agent 重启后接手改名前建了一半的构建 VM 时，照常先把半成品清掉（04 第 8.6 节），然后也在这里报，不再重建；构建 VM 建好、还没装完时在 `Installed` 报；都是终态失败，不消耗重试次数，不下载、不建 VM、不跑安装。要用新模板，声明一个当前配方的新模板名。与阶段的对应：`ImageDownloaded` 没完成是 `Downloading`，`BuildVMCreated` 没完成是 `Building`，`Installed` 没完成是 `Installing`，`Sealed` 没完成是 `Sealing`。

### 7.4 下发时的拒收原因

接口返回 HTTP 状态码加下面的错误码（格式见《03-protocol-and-api.md》第 1.3 节）：

| 错误码 | 含义 |
|---|---|
| `StaleGeneration` | 版本比本地小 |
| `GenerationConflict` | 版本相同而摘要不同 |
| `Tombstoned` | 同名资源已被清除过 |
| `SchemaUnknownField`、`SchemaMissingField`、`SchemaInvalidValue` | 结构校验不过 |
| `ImmutableFieldChanged` | 不可变字段被改 |
| `InvariantViolation` | 违反底线，`details.invariant` 写明第几条 |
| `UniquenessConflict` | 号位、VMID、地址、代理与本机其他组重复 |
| `WrongHost` | `metadata.host` 不是本机 |
| `StaleController`、`UnknownController` | 代际号过低；不是登记的控制面实例 |
| `SecretVersionConflict`、`SecretInUse` | 见第 6.1 节 |
| `ActionInProgress`、`ActionNotAllowed` | 同类动作正在进行；这种动作不适用于这个对象，或违反底线。前置条件不满足和过期不是 HTTP 错误，而是动作记录的 `Rejected`、`Expired` 状态（第 6.2 节） |
| `StoreChanged` | 长轮询带来的库标识与本地的不同 |
| `TemplateInUse` | 还有组引用的模板被设为 `Absent` |
| `ReleaseRejected` | `details.reason` 取 `SignatureInvalid`、`ArtifactMissing`、`DigestMismatch`、`KnownBad`（在失败名单里）、`VersionReused`（本机已有这个版本号的程序，指纹不同） |

两边共用的通用错误码（不针对某个资源的规则）：`NotFound`（404，对象不存在）、`Unavailable`（503，agent 正在启动或切换，带 `Retry-After`）、`Internal`（500，内部错误，细节只进日志）、`NotDeletable`（409，资源的阶段不允许删除，见 03 第 2.2 节）、`NotInTrial`（409，确认升级时不在试用期或版本对不上，见 03 第 2.7 节）。claudam-control 对你的接口另用：`Unauthorized`（401，管理令牌缺失或不对；M9 起也指会话令牌查不到、过期、已撤销或换过管理令牌）、`Forbidden`（403，`Host` 头不在允许的值里；M9 起也指会话令牌调了没对会话放开的接口，`details.reason` 为 `NotOpenToSessions` 或 `ReadScope`，11 第 3.1 节）、`ConfirmationRequired`（400，破坏性操作缺 `confirm` 或值不是对象的名字）、`Conflict`（409，与当前状态冲突，`details.reason` 写明，例如宿主机还有组、指纹对不上）。

claudam-control 对你的接口另有三个错误码：`ReadOnly`（代际号对不上，全局只读）、`HostWriteBlocked`（某台宿主机对账冲突后停止了写入）、`IdempotencyKeyReused`（同一个幂等键而请求内容不同）。管理界面另用两个（M9）：`RateLimited`（429，连续出示错误的令牌登录后，一段时间内拒绝出示错误令牌的登录，带 `Retry-After`；出示对的令牌不受影响，11 第 3.6 节）；`PreconditionFailed`（412，`If-Match` 和对象现在的版本号不同，`details` 带现在的版本号；见 03 第 4.9 节）。`AgentTooOld` 不是错误码，是宿主机不可调度的一种原因；带安装项的组没有修订号够的宿主机时，它也是这一组 `Unschedulable` 的原因，`PATCH`、`reset-work` 被挡时出现在 `Conflict` 的 `details.reason` 里（03 第 4.6 节）。

开放服务端口（M13，`PUT /tenants/{id}/services`，03 第 4.6 节）被挡时都是 409 `Conflict`，`details.reason` 取：

| `details.reason` | 何时 | 下一步 |
|---|---|---|
| `ServicesDisabled` | 控制面没设 `CLAUDAM_SERVICE_DOMAIN` | 先按 09 第 15 节打开这个功能 |
| `NotDelivered` | 这一组还没交付过 | 等它第一次 `Ready` |
| `AgentTooOld` | 宿主机的 agent 结构修订号不到 7，或升级还没确认 | 先升级 agent |
| `GatewayTemplateTooOld` | 这一组的网关克隆自配方 4 以前的模板；`details.template` 写明是哪个 | 先用新模板重建网关 |
| `PlainHttpUnavailable` | 这次有端口把 `plainHttp` 改成真（或新开就带着它），而宿主机没放行 80 | 先开 80（09 第 15 节），或者改回只收 HTTPS |

有安装项要端口时（第 4.3 节），调度和重装也看上表：调度时缺 `ServicesDisabled`、`AgentTooOld`、`GatewayTemplateTooOld` 里的哪一样，组就停在 `Unschedulable`，原因就是它；`reset-work` 和带 `software` 的 `PATCH` 要新挑端口而开不了时回 409，`details.reason` 同样取这三个，另有 `ServicePortsFull`：已经开满 8 个，先关掉一个。

删除安装项被挡时是 409 `Conflict`，`details.reason` 为 `RequiredByOthers`：别的安装项还写着「要先装」它，名字列在 `details.requiredBy`（03 第 4.10 节）。

Meridian 端口另有两个（M14，03 第 4.6 节）：`MeridianPort`，想把标了的端口改回普通端口；`NoMeridianPort`，这一组没有标成 Meridian 的端口，停不了也恢复不了。

已清除、在待删除或正在删除的组照别的接口一样回 409 `Conflict`。按上表的次序判断，先中先停。只关端口、不开新的时不受这张表限制（03 第 4.6 节）。

用户端（M14，03 第 4.12 节）用的也是上面的通用错误码，不加新的；分得更细的写在 `details.reason`：

| 状态码和错误码 | `details.reason` | 何时 |
|---|---|---|
| 401 `Unauthorized` | `WrongCredential` | 重新验证时密码或验证码不对。会话还在；没带这个原因的 401 是没登录或会话已失效，页面据此决定是提示重填还是回登录页 |
| 403 `Forbidden` | `ReauthRequired` | 10 分钟内没有验证过（和管理端同一个拼写） |
| 403 `Forbidden` | `ViewOnly` | 这一样操作前期不开放给用户：开关机、重装、改服务端口（12 第 7 节） |
| 403 `Forbidden` | `OriginMismatch` | 改动请求的 `Origin` 不是用户端的地址，或者没带 |
| 403 `Forbidden` | `AccountDisabled` | 账号停用了。只在登录凭据对了之后才说 |
| 403 `Forbidden` | `TermsNotAccepted` | 条款换了版本，还没重新同意 |
| 409 `Conflict` | `RegistrationClosed` | 暂停注册 |
| 409 `Conflict` | `RequestPending`、`TenantLimitReached` | 已有一个待批的申请；到了组数上限 |
| 409 `Conflict` | `AlreadyDecided` | 申请已经批准、拒绝或撤回（管理接口也用） |
| 409 `Conflict` | `LastLoginMethod`、`IdentityInUse` | 解绑之后就没有登录方式了；这个 Google 账号绑着别的用户 |
| 409 `Conflict` | `OwnsTenants` | 注销或删除用户时名下还有组（`Deleted`、`Purged` 的不算），或有待批的申请 |
| 409 `Conflict` | `NotAvailable` | 现在做不了（服务端口被上一张表挡住、组不在能做的阶段）；真正的原因不给用户 |
| 409 `Conflict` | `KeyLimitReached` | 这个 Meridian 已经有 10 把密钥 |
| 409 `Conflict` | `OwnershipPending` | 尚未完成交接，不能指派给新用户或恢复入口 |
| 409 `Conflict` | `UserDisabled` | 管理员批准申请或指派时目标用户已停用 |
| 503 `Unavailable` | `MeridianUnavailable` | 读不到这一组的 Meridian：没有能用的入口、没起来、回答不对 |
| 429 `RateLimited` | `ResetLimit` | 重装的次数到了，带 `Retry-After` |

接支付渠道（14 第 5 节）时，管理接口被挡的原因也写在 `details.reason`：

| 状态码和错误码 | `details.reason` | 何时 |
|---|---|---|
| 400 `SchemaInvalidValue` | `KeyRejected`、`PermissionDenied` | Stripe 不认这个接口密钥；认，但缺权限（`details.permission` 写明缺哪项） |
| 409 `Conflict` | `OtherAccount` | 新密钥看不到未结订单的会话：不是同一个 Stripe 账户 |
| 409 `Conflict` | `ProviderInUse`、`OrdersOpen` | 这一套密钥正在收款；还有未结订单靠它核对 |
| 409 `Conflict` | `WebhookMissing` | 正式环境还没填通知的签名密钥，不能打开收款 |

支付渠道的故障分类，在付款状态的 `failure` 里，日志也用这几个词：`Unreachable`（连不上或超时）、`KeyRejected`、`PermissionDenied`、`RateLimited`、`ProviderError`（渠道自己出错）、`RequestRefused`（渠道拒绝这个请求，`failureCode` 是它的错误码，例如 `amount_too_small`）、`SessionNotFound`（渠道没有这个会话）、`UntrustedAddress`（收银台地址不是渠道的）。

服务网址上平台自己回的错误不用上面的格式，另有五个代码（`not_found`、`path_not_open`、`invalid_key`、`upstream_unreachable`、`route_unavailable`，03 第 4.11 节）：那是给租户的客户端看的。

《04-dataplane.md》第 6.5 节里自检各项的 `detail` 取值只在 `claudam-gw` 的输出里用，不是条件的原因码。

---

## 8. 事件

```yaml
seq: 5512
time: "2026-12-09T03:00:00Z"
level: Warning                    # Info | Warning | Critical
code: TENANT_GATEWAY_RESTARTED
resource: {kind: Tenant, name: aB3xQ9}
message: "网关 VM 被发现已停止，已启动"
details: {}
```

| 代码 | 级别 | 何时 |
|---|---|---|
| `HOST_STEP_DONE`、`HOST_STEP_FAILED` | Info、Warning | 宿主机配置的某一段：对当前输入由没做完变成做完时记一次 `HOST_STEP_DONE`；用完重试次数或碰上不可重试的错误时记一次 `HOST_STEP_FAILED`，带 `details.reason`。都带 `details.step`、`details.generation`。见下面「步骤事件」 |
| `HOST_DRIFT_CORRECTED` | Warning | 自动纠正了一项宿主机设置；`details.item` |
| `HOST_FIREWALL_TX_STARTED`、`HOST_FIREWALL_CONFIRMED` | Info | 防火墙事务 |
| `HOST_FIREWALL_REVERTED` | Critical | 事务被回退；`details.reason` |
| `HOST_FIREWALL_DISABLED_EXTERNALLY`、`HOST_FIREWALL_REENABLED` | Critical、Warning | 规则仍是基线、只有总开关被人关掉（04 第 9.6 节）：`FirewallEnforced` 原来不为假时记一次 `DISABLED_EXTERNALLY`，关着而没能纠正（暂停、防抖）时不重复记；重新打开后记 `REENABLED` |
| `HOST_FIREWALL_DRIFTED` | Critical | 规则被改 |
| `HOST_PVE_UNREACHABLE`、`HOST_PVE_RECOVERED` | Critical、Info | 本机 PVE 接口：`PVEHealthy` 因 `APIUnreachable` 或 `TokenInvalid` 变假时记一次 `UNREACHABLE`，带 `details.reason`；之后不再是这两个原因时记一次 `RECOVERED`。和状态在同一个本地事务里落盘 |
| `HOST_REBOOTED`、`HOST_PACKAGES_UPGRADED` | Info | 动作的结果 |
| `HOST_PVE_VERSION_UNTESTED` | Warning | 升级后的 PVE 版本不在测试范围 |
| `HOST_ROOT_NO_SECOND_FACTOR` | Warning | 每天一次 |
| `HOST_DISK_WEAR_HIGH`、`HOST_STORAGE_LOW`、`HOST_TIME_UNSYNCED`、`HOST_CERT_EXPIRING` | Warning | 巡检 |
| `HOST_PENDING_NETWORK_CHANGES` | Critical | 应用 SDN 前发现待应用的网络改动 |
| `HOST_UPLINK_CHANGED` | Critical | 应用 SDN 后发现 `vmbr0` 的地址或默认路由变了；agent 停止一切改动 |
| `HOST_PAUSED`、`HOST_RESUMED` | Warning、Info | 暂停开关生效、解除时各记一次，不管是宿主机上直接建删文件、文件里的到期时间到了，还是 `Pause`、`Resume` 动作；`details.until` 有到期时间时带上 |
| `TEMPLATE_READY`、`TEMPLATE_FAILED` | Info、Warning | |
| `TENANT_STEP_DONE`、`TENANT_STEP_FAILED` | Info、Warning | 一组的某一步对当前输入由没做完变成做完时记一次 `TENANT_STEP_DONE`；组进 `Failed` 时记一次 `TENANT_STEP_FAILED`，带停在哪一步和 `details.reason`（删除用完重试次数时 `step` 为 `Delete`，`reason` 同 `status.failed.reason`，第 4.2 节；错误原文不进事件；停在 `WorkSoftwareInstalled` 时另带 `details.item`、`details.revision`，不带 `logTail`）。都带 `details.step`、`details.generation`。见下面「步骤事件」 |
| `TENANT_READY`、`TENANT_DELETED` | Info | |
| `TENANT_BLOCKED` | Warning | `details.reason` |
| `TENANT_PROXY_CHECK_FAILED` | Warning | 开通或换代理时的验收不过 |
| `TENANT_PROXY_UNHEALTHY`、`TENANT_PROXY_RECOVERED` | Warning、Info | 巡检 |
| `TENANT_GATEWAY_RESTARTED`、`TENANT_GATEWAY_RECREATED`、`TENANT_GATEWAY_RECONFIGURED` | Warning | 自动纠正 |
| `TENANT_WORK_MISSING` | Critical | |
| `TENANT_GATEWAY_DIRECT_NOT_BLOCKED` | Critical | 网关自检发现不经代理也能直连外网 |
| `TENANT_CONFIG_DRIFT` | Warning | `details.diff` |
| `TENANT_VM_BUSY`、`TENANT_VM_BUSY_CLEARED` | Warning、Info | 在等别人的任务或锁满 5 分钟时、之后不再等时各记一次（04 第 4.1 节）；`details` 是 `status.waiting` 的内容，`CLEARED` 另带 `waitedSeconds` |
| `ACCESS_POINT_READY`、`ACCESS_POINT_FAILED` | Info、Warning | 平台接入点第一次（这一代）到 `Ready`；用完重试次数进 `Failed`，带停在哪一步和 `details.reason`（删除时同 `TENANT_STEP_FAILED`） |
| `ACCESS_POINT_RESTARTED`、`ACCESS_POINT_RECREATED`、`ACCESS_POINT_RECONFIGURED` | Warning | 接入点的自动纠正，同网关的三个 |
| `ACCESS_FORWARD_RESTORED` | Warning | 宿主机 nat 表里接入点的端口转发不在或被改，已写回（含宿主机重启后）；`details.diff` |
| `ACCESS_UNREACHABLE`、`ACCESS_REACHABLE` | Warning、Info | `SSHReachable` 变假、变回真；`details.reason` |
| `ACCESS_ACCOUNT_APPLIED`、`ACCESS_ACCOUNT_REMOVED` | Info | 接入点上一组的账号写入（新建或内容变了）、撤掉；`details.tenant`、`details.accountDigest` |
| `ACCESS_RELAY_CHECK_FAILED` | Warning | 一个账号的中转核对由通过变成不通过（或第一次就不通过）；`details.tenant`、`details.result` |
| `DRIFT_FLAPPING`、`DRIFT_FLAPPING_CLEARED` | Critical、Info | 防抖 |
| `ORPHAN_VM_FOUND`、`ORPHAN_VNET_FOUND` | Warning | 每个对象只在首次发现和消失时各记一次；消失时 `details.gone` 为真 |
| `DELETE_QUOTA_EXCEEDED`、`DELETE_QUOTA_GRANTED` | Critical、Warning | |
| `ACTION_ACCEPTED`、`ACTION_SUCCEEDED`、`ACTION_FAILED`、`ACTION_REJECTED`、`ACTION_EXPIRED` | Info 或 Warning | |
| `AGENT_STARTED`、`AGENT_UPGRADE_STAGED`、`AGENT_UPGRADE_CONFIRMED` | Info | |
| `AGENT_UPGRADE_ROLLED_BACK` | Critical | agent 启动时发现 `failed.json` 里有还没报过的行（回滚脚本每回滚一次追加一行，04 第 11 节）：每行记一条，`details` 带版本、指纹和回滚的时间；报到第几行记在 `meta.upgrade_failed_reported`（05 第 3.1 节） |
| `AGENT_STORE_CREATED` | Critical | 本地库是新建的（第一次启动之外出现就说明库被重建了） |
| `CONTROLLER_STALE_REJECTED`、`CONTROLLER_UNKNOWN_REJECTED` | Critical | 因第 13 条底线拒绝了一个写请求（读请求不记）；`details` 带对方报的实例标识（最多 64 个字符）、代际号、本机记着的代际号和接口。同一个实例标识和代际号在 agent 的一次运行里只记一次 |
| `CONTROLLER_TAKEOVER` | Critical | 接管 |
| `RESOURCE_REJECTED` | Warning | 下发被拒；`details.code` |
| `INVARIANT_VIOLATION` | Critical | 下发的声明违反底线被拒收（和 `RESOURCE_REJECTED` 各记一条），`details` 带第几条（`invariant`）和错误信息；数据密钥换了、本地密钥作废时也记一条（05 第 3.5 节）。宿主机动作因第 11 条被拒（间隔不够、手上有事）是这条底线平常的用法，控制面事先不查，只记 `ACTION_REJECTED` |

控制面自己产生的事件用 `CP_` 前缀：`CP_HOST_OFFLINE`、`CP_HOST_ONLINE`、`CP_RECONCILE_CONFLICT`、`CP_PROXY_MARKED_BAD`、`CP_PROXY_SWAP_SUSPENDED`、`CP_TENANT_UNSCHEDULABLE`、`CP_TENANT_SOFTWARE_SKIPPED`（Warning，2026-12-28 起不再产生：调度时取的就是当时的全部安装项，08 第 5.24 条；以前的记录还在，`details.skipped` 列出跳过的名字）、`CP_BACKUP_DONE`、`CP_BACKUP_FAILED`、`CP_BACKUP_UPLOADED`（Info，`details` 带对象名和大小）、`CP_BACKUP_UPLOAD_FAILED`（Critical，`details` 带对象名和错误码；连着失败只记第一次）、`CP_EPOCH_MISMATCH`（Critical：启动时数据库和密钥目录的代际号对不上，或 agent 拒绝了这个控制面，`details` 带宿主机、错误码、agent 的代际号）、`CP_AGENT_STORE_CHANGED`、`CP_CERT_RENEWED`、`CP_HOST_ENROLLED`（Info，`details` 带预检报告）、`CP_HOST_ENROLL_FAILED`（Warning，`details` 带失败的步骤和预检报告）、`CP_AGENT_REINSTALLED`（Info，`details` 带装上的版本和两个选项）。`CP_HOST_LAYOUT_MIGRATED`（Info，宿主机上的布局迁到了新名字，`details` 带改了东西的步骤和新 agent 的 `/v1/info` 摘要）、`CP_HOST_LAYOUT_MIGRATION_FAILED`（Warning，迁移停在某一步，`details` 带步骤、错误、退没退回、退回后旧 agent 答没答；没退回或旧 agent 不答时为 Critical），04 第 15.5 节。agent 的 `CONTROLLER_TAKEOVER` 进控制面时，`details` 里补上 `epochLabel`、`previousEpochLabel`、`CP_FIREWALL_VERIFY_FAILED`（Warning，防火墙事务的外部验证有一项不过，`details` 写明是哪一项；不确认，等 agent 回退）、`CP_FIREWALL_GAVE_UP`（Critical，事务回退后自动再试的那一次也没成，停下等你处理）。`CP_TAKEOVER_DONE`（Warning，一次接管做完，`details` 是接管的返回；有暂不下发或冲突的资源时为 Critical）、`CP_HOST_TAKEN_OVER`（Info，一台离线时没接管上的宿主机连上后补做完，`details` 同一台宿主机的那一段）。`CP_AGENT_UPGRADED`（Info，升级确认成功，`details` 带版本和指纹）、`CP_AGENT_UPGRADE_FAILED`（Critical，`details` 带版本、指纹和原因：`ReleaseRejected` 的原因、`RolledBack`、`NoAnswer`）。`CP_PROBE_TRIAL_DONE`（Info，预检试写跑完且没有残留，`details` 是试写报告；报告里某项为 `Fail` 是对 PVE 行为的结论，不算试写失败）、`CP_PROBE_TRIAL_FAILED`（Warning，没跑完或有残留，`details` 带失败的步骤、错误和能取到的试写报告）。`CP_ACCESS_UNREACHABLE`（Warning，控制面从外面连平台接入点上某一组的公网端口由通过变成不通过，`details` 带宿主机、编号、端口、结论）、`CP_ACCESS_REACHABLE`（Info，恢复），见 03 第 3.2a 节。`CP_LOGIN_FAILED`（Warning，M9：管理界面的登录连续失败、限速生效时记一条，`details` 带连续失败的次数和限速的时长；不是每次失败一条，11 第 3.6 节。2026-12-18 起按来源计，`details` 另带 `source`，一个来源第一次被锁时记一条）。`CP_LOGIN_PAUSED`（Critical，2026-12-18 加：最近一小时内全部来源的登录和重新验证合计错满 50 次，全部暂停 15 分钟，`details` 带失败次数和暂停的时长，03 第 4.9 节）。`CP_LOGIN_OTP_CHANGED`（Warning，2026-12-20 加：登录要不要一次性码改了，开和关都记，`details` 带 `required`、`source`，03 第 4.9 节）。`CP_FIREWALL_CONFIRMED_LOCALLY`（Warning，2026-12-18 加：外部确认关着时防火墙事务只在本机确认，`details` 带事务号和规则摘要；外面连不连得进来没测过，03 第 3.3 节）。`CP_ENVIRONMENT_REQUESTED`（Info，M14：有用户申请环境，`details` 带申请和用户的标识，不带邮箱）、`CP_USER_SERVICES_BLOCKED`（Warning，M14：用户要开服务端口而做不了，`details.reason` 是第 7.4 节服务端口那张表里的值；同一组同一原因 24 小时记一次）、`CP_MAIL_FAILED`（Warning，M14：给用户的邮件发不出去，`details` 只带 SMTP 数字状态码 `code` 和固定错误分类 `class`，取值见 03 第 4.13 节；连着失败只记第一次）、`CP_MAIL_LIMIT_REACHED`（Warning，M14：当天带链接或验证码的邮件到了全站上限，`details` 带是哪个上限 `limit`（`registration` 或 `total`）和封数 `count`）。用户登录失败不记事件，只记审计：登录页是公开的，记了会把别的事件淹掉。

购买与续费的两个：`CP_CLEANUP_DISARMED`（Warning，到期自动销毁自己关掉了，`details.reason` 为 `ScanGap`、`ClockBack` 或 `BulkExpiry`）、`CP_PAYMENT_UNMATCHED`（Critical，付款通知 30 分钟后仍对不上订单，`details` 带渠道、支付会话或交易号、事件编号），见 14 第 2、3 节。

**步骤事件。** 只在状态变化时记，重新观察仍是做完的、退避中重试的都不记：开通一组记十条 `TENANT_STEP_DONE`（没有安装项的组也是十条，最后一步一进来就算完成），换代理三条，重装工作 VM 四条，重建网关四条；agent 升到带 `WorkSoftwareInstalled` 的版本后，已有的每一组补记这一步的一条；宿主机配置平时没有；迁家族时 `SDNReady`、`PoolsReady`、`ObjectsMigrated` 各一条；agent 升到带 `ObjectsMigrated` 的版本后，每台宿主机补记这一步的一条。事件和步骤状态在同一个本地事务里落盘，进程在中间被杀也不会丢一条或多记一条。模板的步骤不记事件，只有 `TEMPLATE_READY`、`TEMPLATE_FAILED`。

事件的 `message` 和 `details` 里不出现密钥内容。

---

## 9. 内置默认值汇总

实现时集中放在一个文件里，方便核对。

| 项 | 值 | 可配置 |
|---|---|---|
| 步骤退避 | 5 秒起，每次翻倍，上限 `backoffMaxSeconds`（600） | 上限可配 |
| 重试预算 | `retryBudget`（8），按连续失败计；执行成功而观察仍不满足也算一次失败（01 第 7 节） | 可配，硬上限 20 |
| 全局暂时性错误的退避 | 5 秒起翻倍，上限 60 秒；不计预算。退避期内所有步骤都不动手；退避期满放行下一次尝试，这次再失败才翻倍（退避期内读到的失败不算一次尝试）；任何一次成功清零 | 否 |
| 定时重新调和 | Tenant 60 秒，步骤都做完后 30 秒（健康巡检，01 第 9.4 节）；HostConfig 60 秒；Template 只在未就绪时 30 秒 | 否 |
| 防抖 | 一小时内纠正超过 `flapLimitPerHour`（5）次；连续 1 小时没有偏差后恢复 | 次数可配 |
| 删除额度 | `deleteQuotaPerHour`（3），滚动一小时 | 可配，硬上限 10 |
| 销毁保留期 | 24 小时（控制面侧） | 每次请求可指定 |
| 防火墙事务超时 | 300 秒；写规则加等生效超过 60 秒 agent 自己立即回退 | 否 |
| 升级试用期 | 600 秒；切换前等待手上任务最多 300 秒 | 否 |
| 开通时换代理 | 每组最多 3 次；同一宿主机连续 4 个失败熔断 | 控制面配置 |
| 代理自检 | 两轮，间隔 30 秒；巡检每 10 分钟，连续 3 次不过才让 `ProxyHealthy` 变假 | 否 |
| 容量不足的重新评估 | 5 分钟 | 否 |
| Guest Agent 的就绪等待 | 网关和平台接入点 180 秒；工作 VM 和建模板的临时 VM 300 秒 | 否 |
| Guest Agent 单次调用的硬超时 | 按调用种类：`claudam-gw status` 15 秒；`claudam-gw restart-services` 60 秒；`claudam-gw apply` 和工作 VM 的验收探测 120 秒；工作 VM 里启动一项安装（`work-install-start`）30 秒、查一项的进度（`work-install-status`）15 秒；`claudam-gw selfcheck` 150 秒；`cloud-init status --wait` 300 秒；建模板时的每条安装命令 300 秒（建议值）。`claudam-ap apply` 120 秒；`claudam-ap status` 15 秒；`claudam-ap account put`、`account delete`、`check` 各 30 秒；`claudam-ap restart-services` 60 秒。没有列出的一律 120 秒 | 否 |
| Guest Agent 的输出上限 | 64 KiB | 否 |
| 安装项的上限 | 一份列表 16 项；`script` 每项 16 KiB、合计 64 KiB；`verify` 512 字节；`timeoutSeconds` 60 到 1800、缺省 600、合计 3600（第 4.3 节） | 否 |
| 安装的时限 | 脚本按各项的 `timeoutSeconds`，在 VM 里由 `timeout` 管，到点 10 秒后强杀；`verify` 60 秒；agent 自己的兜底是这一项的 `timeoutSeconds` 加 90 秒，单调时钟，从看到这一项在跑起算，agent 重启后重新计 | 否 |
| 安装查进度的间隔 | 5 秒（调和引擎对「进行中」的重排间隔），不计失败、不退避 | 否 |
| 安装的失败上限 | 同一项连续 3 次（第 7.2 节） | 否 |
| 安装失败带回的日志 | 最后 1 KiB，滤成可打印的 ASCII | 否 |
| 开放的服务端口 | 每组至多 8 个，缺省没有；1024 到 65535，除去 1080、2222、5353、7890、7891（第 4.4 节） | 否 |
| 服务端口的并发 | 每个网关合计 256 个并发连接、每秒 500 个新建（突发 1000），超过的回 RST（04 第 6.1 节；沙箱里定的，07 第 2.35 节） | 否 |
| 用户端（M14） | 会话空闲 7 天、最长 30 天；重新验证 10 分钟；注册和找回的链接 30 分钟；验证码 10 分钟、错 5 次作废 | 会话的两项可配 |
| Meridian（M14，13 第 3～6 节） | 每个最多 10 把密钥，名称 1～48 字符；页面 60 秒刷新，同一组至少隔 10 秒才再读；额度满 5 分钟不显示；明文最多显示 60 秒 | 10 把是负责人定的，其余先按设计值做 |
| 用户的重装 | 每组 24 小时 2 次；每台宿主机每小时至多 1 次来自用户（同时占「删除额度」） | 否 |
| 用户的组数 | 每人 1；同时一个待批的申请 | 组数由你逐人改 |
| 给用户的邮件 | 每个收件地址每小时 3 封、每天 10 封；每个来源每小时 10 封；带链接或验证码的全站每天 200 封，其中注册信最多 120 封 | 否 |
| 密码计算的并发 | 用户端、管理端各一份：同时 2 个，排队至多 8 个、等 5 秒（03 第 4.9 节） | 否 |
| 平台接入点的巡检 | `claudam-ap status` 每 5 分钟；端口转发每 1 分钟；从宿主机连接入点上每个生效账号的 sshd（各自的端口）每 5 分钟，某个端口连续 2 次不过才让 `SSHReachable` 变假，一次通过就变回真；每个账号的中转核对在写入后做一次，之后每 30 分钟一次 | 否 |
| 宿主机动作最小间隔 | 重启 30 分钟；软件包升级 60 分钟 | 否 |
| 宿主机只报告项的阈值 | 固态盘磨损 80%；存储剩余不足 15%；agent 证书剩余不足 30 天；测过的 PVE 版本 `9.3.` 系列 | 否 |
| 证书 | 有效期 2 年，剩余不足 30 天时续期；CA 10 年 | 控制面配置 |
| 保留期 | agent：事件 30 天，动作与执行日志 90 天，启动时清一次、之后每天一次；墓碑永久。控制面：事件 180 天，随每分钟的周期任务分批清；审计和历史不清 | 否 |
| 连接状态阈值 | 1 分钟、10 分钟（01 第 5.1 节） | 否 |
| 全量对账 | 10 分钟，以及每次重新连上 | 控制面配置 |

---

## 10. AccessPoint

平台接入点（08 第 5.11 到 5.15 条）。每台宿主机同时至多一份没有清除的，名字 `ap-<序号>`（第 1.1 节）。没有这份声明时 agent 什么都不建，和本期之前一样。控制面在你第一次设置接入点时生成第 1 版（03 第 4.8 节）。做法在 04 第 14 节。

### 10.1 `spec`

```yaml
spec:
  state: Present                  # Present | Absent
  vmid: 10100
  incarnation: 1
  template: ap-2026.12.1
  storage: local
  sizes: {cores: 2, memoryMiB: 2048, diskGiB: 4}
  address: 10.221.1.2/24
  exposure: {basePort: 20000}
  accounts:
    - tenant: aB3xQ9
      workIncarnation: 1
      workHostKey: "ssh-ed25519 AAAA…"
      authorizedKeys: ["ssh-ed25519 AAAA…"]
      platformKey: {name: platkey-aB3xQ9, version: 1}
      hostKey: {name: aphost-aB3xQ9, version: 1}
```

| 字段 | 取值 | 可变性 | 用在哪一步 |
|---|---|---|---|
| `state` | `Present`、`Absent` | 可变（`Absent` 之后不能改回） | 删除 |
| `vmid` | 机器号 × 10000 + 100 | 不可变 | |
| `incarnation` | 正整数，只增 | 可变 | `AccessPointCreated`：加一即重建 |
| `template` | 本机角色为 `Access` 的模板名 | 仅创建时 | `AccessPointCreated` |
| `storage` | `local` | 不可变 | `AccessPointCreated` |
| `sizes` | 整数；各项不超过 `HostConfig` 的 `capacity.platformReserve`；`diskGiB` 等于模板的磁盘 | 仅创建时 | `AccessPointCreated` |
| `address` | `10.221.<机器号>.2/24` | 不可变 | |
| `exposure.basePort` | 整数。第 n 号位那一组的端口是 `basePort + n`，整段 `basePort + 1` 到 `basePort + 240` 要在 1024 到 32767 之间，段内不能有 22、111、2222、3128、8006、9443（底线 1、14）；控制面另外要求段内没有 `HostConfig` 的 `firewall.extraRules` 放行的端口。控制面缺省 20000（08 第 5.14 条） | 可变 | `AccessPointForwarded` |
| `accounts` | 0 到 240 项，按 `tenant` 的字节序排序，`tenant` 不重复 | 可变 | 不是步骤的输入。步骤都做完后由控制器逐个对齐（04 第 14.7 节） |
| `accounts[].tenant` | 编号 | — | |
| `accounts[].workIncarnation` | 正整数 | — | 这把主机公钥属于工作 VM 的哪一代 |
| `accounts[].workHostKey` | 一行 `ssh-ed25519` 公钥，只有类型和内容两段，不带注释 | — | |
| `accounts[].authorizedKeys` | 1 项（本期上限，以后放宽不改格式）。每项是一行 OpenSSH 公钥，只有类型和内容两段，不带选项、不带注释；类型限 `ssh-ed25519`、`ecdsa-sha2-nistp256`、`ecdsa-sha2-nistp384`、`ecdsa-sha2-nistp521`、`sk-ssh-ed25519@openssh.com`、`sk-ecdsa-sha2-nistp256@openssh.com`。一行不超过 512 字节，只含可打印 ASCII；内容按 base64 解开后必须是这个类型的公钥（类型名对得上，ECDSA 的点在曲线上），多一个字节也不收 | — | |
| `accounts[].platformKey` | 密钥引用，名字必须是 `platkey-<这一组的编号>` | — | |
| `accounts[].hostKey` | 密钥引用（`SSHPrivateKey`），名字必须是 `aphost-<这一组的编号>`：这一组的 sshd 用的主机私钥。每组一把，不共用（08 第 5.14 条） | — | |

账号里没有中转地址，也没有对外端口。agent 从这一组自己的 `Tenant` 声明里取 `gateway.egressAddress`、`gateway.relay.port` 和号位（端口是 `basePort` 加号位，算法在 `internal/core`），不信接入点声明里的任何地址：一个账号只可能连到它自己那一组的网关，只可能听它自己号位的那个端口。

一个账号只在下面几条都成立时生效（写进接入点），否则不写、已写的撤掉，状态里记为 `Inactive`：本机有这一组的 `Tenant`，`state` 为 `Present`，`everReady` 为真，阶段不是 `Deleting`、`Deleted`；`spec.work.incarnation` 等于 `workIncarnation`。最后一条挡住重装之后、新主机公钥还没送到之前的那段时间。

不收 RSA 公钥：240 个账号要放得进一份声明（资源上限 256 KiB，03 第 1.1 节），RSA 公钥一把就要 700 多字节。注释只存在控制面，不下发：注释是租户写的任意文字，而经 Guest Agent 送进去的输入只能是 ASCII（04 第 6 节）。

### 10.2 `status`

```yaml
status:
  observedGeneration: 3
  phase: Ready                    # Pending | Provisioning | Ready | Degraded | Updating | Blocked | Failed | Deleting | Deleted
  everReady: true
  blocked: null                   # 同 Tenant
  failed: null                    # 同 Tenant（删除用完重试次数时）
  waiting: null                   # 同 Tenant（04 第 4.1 节），step 为步骤名、Delete 或 Health
  conditions: [...]               # 第 10.4 节
  vm: {vmid: 10100, incarnation: 1, power: running, template: ap-2026.12.1,
       configDigest: "sha256:…"}
  forward: {ports: "20001:20240", inSync: true}
  accounts:
    - {tenant: aB3xQ9, state: Active, reason: "", accountDigest: "sha256:…", port: 20007,
       sshd: started, hostKeyVersion: 1, hostKeyFingerprint: "SHA256:…",
       relay: {result: Pass, at: "2026-12-15T03:00:00Z"}}
```

`accounts[].state`：

| 值 | 含义 | `reason` |
|---|---|---|
| `Active` | 已写进接入点，最近一次中转核对通过 | 空 |
| `Pending` | 生效条件都满足，还没写进去或还没核对；接入点自己还没就绪时也是它 | `AccessPointNotReady`、`WaitingForSecret`（平台私钥或这一组的主机私钥没收到）或空 |
| `Failed` | 写入失败（含这一组的 sshd 起不来），或中转核对不过 | `ApplyFailed`、`RelayUnreachable`、`HostKeyMismatch` |
| `Inactive` | 不满足第 10.1 节的生效条件，不写 | `TenantNotFound`、`TenantNotDelivered`、`TenantDeleting`、`WorkIncarnationMismatch` |

`HostKeyMismatch` 指经中转看到的工作 VM 主机公钥和账号里的不一样：租户换过主机密钥，或者连到的不是这一组的工作 VM。账号照样留着，但 `claudam-ap connect` 校验不过就拒绝连接，所以这一组实际上进不去，直到控制面送来新的主机公钥（重装之后），或者你处理。中转核对只读主机公钥，不登录工作 VM（底线 12 的精神：交付之后不进租户的 VM 做事）。

`time`、`at` 这类时间只用于显示。

### 10.3 步骤的输入

| 步骤 | 输入字段 | 连带重做 |
|---|---|---|
| `AccessPointCreated` | `vmid`、`incarnation`、`storage` | `AccessPointFirewalled`、`AccessPointConfigured` |
| `AccessPointFirewalled` | `address`、`exposure.basePort`，加本机的机器号（推出 `gwout` 网段） | `AccessPointConfigured` |
| `AccessPointConfigured` | `address`、`exposure.basePort`（接入点里 nftables 放行的端口段） | 无 |
| `AccessPointForwarded` | `address`、`exposure.basePort`，加本机 `agent.yaml` 里的对外网桥和公网地址 | 无 |

账号不在任何一步的输入里：加删一个账号不重做步骤，只启停这一组自己的 sshd，不动别的组的。`basePort` 变了，各组的端口跟着变：`AccessPointFirewalled`、`AccessPointConfigured`、`AccessPointForwarded` 重做，各账号按新端口重写（摘要变了），各组的 sshd 逐个重启到新端口。

### 10.4 条件与阶段

| 条件 | 类 | 为假时的原因码 | `details` |
|---|---|---|---|
| `AccessPointCreated` | 步骤 | `OwnershipConflict`、`TemplateNotReady`、`CloneFailed`、`Rebuilding` | |
| `AccessPointFirewalled` | 步骤 | `ApplyFailed` | |
| `AccessPointConfigured` | 步骤 | `GuestAgentTimeout`、`ApplyRejected`、`ServiceFailed` | `claudam-ap` 的退出码与阶段 |
| `AccessPointForwarded` | 步骤 | `ApplyFailed`、`ForwardingDisabled`（`vmbr0` 或 `plat` 的转发开关不是 1，不计重试预算） | 命令的退出码和错误输出的头一行；读到的转发开关 |
| `AccessPointRunning` | 健康 | `Stopped`、`Missing`、`Flapping` | |
| `AccessPointHealthy` | 健康 | `ServiceDown`、`ConfigDrifted`、`FilesModified`、`GuestAgentTimeout`、`Flapping` | |
| `PortForwardInSync` | 健康 | `Missing`、`Modified`、`Flapping` | 差异 |
| `SSHReachable` | 健康 | `Unreachable`、`HostKeyMismatch` | 哪些编号的端口不通或主机公钥不是这一组的，各自连续不过的次数 |
| `AccountsInSync` | 健康 | `ApplyFailed` | 写不进去的编号 |
| `ConfigInSync` | 健康 | `SizesChanged`、`FirewallRulesChanged`、`MarkerMissing` | 差异列表 |

任何步骤条件都可能出现的通用原因同第 7.2 节：`RetryBudgetExhausted`、`Paused`、`WaitingForHost`（`HostConfig` 的 `SDNReady` 或 `FirewallConfirmed` 没就绪）、`InProgress`。

`SSHReachable` 是从宿主机连接入点上各组的 sshd（04 第 14.6 节），测不到公网端口那一段；那一段由控制面从你的电脑上测，不进这里的条件。中转核对不过只记在账号上，不进 `AccountsInSync`：租户自己换了主机密钥不该让接入点一直 `Degraded`。

阶段：`Absent` 时同 `Tenant`（01 第 4.3 节），只看删除的几步：删完是 `Deleted`，删除被挡住是 `Blocked`，删除用完重试次数是 `Failed`，其余是 `Deleting`。不是 `Absent` 时：`blocked` 非空是 `Blocked`（原因只有 `OwnershipConflict`：接入点不动 SDN，删它也不计删除额度）；有步骤用完重试次数是 `Failed`；有步骤没做完：`everReady` 为假时依赖没就绪是 `Pending`、否则 `Provisioning`，`everReady` 为真是 `Updating`；步骤都做完而有健康条件为假是 `Degraded`；否则 `Ready`。接入点的阶段不影响任何一组的阶段。

---

## 变更记录

2026-12-09：首版，随 v0.4 设计包。

2026-12-09：开工前补细节（10 第 7 节）。第 1.2 节增加「摘要在版本之间不变」；第 9 节 Guest Agent 的超时改为按调用种类列出，与 04 对齐。

2026-12-09：第 5 节补上 `HostConfig` 各段的输入（实现 M0 时发现没写）。

2026-12-09：实现 M1 时补：第 7.4 节列出两边共用的通用错误码（`NotFound`、`Unavailable`、`Internal`、`NotDeletable`、`NotInTrial`）和 cc-control 对你的接口用的 `Unauthorized`、`Forbidden`、`ConfirmationRequired`、`Conflict`。

2026-12-09：实现 M2 时补：第 8 节加 `CP_HOST_ENROLLED`、`CP_HOST_ENROLL_FAILED`、`CP_AGENT_REINSTALLED` 三个控制面事件。接入和重装的结果原先只在宿主机的 `enroll_step`、`enroll_error` 里，预检报告无处存放。

2026-12-08：实现 M3 时补：`SSHHardened` 加原因码 `NoAuthorizedKey`（授权密钥文件里没有公钥，不关密码登录），见《04》第 12.1 节。

2026-12-08：实现 M3 时补：第 2.3 节写明控制面生成的初始 `HostConfig`（第一次 `PATCH` 时以它为底生成，接入时不自动下发；数据盘留空、附加规则只带 ping）；第 8 节加 `CP_FIREWALL_VERIFY_FAILED`、`CP_FIREWALL_GAVE_UP` 两个控制面事件。原设计没写初始声明从哪来，也没有给外部验证失败和放弃重试留事件代码。

2026-12-08：实现 M4 时补：第 5 节加 `Template` 四步的输入。

2026-12-08：实现 M6 时补：第 9 节写明步骤都做完的 Tenant 每 30 秒重新调和一次，与 01 第 9.4 节「本平台的 VM」巡检 30 秒一致（原表只写了 60 秒，满足不了 06 里「网关被停 30 秒内发现」）。

2026-12-08：实现 M6 时补：第 8 节写明孤儿消失时用同一事件代码、`details.gone` 为真；第 9 节加宿主机只报告项的阈值（04 第 4.7 节）。原设计没有消失事件的代码，也没给阈值。

2026-12-08：实现 M6 时补：第 9 节「全局暂时性错误的退避」写明退避期满后放行下一次尝试、退避期内的失败不翻倍（环境类故障测试发现退避期满后不再尝试的缺陷）。
2026-12-08：实现 M7 时补：第 8 节加 `CP_TAKEOVER_DONE`、`CP_HOST_TAKEN_OVER` 两个控制面事件，记录接管的结果。
2026-12-08：实现 M7 时补：第 8 节加 `CP_AGENT_UPGRADED`、`CP_AGENT_UPGRADE_FAILED`。

2026-12-08：负责人定：证书剩余有效期不足 30 天时续期（原为不足一半）。

2026-12-09：负责人同意试写由控制面启动：第 8 节加 `CP_PROBE_TRIAL_DONE`、`CP_PROBE_TRIAL_FAILED`。

2026-12-09：负责人定（R3 前）：`ssh.passwordAuthentication` 允许 `true`，只能由 `true` 改为 `false`；为 `true` 时 SSH 段不动 `sshd`，`SSHHardened` 为假、原因 `PasswordAuthAllowed`，宿主机不可调度。第 1.3 节补一段单向规则的说明。

2026-12-09：R3 后补：第 9 节「重试预算」写明执行成功而观察仍不满足也算一次失败。

2026-12-10：第 8 节写明步骤事件何时记：`TENANT_STEP_DONE`、`HOST_STEP_DONE` 在一步对当前输入由没做完变成做完时记一次，`HOST_STEP_FAILED` 在一段用完重试或碰上不可重试的错误时记一次，`TENANT_STEP_FAILED` 照旧在组进 `Failed` 时记；与步骤状态同一事务落盘。原来这三条只在表里，代码从没发出过（R7 第 6 步发现，负责人定补上）。

2026-12-11：第 8 节写明 `HOST_PAUSED`、`HOST_RESUMED` 按暂停开关的实际变化记，含在宿主机上直接建删暂停文件和到期。原来只在 `Pause`、`Resume` 动作里记（R8 第 2 步发现，负责人定改）。

2026-12-13：第 8 节 `CP_AGENT_REINSTALLED` 的 `details` 带装上的版本（03 第 4.3 节重装可选版本）。

2026-12-13：第 8 节写明 `CP_EPOCH_MISMATCH` 的两种来源和 `details`；`CONTROLLER_TAKEOVER` 进控制面时补可读的代际号（03 第 3.7 节）。

2026-12-13：第 4.2 节 `Tenant` 的状态加 `waiting`；第 8 节加 `TENANT_VM_BUSY`、`TENANT_VM_BUSY_CLEARED`（04 第 4.1 节；负责人定）。

2026-12-14：加第 10 节 `AccessPoint`（平台接入点，08 第 5.11 到 5.13 条）；第 1.1 节加它的命名；第 3 节模板加角色 `Access`；第 6.1 节加密钥类型 `SSHPrivateKey` 和三种名字；第 4.2 节写明工作 VM 主机公钥由控制面另存；第 8 节加 `ACCESS_` 开头的事件；第 9 节加接入点的超时和巡检频率。

2026-12-14：负责人把外面怎么连到接入点改选甲（08 第 5.12 条）：第 10 节 `spec` 去掉 `tunnel`、加 `exposure.port`；加步骤 `AccessPointForwarded`；健康条件 `TunnelUp` 换成 `PortForwardInSync`、`SSHReachable`；第 6.1 节去掉 `aptunnel-<节点名>`；第 8 节事件、第 9 节巡检跟着改。

2026-12-14：第 10.4 节 `AccessPointForwarded` 加原因 `ForwardingDisabled`（04 第 14.4 节）。

2026-12-14：每组一个对外端口、接入点上每组一个 sshd、每组一把主机密钥（08 第 5.14 条）：第 10.1 节去掉 `hostKey`、`exposure.port` 改为 `exposure.basePort`、账号加 `hostKey`；第 10.2 节 `forward` 显示整段、账号加端口和 sshd 的状态；第 10.3、10.4 节跟着改；第 6.1 节主机私钥改名 `aphost-<编号>`；第 8 节 `CP_ACCESS_UNREACHABLE` 的 `details` 带编号；第 9 节巡检按端口。

2026-12-14：第 10 节开头引用的决定改为 08 第 5.11 到 5.15 条。

2026-12-14：第 10.4 节 `AccessPointConfigured` 去掉 `WaitingForSecret`：08 第 5.14 条之后主机私钥按组随账号写入，`ccap apply` 的输入里没有任何密钥（04 第 14.8 节），等密钥只发生在账号上（第 10.2 节 `Pending` 的 `WaitingForSecret`）。阶段一段写明 `Absent` 时的取法同 `Tenant`。第 10.1 节公钥一行的上限 512 字节、内容须与类型相符（M8-02 实现时补）。

2026-12-15：加管理界面（《11-web-admin.md》）：第 7.4 节加错误码 `RateLimited`；第 8 节加事件 `CP_LOGIN_FAILED`。都是 M9 要加的，还没实现。

2026-12-16：第 8 节加事件 `CP_BACKUP_UPLOADED`、`CP_BACKUP_UPLOAD_FAILED`（备份上传到兼容 S3 的存储，08 第 2.16 条）。

2026-12-16：第 6.2 节「保留」写明只清已结束的动作、按结束时间算，以及清掉的动作号为什么不会再被执行；第 9 节保留期一行加清理的时机和控制面的事件、审计、历史，连接状态阈值改为不可配置（原写「控制面配置」，实际没有这个配置项）。原因：agent 和控制面都没有调用清理的代码（方案 `docs/proposals/web-admin.md` 第 12 节第 2、5 条）。

2026-12-16：第 4.2、10.2 节加 `status.failed`：删除用完重试次数时报原因码和那条错误的第一行；第 7.2 节列删除失败的原因码（新增 `NICsAttached`、`DeleteFailed`）；第 8 节写明删除进 `Failed` 时事件的 `step`、`reason`。删 `Kdcj93` 时原因只在 agent 的日志里，控制面看不到（负责人定）。

2026-12-16：第 7.4 节 `Unauthorized`、`Forbidden` 写明会话令牌的情形；加 `PreconditionFailed`；`RateLimited` 写明只挡出示错误令牌的登录（08 第 7.21、8.8、8.9 条，11 第 3 节）。

2026-12-17：加开通时给工作 VM 装环境（08 第 5.16 条，M10）：第 4.1 节 `work.software`；第 4.2 节 `status.work.software`；加第 4.3 节安装项的字段、上限和规则；第 5 节加第十步 `WorkSoftwareInstalled`（无输入）和三处连带重做；第 7.2 节加它的四个原因码、`logTail`、同一项 3 次即停；第 8 节步骤事件的条数（开通十条、重装四条）和 `details.item`；第 9 节两种新调用的超时、安装项的上限和时限。还没实现。

2026-12-17：第 1.2 节写明规范化 JSON 不转义 `<`、`>`、`&`，`spec` 嵌进信封和 agent 的资源视图时字节不能变。M10-03 写测试时发现：控制面用 `json.Marshal` 生成信封，会把 `&&` 改写成 `\u0026\u0026`，带安装项的声明会被 agent 拒收；之前的 `spec` 里没有这三个字符，所以没出过事。

2026-12-17：第 7.2 节写明步骤失败的 `details` 记在本地库里，等退避和进 `Failed` 期间一直带着。原来 agent 只在 `Blocked` 时带 `details`，暂时性失败和用完次数时的 `details`（`WorkVerified` 的探测结果、`GatewayConfigured` 的退出码、安装的 `logTail`）都没带出去。M10-05 写代码时发现。

2026-12-17：第 7.2 节 `PostInstallCheckFailed` 的 `details` 加上 `output`（探测的输出读不懂）。M10-05 写代码时补。

2026-12-17：第 8 节加控制面事件 `CP_TENANT_SOFTWARE_SKIPPED`（负责人定：还没调度的组选的安装项被删了，调度时跳过它照常开通，03 第 3.2 节）。

2026-12-18：第 1 节的 `lastTransitionTime` 写明取变化那一刻的时间。R14 看到 agent 取的是这一轮开始的时刻：第一轮做完的九步显示同一秒（07 第 2.26 节的那一组）。改的是 agent，规则没变。

2026-12-18：第 7.4 节 `ReleaseRejected` 的原因加 `VersionReused`：本机已有这个版本号的程序、指纹不同（04 第 11 节）。

2026-12-18：审查后补：第 7.1 节 `PVEHealthy` 加原因码 `Flapping`（启动 `pve-firewall` 的自动纠正有防抖，代码早就会报），并写明这个条件怎么得出——本机 PVE 接口连不上时 agent 原先一直不发状态，控制面看到的还是上一次的全真；第 8 节写明 `HOST_FIREWALL_DISABLED_EXTERNALLY`、`HOST_PVE_UNREACHABLE`、`HOST_PVE_RECOVERED`、`AGENT_UPGRADE_ROLLED_BACK`、`CONTROLLER_STALE_REJECTED`、`CONTROLLER_UNKNOWN_REJECTED` 何时记、去不去重（原先表里有、代码从来不记），`INVARIANT_VIOLATION` 写明只对声明记，宿主机动作因第 11 条被拒只记 `ACTION_REJECTED`。

2026-12-18：第 7 节「条件为 `Unknown` 时是 `NotEvaluated`」：审查后加了测试（控制器测试里每一次发布的条件都按本节的表核对），发现 agent 把还没轮到的步骤发成假、原因 `NotEvaluated`，控制面会把它当成停下的原因，管理界面会画成失败。改的是 agent（发成 `Unknown`），规则没变。

2026-12-18：第 4.1 节例子里平台公钥的注释随项目改名从 `cc-platform:<编号>` 改成 `claudam:<编号>`。控制面只给以后新开的组这样写；已有的组的 `platformPublicKey` 只在创建时定（第 4.2 节），注释留着旧的，摘要不变。测试数据（`internal/resources/fixture`）的注释留着旧的，它是摘要的固定输入（第 1.2 节）。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（变更记录不改）。第 1.1 节加 `apiVersion` 两种都收；第 2.1 节 `sdn.zone`、平台 VNet 的键、`pools` 按名字的家族校验，加「名字的家族」一段；第 3.1 节网关、接入点的配方版本 2，1 退役；第 6.3 节发布清单两种 `schema` 都收。

2026-12-18：第 7.3 节 `ImageDownloaded`、`Installed` 加原因码 `RecipeRetired`：项目改名后网关和接入点的配方 1（装 `ccgw`、`ccap`）退役，已建好的模板照用，但 agent 不再建它（08 第 3.5 条）。

2026-12-18：第 3.1 节模板的 `status.manifest` 写明 `gwVersion`、`apVersion` 原名 `ccgwVersion`、`ccapVersion`，agent 读本地存的清单时两种都认。原来改名时只换了键名，没写旧记录怎么读：升级之后已建好的模板会丢掉这两个版本号。

2026-12-18：审查后补：第 7.3 节 `BuildVMCreated` 也加 `RecipeRetired`。镜像文件按文件名共用，别的模板下过同名镜像时 `ImageDownloaded` 直接成立，原来会接着建构建 VM、传配置光盘，到 `Installed` 才失败。

2026-12-18：控制面搬到宿主机并对公网（08 第 1.17、8.11 条）：第 8 节加 `CP_LOGIN_PAUSED`、`CP_FIREWALL_CONFIRMED_LOCALLY`，`CP_LOGIN_FAILED` 改按来源计。

2026-12-18：M11-07，迁到新家族（04 第 15.4 节）。第 2.1 节：`sdn.zone`、`pools` 的可变性写明迁家族的例外，家族一段改为经 `migrate-objects` 迁、要修订号 5；第 2.2 节 `pendingChange` 加备注还是旧前缀的情形；第 5 节加 `ObjectsMigrated` 的输入；第 7.1 节加 `ObjectsMigrated`，`SDNReady` 加 `OwnershipConflict`（代码里本来就报，表里漏了）、`LegacyZoneUnsupported`，`PoolsReady` 加 `LegacyPoolNotEmpty`；步骤事件补迁家族和加步骤时各记的一条。

2026-12-18：第 8 节加 `CP_HOST_LAYOUT_MIGRATED`、`CP_HOST_LAYOUT_MIGRATION_FAILED`（布局的迁移，04 第 15.5 节，M11-06）。

2026-12-18：新原因码 `BridgeNotRemoved`（删掉的 VNet 的网桥留在内核里，04 第 4.2 节最后，07 第 2.31 节）：第 7.1 节 `ObjectsMigrated` 加它和清理那次 SDN 事务的原因码；第 7.2 节一组的 `Blocked` 原因和删除失败的原因各加一条。

2026-12-20：第 8 节加 `CP_LOGIN_OTP_CHANGED`（登录的一次性码可以关，08 第 8.11 条）。

2026-12-20：第 3 节 `recipe.version`：网关的配方 3（工作 VM 能 ping 外网，08 第 5.19 条），要修订号 6；网关的配方 2 退役（第 7.3 节 `RecipeRetired`）。

2026-12-21：从外面用工作 VM 里的服务（08 第 5.20 条，M13）：第 2.1 节 `extraRules` 写明 443、80 的用处；第 3.1 节网关的配方 4，要修订号 7；第 4.1 节加 `gateway.services.ports`，新加第 4.4 节；第 5 节两步的输入加它（没有时不参与摘要）；第 7.4 节加开端口被挡的 `details.reason`；第 9 节加两行。还没实现。

2026-12-22：第 5、9 节：服务端口的新建速率从每秒 50 个改成 500 个；什么时候断已有的连接写细（M13 的沙箱核对，07 第 2.35 节）。

2026-12-22：M13 的代码写完，第 3.1 节网关的配方 4 改成现在的；2026-12-21 那一条的「还没实现」作废。

2026-12-24：用户端（M14，08 第 1.19 条）：第 7.4 节加用户端的 `details.reason`；第 8 节加 `CP_ENVIRONMENT_REQUESTED`、`CP_USER_SERVICES_BLOCKED`、`CP_MAIL_FAILED`、`CP_MAIL_LIMIT_REACHED`；第 9 节加五行。资源的字段不变。还没实现。

2026-12-25：第 7.4、9 节补齐 Meridian 绑定、操作核对、交接及时间参数。

2026-12-25：第 9 节密码计算的并发加上管理端那一份，注册信单独设上限。

2026-12-25：第 7.4 节用户端加 `WrongCredential`（M14-04）：不加的话，页面分不出「密码填错了」和「登录已失效」。

2026-12-25：第 8 节写明 `CP_MAIL_FAILED`、`CP_MAIL_LIMIT_REACHED` 的 `details`（M14-05）。

2026-12-26：第 7.4 节按 13 的新做法改 Meridian 的原因码：加 `KeyLimitReached`、`MeridianPort`、`NoMeridianPort`，去掉 `SubscriptionUnavailable`、`OperationPending` 和密钥版本的 412、422；第 9 节改时间参数。

2026-12-27：第 4.3 节：安装项之间可以写「要先装」（`requires`，08 第 5.23 条），控制面核列表里有没有、在不在前面；声明的字段不变，agent 不用改。第 7.4 节加 `RequiredByOthers`。

2026-12-28：第 4.3 节：声明里是全部安装项，次序是安装项页上排的（08 第 5.24 条）；字段、上限、摘要都不变，agent 不用改。第 8 节：`CP_TENANT_SOFTWARE_SKIPPED` 不再产生。

2026-12-28：第 4.3 节加要端口的安装项（`@SERVICE_PORT@`），第 7.4 节加 `ServicePortsFull` 和调度时的三个原因（08 第 5.25 条）；声明的格式不变。

2026-12-29：工作 VM 增加可选 work.meridian，含 port 和 key（meridian-<组编号> 的 SecretRef），随工作 VM 创建。MeridianKey 的 data.key 是 32 字节的十六进制串。两者要求修订号 8。

2026-12-29 · 修订号 8 的 work.meridianPorts 保存本代已标记端口，组内 TLS 凭据随 MeridianKey 交付。工作 VM 上报本代安装项验证结果。

2026-12-31：第 7.4 节加接 Stripe 时的原因和支付渠道的故障分类；`CP_PAYMENT_UNMATCHED` 的 `details` 在争议时带交易号。
